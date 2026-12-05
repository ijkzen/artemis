package wire_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/wire"
	"github.com/ijkzen/artemis/internal/secret"
)

func TestCrossOriginRedirectIsRejected(t *testing.T) {
	t.Parallel()

	var reached bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/stolen", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(source.Close)

	client, err := wire.New(wire.Config{BaseURL: source.URL})
	if err != nil {
		t.Fatalf("wire.New: %v", err)
	}
	_, err = client.Post(context.Background(), "/chat/completions", map[string]any{"model": "m"})
	if !errors.Is(err, wire.ErrCrossOriginRedirect) {
		t.Fatalf("Post error = %v, want ErrCrossOriginRedirect", err)
	}
	if reached {
		t.Error("the cross-origin target received the request")
	}
}

func TestSameOriginRedirectsAreLimitedToThree(t *testing.T) {
	t.Parallel()

	var hops int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hops++
		if hops <= 3 {
			http.Redirect(w, r, "/next", http.StatusTemporaryRedirect)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	client, err := wire.New(wire.Config{BaseURL: server.URL})
	if err != nil {
		t.Fatalf("wire.New: %v", err)
	}
	resp, err := client.Post(context.Background(), "/start", map[string]any{})
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if hops != 4 {
		t.Errorf("hops = %d, want the original plus three redirects", hops)
	}

	hops = 0
	four := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hops++
		http.Redirect(w, r, r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(four.Close)
	client, err = wire.New(wire.Config{BaseURL: four.URL})
	if err != nil {
		t.Fatalf("wire.New: %v", err)
	}
	if _, err := client.Post(context.Background(), "/loop", map[string]any{}); !errors.Is(err, wire.ErrTooManyRedirects) {
		t.Fatalf("loop error = %v, want ErrTooManyRedirects", err)
	}
}

func TestHTTPErrorClassifiesStatuses(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		status    int
		body      string
		header    http.Header
		code      string
		retryable bool
		after     time.Duration
	}{
		{"auth", http.StatusUnauthorized, `{"error":{"message":"bad key","type":"authentication_error"}}`, nil, provider.CodeAuth, false, 0},
		{"forbidden", http.StatusForbidden, `{"error":{"message":"no access"}}`, nil, provider.CodeAuth, false, 0},
		{"quota", http.StatusPaymentRequired, `{"error":{"message":"insufficient_quota"}}`, nil, provider.CodeQuota, false, 0},
		{"rate limit", http.StatusTooManyRequests, `{"error":{"message":"slow down"}}`, http.Header{"Retry-After": {"7"}}, provider.CodeRateLimited, true, 7 * time.Second},
		{"rate limit date", http.StatusTooManyRequests, `{}`, http.Header{"Retry-After": {time.Now().Add(2 * time.Minute).UTC().Format(http.TimeFormat)}}, provider.CodeRateLimited, true, 0},
		{"server", http.StatusBadGateway, `oops`, nil, provider.CodeServerError, true, 0},
		{"server retry after", http.StatusServiceUnavailable, `oops`, http.Header{"Retry-After": {"9"}}, provider.CodeServerError, true, 9 * time.Second},
		{"context", http.StatusBadRequest, `{"error":{"message":"maximum context length is 8192 tokens","code":"context_length_exceeded"}}`, nil, provider.CodeContextOverflow, false, 0},
		{"payload", http.StatusRequestEntityTooLarge, `{"error":{"message":"request entity too large"}}`, nil, provider.CodePayload, false, 0},
		{"policy", http.StatusBadRequest, `{"error":{"message":"blocked by content policy"}}`, nil, provider.CodePolicy, false, 0},
		{"unsupported", http.StatusBadRequest, `{"error":{"message":"unsupported parameter"}}`, nil, provider.CodeUnsupported, false, 0},
		{"invalid", http.StatusUnprocessableEntity, `{"error":{"message":"bad schema"}}`, nil, provider.CodeInvalidRequest, false, 0},
	}
	for _, tc := range cases {
		if tc.header == nil {
			tc.header = http.Header{}
		}
		resp := &http.Response{
			StatusCode: tc.status,
			Header:     tc.header,
			Body:       io.NopCloser(strings.NewReader(tc.body)),
		}
		err := wire.ReadHTTPError(resp, wire.NewRedactor())
		var providerErr *provider.Error
		if !errors.As(err, &providerErr) {
			t.Fatalf("%s: error = %T %v, want *provider.Error", tc.name, err, err)
		}
		if providerErr.Code != tc.code || providerErr.Retryable != tc.retryable {
			t.Errorf("%s: error = %+v, want code %q retryable %v", tc.name, providerErr, tc.code, tc.retryable)
		}
		if tc.after > 0 && (providerErr.RetryAfter < tc.after-time.Second || providerErr.RetryAfter > tc.after+time.Second) {
			t.Errorf("%s: retry after = %v, want about %v", tc.name, providerErr.RetryAfter, tc.after)
		}
	}
}

func TestReadHTTPErrorRedactsCredentials(t *testing.T) {
	t.Parallel()

	const canary = "sk-live-canary-0123456789abcdef"
	redactor := wire.NewRedactor(secret.New(canary), secret.New("configured-header-value"))
	resp := &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{"X-Request-Id": {"req_123"}},
		Body: io.NopCloser(strings.NewReader(
			`{"error":{"message":"key ` + canary + ` and configured-header-value rejected\n with control"}}`)),
	}
	err := wire.ReadHTTPError(resp, redactor)
	var providerErr *provider.Error
	if !errors.As(err, &providerErr) {
		t.Fatalf("error = %T", err)
	}
	if strings.Contains(providerErr.Message, canary) || strings.Contains(providerErr.Message, "configured-header-value") {
		t.Errorf("message leaks a credential: %q", providerErr.Message)
	}
	if strings.ContainsAny(providerErr.Message, "\n\r") {
		t.Errorf("message keeps control characters: %q", providerErr.Message)
	}
	if providerErr.RequestID != "req_123" {
		t.Errorf("request ID = %q, want req_123", providerErr.RequestID)
	}
}

func TestSSEParsesCommentsEventsAndMultilineData(t *testing.T) {
	t.Parallel()

	stream := wire.NewSSE(strings.NewReader(
		": keep-alive\r\n\r\n" +
			"event: message_start\r\n" +
			"data: {\"a\":1}\r\n\r\n" +
			"data: first\n" +
			"data: second\n\n" +
			"data: [DONE]\n\n"))
	event, data, err := stream.Next()
	if err != nil || event != "message_start" || string(data) != `{"a":1}` {
		t.Fatalf("first event = %q %q %v", event, data, err)
	}
	event, data, err = stream.Next()
	if err != nil || event != "" || string(data) != "first\nsecond" {
		t.Fatalf("second event = %q %q %v", event, data, err)
	}
	event, data, err = stream.Next()
	if err != nil || string(data) != "[DONE]" {
		t.Fatalf("third event = %q %q %v", event, data, err)
	}
	if _, _, err := stream.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("end error = %v, want io.EOF", err)
	}
}

func TestMarshalRequestMergesTheBodyOverlay(t *testing.T) {
	t.Parallel()

	base := map[string]any{
		"model":       "m",
		"stream":      true,
		"temperature": 0.2,
		"metadata":    map[string]any{"trace": "one"},
	}
	overlay := map[string]any{
		"temperature":    0.7,
		"metadata":       map[string]any{"app": "artemis"},
		"Host":           "evil.example",
		"Content-Length": 1,
	}
	raw, err := wire.MarshalRequest(base, overlay)
	if err != nil {
		t.Fatalf("MarshalRequest: %v", err)
	}
	got := string(raw)
	for _, want := range []string{`"temperature":0.7`, `"app":"artemis"`, `"trace":"one"`} {
		if !strings.Contains(got, want) {
			t.Errorf("body = %s, want %s", got, want)
		}
	}
	for _, unwanted := range []string{"evil.example", `"Content-Length"`} {
		if strings.Contains(got, unwanted) {
			t.Errorf("body = %s, must not contain %s", got, unwanted)
		}
	}
}

func TestEndpointPreservesBaseQueryAndJoinsPath(t *testing.T) {
	t.Parallel()

	client, err := wire.New(wire.Config{BaseURL: "https://example.test/v1?api-version=2026-01-01"})
	if err != nil {
		t.Fatalf("wire.New: %v", err)
	}
	got, err := client.Endpoint("/chat/completions")
	if err != nil {
		t.Fatalf("Endpoint: %v", err)
	}
	want := "https://example.test/v1/chat/completions?api-version=2026-01-01"
	if got != want {
		t.Errorf("endpoint = %q, want %q", got, want)
	}
}

func TestNewRejectsAmbiguousBaseURLs(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{"", "example.com/v1", "ftp://example.com/v1", "https://user:pass@example.com/v1", "https://example.com/v1#frag"} {
		if _, err := wire.New(wire.Config{BaseURL: raw}); err == nil {
			t.Errorf("wire.New(%q) succeeded, want a configuration error", raw)
		}
	}
	if _, err := wire.New(wire.Config{BaseURL: "http://127.0.0.1:11434/v1"}); err != nil {
		t.Errorf("loopback http base URL rejected: %v", err)
	}
}

func TestTransportFailureIsRetryable(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	endpoint := server.URL
	server.Close()

	client, err := wire.New(wire.Config{BaseURL: endpoint})
	if err != nil {
		t.Fatalf("wire.New: %v", err)
	}
	_, err = client.Post(context.Background(), "/chat/completions", map[string]any{})
	var providerErr *provider.Error
	if !errors.As(err, &providerErr) {
		t.Fatalf("error = %T %v, want *provider.Error", err, err)
	}
	if providerErr.Code != provider.CodeUnavailable || !providerErr.Retryable {
		t.Errorf("error = %+v, want a retryable provider_unavailable", providerErr)
	}
}

func TestRetryAfterBeyondTheCapIsTerminal(t *testing.T) {
	t.Parallel()

	resp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{"Retry-After": {"1200"}},
		Body:       io.NopCloser(strings.NewReader(`{}`)),
	}
	err := wire.ReadHTTPError(resp, wire.NewRedactor())
	var providerErr *provider.Error
	if !errors.As(err, &providerErr) {
		t.Fatalf("error = %T", err)
	}
	if providerErr.Retryable {
		t.Error("a Retry-After over 15 minutes is retryable, want terminal")
	}
	if providerErr.RetryAfter != 20*time.Minute {
		t.Errorf("retry after = %v, want the server ask preserved", providerErr.RetryAfter)
	}
}

func TestProxyConfigBuildsATransport(t *testing.T) {
	t.Parallel()

	client, err := wire.New(wire.Config{BaseURL: "https://example.test/v1", Proxy: "http://127.0.0.1:3128"})
	if err != nil {
		t.Fatalf("wire.New: %v", err)
	}
	transport, ok := client.Transport().(*http.Transport)
	if !ok || transport.Proxy == nil {
		t.Fatalf("transport = %T, want an http.Transport with a proxy", client.Transport())
	}
	req := &http.Request{URL: mustURL(t, "https://example.test/v1/models")}
	proxy, err := transport.Proxy(req)
	if err != nil || proxy == nil || proxy.String() != "http://127.0.0.1:3128" {
		t.Errorf("proxy = %v (%v), want the configured proxy", proxy, err)
	}
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse URL: %v", err)
	}
	return u
}
