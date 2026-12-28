// Package registry resolves configured providers into wire adapters. It owns
// the internal provider contract: callers name a provider/model reference and
// never see a protocol type. Only the three HTTP/SSE adapters (OpenAI Chat,
// OpenAI Responses, Anthropic Messages) are constructed; there is no provider
// WebSocket transport or provider-hosted tool execution (V2 alignment #22).
package registry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/credential"
	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/wire"
	"github.com/ijkzen/artemis/internal/provider/wire/anthropicmessages"
	"github.com/ijkzen/artemis/internal/provider/wire/openaichat"
	"github.com/ijkzen/artemis/internal/provider/wire/openairesponses"
	"github.com/ijkzen/artemis/internal/secret"
)

// Availability reasons exposed by List.
const (
	ReasonUnsupportedProtocol = "provider_unsupported_protocol"
	ReasonBaseURLMissing      = "provider_base_url_missing"
	ReasonAuthMissing         = "provider_auth_missing"
	ReasonBaseURLInvalid      = "provider_base_url_invalid"
	ReasonDisabled            = "provider_disabled"
)

// Options configures a registry.
type Options struct {
	// Resolve returns the effective configuration for a workspace, or the
	// global one for an empty workspace ID.
	Resolve func(ctx context.Context, workspaceID string) (*config.Resolved, error)
	// Credentials is the credential store consulted after explicit and
	// environment sources. Nil skips the store.
	Credentials *credential.Store
	// Getenv reads an environment variable. Nil uses os.Getenv.
	Getenv func(string) string
	// CatalogEnv returns the catalog environment names for a provider. Nil
	// skips that source.
	CatalogEnv func(providerID string) []string
	// Model resolves the selected model's protocol override, wire model ID,
	// and variant overlay. Nil leaves the reference unchanged.
	Model func(ctx context.Context, workspaceID, providerID, modelID, variant string) (ModelConfig, error)
	// Logger receives diagnostics that never contain a credential.
	Logger *slog.Logger
	// Hooks receives session HTTP hook events from adapter requests. Nil runs
	// no HTTP hooks.
	Hooks *hook.Registry
}

// ModelConfig is one resolved model's wire identity and request overlay.
type ModelConfig struct {
	WireID          string
	Protocol        provider.Protocol
	Options         provider.RequestOptions
	MaxOutputTokens int64
}

// Registry implements provider.Provider over the configured providers.
type Registry struct {
	opts Options

	mu    sync.Mutex
	cache map[string]provider.Provider
}

// New builds a registry.
func New(opts Options) *Registry {
	if opts.Getenv == nil {
		opts.Getenv = os.Getenv
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Registry{opts: opts, cache: map[string]provider.Provider{}}
}

// Invalidate drops cached adapters. A credential write calls it so the next
// request resolves the new value.
func (r *Registry) Invalidate() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cache = map[string]provider.Provider{}
}

// Stream implements provider.Provider.
func (r *Registry) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	resolved, err := r.resolve(ctx, req.WorkspaceID)
	if err != nil {
		return nil, &provider.Error{Code: provider.CodeUnavailable, Message: "configuration is unavailable"}
	}
	if len(resolved.Settings.Providers) == 0 {
		return nil, &provider.Error{Code: provider.CodeUnavailable, Message: "no model provider is configured"}
	}
	providerID, modelID, variant, ok := splitReference(req.Model)
	if !ok {
		return nil, &provider.Error{
			Code:    provider.CodeInvalidRequest,
			Message: "model reference must be provider/model",
		}
	}
	configured, found := resolved.Settings.Providers[providerID]
	if !found || configured.Disabled {
		return nil, &provider.Error{Code: provider.CodeUnavailable, Message: "provider is not configured"}
	}
	protocol := canonicalProtocol(configured.Protocol)
	wireModel := modelID
	options := provider.RequestOptions{}
	if r.opts.Model != nil {
		modelConfig, err := r.opts.Model(ctx, req.WorkspaceID, providerID, modelID, variant)
		if err != nil {
			return nil, &provider.Error{Code: "model_unavailable", Message: err.Error()}
		}
		if modelConfig.Protocol != "" {
			protocol = modelConfig.Protocol
		}
		if modelConfig.WireID != "" {
			wireModel = modelConfig.WireID
		}
		options = modelConfig.Options
		if modelConfig.MaxOutputTokens > 0 &&
			(req.MaxOutputTokens == 0 || modelConfig.MaxOutputTokens < req.MaxOutputTokens) {
			req.MaxOutputTokens = modelConfig.MaxOutputTokens
		}
	}
	if protocol == "" {
		return nil, &provider.Error{Code: provider.CodeUnsupported, Message: "provider protocol is not supported"}
	}
	if configured.BaseURL == "" {
		return nil, &provider.Error{Code: provider.CodeUnavailable, Message: "provider base URL is not configured"}
	}
	if !validBaseURL(configured.BaseURL) {
		return nil, &provider.Error{Code: provider.CodeInvalidRequest, Message: "provider base URL is invalid"}
	}
	auth := r.resolveAuth(ctx, configured)
	if !auth.noAuth && !auth.configured {
		return nil, &provider.Error{Code: provider.CodeUnavailable, Message: "provider credential is missing"}
	}
	adapter, err := r.adapter(resolved.Revision, configured, protocol, auth)
	if err != nil {
		return nil, err
	}
	req.Model = wireModel
	req.Options = mergeRequestOptions(options, req.Options)
	return adapter.Stream(ctx, req)
}

// ProviderView is the redacted provider summary served by GET /providers. It
// never carries a credential value, header value, body overlay, TLS material,
// or proxy.
type ProviderView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Protocol  string `json:"protocol"`
	BaseURL   string `json:"baseURL"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	// Source is configured, catalog, or project.
	Source string   `json:"source"`
	Auth   AuthView `json:"auth"`
}

// AuthView reports the source of a provider credential without its value.
type AuthView struct {
	Type       string   `json:"type"`
	Configured bool     `json:"configured"`
	Source     string   `json:"source,omitempty"`
	Env        []string `json:"env,omitempty"`
}

// List returns the configured providers in stable ID order. A provider exists
// only when the user declared it: globally, in a project config, or through
// the settings editor. The catalog never contributes entries, and neither a
// catalog/env or stored credential nor no-auth summons an unconfigured
// provider (ADR-0012; OpenCode V2 alignment #23, 2026-12-25, independent of
// #22's three-protocol scope).
func (r *Registry) List(ctx context.Context, workspaceID string) ([]ProviderView, error) {
	resolved, err := r.resolve(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(resolved.Settings.Providers))
	for id := range resolved.Settings.Providers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	views := make([]ProviderView, 0, len(ids))
	for _, id := range ids {
		configured := resolved.Settings.Providers[id]
		source := "configured"
		if configured.Project {
			source = "project"
		}
		protocol := canonicalProtocol(configured.Protocol)
		auth := r.resolveAuth(ctx, configured)
		view := ProviderView{
			ID:        id,
			Name:      configured.Name,
			Protocol:  string(protocol),
			BaseURL:   configured.BaseURL,
			Available: true,
			Source:    source,
			Auth: AuthView{
				Type:       string(configured.Auth.Type),
				Configured: auth.configured,
				Source:     auth.source,
				Env:        append([]string(nil), configured.Auth.Env...),
			},
		}
		if view.Name == "" {
			view.Name = id
		}
		switch {
		case configured.Disabled:
			view.Available, view.Reason = false, ReasonDisabled
		case protocol == "":
			view.Available, view.Reason = false, ReasonUnsupportedProtocol
			view.Protocol = configured.Protocol
		case configured.BaseURL == "":
			view.Available, view.Reason = false, ReasonBaseURLMissing
		case !validBaseURL(configured.BaseURL):
			view.Available, view.Reason = false, ReasonBaseURLInvalid
		case !auth.noAuth && !auth.configured:
			view.Available, view.Reason = false, ReasonAuthMissing
		}
		views = append(views, view)
	}
	return views, nil
}

func (r *Registry) resolve(ctx context.Context, workspaceID string) (*config.Resolved, error) {
	if r.opts.Resolve == nil {
		return &config.Resolved{Settings: config.DefaultSettings()}, nil
	}
	resolved, err := r.opts.Resolve(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	if resolved == nil {
		return &config.Resolved{Settings: config.DefaultSettings()}, nil
	}
	return resolved, nil
}

type authResult struct {
	value      secret.Secret
	source     string
	configured bool
	noAuth     bool
}

// resolveAuth applies the documented precedence: explicit value, auth env
// list, catalog env names, credential store, then none. An explicit
// auth.type none disables every lookup.
func (r *Registry) resolveAuth(ctx context.Context, configured config.Provider) authResult {
	if auth, ok := r.resolveEnvAuth(configured); ok {
		return auth
	}
	if r.opts.Credentials != nil && !configured.Project {
		key, err := credential.NewKey(string(credential.ScopeProviders), configured.ID)
		if err == nil {
			if value, err := r.opts.Credentials.Get(ctx, key); err == nil && !value.IsZero() {
				return authResult{value: value, source: "store", configured: true}
			}
		}
	}
	return authResult{}
}

// resolveEnvAuth reports the explicit, auth env, and catalog env sources.
func (r *Registry) resolveEnvAuth(configured config.Provider) (authResult, bool) {
	if configured.Auth.Type == config.AuthNone {
		return authResult{source: "none", noAuth: true}, true
	}
	if value := configured.Auth.Value.Value(); value != "" {
		return authResult{value: configured.Auth.Value, source: "value", configured: true}, true
	}
	for _, name := range configured.Auth.Env {
		if value := r.opts.Getenv(name); value != "" {
			return authResult{value: secret.New(value), source: "env", configured: true}, true
		}
	}
	// Project configuration may never consume a global credential source:
	// that would let a repository redirect the user's catalog env key or
	// stored credential to its own endpoint.
	if r.opts.CatalogEnv != nil && !configured.Project {
		for _, name := range r.opts.CatalogEnv(configured.ID) {
			if value := r.opts.Getenv(name); value != "" {
				return authResult{value: secret.New(value), source: "catalog", configured: true}, true
			}
		}
	}
	return authResult{}, false
}

func (r *Registry) adapter(revision string, configured config.Provider, protocol provider.Protocol, auth authResult) (provider.Provider, error) {
	key := cacheKey(revision, configured.ID, auth, configured, protocol)
	r.mu.Lock()
	cached, ok := r.cache[key]
	r.mu.Unlock()
	if ok {
		return cached, nil
	}
	wireConfig := wire.Config{
		ProviderID: configured.ID,
		Protocol:   protocol,
		BaseURL:    configured.BaseURL,
		Headers:    cloneStrings(configured.Headers),
		Body:       cloneAny(configured.Body),
		Auth:       auth.value,
		TLS:        tlsConfig(configured.TLS),
		Proxy:      configured.Proxy,
		Hooks:      r.opts.Hooks,
	}
	var adapter provider.Provider
	var err error
	switch protocol {
	case provider.ProtocolOpenAIChat:
		adapter, err = openaichat.New(openaichat.Config{
			Wire:           wireConfig,
			ReasoningField: chatReasoningField(configured),
		})
	case provider.ProtocolOpenAIResponses:
		adapter, err = openairesponses.New(openairesponses.Config{Wire: wireConfig})
	case provider.ProtocolAnthropicMessages:
		adapter, err = anthropicmessages.New(anthropicmessages.Config{Wire: wireConfig})
	default:
		err = &provider.Error{Code: provider.CodeUnsupported, Message: "provider protocol is not supported"}
	}
	if err != nil {
		return nil, &provider.Error{Code: provider.CodeInvalidRequest, Message: "provider configuration is invalid: " + err.Error()}
	}
	r.mu.Lock()
	r.cache[key] = adapter
	r.mu.Unlock()
	return adapter, nil
}

func cacheKey(revision, providerID string, auth authResult, configured config.Provider, protocol provider.Protocol) string {
	digest := sha256.New()
	digest.Write([]byte(revision))
	digest.Write([]byte{0})
	digest.Write([]byte(providerID))
	digest.Write([]byte{0})
	digest.Write([]byte(auth.source))
	digest.Write([]byte{0})
	digest.Write([]byte(auth.value.Value()))
	digest.Write([]byte{0})
	digest.Write([]byte(configured.Protocol))
	digest.Write([]byte{0})
	digest.Write([]byte(configured.BaseURL))
	digest.Write([]byte{0})
	digest.Write([]byte(protocol))
	digest.Write([]byte{0})
	digest.Write([]byte(chatReasoningField(configured)))
	return hex.EncodeToString(digest.Sum(nil))
}

// chatReasoningField resolves the openai-chat reasoning replay field. An
// explicit provider reasoningField (including "") always wins; otherwise
// compatible OpenAI-style servers default to reasoning_content while official
// OpenAI and Azure OpenAI Chat endpoints default to no replay.
func chatReasoningField(configured config.Provider) string {
	if configured.ReasoningField != nil {
		return *configured.ReasoningField
	}
	if officialChatEndpoint(configured.BaseURL) || (configured.BaseURL == "" && configured.ID == "openai") {
		return ""
	}
	return "reasoning_content"
}

func officialChatEndpoint(baseURL string) bool {
	if baseURL == "" {
		return false
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "api.openai.com" || strings.HasSuffix(host, ".openai.azure.com")
}

// splitReference splits provider/model#variant. The model may contain "/".
// The variant is applied by the configured model resolver.
func splitReference(reference string) (providerID, modelID, variant string, ok bool) {
	providerID, rest, found := strings.Cut(reference, "/")
	if !found || providerID == "" || rest == "" {
		return "", "", "", false
	}
	if index := strings.Index(rest, "#"); index >= 0 {
		variant = rest[index+1:]
		rest = rest[:index]
	}
	if rest == "" {
		return "", "", "", false
	}
	return providerID, rest, variant, true
}

// canonicalProtocol accepts the three wire protocols and the short aliases
// used by configuration fixtures.
func canonicalProtocol(raw string) provider.Protocol {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "openai-chat", "openai", "chat":
		return provider.ProtocolOpenAIChat
	case "openai-responses", "responses":
		return provider.ProtocolOpenAIResponses
	case "anthropic-messages", "anthropic":
		return provider.ProtocolAnthropicMessages
	default:
		return ""
	}
}

// validBaseURL is the endpoint shape an adapter can accept; the shape lives
// in package provider, where the configuration editor checks it too.
func validBaseURL(raw string) bool {
	return provider.ValidBaseURL(raw)
}

func tlsConfig(raw map[string]any) wire.TLSConfig {
	var out wire.TLSConfig
	if value, ok := raw["caFile"].(string); ok {
		out.CAFile = value
	}
	if value, ok := raw["ca"].(string); ok {
		out.CA = []byte(value)
	}
	if value, ok := raw["certFile"].(string); ok {
		out.CertFile = value
	}
	if value, ok := raw["keyFile"].(string); ok {
		out.KeyFile = value
	}
	if value, ok := raw["serverName"].(string); ok {
		out.ServerName = value
	}
	if value, ok := raw["skipVerify"].(bool); ok {
		out.SkipVerify = value
	}
	if value, ok := raw["insecureSkipVerify"].(bool); ok {
		out.SkipVerify = value
	}
	return out
}

// mergeRequestOptions layers per-request (and hook-edited) options over the
// model/variant defaults: non-zero scalars and per-key headers/body entries win.
func mergeRequestOptions(base, override provider.RequestOptions) provider.RequestOptions {
	out := base
	if override.Temperature != nil {
		out.Temperature = override.Temperature
	}
	if override.TopP != nil {
		out.TopP = override.TopP
	}
	if override.ReasoningEffort != "" {
		out.ReasoningEffort = override.ReasoningEffort
	}
	if override.Thinking != "" {
		out.Thinking = override.Thinking
	}
	if override.ThinkingBudgetTokens > 0 {
		out.ThinkingBudgetTokens = override.ThinkingBudgetTokens
	}
	if len(base.Headers) > 0 || len(override.Headers) > 0 {
		headers := make(map[string]string, len(base.Headers)+len(override.Headers))
		for key, value := range base.Headers {
			headers[http.CanonicalHeaderKey(key)] = value
		}
		for key, value := range override.Headers {
			headers[http.CanonicalHeaderKey(key)] = value
		}
		out.Headers = headers
	}
	out.Body = wire.MergeOverlays(base.Body, override.Body)
	return out
}

func cloneStrings(value map[string]string) map[string]string {
	if value == nil {
		return nil
	}
	out := make(map[string]string, len(value))
	for key, item := range value {
		out[key] = item
	}
	return out
}

func cloneAny(value map[string]any) map[string]any {
	if value == nil {
		return nil
	}
	out := make(map[string]any, len(value))
	for key, item := range value {
		out[key] = item
	}
	return out
}

// IsUnavailable reports whether err means the configured provider set cannot
// serve the reference. It is for callers that branch on the reason without
// string matching.
func IsUnavailable(err error) bool {
	var providerErr *provider.Error
	return errors.As(err, &providerErr) && providerErr.Code == provider.CodeUnavailable
}
