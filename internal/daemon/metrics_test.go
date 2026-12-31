package daemon_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/telemetry"
	"github.com/ijkzen/artemis/protocol"
)

// Default telemetry is off with no debug listener, and an enabled metrics
// listener serves only GET /metrics on its own loopback socket with pprof's
// browser/Host guard — never on the API handler or pprof's routes.
func TestMetricsListenerDefaultOffAndSecurityIsolation(t *testing.T) {
	t.Parallel()

	t.Run("disabled by default", func(t *testing.T) {
		t.Parallel()
		srv := startPProfDaemon(t, daemon.Options{StateDir: t.TempDir(), Listen: "127.0.0.1:0"})
		if srv.MetricsEndpoint() != "" {
			t.Fatalf("MetricsEndpoint default = %q, want empty", srv.MetricsEndpoint())
		}
		// Even an authenticated API request to /metrics must not hit metrics.
		ts := httptest.NewServer(srv.Handler())
		t.Cleanup(ts.Close)
		req, err := http.NewRequest(http.MethodGet, ts.URL+"/metrics", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+srv.LocalToken())
		resp, err := http.DefaultTransport.RoundTrip(req) // never use environment proxy
		if err != nil {
			t.Fatalf("API /metrics request: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Fatalf("API handler served /metrics with status 200 — debug surface leaked onto API handler")
		}
	})

	t.Run("loopback guards routes and methods", func(t *testing.T) {
		t.Parallel()
		srv := startPProfDaemon(t, daemon.Options{StateDir: t.TempDir(), MetricsListen: "127.0.0.1:0"})
		endpoint := srv.MetricsEndpoint()
		if endpoint == "" {
			t.Fatal("MetricsEndpoint empty when MetricsListen set")
		}
		if srv.PProfEndpoint() != "" {
			t.Error("enabling MetricsListen also enabled pprof listener — listeners must be independent")
		}

		client := pprofClient(t)
		resp, body := getPProf(t, client, endpoint+"/metrics", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /metrics status = %d body=%s", resp.StatusCode, body)
		}
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain; version=0.0.4") {
			t.Errorf("Content-Type = %q", ct)
		}
		text := string(body)
		if !strings.Contains(text, "artemis_telemetry_spans_dropped_total") {
			t.Errorf("metrics exposition missing telemetry self-health counters:\n%s", text)
		}
		if !strings.Contains(text, "artemis_agent_turn_duration_seconds") {
			t.Errorf("daemon-owned telemetry should enable business metric families:\n%s", text)
		}

		for _, path := range []string{"/", "/debug/pprof/", "/metrics/extra"} {
			r, _ := getPProf(t, client, endpoint+path, nil)
			if r.StatusCode != http.StatusNotFound {
				t.Errorf("GET %s on metrics listener = %d, want 404", path, r.StatusCode)
			}
		}

		guardCases := []struct {
			name   string
			mutate func(*http.Request)
		}{
			{"origin", func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") }},
			{"cross-site fetch", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }},
			{"non-loopback host", func(r *http.Request) { r.Host = "attacker.example" }},
		}
		for _, gc := range guardCases {
			r, _ := getPProf(t, client, endpoint+"/metrics", gc.mutate)
			if r.StatusCode != http.StatusForbidden {
				t.Errorf("%s guard status = %d, want 403", gc.name, r.StatusCode)
			}
		}

		postReq, err := http.NewRequest(http.MethodPost, endpoint+"/metrics", strings.NewReader("x"))
		if err != nil {
			t.Fatal(err)
		}
		postResp, err := client.Do(postReq)
		if err != nil {
			t.Fatalf("POST /metrics: %v", err)
		}
		_, _ = io.Copy(io.Discard, postResp.Body)
		_ = postResp.Body.Close()
		if postResp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("POST /metrics = %d, want 405", postResp.StatusCode)
		}
	})
}

// Non-loopback addresses, occupied ports, and non-regular span files fail
// Start cleanly and leave no leaked listener, open span file, or state lock.
func TestMetricsAndTelemetryFailuresReleaseResourcesOnStart(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		mutate func(t *testing.T, o *daemon.Options, extraDir string)
	}{
		{"wildcard 0.0.0.0 refused", func(_ *testing.T, o *daemon.Options, _ string) { o.MetricsListen = "0.0.0.0:0" }},
		{"empty host wildcard refused", func(_ *testing.T, o *daemon.Options, _ string) { o.MetricsListen = ":0" }},
		{"busy metrics port closes opened spans file and lock", func(t *testing.T, o *daemon.Options, extraDir string) {
			// Hold the occupied port until subtest cleanup via t.Cleanup so it
			// cannot be released when this setup closure returns.
			busy, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatalf("occupy port: %v", err)
			}
			t.Cleanup(func() { _ = busy.Close() })
			o.MetricsListen = busy.Addr().String()
			o.PProfListen = "127.0.0.1:0"
			o.TelemetrySpansFile = filepath.Join(extraDir, "partial-start-spans.jsonl")
		}},
		{"directory spans path refused releases metrics port and lock", func(_ *testing.T, o *daemon.Options, extraDir string) {
			o.MetricsListen = "127.0.0.1:0"
			o.TelemetrySpansFile = extraDir
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stateDir := t.TempDir()
			extraDir := t.TempDir()
			opts := daemon.Options{
				StateDir:   stateDir,
				ConfigHome: t.TempDir(),
				Home:       t.TempDir(),
				Listen:     "",
				Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
			}
			tc.mutate(t, &opts, extraDir)
			spansFile := opts.TelemetrySpansFile

			srv, startErr := daemon.Start(context.Background(), opts)
			if startErr == nil {
				if srv != nil {
					shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					_ = srv.Shutdown(shCtx)
					cancel()
				}
				t.Fatal("daemon.Start succeeded for invalid telemetry config, want error")
			}

			// State single-instance lock must be free again.
			st, openErr := state.Open(context.Background(), stateDir)
			if openErr != nil {
				t.Fatalf("state.Open after failed daemon.Start failed (lock leaked?): %v", openErr)
			}
			_ = st.Close()

			// Any span file created before a later bind failure must be closed
			// and removable (Windows requires closed handles to remove files).
			if info, statErr := os.Stat(spansFile); statErr == nil && info.Mode().IsRegular() {
				if removeErr := os.Remove(spansFile); removeErr != nil {
					t.Errorf("remove spans file after failed Start: %v", removeErr)
				}
			}
		})
	}
}

// Project/global config files cannot turn on the metrics listener (ADR-0002
// parity with pprof: debug surfaces are CLI/env only).
func TestConfigFileCannotEnableMetricsListener(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	cfgPath := filepath.Join(cfgDir, "artemis.json")
	raw := []byte(`{"metrics":{"listen":"127.0.0.1:0"},"telemetry":{"metricsListen":"127.0.0.1:0","spansFile":"/tmp/should-not-exist.jsonl"}}`)
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	srv := startPProfDaemon(t, daemon.Options{StateDir: t.TempDir(), ConfigPath: cfgPath})
	if srv.MetricsEndpoint() != "" {
		t.Fatalf("config file enabled metrics listener: %s", srv.MetricsEndpoint())
	}
}

// A real prompt runs through the daemon-owned telemetry recorder, exposes
// low-cardinality execution/attempt metrics with no session ID labels, and
// flushes JSONL spans on daemon Shutdown after runtime terminal facts land.
func TestMetricsAndJSONLSpansEndToEndThroughDaemonLifecycle(t *testing.T) {
	t.Parallel()

	spansPath := filepath.Join(t.TempDir(), "spans.jsonl")
	models := fake.New(fake.Step{Deltas: []string{"metrics answer"}, Finish: "stop"})
	srv := startPProfDaemon(t, daemon.Options{
		StateDir:           t.TempDir(),
		Listen:             "127.0.0.1:0",
		MetricsListen:      "127.0.0.1:0",
		TelemetrySpansFile: spansPath,
		Agent:              agent.Options{Provider: models},
	})
	if srv.MetricsEndpoint() == "" {
		t.Fatal("MetricsEndpoint empty")
	}

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	httpClient := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{Proxy: nil}}
	t.Cleanup(httpClient.CloseIdleConnections)

	post := func(path string, body any, out any) {
		t.Helper()
		rawBody, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(string(rawBody)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+srv.LocalToken())
		req.Header.Set("Content-Type", "application/json")
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		data, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
			t.Fatalf("POST %s status = %d (%s)", path, resp.StatusCode, data)
		}
		if out != nil {
			if err := json.Unmarshal(data, out); err != nil {
				t.Fatalf("decode %s response: %v", path, err)
			}
		}
	}

	var ws protocol.Workspace
	post("/api/v1/workspaces", map[string]any{"root": t.TempDir()}, &ws)
	var sess protocol.Session
	post("/api/v1/sessions", map[string]any{"workspaceID": ws.ID}, &sess)
	post("/api/v1/sessions/"+string(sess.ID)+"/prompt", map[string]any{"text": "hello metrics", "delivery": "queue"}, nil)

	bearerClient := &http.Client{Transport: &bearerTransport{token: srv.LocalToken(), base: http.DefaultTransport}}
	api, err := protocol.NewClient(ts.URL, protocol.WithClient(bearerClient))
	if err != nil {
		t.Fatalf("protocol.NewClient: %v", err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		sync, syncErr := api.GetSessionSync(context.Background(), protocol.GetSessionSyncParams{ID: sess.ID})
		if syncErr == nil && sync.Execution.Set && sync.Execution.Value.Status != protocol.ExecutionStatusRunning {
			if sync.Execution.Value.Status != protocol.ExecutionStatusSucceeded {
				t.Fatalf("execution status = %s, want succeeded", sync.Execution.Value.Status)
			}
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	sync, err := api.GetSessionSync(context.Background(), protocol.GetSessionSyncParams{ID: sess.ID})
	if err != nil || !sync.Execution.Set || sync.Execution.Value.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution did not reach succeeded: sync=%+v err=%v", sync.Execution, err)
	}

	metricsClient := pprofClient(t)
	resp, body := getPProf(t, metricsClient, srv.MetricsEndpoint()+"/metrics", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("scrape status = %d", resp.StatusCode)
	}
	text := string(body)
	for _, want := range []string{
		`artemis_agent_turn_duration_seconds_count{outcome="succeeded"} 1`,
		`artemis_model_attempt_duration_seconds_count{model_role="primary",outcome="succeeded",error_code="none"} 1`,
		`artemis_model_call_attempts_count{model_role="primary"} 1`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("live scrape missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, string(sess.ID)) {
		t.Errorf("live scrape leaked session ID %s into metric labels", sess.ID)
	}

	// 10s shutdown budgets were exceeded on loaded Windows -race runners during
	// final PRAGMA optimize / WAL checkpoint; still assert clean nil Shutdown.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	shutdownErr := srv.Shutdown(shutdownCtx)
	cancel()
	if shutdownErr != nil {
		t.Fatalf("daemon.Shutdown returned %v, want nil", shutdownErr)
	}

	f, err := os.Open(spansPath)
	if err != nil {
		t.Fatalf("open spans file after shutdown: %v", err)
	}
	defer func() { _ = f.Close() }()
	var records []telemetry.SpanRecord
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var r telemetry.SpanRecord
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatalf("invalid JSONL line %q: %v", sc.Text(), err)
		}
		records = append(records, r)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("read spans file: %v", err)
	}
	rootFound, attemptFound := false, false
	for _, r := range records {
		if r.Name == "invoke_agent" && r.ExecutionID == string(sync.Execution.Value.ID) {
			rootFound = true
			if r.Outcome != "succeeded" {
				t.Errorf("flushed root outcome = %q, want succeeded", r.Outcome)
			}
		}
		if r.Name == "model.attempt" && r.Attrs["artemis.model_role"] == "primary" {
			attemptFound = true
		}
		if r.Outcome == "abandoned" {
			t.Errorf("span %s abandoned after clean shutdown drain (Shutdown closed active before worker drain?)", r.Name)
		}
	}
	if !rootFound || !attemptFound {
		t.Fatalf("flushed JSONL spans missing root=%v attempt=%v (records=%d)", rootFound, attemptFound, len(records))
	}

	// Metrics socket must be closed after Shutdown.
	postShutdownCtx, cancelGet := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelGet()
	req, _ := http.NewRequestWithContext(postShutdownCtx, http.MethodGet, srv.MetricsEndpoint()+"/metrics", nil)
	postResp, getErr := metricsClient.Do(req)
	if getErr == nil {
		_ = postResp.Body.Close()
		t.Error("metrics listener still served requests after daemon Shutdown")
	}
}

// Caller-injected Agent.Telemetry remains caller-owned: daemon serves its
// metrics when MetricsListen is set but never closes the recorder or writes a
// daemon TelemetrySpansFile on its behalf.
func TestMetricsListenerRespectsCallerOwnedTelemetry(t *testing.T) {
	t.Parallel()

	count := 0
	callerRec := telemetry.New(telemetry.Options{
		SpanHandler:   func(telemetry.SpanRecord) { count++ },
		EnableMetrics: true, // caller enables its own business metrics; daemon must not override
	})
	spansPath := filepath.Join(t.TempDir(), "caller-ignored.jsonl")
	srv := startPProfDaemon(t, daemon.Options{
		StateDir:           t.TempDir(),
		MetricsListen:      "127.0.0.1:0",
		TelemetrySpansFile: spansPath,
		Agent:              agent.Options{Telemetry: callerRec},
	})

	_, span := callerRec.StartRoot(context.Background(), "context.build")
	span.End("succeeded")
	if count != 1 {
		t.Fatalf("caller SpanHandler received %d spans, want 1", count)
	}

	resp, body := getPProf(t, pprofClient(t), srv.MetricsEndpoint()+"/metrics", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("scrape status = %d", resp.StatusCode)
	}
	if !strings.Contains(string(body), `artemis_agent_context_build_duration_seconds_count{outcome="succeeded"} 1`) {
		t.Errorf("metrics listener did not serve caller-injected recorder metrics:\n%s", body)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = srv.Shutdown(shutdownCtx)
	cancel()

	if _, spanAfter := callerRec.StartRoot(context.Background(), "context.build"); spanAfter == nil {
		t.Error("daemon Shutdown closed caller-owned telemetry recorder — ownership violated")
	}
	if _, err := os.Stat(spansPath); !os.IsNotExist(err) {
		t.Errorf("daemon wrote TelemetrySpansFile for caller-owned recorder: stat err=%v", err)
	}
	_ = callerRec.Shutdown(context.Background())
}
