//go:build unix

package agent_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/jobs"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

type gateShellModel struct {
	mu      sync.Mutex
	cmdByID map[string]string
	calls   map[string]int
}

func (m *gateShellModel) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	scope, _ := provider.HTTPHookScopeFromContext(ctx)
	m.mu.Lock()
	cmd := m.cmdByID[scope.SessionID]
	m.calls[scope.SessionID]++
	n := m.calls[scope.SessionID]
	m.mu.Unlock()

	if n == 1 {
		inputBytes, _ := json.Marshal(map[string]string{"command": cmd})
		return &scriptedStream{next: eventSequence([]provider.Event{
			&provider.ToolCalls{Calls: []provider.ToolCall{{ID: "sh_" + scope.SessionID, Name: "shell", Input: string(inputBytes)}}},
			&provider.Finish{Reason: "tool_calls"},
		}, nil)}, nil
	}
	return &scriptedStream{next: eventSequence([]provider.Event{
		&provider.TextDelta{Text: "shell gate done"},
		&provider.Finish{Reason: "stop"},
	}, nil)}, nil
}

// Invariant: cross-session concurrent foreground shells are counted in the
// process envelope while ZERO provider model streams/permits are held, and
// P2-2's per-attempt tool barrier (shell serial within one turn) does NOT
// serialize shell processes ACROSS independent sessions. Deterministic file
// gate (no sleep-timing race), with bounded shell self-termination guard.
func TestProviderEnvelopeFixtureForegroundProcessEnvelopeDuringTools(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	ws, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gateDir := t.TempDir()
	goFile := gateDir + "/release-go"

	jobsMgr := jobs.New(jobs.Options{})
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = jobsMgr.Shutdown(cctx)
	})
	tools := tool.NewRuntime(tool.Options{Gate: allowAll{}, Jobs: jobsMgr})
	model := &gateShellModel{cmdByID: make(map[string]string), calls: make(map[string]int)}

	rt := startStreamingToolRuntime(t, store, model, nil, nil, func(o *agent.Options) {
		o.Tools = tools
		o.ForegroundJobs = jobsMgr
		o.ExecutionsProvider = 2
		o.Headless = true
	})

	const N = 8
	sessions := make([]*state.Session, 0, N)
	for i := 0; i < N; i++ {
		sess, err := store.CreateSession(ctx, ws.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		sessions = append(sessions, sess)
		// Shell touches ready marker and blocks until goFile exists (max ~5s).
		model.cmdByID[sess.ID] = fmt.Sprintf(
			"touch '%s/r-%d'; i=0; while [ ! -f '%s' ]; do i=$((i+1)); [ $i -gt 200 ] && exit 9; sleep 0.02; done",
			gateDir, i, goFile,
		)
	}

	for _, sess := range sessions {
		promptSession(t, store, rt, sess, "run gated shell")
	}

	// Structural deterministic state: all 8 shells blocked on gate -> none can
	// finish -> 8 foreground processes running and 0 model streams in flight.
	envWaitCond(t, 8*time.Second, "8 foreground shell processes running with 0 model streams in flight", func() bool {
		env := rt.ResourceEnvelope()
		return env.ProcessesAvailable && env.ForegroundProcesses == N && env.BackgroundProcesses == 0 && env.ActiveModelStreams == 0
	})
	env := rt.ResourceEnvelope()
	if env.ForegroundProcesses != N || env.TotalShellProcesses != N || env.ActiveModelStreams != 0 || env.ActivePrimaryStreams != 0 {
		t.Fatalf("process/model envelope at gate = %+v, want fg=8 bg=0 total=8 modelStreams=0", env)
	}

	if err := os.WriteFile(goFile, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, sess := range sessions {
		ex := paWaitTerminal(t, store, sess.ID, 15*time.Second)
		if ex.Status != protocol.ExecutionStatusSucceeded {
			t.Fatalf("session %s status=%v (%s), want succeeded", sess.ID, ex.Status, ex.Message)
		}
		counts := countEventTypes(t, store, sess.ID)
		if counts[protocol.EventToolSuccess] != 1 {
			t.Fatalf("session %s tool.success = %d, want 1", sess.ID, counts[protocol.EventToolSuccess])
		}
	}
}
