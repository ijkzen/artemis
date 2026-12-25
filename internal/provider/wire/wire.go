// Package wire holds what the three provider adapters share: one HTTP client
// per provider configuration, bounded redirects, an SSE reader, request body
// overlays, and error classification and redaction. It never logs or returns a
// credential.
package wire

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/secret"
)

// Redirect limits. A redirect is followed only when it stays on the original
// origin; credentials never cross hosts.
const (
	MaxRedirects = 3
)

// Errors returned while opening a request. Adapters map them to terminal
// provider errors.
var (
	// ErrCrossOriginRedirect reports a redirect to another scheme or host.
	ErrCrossOriginRedirect = errors.New("provider: cross-origin redirect rejected")
	// ErrTooManyRedirects reports more than MaxRedirects same-origin hops.
	ErrTooManyRedirects = errors.New("provider: too many redirects")
)

// TLSConfig is the per-provider TLS material.
type TLSConfig struct {
	CAFile     string
	CA         []byte
	CertFile   string
	KeyFile    string
	ServerName string
	SkipVerify bool
}

// Config is one provider endpoint configuration. Adapters complete the
// protocol-specific auth header before calling New.
type Config struct {
	ProviderID string
	Protocol   provider.Protocol
	BaseURL    string
	Headers    map[string]string
	Body       map[string]any
	// Auth is the resolved credential. Its zero value means no credential.
	Auth secret.Secret
	// AuthHeader names the header the credential is sent in. Empty means
	// "Authorization"; AuthPrefix is prepended to the value, and defaults to
	// "Bearer " for Authorization.
	AuthHeader string
	AuthPrefix string
	TLS        TLSConfig
	Proxy      string
	// AllowInsecureHTTP permits an http base URL on a non-local host. It is
	// only reachable through global configuration.
	AllowInsecureHTTP bool
	// HTTPClient replaces the built client. Tests use it.
	HTTPClient *http.Client
	// Hooks is the trusted in-process hook registry for session HTTP model
	// requests. Nil runs no HTTP hooks. Only requests carrying a session hook
	// scope on their context trigger hooks; discovery GETs never do.
	Hooks *hook.Registry
}

// Client is one provider's HTTP client.
type Client struct {
	cfg      Config
	endpoint *url.URL
	client   *http.Client
	redactor *Redactor
}

// New validates the base URL and builds the client. The transport is cloned
// from http.DefaultTransport so connection pooling and HTTP/2 stay standard.
func New(cfg Config) (*Client, error) {
	endpoint, err := url.Parse(cfg.BaseURL)
	if err != nil || endpoint.Host == "" || endpoint.User != nil || endpoint.Fragment != "" {
		return nil, fmt.Errorf("provider: invalid base URL")
	}
	if endpoint.Scheme != "https" && endpoint.Scheme != "http" {
		return nil, fmt.Errorf("provider: base URL must be http or https")
	}
	if endpoint.Scheme == "http" && !cfg.AllowInsecureHTTP && !isLocalHost(endpoint.Hostname()) {
		return nil, fmt.Errorf("provider: remote base URL must use https")
	}
	secrets := make([]secret.Secret, 0, len(cfg.Headers)+1)
	if !cfg.Auth.IsZero() {
		secrets = append(secrets, cfg.Auth)
	}
	for _, value := range cfg.Headers {
		secrets = append(secrets, secret.New(value))
	}
	client := cfg.HTTPClient
	if client == nil {
		roundTripper, err := transport(cfg)
		if err != nil {
			return nil, err
		}
		client = &http.Client{
			Transport: roundTripper,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) > MaxRedirects {
					return ErrTooManyRedirects
				}
				// A request may override its endpoint (a model.request hook
				// sets provider.Request.BaseURL); keep every redirect on the
				// origin of the request that was actually sent.
				origin := endpoint
				if len(via) > 0 {
					origin = via[0].URL
				}
				if !sameOrigin(origin, req.URL) {
					return ErrCrossOriginRedirect
				}
				return nil
			},
		}
	}
	return &Client{cfg: cfg, endpoint: endpoint, client: client, redactor: NewRedactor(secrets...)}, nil
}

// transport builds the per-provider transport. A proxy from configuration
// replaces the environment proxy; otherwise the standard HTTPS_PROXY and
// NO_PROXY behavior applies. A missing CA or client certificate is a
// configuration error rather than a silent fallback to public roots.
func transport(cfg Config) (*http.Transport, error) {
	base, _ := http.DefaultTransport.(*http.Transport)
	var t *http.Transport
	if base != nil {
		t = base.Clone()
	} else {
		t = &http.Transport{}
	}
	t.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	t.TLSHandshakeTimeout = 10 * time.Second
	t.ResponseHeaderTimeout = 60 * time.Second
	if cfg.Proxy != "" {
		proxy, err := url.Parse(cfg.Proxy)
		if err != nil || proxy.Host == "" {
			return nil, fmt.Errorf("provider: invalid proxy URL")
		}
		t.Proxy = http.ProxyURL(proxy)
	}
	if cfg.TLS.CAFile != "" || len(cfg.TLS.CA) > 0 || cfg.TLS.CertFile != "" ||
		cfg.TLS.KeyFile != "" || cfg.TLS.ServerName != "" || cfg.TLS.SkipVerify {
		config := &tls.Config{
			ServerName: cfg.TLS.ServerName,
			// SkipVerify is global-only and warned by configuration.
			InsecureSkipVerify: cfg.TLS.SkipVerify, //nolint:gosec // explicit global opt-in
			MinVersion:         tls.VersionTLS12,
		}
		if len(cfg.TLS.CA) > 0 || cfg.TLS.CAFile != "" {
			pool, err := x509.SystemCertPool()
			if err != nil || pool == nil {
				pool = x509.NewCertPool()
			}
			pem := cfg.TLS.CA
			if len(pem) == 0 {
				read, err := os.ReadFile(cfg.TLS.CAFile)
				if err != nil {
					return nil, fmt.Errorf("provider: CA file could not be read")
				}
				pem = read
			}
			if !pool.AppendCertsFromPEM(pem) {
				return nil, fmt.Errorf("provider: CA contains no certificate")
			}
			config.RootCAs = pool
		}
		if cfg.TLS.CertFile != "" || cfg.TLS.KeyFile != "" {
			cert, err := tls.LoadX509KeyPair(cfg.TLS.CertFile, cfg.TLS.KeyFile)
			if err != nil {
				return nil, fmt.Errorf("provider: client certificate could not be loaded")
			}
			config.Certificates = []tls.Certificate{cert}
		}
		t.TLSClientConfig = config
	}
	return t, nil
}

func isLocalHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate()
}

func sameOrigin(base, target *url.URL) bool {
	return strings.EqualFold(base.Scheme, target.Scheme) && strings.EqualFold(base.Host, target.Host)
}

// Endpoint joins the base URL path and the protocol path, preserving a base
// query string used by API-version deployments.
func (c *Client) Endpoint(path string) (string, error) {
	return joinEndpoint(c.endpoint, path), nil
}

// endpointFor resolves the target for a request whose BaseURL may override
// the configured endpoint. An override must satisfy provider.ValidBaseURL so
// a hook cannot redirect a request to a non-HTTPS public host.
func (c *Client) endpointFor(baseURL, path string) (string, error) {
	if baseURL == "" {
		return c.Endpoint(path)
	}
	if !provider.ValidBaseURL(baseURL) {
		return "", fmt.Errorf("provider: invalid base URL override")
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Host == "" {
		return "", fmt.Errorf("provider: invalid base URL override")
	}
	return joinEndpoint(parsed, path), nil
}

func joinEndpoint(base *url.URL, path string) string {
	joined := strings.TrimSuffix(base.Path, "/") + "/" + strings.TrimPrefix(path, "/")
	target := *base
	target.Path = joined
	return target.String()
}

// Transport returns the HTTP transport for tests and diagnostics.
func (c *Client) Transport() http.RoundTripper {
	return c.client.Transport
}

// Redactor returns the client's sanitizer.
func (c *Client) Redactor() *Redactor {
	return c.redactor
}

// Post sends one JSON request. A non-2xx answer is returned as a typed,
// sanitized *provider.Error and the body is closed. A transport failure is a
// retryable provider_unavailable error; context cancellation is returned
// unchanged.
func (c *Client) Post(ctx context.Context, path string, payload any) (*http.Response, error) {
	return c.PostWith(ctx, path, payload, nil)
}

// PostWith sends one JSON request with per-request headers, which overlay the
// configured headers but never the auth header. It is how a model or variant
// adds provider-specific headers without rebuilding the adapter.
func (c *Client) PostWith(ctx context.Context, path string, payload any, headers map[string]string) (*http.Response, error) {
	return c.PostWithBase(ctx, "", path, payload, headers)
}

// PostWithBase is PostWith with an optional per-request base URL override. An
// empty baseURL uses the configured endpoint; an override must pass the same
// public-endpoint shape configuration requires.
func (c *Client) PostWithBase(ctx context.Context, baseURL, path string, payload any, headers map[string]string) (*http.Response, error) {
	endpoint, err := c.endpointFor(baseURL, path)
	if err != nil {
		return nil, &provider.Error{Code: provider.CodeInvalidRequest, Message: "invalid provider endpoint"}
	}
	var body io.Reader
	switch value := payload.(type) {
	case nil:
	case []byte:
		body = strings.NewReader(string(value))
	case json.RawMessage:
		body = strings.NewReader(string(value))
	default:
		raw, err := json.Marshal(value)
		if err != nil {
			return nil, &provider.Error{Code: provider.CodeInvalidRequest, Message: "request could not be encoded"}
		}
		body = strings.NewReader(string(raw))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		return nil, &provider.Error{Code: provider.CodeInvalidRequest, Message: "invalid provider request"}
	}
	c.applyHeaders(req, headers)
	httpClient := c.client
	if c.cfg.Hooks != nil {
		cloned := *c.client
		base := cloned.Transport
		if base == nil {
			base = http.DefaultTransport
		}
		cloned.Transport = &httpHookTransport{base: base, hooks: c.cfg.Hooks, providerID: c.cfg.ProviderID}
		httpClient = &cloned
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, c.transportError(ctx, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer func() { _ = resp.Body.Close() }()
		return nil, ReadHTTPError(resp, c.redactor)
	}
	return resp, nil
}

// Get sends one JSON GET. It is used for discovery endpoints such as the
// provider's model list; the redirect, TLS, proxy, and redaction rules are the
// same as a request. A non-2xx answer is a typed, sanitized error.
func (c *Client) Get(ctx context.Context, path string) (*http.Response, error) {
	endpoint, err := c.Endpoint(path)
	if err != nil {
		return nil, &provider.Error{Code: provider.CodeInvalidRequest, Message: "invalid provider endpoint"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, &provider.Error{Code: provider.CodeInvalidRequest, Message: "invalid provider request"}
	}
	c.applyHeaders(req, nil)
	req.Header.Set("Accept", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, c.transportError(ctx, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer func() { _ = resp.Body.Close() }()
		return nil, ReadHTTPError(resp, c.redactor)
	}
	return resp, nil
}

// applyHeaders sets the standard headers, the configured headers, the
// per-request headers, then the auth header. Configuration and variants
// cannot override Host, Content-Length, or Connection.
func (c *Client) applyHeaders(req *http.Request, extra map[string]string) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	for name, value := range c.cfg.Headers {
		switch strings.ToLower(name) {
		case "host", "content-length", "connection":
			continue
		}
		req.Header.Set(name, value)
	}
	for name, value := range extra {
		switch strings.ToLower(name) {
		case "host", "content-length", "connection":
			continue
		}
		req.Header.Set(name, value)
	}
	if c.cfg.Auth.IsZero() {
		return
	}
	header := c.cfg.AuthHeader
	if header == "" {
		header = "Authorization"
	}
	prefix := c.cfg.AuthPrefix
	if prefix == "" && strings.EqualFold(header, "Authorization") {
		prefix = "Bearer "
	}
	req.Header.Set(header, prefix+c.cfg.Auth.Value())
}

// transportError classifies an error from http.Client.Do. A redirect sentinel
// and a canceled context are preserved; everything else is a retryable
// unavailable failure with a sanitized message.
func (c *Client) transportError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	switch {
	case errors.Is(err, ErrCrossOriginRedirect), errors.Is(err, ErrTooManyRedirects):
		return err
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	}
	return &provider.Error{
		Code:      provider.CodeUnavailable,
		Message:   c.redactor.Sanitize(err.Error()),
		Retryable: true,
	}
}

// MaxRetryAfter is the longest server ask a retry may honor. A longer ask
// fails instead of stalling the execution.
const MaxRetryAfter = 15 * time.Minute

// DecodeJSON reads a bounded non-streaming response body.
func DecodeJSON(resp *http.Response, target any) error {
	defer func() { _ = resp.Body.Close() }()
	decoder := json.NewDecoder(io.LimitReader(resp.Body, 32<<20))
	if err := decoder.Decode(target); err != nil {
		return &provider.Error{Code: provider.CodeIncompleteStream, Message: "provider response could not be decoded", Retryable: true}
	}
	return nil
}

// IsSSE reports whether the response is an event stream.
func IsSSE(resp *http.Response) bool {
	return strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream")
}
