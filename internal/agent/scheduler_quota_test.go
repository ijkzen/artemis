package agent_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// quotaGateProvider blocks every model stream in Stream until release closes.
// The caller routes each session's model to its session ID via SystemPrompt so
// the gate can measure in-flight streams per session as well as globally.
type quotaGateProvider struct {
	release <-chan struct{}
	next    provider.Provider

	mu          sync.Mutex
	inFlight    map[string]int
	maxInFlight map[string]int
	activeTotal int
	maxTotal    int
	calls       int
	entered     chan string
}

func newQuotaGateProvider(release <-chan struct{}) *quotaGateProvider {
	return &quotaGateProvider{
		release:     release,
		next:        fake.New(),
		inFlight:    map[string]int{},
		maxInFlight: map[string]int{},
		entered:     make(chan string, 256),
	}
}

func (p *quotaGateProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	p.mu.Lock()
	p.inFlight[req.Model]++
	p.maxInFlight[req.Model] = max(p.maxInFlight[req.Model], p.inFlight[req.Model])
	p.activeTotal++
	p.maxTotal = max(p.maxTotal, p.activeTotal)
	p.calls++
	p.mu.Unlock()

	defer func() {
		p.mu.Lock()
		p.inFlight[req.Model]--
		p.activeTotal--
		p.mu.Unlock()
	}()

	select {
	case p.entered <- req.Model:
	default:
	}

	select {
	case <-p.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return p.next.Stream(ctx, req)
}

func (p *quotaGateProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *quotaGateProvider) assertSerialPerSession(t *testing.T, sessionIDs []string) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, id := range sessionIDs {
		if got := p.maxInFlight[id]; got != 1 {
			t.Errorf("session %s max concurrent provider streams = %d, want 1", id, got)
		}
	}
}

func sessionModelPrompt(ctx context.Context, turn agent.TurnRequest) (*agent.TurnContext, error) {
	return &agent.TurnContext{Model: turn.SessionID}, nil
}

func waitSchedulerCondition(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func waitSessionsEntered(t *testing.T, gate *quotaGateProvider, want int) map[string]bool {
	t.Helper()
	seen := map[string]bool{}
	deadline := time.After(20 * time.Second)
	for len(seen) < want {
		select {
		case id := <-gate.entered:
			seen[id] = true
		case <-deadline:
			t.Fatalf("only %d of %d sessions blocked in the provider", len(seen), want)
		}
	}
	return seen
}

// OpenCode V2 semantics: no global (formerly 8) or per-workspace (formerly 2)
// execution cap holds back an idle session with work. All 12 sessions run in
// the provider simultaneously while each session stays serial, even under
// wake storms and ResumeSuspended sweeps.
func TestSchedulerRunsBeyondRetiredGlobalAndWorkspaceQuotas(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ws1, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace 1: %v", err)
	}
	ws2, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace 2: %v", err)
	}

	type sessionInfo struct {
		id string
		ws string
	}
	infos := make([]sessionInfo, 0, 12)
	ids := make([]string, 0, 12)
	for i := 0; i < 12; i++ {
		wsID := ws1.ID
		if i >= 7 {
			wsID = ws2.ID // 7 sessions in ws1 (>2), 5 in ws2 (>2), 12 global (>8)
		}
		session, err := store.CreateSession(ctx, wsID, "")
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		infos = append(infos, sessionInfo{id: session.ID, ws: wsID})
		ids = append(ids, session.ID)
	}

	release := make(chan struct{})
	gate := newQuotaGateProvider(release)
	runtime := startRuntime(t, store, gate, func(opts *agent.Options) {
		opts.SystemPrompt = sessionModelPrompt
	})

	// Two queued prompts per session: a second item must never start a second
	// concurrent stream inside one session.
	for _, info := range infos {
		for _, text := range []string{"first", "second"} {
			if _, _, err := store.AdmitPrompt(ctx, info.id,
				state.Prompt{Text: text, Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
				t.Fatalf("AdmitPrompt: %v", err)
			}
		}
		runtime.Wake(ctx, info.id, info.ws)
	}

	seen := waitSessionsEntered(t, gate, len(infos))
	for _, info := range infos {
		if !seen[info.id] {
			t.Fatalf("session %s never reached the provider", info.id)
		}
	}
	gate.mu.Lock()
	maxTotal := gate.maxTotal
	gate.mu.Unlock()
	if maxTotal != 12 {
		t.Errorf("max concurrent provider streams = %d, want 12", maxTotal)
	}

	// Wake storms and recovery sweeps over running sessions must neither start
	// a second actor nor bump durable resume-attempt counters.
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, info := range infos {
				for k := 0; k < 5; k++ {
					runtime.Wake(ctx, info.id, info.ws)
				}
			}
		}()
	}
	wg.Wait()
	for sweep := 0; sweep < 2; sweep++ {
		if err := runtime.ResumeSuspended(ctx); err != nil {
			t.Fatalf("ResumeSuspended while active: %v", err)
		}
	}
	for _, id := range ids {
		claim, err := store.ExecutionClaim(ctx, id)
		if err != nil {
			t.Fatalf("ExecutionClaim(%s): %v", id, err)
		}
		if claim.ResumeAttempts != 0 {
			t.Errorf("ResumeAttempts on actively running session %s = %d, want 0", id, claim.ResumeAttempts)
		}
	}
	gate.assertSerialPerSession(t, ids)

	close(release)

	// All 24 first-turn prompts complete and every session goes idle with no
	// open inbox items and its execution claim released.
	waitSchedulerCondition(t, "initial turns to finish and claims to release", func() bool {
		if gate.callCount() != 24 {
			return false
		}
		for _, id := range ids {
			if runtime.Active(id) {
				return false
			}
			open, err := store.ListInbox(ctx, id)
			if err != nil || len(open) != 0 {
				return false
			}
			if _, err := store.ExecutionClaim(ctx, id); !errors.Is(err, state.ErrNotFound) {
				return false
			}
		}
		return true
	})

	// Post-done wake: one more prompt per session runs cleanly on the same
	// scheduler without lost wakeups or negative/leaked slot counters.
	for _, info := range infos {
		if _, _, err := store.AdmitPrompt(ctx, info.id,
			state.Prompt{Text: "after done", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
			t.Fatalf("AdmitPrompt post-done: %v", err)
		}
		runtime.Wake(ctx, info.id, info.ws)
	}
	waitSchedulerCondition(t, "post-done turns to finish", func() bool {
		if gate.callCount() != 36 {
			return false
		}
		for _, id := range ids {
			if runtime.Active(id) {
				return false
			}
			open, err := store.ListInbox(ctx, id)
			if err != nil || len(open) != 0 {
				return false
			}
		}
		return true
	})

	for _, id := range ids {
		latest, err := store.LatestExecution(ctx, id)
		if err != nil || latest.Status != protocol.ExecutionStatusSucceeded {
			t.Errorf("latest execution for %s = %+v, %v; want succeeded", id, latest, err)
		}
	}
	gate.assertSerialPerSession(t, ids)
}

// Startup recovery resumes more than the retired 8 global and 2 per-workspace
// caps concurrently; a second ResumeSuspended pass and concurrent Wakes over
// those already-resumed sessions neither duplicate actors nor inflate resume
// attempt counters.
func TestSchedulerRecoveryResumesManySessionsWithoutDuplicateActors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	ws1, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace 1: %v", err)
	}
	ws2, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace 2: %v", err)
	}
	sessions := make([]*state.Session, 0, 10)
	ids := make([]string, 0, 10)
	for i := 0; i < 10; i++ {
		wsID := ws1.ID
		if i >= 6 {
			wsID = ws2.ID // 6 in ws1, 4 in ws2, 10 total (>2/workspace, >8 global)
		}
		session, err := store.CreateSession(ctx, wsID, "")
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		seedClaimedOpenTurn(t, store, session, "recover queued work")
		sessions = append(sessions, session)
		ids = append(ids, session.ID)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close crashed store: %v", err)
	}

	reopened, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open after crash: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if _, err := agent.Recover(ctx, reopened, discardAgentLogger()); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	release := make(chan struct{})
	gate := newQuotaGateProvider(release)
	runtime := startRuntime(t, reopened, gate, func(opts *agent.Options) {
		opts.SystemPrompt = sessionModelPrompt
	})

	if err := runtime.ResumeSuspended(ctx); err != nil {
		t.Fatalf("ResumeSuspended: %v", err)
	}
	seen := waitSessionsEntered(t, gate, len(ids))
	for _, id := range ids {
		if !seen[id] {
			t.Fatalf("suspended session %s did not resume before release", id)
		}
	}

	baselineAttempts := make(map[string]int64, len(ids))
	for _, id := range ids {
		claim, err := reopened.ExecutionClaim(ctx, id)
		if err != nil {
			t.Fatalf("ExecutionClaim: %v", err)
		}
		baselineAttempts[id] = claim.ResumeAttempts
	}
	// All ten resumed actors are inside Stream, so every one is active.
	if err := runtime.ResumeSuspended(ctx); err != nil {
		t.Fatalf("second ResumeSuspended: %v", err)
	}
	for _, session := range sessions {
		runtime.Wake(ctx, session.ID, session.WorkspaceID)
	}
	for _, id := range ids {
		claim, err := reopened.ExecutionClaim(ctx, id)
		if err != nil {
			t.Fatalf("ExecutionClaim after second sweep: %v", err)
		}
		if claim.ResumeAttempts != baselineAttempts[id] {
			t.Errorf("ResumeAttempts for %s changed from %d to %d on duplicate sweep", id, baselineAttempts[id], claim.ResumeAttempts)
		}
	}
	gate.assertSerialPerSession(t, ids)

	close(release)
	waitSchedulerCondition(t, "all recovered sessions to finish and release claims", func() bool {
		for _, id := range ids {
			if runtime.Active(id) {
				return false
			}
			if _, err := reopened.ExecutionClaim(ctx, id); !errors.Is(err, state.ErrNotFound) {
				return false
			}
			open, err := reopened.ListInbox(ctx, id)
			if err != nil || len(open) != 0 {
				return false
			}
		}
		return true
	})
	gate.assertSerialPerSession(t, ids)
}
