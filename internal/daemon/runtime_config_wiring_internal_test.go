package daemon

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// Invariant: configured subagent depth/fanout reach agent options when the
// caller did not explicitly override them.
func TestApplyAgentLimitSettingsFromConfigAndExplicitOverrides(t *testing.T) {
	t.Parallel()

	settings := config.DefaultSettings()
	settings.Limits.SubagentDepth = 3
	settings.Limits.SubagentFanOut = 2

	got := applyAgentLimitSettings(agent.Options{}, settings)
	if got.MaxSubagentDepth != 3 || got.MaxSubagentFanOut != 2 {
		t.Errorf("mapped limits = (%d, %d), want (3, 2)", got.MaxSubagentDepth, got.MaxSubagentFanOut)
	}

	explicit := applyAgentLimitSettings(agent.Options{MaxSubagentDepth: 4, MaxSubagentFanOut: 5}, settings)
	if explicit.MaxSubagentDepth != 4 || explicit.MaxSubagentFanOut != 5 {
		t.Errorf("explicit options overridden: (%d, %d), want (4, 5)", explicit.MaxSubagentDepth, explicit.MaxSubagentFanOut)
	}
}

// Invariant (ADR-0040): removed limits keys (executionsProvider, inbox,
// jobsSession, jobsGlobal, ptysWorkspace, ptysGlobal) in global AND project
// config files do not restrict provider stream concurrency (even for strict
// depth-1 subagent turns that ADR-0036 capped at 4 or configured value), and do
// not override the built-in inbox limit (state.DefaultInboxLimit).
func TestDaemonStartRemovedLimitsKeysDoNotCapSubagentStreamsOrInbox(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	globalHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(globalHome, "artemis.json"),
		[]byte(`{"limits":{"executionsProvider":1,"inbox":2,"jobsSession":1,"jobsGlobal":1,"ptysWorkspace":1,"ptysGlobal":1}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	projectRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(projectRoot, ".artemis"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectRoot, ".artemis", "artemis.json"),
		[]byte(`{"limits":{"executionsProvider":1,"inbox":2}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	prov := &trackWiringProvider{releaseFor: map[string]chan struct{}{}}
	d, err := Start(ctx, Options{
		StateDir:           t.TempDir(),
		ConfigHome:         globalHome,
		Home:               t.TempDir(),
		DisableConfigWatch: true,
		Listen:             "127.0.0.1:0",
		Logger:             slog.New(slog.NewTextHandler(io.Discard, nil)),
		Agent:              agent.Options{Provider: prov},
	})
	if err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	defer func() {
		sctx, scancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer scancel()
		_ = d.Shutdown(sctx)
	}()

	if got := d.runtime.InboxLimit(); got != state.DefaultInboxLimit {
		t.Errorf("runtime InboxLimit = %d, want built-in %d (removed limits.inbox must be ignored)", got, state.DefaultInboxLimit)
	}

	plainRoot := t.TempDir()
	wsPlain, err := d.store.RegisterWorkspace(ctx, plainRoot)
	if err != nil {
		t.Fatal(err)
	}
	wsProj, err := d.store.RegisterWorkspace(ctx, projectRoot)
	if err != nil {
		t.Fatal(err)
	}

	gatePlain := make(chan struct{})
	gateProj := make(chan struct{})
	prov.mu.Lock()
	prov.releaseFor[wsPlain.ID] = gatePlain
	prov.releaseFor[wsProj.ID] = gateProj
	prov.mu.Unlock()

	// Create real depth-1 subagent sessions (the strict class ADR-0036 capped).
	// Non-empty titles prevent background title streams from touching counts.
	parentPlain, err := d.store.CreateSession(ctx, wsPlain.ID, "plain-parent")
	if err != nil {
		t.Fatal(err)
	}
	parentProj, err := d.store.CreateSession(ctx, wsProj.ID, "proj-parent")
	if err != nil {
		t.Fatal(err)
	}
	mkChildren := func(parentID, wsID string, n int) []*state.Session {
		out := make([]*state.Session, 0, n)
		for i := 0; i < n; i++ {
			s, err := d.store.CreateChildSession(ctx, parentID, "subagent-fixed-title", "build")
			if err != nil {
				t.Fatal(err)
			}
			if s.Depth < 1 || s.ParentID != parentID {
				t.Fatalf("CreateChildSession depth=%d parent=%q, want depth>=1 parent=%s", s.Depth, s.ParentID, parentID)
			}
			out = append(out, s)
		}
		return out
	}
	plainKids := mkChildren(parentPlain.ID, wsPlain.ID, 4)
	projKids := mkChildren(parentProj.ID, wsProj.ID, 3)

	for _, group := range []struct {
		sessions []*state.Session
		wsID     string
	}{{plainKids, wsPlain.ID}, {projKids, wsProj.ID}} {
		for _, s := range group.sessions {
			if _, _, err := d.store.AdmitPrompt(ctx, s.ID, state.Prompt{Text: "work", Delivery: protocol.InboxDeliveryQueue}, 100); err != nil {
				t.Fatal(err)
			}
			d.runtime.Wake(ctx, s.ID, group.wsID)
		}
	}

	// Both workspaces' subagent streams must ALL reach provider concurrently
	// (plain 4 despite global executionsProvider=1, project 3 despite project
	// executionsProvider=1) before either gate opens.
	limitWiringWaitCond(t, 5*time.Second, "plain 4 concurrent subagent streams", func() bool {
		return prov.wsActiveCount(wsPlain.ID) == 4
	})
	limitWiringWaitCond(t, 5*time.Second, "project 3 concurrent subagent streams", func() bool {
		return prov.wsActiveCount(wsProj.ID) == 3
	})
	time.Sleep(50 * time.Millisecond)
	if got := prov.wsActiveCount(wsPlain.ID); got != 4 {
		t.Fatalf("plain active streams during hold = %d, want 4 (no provider cap)", got)
	}
	if got := prov.wsActiveCount(wsProj.ID); got != 3 {
		t.Fatalf("project active streams during hold = %d, want 3 (project executionsProvider ignored)", got)
	}
	if got := prov.wsPeakCount(wsPlain.ID); got != 4 {
		t.Fatalf("plain peak streams = %d, want 4", got)
	}
	if got := prov.wsPeakCount(wsProj.ID); got != 3 {
		t.Fatalf("project peak streams = %d, want 3", got)
	}

	close(gatePlain)
	close(gateProj)
	for _, s := range append(append([]*state.Session{}, plainKids...), projKids...) {
		ex := wiringWaitExecDone(t, d.store, s.ID, 10*time.Second)
		if ex.Status != protocol.ExecutionStatusSucceeded {
			t.Errorf("subagent execution %s status = %v (%s), want succeeded (no budget_exceeded)", s.ID, ex.Status, ex.Message)
		}
	}
}

func wiringWaitExecDone(t *testing.T, st *state.Store, sessionID string, timeout time.Duration) *state.Execution {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		ex, err := st.LatestExecution(context.Background(), sessionID)
		if err == nil && ex != nil && ex.Status != protocol.ExecutionStatusRunning {
			return ex
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for execution on %s", sessionID)
	return nil
}

func limitWiringWaitCond(t *testing.T, timeout time.Duration, msg string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(3 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", msg)
}

type trackWiringProvider struct {
	mu         sync.Mutex
	releaseFor map[string]chan struct{}
	activeByWS map[string]int
	peakByWS   map[string]int
}

func (p *trackWiringProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	p.mu.Lock()
	if p.activeByWS == nil {
		p.activeByWS = make(map[string]int)
		p.peakByWS = make(map[string]int)
	}
	ws := req.WorkspaceID
	p.activeByWS[ws]++
	if p.activeByWS[ws] > p.peakByWS[ws] {
		p.peakByWS[ws] = p.activeByWS[ws]
	}
	gate := p.releaseFor[ws]
	p.mu.Unlock()
	return &trackWiringStream{gate: gate, release: func() {
		p.mu.Lock()
		p.activeByWS[ws]--
		p.mu.Unlock()
	}}, nil
}

func (p *trackWiringProvider) wsPeakCount(ws string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.peakByWS[ws]
}

func (p *trackWiringProvider) wsActiveCount(ws string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.activeByWS[ws]
}

type trackWiringStream struct {
	gate    chan struct{}
	once    sync.Once
	release func()
	sent    bool
}

func (s *trackWiringStream) Next(ctx context.Context) (provider.Event, error) {
	if !s.sent {
		if s.gate != nil {
			select {
			case <-s.gate:
			case <-ctx.Done():
				s.once.Do(s.release)
				return nil, ctx.Err()
			}
		}
		s.sent = true
		return &provider.TextDelta{Text: "ok"}, nil
	}
	s.once.Do(s.release)
	return &provider.Finish{Reason: "stop"}, nil
}

func (s *trackWiringStream) Close() error {
	s.once.Do(s.release)
	return nil
}
