package daemon_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/daemon"
)

func startPProfDaemon(t *testing.T, opts daemon.Options) *daemon.Server {
	t.Helper()
	// Pin StateDir, ConfigHome, and Home at temp directories so the daemon
	// never reads or writes the developer's real configuration.
	if opts.StateDir == "" {
		opts.StateDir = t.TempDir()
	}
	opts.ConfigHome = t.TempDir()
	opts.Home = t.TempDir()
	opts.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	return startTestServer(t, opts)
}

// CPU profiles and execution traces are process-global singletons inside one
// test binary. Tests that start them serialize on this mutex (taken after
// t.Parallel so it is never held while a test is paused).
var pprofGlobalRunMu sync.Mutex

func pprofClient(t *testing.T) *http.Client {
	t.Helper()
	client := &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			Proxy: nil, // never route loopback debug requests through a proxy
		},
	}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func getPProf(t *testing.T, client *http.Client, url string, mutate func(*http.Request)) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if mutate != nil {
		mutate(req)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read %s body: %v", url, err)
	}
	return resp, body
}

func gunzipPProf(t *testing.T, raw []byte) []byte {
	t.Helper()
	if len(raw) < 2 || raw[0] != 0x1f || raw[1] != 0x8b {
		t.Fatalf("pprof body is not gzip-compressed (%d bytes, magic % x)", len(raw), raw[:min(4, len(raw))])
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer func() { _ = zr.Close() }()
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gunzip pprof: %v", err)
	}
	if len(out) == 0 {
		t.Fatal("gunzipped pprof payload is empty")
	}
	return out
}

// Invariant: pprof is opt-in. With no PProfListen there is no debug listener,
// and /debug/pprof is not reachable on the TLS API listener or the in-process
// Handler() surface even with the local bearer token.
func TestPProfDisabledByDefaultAndAbsentFromAPISurfaces(t *testing.T) {
	t.Parallel()

	srv := startPProfDaemon(t, daemon.Options{Listen: "127.0.0.1:0"})
	if got := srv.PProfEndpoint(); got != "" {
		t.Fatalf("PProfEndpoint = %q, want empty when disabled", got)
	}

	client := testClient(t)
	for _, path := range []string{"/debug/pprof/", "/debug/pprof/heap", "/debug/pprof/cmdline"} {
		resp, _ := doJSON(t, client, http.MethodGet, srv.Endpoint()+path, srv.LocalToken())
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("API GET %s with local token = %d, want 404", path, resp.StatusCode)
		}
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/debug/pprof/heap", nil)
	req.Header.Set("Authorization", "Bearer "+srv.LocalToken())
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code == http.StatusOK {
		t.Errorf("in-process Handler() served /debug/pprof/heap: status 200")
	}
}

// Invariant: an enabled loopback listener serves the standard pprof formats
// (index, gzip protobuf heap/CPU, text heap/goroutine, cmdline, symbol, trace)
// independently of whether the main API has a TCP listener at all.
func TestPProfLoopbackListenerServesStandardProfilesWithoutAPIListener(t *testing.T) {
	t.Parallel()
	pprofGlobalRunMu.Lock()
	defer pprofGlobalRunMu.Unlock()

	srv := startPProfDaemon(t, daemon.Options{Listen: "", PProfListen: "127.0.0.1:0"})
	if srv.Endpoint() != "" {
		t.Fatalf("API Endpoint = %q, want empty without Listen", srv.Endpoint())
	}
	base := srv.PProfEndpoint()
	if !strings.HasPrefix(base, "http://127.0.0.1:") {
		t.Fatalf("PProfEndpoint = %q, want http://127.0.0.1:<port>", base)
	}
	client := pprofClient(t)

	resp, body := getPProf(t, client, base+"/debug/pprof/", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), ">heap</a>") || !strings.Contains(string(body), ">goroutine</a>") {
		t.Fatalf("GET /debug/pprof/ = %d, body missing profile index links", resp.StatusCode)
	}

	// Binary heap profile with gc=1 runs a GC cycle and emits gzipped pprof
	// protobuf carrying runtime symbol strings.
	resp, raw := getPProf(t, client, base+"/debug/pprof/heap?gc=1", nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("heap?gc=1 status=%d content-type=%q, want 200 application/octet-stream", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	unzipped := gunzipPProf(t, raw)
	if !bytes.Contains(unzipped, []byte("runtime.")) {
		t.Fatalf("heap pprof payload lacks runtime symbol strings (%d uncompressed bytes)", len(unzipped))
	}

	resp, text := getPProf(t, client, base+"/debug/pprof/heap?debug=1", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(text), "heap profile:") {
		t.Fatalf("heap?debug=1 = %d, want text heap profile", resp.StatusCode)
	}
	resp, text = getPProf(t, client, base+"/debug/pprof/goroutine?debug=1", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(text), "goroutine profile:") {
		t.Fatalf("goroutine?debug=1 = %d, want text goroutine profile", resp.StatusCode)
	}

	resp, raw = getPProf(t, client, base+"/debug/pprof/profile?seconds=1", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("profile?seconds=1 = %d, want 200", resp.StatusCode)
	}
	gunzipPProf(t, raw)

	resp, traceBody := getPProf(t, client, base+"/debug/pprof/trace?seconds=1", nil)
	if resp.StatusCode != http.StatusOK || len(traceBody) == 0 || !bytes.HasPrefix(traceBody, []byte("go 1.")) {
		t.Fatalf("trace?seconds=1 = %d (%d bytes), want non-empty Go execution trace", resp.StatusCode, len(traceBody))
	}

	resp, cmdline := getPProf(t, client, base+"/debug/pprof/cmdline", nil)
	if resp.StatusCode != http.StatusOK || string(cmdline) != strings.Join(os.Args, "\x00") {
		t.Fatalf("cmdline = %d %q, want os.Args NUL-joined", resp.StatusCode, cmdline)
	}
	resp, symbol := getPProf(t, client, base+"/debug/pprof/symbol", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(symbol), "num_symbols:") {
		t.Fatalf("symbol = %d %q, want stdlib symbol response", resp.StatusCode, symbol)
	}
}

// Invariant: importing net/http/pprof registers on http.DefaultServeMux via
// its init(); neither the pprof server nor the API server may serve that
// default mux. The canary handler proves DefaultServeMux itself would answer.
func TestPProfListenerNeverServesDefaultServeMux(t *testing.T) {
	// Not parallel: mutates the process-global http.DefaultServeMux. Path is
	// unique per invocation so -count>1 never double-registers.
	canaryPath := fmt.Sprintf("/artemis-pprof-default-mux-canary-%d-%d", os.Getpid(), time.Now().UnixNano())
	http.HandleFunc(canaryPath, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("default-mux-canary"))
	})

	srv := startPProfDaemon(t, daemon.Options{Listen: "127.0.0.1:0", PProfListen: "127.0.0.1:0"})

	rec := httptest.NewRecorder()
	http.DefaultServeMux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, canaryPath, nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "default-mux-canary" {
		t.Fatalf("fixture broken: DefaultServeMux did not serve canary (%d %q)", rec.Code, rec.Body.String())
	}

	plain := pprofClient(t)
	resp, _ := getPProf(t, plain, srv.PProfEndpoint()+canaryPath, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("pprof listener GET %s = %d, want 404 (must not serve DefaultServeMux)", canaryPath, resp.StatusCode)
	}

	tlsClient := testClient(t)
	resp, _ = doJSON(t, tlsClient, http.MethodGet, srv.Endpoint()+canaryPath, srv.LocalToken())
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("API listener GET %s = %d, want 404 (must not serve DefaultServeMux)", canaryPath, resp.StatusCode)
	}
}

// Invariant: wildcard, empty-host, IPv6 wildcard, and non-loopback bind
// addresses are refused with a loopback error, and a failed pprof bind
// releases the state-directory lock so a subsequent start on the same state
// directory succeeds.
func TestPProfRefusesNonLoopbackAndReleasesStateLockOnFailure(t *testing.T) {
	t.Parallel()

	for _, addr := range []string{"0.0.0.0:0", ":0", "[::]:0", "192.0.2.1:0"} {
		t.Run(strings.ReplaceAll(addr, ":", "_"), func(t *testing.T) {
			t.Parallel()
			stateDir := t.TempDir()
			srv, err := daemon.Start(context.Background(), daemon.Options{
				StateDir:    stateDir,
				ConfigHome:  t.TempDir(),
				Home:        t.TempDir(),
				Listen:      "127.0.0.1:0",
				PProfListen: addr,
				Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
			})
			if err == nil {
				if srv != nil {
					_ = srv.Shutdown(context.Background())
				}
				t.Fatalf("daemon.Start with PProfListen=%q succeeded, want loopback refusal", addr)
			}
			if srv != nil {
				t.Fatalf("daemon.Start returned non-nil server with error: %v", err)
			}
			if !strings.Contains(strings.ToLower(err.Error()), "loopback") {
				t.Errorf("error = %v, want mention of loopback", err)
			}

			// The failed start must not strand the state-directory lock.
			next := startPProfDaemon(t, daemon.Options{StateDir: stateDir, Listen: "127.0.0.1:0"})
			if next.PProfEndpoint() != "" {
				t.Errorf("follow-up server PProfEndpoint = %q, want empty", next.PProfEndpoint())
			}
		})
	}
}

// Invariant: loopback plaintext debug routes reject browser-origin, fetch
// metadata cross-site, and non-loopback Host (DNS rebinding) headers, enforce
// GET-only and bounded integer seconds (refusing values that stdlib CPU
// profiling would silently turn into a 30 s profile), and allow localhost
// Host like standard go tool pprof clients.
func TestPProfLoopbackGuardAndBounds(t *testing.T) {
	t.Parallel()

	srv := startPProfDaemon(t, daemon.Options{Listen: "", PProfListen: "127.0.0.1:0"})
	base := srv.PProfEndpoint()
	port := strings.TrimPrefix(base, "http://127.0.0.1:")

	client := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			Proxy: nil,
		},
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	t.Cleanup(client.CloseIdleConnections)

	cases := []struct {
		name       string
		method     string
		path       string
		mutate     func(*http.Request)
		wantStatus int
	}{
		{"baseline heap text", http.MethodGet, "/debug/pprof/heap?debug=1", nil, http.StatusOK},
		{"origin rejected", http.MethodGet, "/debug/pprof/profile?seconds=30", func(r *http.Request) {
			r.Header.Set("Origin", "https://evil.example")
		}, http.StatusForbidden},
		{"sec-fetch-site cross-site rejected", http.MethodGet, "/debug/pprof/heap", func(r *http.Request) {
			r.Header.Set("Sec-Fetch-Site", "cross-site")
		}, http.StatusForbidden},
		{"sec-fetch-site same-site rejected", http.MethodGet, "/debug/pprof/heap", func(r *http.Request) {
			r.Header.Set("Sec-Fetch-Site", "same-site")
		}, http.StatusForbidden},
		{"dns rebinding host without port rejected", http.MethodGet, "/debug/pprof/heap", func(r *http.Request) {
			r.Host = "evil.example"
		}, http.StatusForbidden},
		{"dns rebinding host with port rejected", http.MethodGet, "/debug/pprof/heap", func(r *http.Request) {
			r.Host = "evil.example:6060"
		}, http.StatusForbidden},
		{"wildcard host header rejected", http.MethodGet, "/debug/pprof/heap", func(r *http.Request) {
			r.Host = "0.0.0.0:" + port
		}, http.StatusForbidden},
		{"localhost host allowed", http.MethodGet, "/debug/pprof/cmdline", func(r *http.Request) {
			r.Host = "localhost:" + port
		}, http.StatusOK},
		{"post method refused", http.MethodPost, "/debug/pprof/heap", nil, http.StatusMethodNotAllowed},
		{"seconds above cap refused on cpu", http.MethodGet, "/debug/pprof/profile?seconds=999999", nil, http.StatusBadRequest},
		{"seconds above cap refused on delta", http.MethodGet, "/debug/pprof/allocs?seconds=999999", nil, http.StatusBadRequest},
		{"non-numeric seconds refused", http.MethodGet, "/debug/pprof/profile?seconds=abc", nil, http.StatusBadRequest},
		{"negative seconds refused", http.MethodGet, "/debug/pprof/profile?seconds=-5", nil, http.StatusBadRequest},
		{"fractional cpu seconds refused instead of 30s fallback", http.MethodGet, "/debug/pprof/profile?seconds=0.2", nil, http.StatusBadRequest},
		{"integer delta seconds under cap honored", http.MethodGet, "/debug/pprof/allocs?seconds=1", nil, http.StatusOK},
		{"trailing slash canonical redirect", http.MethodGet, "/debug/pprof", nil, http.StatusTemporaryRedirect},
		{"unknown profile stays 404", http.MethodGet, "/debug/pprof/no-such-profile", nil, http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req, err := http.NewRequest(tc.method, base+tc.path, nil)
			if err != nil {
				t.Fatalf("NewRequest: %v", err)
			}
			if tc.mutate != nil {
				tc.mutate(req)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("Do %s %s: %v", tc.method, tc.path, err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != tc.wantStatus {
				t.Errorf("%s %s = %d, want %d", tc.method, tc.path, resp.StatusCode, tc.wantStatus)
			}
		})
	}
}

// Invariant: daemon Shutdown cancels in-flight long profiles via the server's
// base context and closes the pprof listener promptly (well under the 30 s
// profile duration), and repeated Shutdown stays idempotent.
func TestPProfShutdownCancelsInflightProfileAndClosesListener(t *testing.T) {
	t.Parallel()
	pprofGlobalRunMu.Lock()
	defer pprofGlobalRunMu.Unlock()

	srv := startPProfDaemon(t, daemon.Options{Listen: "127.0.0.1:0", PProfListen: "127.0.0.1:0"})
	base := srv.PProfEndpoint()
	hostPort := strings.TrimPrefix(base, "http://")

	probeClient := pprofClient(t)
	resp, _ := getPProf(t, probeClient, base+"/debug/pprof/cmdline", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pre-shutdown cmdline = %d, want 200", resp.StatusCode)
	}

	gotConn := make(chan struct{})
	var gotOnce sync.Once
	trace := &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { gotOnce.Do(func() { close(gotConn) }) },
	}
	ctxWithTrace, cancelTrace := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancelTrace()
	profileReq, err := http.NewRequestWithContext(
		httptrace.WithClientTrace(ctxWithTrace, trace),
		http.MethodGet, base+"/debug/pprof/profile?seconds=30", nil,
	)
	if err != nil {
		t.Fatalf("NewRequest profile: %v", err)
	}

	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		resp, err := probeClient.Do(profileReq)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()

	select {
	case <-gotConn:
	case <-clientDone:
		t.Fatal("profile request finished before Shutdown")
	case <-time.After(5 * time.Second):
		t.Fatal("profile request never connected within 5s")
	}

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelShutdown()
	start := time.Now()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown returned error: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("Shutdown took %v, want prompt cancellation well below 3s", elapsed)
	}

	select {
	case <-clientDone:
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight profile client did not finish after Shutdown")
	}

	conn, err := net.DialTimeout("tcp", hostPort, 500*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		t.Errorf("pprof listener %s still accepting connections after Shutdown", hostPort)
	}
	againCtx, cancelAgain := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelAgain()
	if err := srv.Shutdown(againCtx); err != nil {
		t.Errorf("second Shutdown returned %v, want idempotent nil", err)
	}
}
