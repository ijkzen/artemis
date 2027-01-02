package server_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

// Targeted match while A is still running: a targeted request created during A
// and delivered while A is still running must stop A (interrupted/user), leave
// the session able to run a subsequent execution B to success, and never touch
// B's turn when B runs after.
func TestDelayedTargetedInterruptMatchingExecutionStopsOnlyA(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	firstStarted := make(chan struct{})
	models := fake.New(
		fake.Step{Deltas: []string{"execution A"}, Hold: func(ctx context.Context) {
			close(firstStarted)
			<-ctx.Done()
		}},
		fake.Step{Deltas: []string{"execution after match stop"}},
	)
	d, err := daemon.Start(context.Background(), daemon.Options{
		StateDir:   t.TempDir(),
		ConfigHome: t.TempDir(),
		Logger:     quietLogger(),
		Agent:      agent.Options{Provider: models},
	})
	if err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	t.Cleanup(func() { _ = d.Shutdown(context.Background()) })
	base := clientkit.NewHandlerTransport(d.Handler())
	t.Cleanup(func() { _ = base.Close() })
	delayed := &delayedInterruptTransport{base: base, entered: make(chan struct{}), release: make(chan struct{})}
	client, err := sdk.NewClient(sdk.Config{Transport: delayed, Token: sdk.StaticToken(d.LocalToken())})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	var releaseOnce sync.Once
	releaseInterrupt := func() { releaseOnce.Do(func() { close(delayed.release) }) }
	t.Cleanup(releaseInterrupt)
	ws := createWorkspace(t, client)
	session := createSession(t, client, ws.ID, "targeted match")

	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "run A"}); err != nil {
		t.Fatalf("Prompt A: %v", err)
	}
	awaitDelayedInterruptSignal(t, firstStarted, "execution A provider stream")
	var first protocol.ExecutionState
	waitFor(t, "execution A running", func() bool {
		current, ok := latestExecution(t, client, session.ID)
		if ok && current.Status == protocol.ExecutionStatusRunning {
			first = current
			return true
		}
		return false
	})

	// Use raw JSON through delayed transport for the delayed wire proof.
	body := []byte(`{"expectedExecutionId":"` + string(first.ID) + `"}`)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"http://artemis.in-process/api/v1/sessions/"+url.PathEscape(string(session.ID))+"/interrupt",
		bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+d.LocalToken())

	response := make(chan delayedInterruptResult, 1)
	go func() {
		resp, roundTripErr := delayed.RoundTrip(req)
		if resp != nil {
			defer func() { _ = resp.Body.Close() }()
		}
		res := delayedInterruptResult{err: roundTripErr}
		if resp != nil {
			res.status = resp.StatusCode
		}
		response <- res
	}()
	awaitDelayedInterruptSignal(t, delayed.entered, "delayed targeted match transport entry")

	// Release while A is STILL running (A has not finished on its own).
	releaseInterrupt()
	select {
	case result := <-response:
		if result.err != nil {
			t.Fatalf("targeted match RoundTrip: %v", result.err)
		}
		if result.status != http.StatusAccepted {
			t.Fatalf("targeted match status = %d, want 202", result.status)
		}
	case <-time.After(testWaitBudget):
		t.Fatal("timed out waiting for targeted match response")
	}

	waitFor(t, "execution A interrupted by targeted match", func() bool {
		current, ok := latestExecution(t, client, session.ID)
		return ok && current.ID == first.ID && current.Status == protocol.ExecutionStatusInterrupted
	})
	if stopped, _ := latestExecution(t, client, session.ID); stopped.Reason.Value != protocol.InterruptReasonUser {
		t.Fatalf("targeted match interrupt reason = %q, want user", stopped.Reason.Value)
	}

	// Contract (ZCode, ADR-0045): user-stopped A's item is consumed (not
	// returned to inbox) and A's user prompt stays in the transcript. With no
	// other queue items the queue is not paused, so nothing auto-starts. A new
	// prompt B then runs to success in a new execution without reviving A.
	syncBefore, err := client.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync after targeted match: %v", err)
	}
	pendingBefore := 0
	for _, it := range syncBefore.Inbox {
		if string(it.State) == "pending" {
			pendingBefore++
		}
	}
	if pendingBefore != 0 || len(syncBefore.Inbox) != 0 {
		t.Fatalf("inbox after user interrupt = %+v, want no unconsumed or pending items", syncBefore.Inbox)
	}
	if paused, _ := syncBefore.Session.InboxPaused.Get(); paused {
		t.Fatalf("inbox paused after stop with empty remaining queue; want false")
	}
	promptB, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "prompt B"})
	if err != nil {
		t.Fatalf("Prompt B after targeted match: %v", err)
	}
	waitFor(t, "new prompt B executed to success after targeted match", func() bool {
		current, ok := latestExecution(t, client, session.ID)
		return ok && current.ID != first.ID && current.Status == protocol.ExecutionStatusSucceeded
	})
	if calls := models.Calls(); calls != 2 {
		t.Fatalf("provider calls = %d, want exactly 2 (A's interrupted stream + B's turn, A never re-run)", calls)
	}
	syncAfter, err := client.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync after B: %v", err)
	}
	sawPromptA := false
	for _, m := range syncAfter.Messages {
		if m.ID == promptB.Message.ID {
			continue
		}
		if m.Role == protocol.MessageRoleUser && m.Notice.Or("") == "" && m.Text == "run A" {
			sawPromptA = true
		}
	}
	if !sawPromptA {
		t.Fatalf("stopped prompt A no longer present as a user bubble in SessionSync.Messages")
	}

	interruptedCount, succeededCount := 0, 0
	for env, logErr := range client.SessionLog(ctx, session.ID, 0, false) {
		if logErr != nil {
			t.Fatalf("SessionLog: %v", logErr)
		}
		switch env.Type {
		case protocol.EventExecutionInterrupted:
			interruptedCount++
		case protocol.EventExecutionSucceeded:
			succeededCount++
		}
	}
	if interruptedCount != 1 || succeededCount != 1 {
		t.Fatalf("interrupted=%d succeeded=%d, want exactly 1 interrupted (A) and 1 succeeded (later turn)", interruptedCount, succeededCount)
	}
}

// Wire validation and body-shape contracts at the real HTTP handler boundary.
func TestTargetedInterruptWireValidationAndEmptyBodyLegacy(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	aEntered := make(chan struct{})
	models := fake.New(fake.Step{Deltas: []string{"A"}, Hold: func(ctx context.Context) {
		close(aEntered)
		<-ctx.Done()
	}})
	d, err := daemon.Start(context.Background(), daemon.Options{
		StateDir:   t.TempDir(),
		ConfigHome: t.TempDir(),
		Logger:     quietLogger(),
		Agent:      agent.Options{Provider: models},
	})
	if err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	t.Cleanup(func() { _ = d.Shutdown(context.Background()) })
	transport := clientkit.NewHandlerTransport(d.Handler())
	t.Cleanup(func() { _ = transport.Close() })
	sdkTransport := clientkit.NewHandlerTransport(d.Handler())
	t.Cleanup(func() { _ = sdkTransport.Close() })
	sdkClient, err := sdk.NewClient(sdk.Config{Transport: sdkTransport, Token: sdk.StaticToken(d.LocalToken())})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = sdkClient.Close() })
	if err := sdkClient.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	_, session := workspaceAndSession(t, sdkClient)

	if _, err := sdkClient.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "run A"}); err != nil {
		t.Fatalf("Prompt A: %v", err)
	}
	awaitDelayedInterruptSignal(t, aEntered, "execution A provider stream")
	waitFor(t, "execution A running", func() bool {
		current, ok := latestExecution(t, sdkClient, session.ID)
		return ok && current.Status == protocol.ExecutionStatusRunning
	})

	rawPost := func(sessionID string, body []byte, contentType string) (int, []byte) {
		t.Helper()
		u := "http://artemis.in-process/api/v1/sessions/" + url.PathEscape(sessionID) + "/interrupt"
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		req.Header.Set("Authorization", "Bearer "+d.LocalToken())
		resp, err := transport.RoundTrip(req)
		if err != nil {
			t.Fatalf("RoundTrip: %v", err)
		}
		b, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatalf("read response body: %v", err)
		}
		return resp.StatusCode, b
	}

	sid := string(session.ID)
	badCases := []struct {
		name        string
		body        string
		contentType string
		wantStatus  int
	}{
		{name: "missing required expectedExecutionId", body: `{}`, contentType: "application/json", wantStatus: http.StatusBadRequest},
		{name: "unknown field rejected", body: `{"expectedExecutionId":"ex_x","extra":true}`, contentType: "application/json", wantStatus: http.StatusBadRequest},
		{name: "wrong field type", body: `{"expectedExecutionId":123}`, contentType: "application/json", wantStatus: http.StatusBadRequest},
		{name: "malformed JSON", body: `{"expectedExecutionId":`, contentType: "application/json", wantStatus: http.StatusBadRequest},
		{name: "trailing JSON data", body: `{"expectedExecutionId":"ex_x"}{"expectedExecutionId":"ex_y"}`, contentType: "application/json", wantStatus: http.StatusBadRequest},
		{name: "non-JSON content type", body: `{"expectedExecutionId":"ex_x"}`, contentType: "text/plain", wantStatus: http.StatusBadRequest},
	}
	for _, tc := range badCases {
		status, respBody := rawPost(sid, []byte(tc.body), tc.contentType)
		if status != tc.wantStatus {
			t.Errorf("bad body case %s status = %d (body=%s), want %d", tc.name, status, string(respBody), tc.wantStatus)
		}
	}
	// Unknown session ID with a well-formed targeted body returns 404.
	status, respBody := rawPost("ses_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
		[]byte(`{"expectedExecutionId":"ex_x"}`), "application/json")
	if status != http.StatusNotFound {
		t.Errorf("targeted interrupt on missing session status = %d, want 404 (body=%s)", status, string(respBody))
	}

	// None of the rejected requests may have touched running execution A.
	if cur, ok := latestExecution(t, sdkClient, session.ID); !ok || cur.Status != protocol.ExecutionStatusRunning {
		t.Fatalf("execution A state after invalid bodies = %+v, want running", cur)
	}

	// Targeted mismatch on a running execution A -> 202 noop, A stays running.
	status, respBody = rawPost(sid, []byte(`{"expectedExecutionId":"ex_definitely_not_running"}`), "application/json")
	if status != http.StatusAccepted {
		t.Fatalf("targeted mismatch status = %d (body=%s), want 202", status, string(respBody))
	}
	if cur, ok := latestExecution(t, sdkClient, session.ID); !ok || cur.Status != protocol.ExecutionStatusRunning {
		t.Fatalf("execution A state after targeted mismatch = %+v, want running", cur)
	}

	// Content-Type: application/json with an EMPTY body is a legacy bodyless
	// request per ogen's optional body decoder -> session-wide stop -> 202.
	status, respBody = rawPost(sid, nil, "application/json")
	if status != http.StatusAccepted {
		t.Fatalf("empty JSON body legacy status = %d (body=%s), want 202", status, string(respBody))
	}
	waitFor(t, "empty body legacy interrupt stops A", func() bool {
		current, ok := latestExecution(t, sdkClient, session.ID)
		return ok && current.Status == protocol.ExecutionStatusInterrupted
	})
	if cur, _ := latestExecution(t, sdkClient, session.ID); cur.Reason.Value != protocol.InterruptReasonUser {
		t.Fatalf("empty body legacy interrupt reason = %q, want user", cur.Reason.Value)
	}
}
