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
	"github.com/ijkzen/artemis/internal/jobs"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/pty"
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

// Invariant: every Limits config field retained by ADR-0002 ("and the other
// resource limits still apply") is mapped into consumers, and explicit caller
// injections (positive or negative sentinels) are never overwritten.
func TestAllResourceLimitsMappedWithoutOverridingCallerInjections(t *testing.T) {
	t.Parallel()
	s := config.DefaultSettings()
	s.Limits = config.Limits{
		ExecutionsProvider: 6, JobsSession: 7, JobsGlobal: 9,
		PTYsWorkspace: 3, PTYsGlobal: 5, Inbox: 40, SubagentDepth: 2, SubagentFanOut: 3,
	}
	ag := applyAgentLimitSettings(agent.Options{}, s)
	if ag.ExecutionsProvider != 6 || ag.InboxLimit != 40 || ag.MaxSubagentDepth != 2 || ag.MaxSubagentFanOut != 3 {
		t.Errorf("agent limits mapped = (%d, %d, %d, %d), want (6, 40, 2, 3)",
			ag.ExecutionsProvider, ag.InboxLimit, ag.MaxSubagentDepth, ag.MaxSubagentFanOut)
	}
	jl := applyJobsLimitSettings(jobs.Limits{}, s.Limits)
	if jl.ActivePerSession != 7 || jl.ActiveGlobal != 9 {
		t.Errorf("jobs limits = %+v, want 7/9", jl)
	}
	pl := applyPTyLimitSettings(pty.Limits{}, s.Limits)
	if pl.PerWorkspace != 3 || pl.Global != 5 {
		t.Errorf("pty limits = %+v, want 3/5", pl)
	}

	// Explicit caller sentinels preserved: InboxLimit -1 disables cap;
	// ExecutionsProvider -1 disables limiter; positive explicit values win.
	agExp := applyAgentLimitSettings(agent.Options{InboxLimit: -1, ExecutionsProvider: -1, MaxSubagentDepth: 1, MaxSubagentFanOut: 4}, s)
	if agExp.InboxLimit != -1 || agExp.ExecutionsProvider != -1 || agExp.MaxSubagentDepth != 1 || agExp.MaxSubagentFanOut != 4 {
		t.Errorf("explicit agent options overwritten: %+v", agExp)
	}
	jlExp := applyJobsLimitSettings(jobs.Limits{ActivePerSession: 2, ActiveGlobal: 4}, s.Limits)
	if jlExp.ActivePerSession != 2 || jlExp.ActiveGlobal != 4 {
		t.Errorf("explicit jobs limits overwritten: %+v", jlExp)
	}
	plExp := applyPTyLimitSettings(pty.Limits{PerWorkspace: 1, Global: 2}, s.Limits)
	if plExp.PerWorkspace != 1 || plExp.Global != 2 {
		t.Errorf("explicit pty limits overwritten: %+v", plExp)
	}
}

// Invariant: end-to-end daemon.Start wiring — global config limits reach runtime
// InboxLimit and the provider limiter; project .artemis/artemis.json limits can
// tighten executionsProvider further (to 1), never loosen it.
func TestDaemonStartWiresConfigLimitsAndProjectTightening(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	globalHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(globalHome, "artemis.json"),
		[]byte(`{"limits":{"executionsProvider":2,"inbox":17,"jobsSession":7,"jobsGlobal":9,"ptysWorkspace":3,"ptysGlobal":5}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Project directory with tightening project config (executionsProvider 1).
	projectRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(projectRoot, ".artemis"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectRoot, ".artemis", "artemis.json"),
		[]byte(`{"limits":{"executionsProvider":1}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	releaseGlobal := make(chan struct{})
	releaseProj := make(chan struct{})
	prov := &trackWiringProvider{releaseFor: map[string]chan struct{}{}}

	d, err := Start(ctx, Options{
		StateDir:           t.TempDir(),
		ConfigHome:         globalHome,
		Home:               t.TempDir(),
		DisableConfigWatch: true,
		Listen:             "127.0.0.1:0",
		Logger:             slog.New(slog.NewTextHandler(io.Discard, nil)),
		Agent:              agent.Options{Provider: prov, Headless: true},
	})
	if err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	defer func() {
		sctx, scancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer scancel()
		_ = d.Shutdown(sctx)
	}()

	if got := d.runtime.InboxLimit(); got != 17 {
		t.Errorf("runtime InboxLimit = %d, want 17 from config limits.inbox", got)
	}

	// Two workspaces: plain (global cap 2) and projectRoot (project cap 1).
	plainRoot := t.TempDir()
	wsPlain, err := d.store.RegisterWorkspace(ctx, plainRoot)
	if err != nil {
		t.Fatal(err)
	}
	wsProj, err := d.store.RegisterWorkspace(ctx, projectRoot)
	if err != nil {
		t.Fatal(err)
	}

	prov.mu.Lock()
	prov.releaseFor[wsPlain.ID] = releaseGlobal
	prov.releaseFor[wsProj.ID] = releaseProj
	prov.mu.Unlock()

	mkSessions := func(wsID string, n int) []*state.Session {
		out := make([]*state.Session, 0, n)
		for i := 0; i < n; i++ {
			s, err := d.store.CreateSession(ctx, wsID, "")
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		return out
	}
	plainSess := mkSessions(wsPlain.ID, 4)
	projSess := mkSessions(wsProj.ID, 3)

	// Phase 1: plain workspace cap 2 holds (4 sessions -> max 2 concurrent).
	for _, s := range plainSess {
		if _, _, err := d.store.AdmitPrompt(ctx, s.ID, state.Prompt{Text: "plain", Delivery: protocol.InboxDeliveryQueue}, 100); err != nil {
			t.Fatal(err)
		}
		d.runtime.Wake(ctx, s.ID, wsPlain.ID)
	}
	limitWiringWaitCond(t, 5*time.Second, "plain ws peak reaches 2", func() bool {
		return prov.wsPeakCount(wsPlain.ID) == 2
	})
	// Hold briefly and verify plain peak stays 2 while 4 executions active.
	time.Sleep(30 * time.Millisecond)
	if got := prov.wsPeakCount(wsPlain.ID); got != 2 {
		t.Errorf("plain workspace provider peak = %d, want 2", got)
	}
	if got := prov.wsPeakCount(wsProj.ID); got != 0 {
		t.Errorf("project workspace should not have started before Phase 2, got %d", got)
	}
	close(releaseGlobal)
	for _, s := range plainSess {
		wiringWaitExecDone(t, d.store, s.ID, 10*time.Second)
	}

	// Phase 2: project workspace with project config executionsProvider=1:
	// 3 concurrent headless turns must never exceed 1 physical stream at once!
	for _, s := range projSess {
		if _, _, err := d.store.AdmitPrompt(ctx, s.ID, state.Prompt{Text: "proj", Delivery: protocol.InboxDeliveryQueue}, 100); err != nil {
			t.Fatal(err)
		}
		d.runtime.Wake(ctx, s.ID, wsProj.ID)
	}
	limitWiringWaitCond(t, 5*time.Second, "project ws peak reaches 1", func() bool {
		return prov.wsPeakCount(wsProj.ID) == 1
	})
	time.Sleep(60 * time.Millisecond) // hold window to catch any parallel leak
	if got := prov.wsPeakCount(wsProj.ID); got != 1 {
		t.Errorf("project workspace provider peak = %d, want strictly 1 (project limits.executionsProvider=1)", got)
	}
	if got := prov.wsActiveCount(wsProj.ID); got != 1 {
		t.Errorf("project workspace active streams during hold = %d, want 1 (others queued)", got)
	}
	close(releaseProj)
	for _, s := range projSess {
		ex := wiringWaitExecDone(t, d.store, s.ID, 10*time.Second)
		if ex.Status != protocol.ExecutionStatusSucceeded {
			t.Errorf("project session %s status = %v (%s), want succeeded", s.ID, ex.Status, ex.Message)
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
