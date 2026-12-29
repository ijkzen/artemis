package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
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

// delayedInterruptTransport holds the real HTTP interrupt before it reaches
// the server, modeling a request whose delivery is delayed across executions.
type delayedInterruptTransport struct {
	base    http.RoundTripper
	entered chan struct{}
	release chan struct{}
}

func (t *delayedInterruptTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/interrupt") {
		close(t.entered)
		select {
		case <-t.release:
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
	}
	return t.base.RoundTrip(req)
}

type delayedInterruptResult struct {
	status int
	err    error
}

func awaitDelayedInterruptSignal(t *testing.T, signal <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(testWaitBudget):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// Targeted mismatch contract for P2-3 (flips the Phase 0 fixture formerly named
// TestDelayedInterruptForCompletedExecutionStopsSuccessor): an HTTP Stop is
// created while execution A is running and carries expectedExecutionId=A, but
// transport delivery is held until A succeeds and B is running. Because
// expectedExecutionId=A no longer matches the running execution B, the targeted
// request is a 202 no-op and B keeps running untouched.
func TestDelayedTargetedInterruptForCompletedExecutionLeavesSuccessorRunning(t *testing.T) {
	t.Parallel()
	exerciseDelayedHTTPInterruptAfterSuccessorStarts(t, true)
}

// Legacy wire compatibility for P2-3: the existing SDK sends no expected
// execution ID, so its delayed session-wide request must keep stopping B even
// after targeted mismatch handling is introduced.
func TestLegacyHTTPInterruptWithoutExecutionGenerationStopsSuccessor(t *testing.T) {
	t.Parallel()
	exerciseDelayedHTTPInterruptAfterSuccessorStarts(t, false)
}

// exerciseDelayedHTTPInterruptAfterSuccessorStarts creates either a targeted
// request or a bodyless SDK request while A is running. The same transport gate
// delivers it only after A succeeds and B is running.
func exerciseDelayedHTTPInterruptAfterSuccessorStarts(t *testing.T, targeted bool) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	firstStarted := make(chan struct{})
	finishFirst := make(chan struct{})
	secondStarted := make(chan struct{})
	models := fake.New(
		fake.Step{Deltas: []string{"execution A"}, Hold: func(ctx context.Context) {
			close(firstStarted)
			select {
			case <-finishFirst:
			case <-ctx.Done():
			}
		}},
		fake.Step{Deltas: []string{"execution B"}, Hold: func(ctx context.Context) {
			close(secondStarted)
			<-ctx.Done()
		}},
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
	// Release a failed test's HTTP request before client/transport/daemon cleanup.
	t.Cleanup(releaseInterrupt)
	_, session := workspaceAndSession(t, client)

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

	response := make(chan delayedInterruptResult, 1)
	if targeted {
		// Targeted generation field declared in OpenAPI (InterruptRequest):
		// captures execution A's ID while A is running before delivery delay.
		body, err := json.Marshal(map[string]string{"expectedExecutionId": string(first.ID)})
		if err != nil {
			t.Fatalf("encode targeted interrupt: %v", err)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost,
			"http://artemis.in-process/api/v1/sessions/"+url.PathEscape(string(session.ID))+"/interrupt", bytes.NewReader(body))
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+d.LocalToken())
		go func() {
			resp, roundTripErr := delayed.RoundTrip(req)
			if resp != nil {
				defer func() { _ = resp.Body.Close() }()
			}
			result := delayedInterruptResult{err: roundTripErr}
			if resp != nil {
				result.status = resp.StatusCode
			}
			response <- result
		}()
	} else {
		// Exercise the existing public SDK exactly as an old client does: no body
		// and no expected execution generation.
		go func() {
			response <- delayedInterruptResult{err: client.Interrupt(ctx, session.ID)}
		}()
	}
	awaitDelayedInterruptSignal(t, delayed.entered, "delayed interrupt transport entry")

	close(finishFirst)
	waitFor(t, "execution A succeeded", func() bool {
		current, ok := latestExecution(t, client, session.ID)
		return ok && current.ID == first.ID && current.Status == protocol.ExecutionStatusSucceeded
	})
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "run B"}); err != nil {
		t.Fatalf("Prompt B: %v", err)
	}
	awaitDelayedInterruptSignal(t, secondStarted, "execution B provider stream")
	var second protocol.ExecutionState
	waitFor(t, "execution B running", func() bool {
		current, ok := latestExecution(t, client, session.ID)
		if ok && current.Status == protocol.ExecutionStatusRunning {
			second = current
			return true
		}
		return false
	})
	if second.ID == first.ID {
		t.Fatalf("execution B reused A's ID %q", first.ID)
	}

	releaseInterrupt()
	select {
	case result := <-response:
		if result.err != nil {
			t.Fatalf("delayed interrupt (targeted=%v): %v", targeted, result.err)
		}
		if targeted && result.status != http.StatusAccepted {
			t.Fatalf("delayed targeted interrupt status = %d, want 202", result.status)
		}
	case <-time.After(testWaitBudget):
		t.Fatal("timed out waiting for the delayed interrupt response")
	}
	if targeted {
		// Mismatch noop was fully decided before its 202 reply: B must still be
		// running with zero interrupted executions anywhere in the durable log.
		current, ok := latestExecution(t, client, session.ID)
		if !ok || current.ID != second.ID || current.Status != protocol.ExecutionStatusRunning {
			t.Fatalf("after targeted stale Stop (202), execution state = %+v (ok=%v), want B %s running", current, ok, second.ID)
		}
		interruptedEvents := 0
		for env, logErr := range client.SessionLog(ctx, session.ID, 0, false) {
			if logErr != nil {
				t.Fatalf("SessionLog: %v", logErr)
			}
			if env.Type == protocol.EventExecutionInterrupted {
				interruptedEvents++
			}
		}
		if interruptedEvents != 0 {
			t.Fatalf("durable execution.interrupted events after targeted mismatch = %d, want 0", interruptedEvents)
		}
		// Bounded negative window: B must never be stopped even shortly after
		// the noop ack (guards against async post-ack cancellation bugs).
		time.Sleep(200 * time.Millisecond)
		stillB, ok := latestExecution(t, client, session.ID)
		if !ok || stillB.ID != second.ID || stillB.Status != protocol.ExecutionStatusRunning {
			t.Fatalf("execution B state 200ms after targeted mismatch = %+v, want running", stillB)
		}
		if calls := models.Calls(); calls != 2 {
			t.Errorf("provider calls = %d, want A and B only (no extra execution)", calls)
		}
		return
	}

	waitFor(t, "execution B interrupted by the delayed request", func() bool {
		current, ok := latestExecution(t, client, session.ID)
		return ok && current.ID == second.ID && current.Status == protocol.ExecutionStatusInterrupted
	})
	stopped, ok := latestExecution(t, client, session.ID)
	if !ok || stopped.ID != second.ID || stopped.Status != protocol.ExecutionStatusInterrupted || stopped.Reason.Value != protocol.InterruptReasonUser {
		t.Fatalf("delayed Stop (targeted=%v) result = %+v (ok=%v), want execution B interrupted/user", targeted, stopped, ok)
	}
	if calls := models.Calls(); calls != 2 {
		t.Errorf("provider calls = %d, want A and B only", calls)
	}
}
