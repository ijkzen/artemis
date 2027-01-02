package daemon_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
)

type predDaemonEnv struct {
	srv    *daemon.Server
	base   string
	client *http.Client
	api    *protocol.Client
	conn   *clientkit.Connection
	models *fake.Provider
}

func startPredDaemon(t *testing.T) *predDaemonEnv {
	t.Helper()
	baseDir := t.TempDir()
	configHome := filepath.Join(baseDir, "config")
	home := filepath.Join(baseDir, "home")
	for _, dir := range []string{configHome, home} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(configHome, "artemis.jsonc"), []byte(pairCatalogConfig), 0o600); err != nil {
		t.Fatal(err)
	}

	busyStarted := make(chan struct{})
	models := fake.New(
		fake.Step{Deltas: []string{"reply one"}}, // 0: first user turn
		fake.Step{Deltas: []string{"reply two"}}, // 1: second user turn
		fake.Step{Deltas: []string{`{"candidates":[{"text":"run the tests","confidence":0.95},{"text":"commit","confidence":0.4}]}`}}, // 2: prediction
		fake.Step{Deltas: []string{"Nothing to save."}}, // 3: memory extraction
		fake.Step{Hold: func(ctx context.Context) { // 4: held-open turn for busy gate
			select {
			case <-busyStarted:
			default:
				close(busyStarted)
			}
			<-ctx.Done()
		}},
	)
	models.Route = func(req fake.Request) int {
		if strings.Contains(req.System, agent.PromptPredictionMarker) {
			return 2
		}
		lastUser := ""
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if req.Messages[i].Role == provider.RoleUser {
				lastUser = req.Messages[i].Text
				break
			}
		}
		switch {
		case strings.Contains(lastUser, "memory extraction subagent"):
			return 3
		case strings.Contains(lastUser, "hold-open-prompt"):
			return 4
		case strings.Contains(lastUser, "second-prompt"):
			return 1
		default:
			return 0
		}
	}

	srv := startTestServer(t, daemon.Options{
		StateDir:   filepath.Join(baseDir, "state"),
		ConfigHome: configHome,
		Home:       home,
		Agent:      agent.Options{Provider: models},
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	transport := &bearerTransport{token: srv.LocalToken(), base: ts.Client().Transport}
	httpClient := &http.Client{Transport: transport, Timeout: 30 * time.Second}
	api, err := protocol.NewClient(ts.URL, protocol.WithClient(httpClient))
	if err != nil {
		t.Fatalf("protocol.NewClient: %v", err)
	}
	conn, err := clientkit.NewConnection(clientkit.ConnectionConfig{
		Endpoint:  ts.URL,
		Pin:       [32]byte{7},
		Tokens:    clientkit.StaticToken(srv.LocalToken()),
		Transport: clientkit.NewHandlerTransport(srv.Handler()),
	})
	if err != nil {
		t.Fatalf("clientkit.NewConnection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	return &predDaemonEnv{srv: srv, base: ts.URL, client: httpClient, api: api, conn: conn, models: models}
}

func (e *predDaemonEnv) predictionModelCalls() int {
	count := 0
	for _, r := range e.models.Requests() {
		if strings.Contains(r.System, agent.PromptPredictionMarker) {
			count++
		}
	}
	return count
}

// TestPromptPredictionHTTPAndClientKitEndToEnd proves the wire contract and
// real config hot toggle end to end: turn 1 has too little context (no model
// call), turn 2 returns show with candidates and requestID echo without any
// durable writes, turning promptPrediction off through PATCH refuses cached
// text and makes zero model calls, and a running turn answers unavailable.
func TestPromptPredictionHTTPAndClientKitEndToEnd(t *testing.T) {
	t.Parallel()

	env := startPredDaemon(t)
	ctx := context.Background()
	ws, err := env.api.CreateWorkspace(ctx, &protocol.CreateWorkspaceRequest{Root: protocol.NewOptString(t.TempDir())})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	sess, err := env.api.CreateSession(ctx, &protocol.CreateSessionRequest{
		WorkspaceID: ws.ID,
		Title:       protocol.NewOptString("Already titled session"),
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sid := sess.ID

	// Queue delivery lets CreatePrompt return before the actor claims the new
	// inbox item; until then sync still reports the previous succeeded execution
	// and idle session. Anchor on a new execution ID so we never sample turn N-1.
	waitSucceeded := func(prevExecID protocol.ID) (int64, protocol.ID) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			sv, err := env.api.GetSessionSync(ctx, protocol.GetSessionSyncParams{ID: sid})
			if err != nil {
				t.Fatalf("GetSessionSync: %v", err)
			}
			if sv.Execution.Set && sv.Execution.Value.ID != prevExecID {
				st := sv.Execution.Value.Status
				if st == protocol.ExecutionStatusFailed || st == protocol.ExecutionStatusInterrupted {
					t.Fatalf("execution failed/interrupted: %s", st)
				}
				if st == protocol.ExecutionStatusSucceeded && len(sv.Questions) == 0 {
					// Ensure session status settled to idle in projection.
					if string(sv.Session.Status) != "busy" {
						return sv.Watermark, sv.Execution.Value.ID
					}
				}
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatal("session did not reach idle succeeded")
		return 0, ""
	}
	sendPrompt := func(text string) {
		if _, err := env.api.CreatePrompt(ctx, &protocol.PromptRequest{
			Text:     protocol.NewOptString(text),
			Delivery: protocol.OptInboxDelivery{Value: protocol.InboxDeliveryQueue, Set: true},
		}, protocol.CreatePromptParams{ID: sid}); err != nil {
			t.Fatalf("CreatePrompt(%q): %v", text, err)
		}
	}

	// Turn 1: too little context — suppress_no_context and zero model calls.
	sendPrompt("first-prompt")
	wm1, exec1 := waitSucceeded("")
	r1, err := env.conn.PredictPrompt(ctx, string(sid), wm1)
	if err != nil || r1.Decision != "suppress_no_context" {
		t.Fatalf("after turn 1: %+v err=%v, want suppress_no_context", r1, err)
	}
	if got := env.predictionModelCalls(); got != 0 {
		t.Fatalf("prediction model calls after 1 turn = %d, want 0", got)
	}

	// Turn 2: show + candidate + requestID echo, and zero durable side effects.
	sendPrompt("second-prompt")
	wm2, _ := waitSucceeded(exec1)
	res, err := env.conn.PredictPrompt(ctx, string(sid), wm2)
	if err != nil || res.Decision != "show" || len(res.Candidates) != 2 || res.Candidates[0].Text != "run the tests" {
		t.Fatalf("after turn 2 clientkit result = %+v err=%v, want show [run the tests]", res, err)
	}
	// Same revision from cache (model prediction call count stays 1).
	reqID := "client-req-42"
	wire, err := env.api.PredictSessionPrompt(ctx, &protocol.PromptPredictionRequest{
		Revision:  wm2,
		RequestID: protocol.NewOptString(reqID),
	}, protocol.PredictSessionPromptParams{ID: sid})
	if err != nil || wire.Decision != protocol.PromptPredictionResponseDecisionShow || !wire.RequestID.Set || wire.RequestID.Value != reqID {
		t.Fatalf("wire response = %+v err=%v, want show with requestID echo", wire, err)
	}
	if got := env.predictionModelCalls(); got != 1 {
		t.Fatalf("prediction model calls with warm cache = %d, want 1", got)
	}
	// Verify candidate request went to low reasoning variant and had no tools.
	for _, r := range env.models.Requests() {
		if strings.Contains(r.System, agent.PromptPredictionMarker) {
			if len(r.Tools) != 0 {
				t.Errorf("prediction request advertised %d tools, want 0", len(r.Tools))
			}
			if strings.Contains(r.Model, "#high") {
				t.Errorf("prediction used high variant %q", r.Model)
			}
		}
	}

	// Nothing was persisted or broadcast: watermark and message count unchanged.
	svAfter, err := env.api.GetSessionSync(ctx, protocol.GetSessionSyncParams{ID: sid})
	if err != nil || svAfter.Watermark != wm2 {
		t.Fatalf("watermark moved after prediction: before=%d after=%d err=%v", wm2, svAfter.Watermark, err)
	}
	userMsgs := 0
	for _, m := range svAfter.Messages {
		if m.Role == protocol.MessageRoleUser && m.Text == "run the tests" {
			userMsgs++
		}
	}
	if userMsgs != 0 {
		t.Fatalf("suggestion persisted as user message (%d copies)", userMsgs)
	}

	// Toggle off through the real PATCH endpoint via clientkit.
	off := false
	updated, err := env.conn.PatchConfigValues(ctx, clientkit.ConfigPatchValues{PromptPrediction: &off})
	if err != nil {
		t.Fatalf("PatchConfigValues(promptPrediction=false): %v", err)
	}
	rawVal, ok := updated.Values["promptPrediction"]
	if !ok || string(rawVal) != "false" {
		t.Fatalf("PATCH response values.promptPrediction = %q (present=%v), want false", rawVal, ok)
	}
	afterOff, err := env.conn.PredictPrompt(ctx, string(sid), wm2)
	if err != nil || afterOff.Decision != "unavailable" {
		t.Fatalf("after toggle off = %+v err=%v, want unavailable even with warm cache", afterOff, err)
	}
	if got := env.predictionModelCalls(); got != 1 {
		t.Fatalf("model calls after toggle off = %d, want unchanged 1", got)
	}
	// Non-boolean PATCH is rejected 400 and does not flip the stored false value.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/config", bytes.NewBufferString(`{"promptPrediction":"nope"}`))
	req.Header.Set("Authorization", "Bearer "+env.srv.LocalToken())
	req.Header.Set("Content-Type", "application/json")
	env.srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PATCH non-bool status = %d, want 400 (body %s)", rec.Code, rec.Body.String())
	}

	// Toggle back on, then hold a turn open: busy session refuses prediction.
	on := true
	if _, err := env.conn.PatchConfigValues(ctx, clientkit.ConfigPatchValues{PromptPrediction: &on}); err != nil {
		t.Fatalf("re-enable patch: %v", err)
	}
	sendPrompt("hold-open-prompt")
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		sv, err := env.api.GetSessionSync(ctx, protocol.GetSessionSyncParams{ID: sid})
		if err == nil && string(sv.Session.Status) == "busy" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	busyRev := func() int64 {
		sv, err := env.api.GetSessionSync(ctx, protocol.GetSessionSyncParams{ID: sid})
		if err != nil {
			t.Fatal(err)
		}
		return sv.Watermark
	}()
	busyRes, err := env.conn.PredictPrompt(ctx, string(sid), busyRev)
	if err != nil || busyRes.Decision != "unavailable" {
		t.Fatalf("busy prediction = %+v err=%v, want unavailable", busyRes, err)
	}
	if got := env.predictionModelCalls(); got != 1 {
		t.Fatalf("busy prediction burned a model call: count=%d", got)
	}

	// Missing session -> 404 (not a soft 200).
	missingID := protocol.NewID(protocol.PrefixSession)
	_, err = env.api.PredictSessionPrompt(ctx, &protocol.PromptPredictionRequest{Revision: 0}, protocol.PredictSessionPromptParams{ID: protocol.ID(missingID)})
	if err == nil {
		t.Fatal("missing session returned nil error, want 404")
	}
}
