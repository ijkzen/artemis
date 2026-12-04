package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/tlsutil"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

const testFingerprint = "sha256:abababababababababababababababababababababababababababababababab"

type metaJSON struct {
	ProtocolVersion    string   `json:"protocolVersion"`
	MinClientVersion   string   `json:"minClientVersion"`
	EventSchemaVersion int64    `json:"eventSchemaVersion"`
	Capabilities       []string `json:"capabilities"`
	ServerVersion      string   `json:"serverVersion"`
	Fingerprint        string   `json:"fingerprint"`
}

func defaultMeta() metaJSON {
	return metaJSON{
		ProtocolVersion:    protocol.ProtocolVersion,
		MinClientVersion:   protocol.MinClientVersion,
		EventSchemaVersion: protocol.EventSchemaVersion,
		Capabilities:       []string{protocol.CapabilityPTY, protocol.CapabilityRelay},
		ServerVersion:      "test",
		Fingerprint:        testFingerprint,
	}
}

// metaHandler serves /meta, optionally requiring a bearer token, so the test
// can observe that the SDK's transport injected credentials.
func metaHandler(t *testing.T, meta metaJSON, requireToken bool) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/meta" {
			http.NotFound(w, r)
			return
		}
		if requireToken && r.Header.Get("Authorization") != "Bearer handshake-token" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"type":"authentication_required","code":"missing_token","message":"authentication required","status":401}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(meta)
	})
}

func newInProcessClient(t *testing.T, meta metaJSON, cfg sdk.Config) *sdk.Client {
	t.Helper()
	transport := clientkit.NewHandlerTransport(metaHandler(t, meta, false))
	t.Cleanup(func() { _ = transport.Close() })
	cfg.Transport = transport
	client, err := sdk.NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestNewClientValidatesConfig(t *testing.T) {
	t.Parallel()

	token := sdk.StaticToken("token")
	validPin, err := protocol.ParseFingerprint(testFingerprint)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		cfg  sdk.Config
	}{
		{name: "missing token", cfg: sdk.Config{Endpoint: "https://example.invalid", Pin: validPin}},
		{name: "missing endpoint", cfg: sdk.Config{Token: token, Pin: validPin}},
		{name: "insecure scheme", cfg: sdk.Config{Endpoint: "http://example.invalid", Token: token, Pin: validPin}},
		{name: "missing pin", cfg: sdk.Config{Endpoint: "https://example.invalid", Token: token}},
		{name: "empty endpoint", cfg: sdk.Config{Token: token}},
		{name: "userinfo", cfg: sdk.Config{Endpoint: "https://user:pass@example.invalid", Token: token, Pin: validPin}},
		{name: "query", cfg: sdk.Config{Endpoint: "https://example.invalid?x=1", Token: token, Pin: validPin}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if client, err := sdk.NewClient(tc.cfg); err == nil {
				_ = client.Close()
				t.Fatal("NewClient succeeded, want error")
			}
		})
	}

	client, err := sdk.NewClient(sdk.Config{Endpoint: "https://example.invalid", Token: token, Pin: validPin})
	if err != nil {
		t.Fatalf("NewClient with valid config: %v", err)
	}
	_ = client.Close()
}

func TestConnectHandshake(t *testing.T) {
	t.Parallel()

	client := newInProcessClient(t, defaultMeta(), sdk.Config{Token: sdk.StaticToken("handshake-token")})
	if client.API() != nil {
		t.Error("API is non-nil before Connect")
	}
	if err := client.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	meta := client.Meta()
	if meta.ProtocolVersion != protocol.ProtocolVersion {
		t.Errorf("protocolVersion = %q, want %q", meta.ProtocolVersion, protocol.ProtocolVersion)
	}
	if meta.ServerVersion != "test" {
		t.Errorf("serverVersion = %q, want test", meta.ServerVersion)
	}
	if client.API() == nil {
		t.Fatal("API is nil after Connect")
	}
	if err := client.Connect(context.Background()); err != nil {
		t.Fatalf("second Connect: %v", err)
	}
}

func TestConnectRequiresTokenInjection(t *testing.T) {
	t.Parallel()

	transport := clientkit.NewHandlerTransport(metaHandler(t, defaultMeta(), true))
	t.Cleanup(func() { _ = transport.Close() })
	client, err := sdk.NewClient(sdk.Config{Transport: transport, Token: sdk.StaticToken("handshake-token")})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Connect(context.Background()); err != nil {
		t.Fatalf("Connect with the correct token: %v", err)
	}
}

func TestConnectSurfacesAPIError(t *testing.T) {
	t.Parallel()

	transport := clientkit.NewHandlerTransport(metaHandler(t, defaultMeta(), true))
	t.Cleanup(func() { _ = transport.Close() })
	client, err := sdk.NewClient(sdk.Config{Transport: transport, Token: sdk.StaticToken("wrong")})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	err = client.Connect(context.Background())
	var apiErr *sdk.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("Connect error = %v, want *sdk.APIError", err)
	}
	if apiErr.Status != http.StatusUnauthorized || apiErr.Code != "missing_token" {
		t.Errorf("APIError = %+v, want 401 missing_token", apiErr)
	}
}

func TestConnectRejectsProtocolMajorMismatch(t *testing.T) {
	t.Parallel()

	meta := defaultMeta()
	meta.ProtocolVersion = "2.0"
	client := newInProcessClient(t, meta, sdk.Config{Token: sdk.StaticToken("token")})

	err := client.Connect(context.Background())
	var incompatible *sdk.IncompatibleError
	if !errors.As(err, &incompatible) {
		t.Fatalf("Connect error = %v, want *sdk.IncompatibleError", err)
	}
	if incompatible.ServerProtocol != "2.0" {
		t.Errorf("ServerProtocol = %q, want 2.0", incompatible.ServerProtocol)
	}
}

func TestConnectRejectsNewerMinimumClient(t *testing.T) {
	t.Parallel()

	meta := defaultMeta()
	meta.MinClientVersion = "99.0.0"
	client := newInProcessClient(t, meta, sdk.Config{Token: sdk.StaticToken("token")})

	err := client.Connect(context.Background())
	var incompatible *sdk.IncompatibleError
	if !errors.As(err, &incompatible) {
		t.Fatalf("Connect error = %v, want *sdk.IncompatibleError", err)
	}
	if !strings.Contains(incompatible.Error(), "99.0.0") {
		t.Errorf("error = %q, want the minimum version", incompatible.Error())
	}
}

func TestConnectRejectsMissingCapability(t *testing.T) {
	t.Parallel()

	meta := defaultMeta()
	meta.Capabilities = []string{protocol.CapabilityRelay}
	client := newInProcessClient(t, meta, sdk.Config{
		Token:                sdk.StaticToken("token"),
		RequiredCapabilities: []string{protocol.CapabilityPTY, protocol.CapabilityMCP},
	})

	err := client.Connect(context.Background())
	var missing *sdk.MissingCapabilityError
	if !errors.As(err, &missing) {
		t.Fatalf("Connect error = %v, want *sdk.MissingCapabilityError", err)
	}
	if len(missing.Missing) != 2 {
		t.Errorf("missing = %v, want pty and mcp", missing.Missing)
	}
}

func TestConnectRejectsInvalidFingerprint(t *testing.T) {
	t.Parallel()

	meta := defaultMeta()
	meta.Fingerprint = "not-a-fingerprint"
	client := newInProcessClient(t, meta, sdk.Config{Token: sdk.StaticToken("token")})

	err := client.Connect(context.Background())
	var incompatible *sdk.IncompatibleError
	if !errors.As(err, &incompatible) {
		t.Fatalf("Connect error = %v, want *sdk.IncompatibleError", err)
	}
}

func TestConnectWithPinnedTLS(t *testing.T) {
	t.Parallel()

	identity, err := tlsutil.LoadOrCreate(t.TempDir(), []string{"127.0.0.1"})
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	meta := defaultMeta()
	meta.Fingerprint = identity.Fingerprint()
	ts := httptest.NewUnstartedServer(metaHandler(t, meta, true))
	ts.TLS = identity.ServerConfig()
	ts.StartTLS()
	t.Cleanup(ts.Close)

	client, err := sdk.NewClient(sdk.Config{
		Endpoint: ts.URL,
		Pin:      identity.Pin(),
		Token:    sdk.StaticToken("handshake-token"),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if got, want := client.Meta().Fingerprint, identity.Fingerprint(); got != want {
		t.Errorf("fingerprint = %q, want %q", got, want)
	}
}

func TestConnectWrongPinIsTyped(t *testing.T) {
	t.Parallel()

	identity, err := tlsutil.LoadOrCreate(t.TempDir(), []string{"127.0.0.1"})
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	meta := defaultMeta()
	meta.Fingerprint = identity.Fingerprint()
	ts := httptest.NewUnstartedServer(metaHandler(t, meta, true))
	ts.TLS = identity.ServerConfig()
	ts.StartTLS()
	t.Cleanup(ts.Close)

	wrong := identity.Pin()
	wrong[0] ^= 0xff
	client, err := sdk.NewClient(sdk.Config{
		Endpoint: ts.URL,
		Pin:      wrong,
		Token:    sdk.StaticToken("handshake-token"),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	err = client.Connect(context.Background())
	var mismatch *sdk.PinMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("Connect error = %v, want *sdk.PinMismatchError", err)
	}
	if mismatch.Expected != protocol.FormatFingerprint(wrong) {
		t.Errorf("Expected = %q, want the configured pin", mismatch.Expected)
	}
	if mismatch.Actual != identity.Fingerprint() {
		t.Errorf("Actual = %q, want %q", mismatch.Actual, identity.Fingerprint())
	}
}

func TestCloseIsIdempotentAndTerminal(t *testing.T) {
	t.Parallel()

	client := newInProcessClient(t, defaultMeta(), sdk.Config{Token: sdk.StaticToken("token")})
	if err := client.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if err := client.Connect(context.Background()); !errors.Is(err, sdk.ErrClosed) {
		t.Errorf("Connect after Close = %v, want ErrClosed", err)
	}
	if client.API() != nil {
		t.Error("API is non-nil after Close")
	}
}

func TestAPIClientReachesTheServer(t *testing.T) {
	t.Parallel()

	// The generated client only knows the operations in the schema; GetMeta
	// exercises the same authenticated transport as future calls.
	client := newInProcessClient(t, defaultMeta(), sdk.Config{Token: sdk.StaticToken("token")})
	if err := client.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	meta, err := client.API().GetMeta(context.Background())
	if err != nil {
		t.Fatalf("API GetMeta: %v", err)
	}
	if meta.ProtocolVersion != protocol.ProtocolVersion {
		t.Errorf("protocolVersion = %q, want %q", meta.ProtocolVersion, protocol.ProtocolVersion)
	}
}

func TestConnectDoesNotFollowRedirects(t *testing.T) {
	t.Parallel()

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://attacker.invalid/steal", http.StatusFound)
	})
	transport := clientkit.NewHandlerTransport(handler)
	t.Cleanup(func() { _ = transport.Close() })
	client, err := sdk.NewClient(sdk.Config{
		Transport: transport,
		Token:     sdk.StaticToken("secret-token"),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	err = client.Connect(context.Background())
	var apiErr *sdk.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("Connect error = %v, want *sdk.APIError for the redirect", err)
	}
	if apiErr.Status != http.StatusFound {
		t.Errorf("status = %d, want 302", apiErr.Status)
	}
}

func TestTokenSourceFailureDoesNotLeakToken(t *testing.T) {
	t.Parallel()

	transport := clientkit.NewHandlerTransport(metaHandler(t, defaultMeta(), false))
	t.Cleanup(func() { _ = transport.Close() })
	client, err := sdk.NewClient(sdk.Config{
		Transport: transport,
		Token:     sdk.TokenSourceFunc(func(context.Context) (string, error) { return "", errors.New("keychain locked") }),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	err = client.Connect(context.Background())
	if err == nil {
		t.Fatal("Connect succeeded with a failing token source")
	}
	if strings.Contains(err.Error(), "handshake-token") {
		t.Errorf("error leaked a token: %v", err)
	}
}
