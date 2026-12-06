package safeurl_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/safeurl"
)

func staticResolve(addresses ...string) func(context.Context, string) ([]netip.Addr, error) {
	return func(context.Context, string) ([]netip.Addr, error) {
		out := make([]netip.Addr, 0, len(addresses))
		for _, address := range addresses {
			parsed, err := netip.ParseAddr(address)
			if err != nil {
				return nil, err
			}
			out = append(out, parsed)
		}
		return out, nil
	}
}

func TestFetchRejectsNonHTTPSURLs(t *testing.T) {
	t.Parallel()

	client := safeurl.New(safeurl.Options{Resolve: staticResolve("93.184.216.34")})
	for _, raw := range []string{
		"http://example.com/AGENTS.md",
		"ftp://example.com/AGENTS.md",
		"file:///etc/passwd",
		"https://user:pass@example.com/AGENTS.md",
	} {
		if _, err := client.Fetch(context.Background(), raw); err == nil {
			t.Errorf("Fetch(%q) succeeded, want a rejected URL", raw)
		}
	}
}

func TestFetchRejectsNonPublicDestinations(t *testing.T) {
	t.Parallel()

	private := []string{
		"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1",
		"169.254.169.254", "100.64.0.1", "0.0.0.0", "224.0.0.1",
		"198.18.0.1", "203.0.113.5", "192.0.2.9", "255.255.255.255",
		"::1", "::", "fc00::1", "fe80::1", "ff02::1", "2001:db8::1",
		"::ffff:10.0.0.1", "64:ff9b::a00:1", "2002:0a00:0001::1",
	}
	for _, address := range private {
		address := address
		t.Run(address, func(t *testing.T) {
			t.Parallel()
			client := safeurl.New(safeurl.Options{Resolve: staticResolve(address)})
			_, err := client.Fetch(context.Background(), "https://example.com/AGENTS.md")
			if !errors.Is(err, safeurl.ErrNonPublic) {
				t.Fatalf("Fetch with address %s error = %v, want ErrNonPublic", address, err)
			}
		})
	}
}

func TestFetchRejectsAHostWithAnyNonPublicAddress(t *testing.T) {
	t.Parallel()

	client := safeurl.New(safeurl.Options{
		Resolve: staticResolve("93.184.216.34", "10.0.0.1"),
	})
	if _, err := client.Fetch(context.Background(), "https://example.com/AGENTS.md"); !errors.Is(err, safeurl.ErrNonPublic) {
		t.Fatalf("error = %v, want ErrNonPublic when one resolved address is private", err)
	}
}

// TestCheckAddressJudgesZonedAddressesByTheirAddressPart covers scoped IPv6
// literals: a zone names the interface, so the policy sees the address part.
// netip.Prefix.Contains reports false for any zoned address, so leaving the
// zone in place would let link-local and loopback destinations pass every
// denied prefix.
func TestCheckAddressJudgesZonedAddressesByTheirAddressPart(t *testing.T) {
	t.Parallel()

	for _, address := range []string{"fe80::1%en0", "::1%lo0", "fe80::1"} {
		if err := safeurl.CheckAddress(netip.MustParseAddr(address)); !errors.Is(err, safeurl.ErrNonPublic) {
			t.Errorf("CheckAddress(%s) = %v, want ErrNonPublic", address, err)
		}
	}
	if err := safeurl.CheckAddress(netip.MustParseAddr("2606:4700:4700::1111%en0")); err != nil {
		t.Errorf("CheckAddress(zoned global address) = %v, want nil", err)
	}
}

func TestFetchRejectsAZonedLinkLocalHost(t *testing.T) {
	t.Parallel()

	// The bare literal branch of the validation runs before any dial, so the
	// scoped host needs no resolver and no listener.
	client := safeurl.New(safeurl.Options{})
	_, err := client.Fetch(context.Background(), "https://[fe80::1%25en0]/AGENTS.md")
	if !errors.Is(err, safeurl.ErrNonPublic) {
		t.Fatalf("Fetch with a zoned link-local host = %v, want ErrNonPublic", err)
	}
}

// publicServer starts a TLS server whose certificate names example.com and
// returns it plus a dialer that ignores the requested address, so the guarded
// client can be exercised without real DNS.
func publicServer(t *testing.T) (*httptest.Server, func(context.Context, string, string) (net.Conn, error), func() *tls.Config) {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/AGENTS.md":
			_, _ = w.Write([]byte("# Project rules\nUse the glossary.\n"))
		case "/large":
			_, _ = w.Write([]byte(strings.Repeat("x", 4096)))
		case "/redirect-private":
			http.Redirect(w, r, "https://private.example/AGENTS.md", http.StatusFound)
		case "/redirect":
			http.Redirect(w, r, "https://example.com/AGENTS.md", http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "https://example.com/loop", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	address := server.Listener.Addr().String()
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, address)
	}
	tlsConfig := func() *tls.Config {
		pool := x509.NewCertPool()
		pool.AddCert(server.Certificate())
		return &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	return server, dial, tlsConfig
}

func TestFetchReadsAPublicHTTPSDocument(t *testing.T) {
	t.Parallel()

	_, dial, tlsConfig := publicServer(t)
	client := safeurl.New(safeurl.Options{
		Resolve:   staticResolve("93.184.216.34"),
		Dial:      dial,
		TLSConfig: tlsConfig(),
	})
	body, err := client.Fetch(context.Background(), "https://example.com/AGENTS.md")
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if got, want := string(body), "# Project rules\nUse the glossary.\n"; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
}

func TestFetchFollowsAValidatedRedirect(t *testing.T) {
	t.Parallel()

	_, dial, tlsConfig := publicServer(t)
	client := safeurl.New(safeurl.Options{
		Resolve:   staticResolve("93.184.216.34"),
		Dial:      dial,
		TLSConfig: tlsConfig(),
	})
	body, err := client.Fetch(context.Background(), "https://example.com/redirect")
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if !strings.Contains(string(body), "Project rules") {
		t.Errorf("body = %q, want the redirected document", body)
	}
}

func TestFetchRevalidatesRedirectsToNonPublicDestinations(t *testing.T) {
	t.Parallel()

	_, dial, tlsConfig := publicServer(t)
	client := safeurl.New(safeurl.Options{
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			if host == "private.example" {
				return staticResolve("10.0.0.1")(context.Background(), host)
			}
			return staticResolve("93.184.216.34")(context.Background(), host)
		},
		Dial:      dial,
		TLSConfig: tlsConfig(),
	})
	_, err := client.Fetch(context.Background(), "https://example.com/redirect-private")
	if !errors.Is(err, safeurl.ErrNonPublic) {
		t.Fatalf("error = %v, want ErrNonPublic for a redirect to a private host", err)
	}
}

func TestFetchStopsAfterTheRedirectLimit(t *testing.T) {
	t.Parallel()

	_, dial, tlsConfig := publicServer(t)
	client := safeurl.New(safeurl.Options{
		Resolve:      staticResolve("93.184.216.34"),
		Dial:         dial,
		TLSConfig:    tlsConfig(),
		MaxRedirects: 2,
	})
	if _, err := client.Fetch(context.Background(), "https://example.com/loop"); !errors.Is(err, safeurl.ErrRedirect) {
		t.Fatalf("error = %v, want ErrRedirect", err)
	}
}

func TestFetchCapsTheBody(t *testing.T) {
	t.Parallel()

	_, dial, tlsConfig := publicServer(t)
	client := safeurl.New(safeurl.Options{
		Resolve:   staticResolve("93.184.216.34"),
		Dial:      dial,
		TLSConfig: tlsConfig(),
		MaxBytes:  1024,
	})
	_, err := client.Fetch(context.Background(), "https://example.com/large")
	if !errors.Is(err, safeurl.ErrTooLarge) {
		t.Fatalf("error = %v, want ErrTooLarge", err)
	}
}

func TestFetchAllowsNonPublicWhenConfigured(t *testing.T) {
	t.Parallel()

	_, dial, tlsConfig := publicServer(t)
	client := safeurl.New(safeurl.Options{
		AllowNonPublic: true,
		Resolve:        staticResolve("10.0.0.1"),
		Dial:           dial,
		TLSConfig:      tlsConfig(),
	})
	body, err := client.Fetch(context.Background(), "https://example.com/AGENTS.md")
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if !strings.Contains(string(body), "Project rules") {
		t.Errorf("body = %q, want the document", body)
	}
}

// TestGuardedDialReachesTheValidatedPeer exercises the default dialer: the
// options carry no Dial override, so the request goes through guardedDial and
// its Control hook. The hook receives "IP:port" from the kernel; before the
// fix it parsed the whole string as an address and rejected every dial.
func TestGuardedDialReachesTheValidatedPeer(t *testing.T) {
	t.Parallel()

	server, _, tlsConfig := publicServer(t)
	_, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatalf("split server address: %v", err)
	}
	// AllowNonPublic lets the validated loopback destination through, so the
	// test needs no real public host while still using the guarded dialer.
	client := safeurl.New(safeurl.Options{
		AllowNonPublic: true,
		Resolve:        staticResolve("127.0.0.1"),
		TLSConfig:      tlsConfig(),
	})
	body, err := client.Fetch(context.Background(), "https://example.com:"+port+"/AGENTS.md")
	if err != nil {
		t.Fatalf("Fetch through the guarded dialer: %v", err)
	}
	if got, want := string(body), "# Project rules\nUse the glossary.\n"; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
}

func TestFetchHonorsTheTimeout(t *testing.T) {
	t.Parallel()

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	t.Cleanup(server.Close)
	address := server.Listener.Addr().String()
	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())
	client := safeurl.New(safeurl.Options{
		Resolve: staticResolve("93.184.216.34"),
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, network, address)
		},
		TLSConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		Timeout:   50 * time.Millisecond,
	})
	if _, err := client.Fetch(context.Background(), "https://example.com/slow"); err == nil {
		t.Fatal("Fetch succeeded, want a timeout error")
	}
}
