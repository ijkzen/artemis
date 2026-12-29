package agent

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/jobs"
	"github.com/ijkzen/artemis/protocol"
)

// Hard tree budgets (Phase 3 P1-4, ADR-0036).
//
// A budget window is scoped to one agent tree rooted at rootSessionID for the
// lifetime of its currently active runTurn windows. While at least one turn
// window is attached, all concurrent turns in that tree (root turn and its
// subagent child turns) share the same treeBudget counters, limits, and start
// time. The window state is removed from Runtime.budgets as soon as refs hits
// zero, so idle sessions leave zero map entries and zero timers/goroutines
// (ADR-0020, ADR-0034 discipline).
//
// Exceeding any enabled dimension trips the budget once and produces
// turnFailure{code: "budget_exceeded", ...} -> execution.failed with
// status=failed and code="budget_exceeded" (same path as step_limit), never
// execution.succeeded and never execution.interrupted(user): budget checks
// never cancel execution.ctx and never mask a caller ctx cancellation.

// BudgetLimits configures hard tree budget dimensions. A dimension with a
// non-positive value is unbounded in that dimension (for pointer fields on
// BudgetOptions, a non-nil pointer with zero fields explicitly disables all
// budget dimensions for that class, whereas a nil pointer selects defaults).
type BudgetLimits struct {
	// MaxSteps caps cumulative steps started across all turns in the budget
	// window. At most MaxSteps steps run; attempting step MaxSteps+1 fails with
	// code "budget_exceeded" BEFORE step.started is persisted. A turn that
	// finishes naturally within MaxSteps steps succeeds normally.
	MaxSteps int
	// MaxTokens caps cumulative normalized TotalTokens (fallback
	// InputTokens+OutputTokens, matching catalog NormalizeUsage) charged once
	// per physical stream attempt from its final Usage snapshot (including
	// compaction summary streams and subagent turns in the window; excluding
	// post-turn background title generation outside the window).
	MaxTokens int64
	// MaxCostUSD caps cumulative catalog-normalized advisory CostUSD. When
	// prices are unknown CostUSD is nil and adds 0 (counts are never estimated);
	// pair a cost-only budget with a token/step/wall bound if prices may be absent.
	MaxCostUSD float64
	// MaxWallClock bounds wall-clock time from window creation: enforced
	// promptly on provider stream reads (inner Next deadline shortened to the
	// budget deadline, never cancelling execution.ctx) and at step boundaries.
	// In-flight tool goroutines are joined by the existing step cleanup and
	// bounded by their own tool timeouts rather than force-killed by budget.
	MaxWallClock time.Duration
}

// BudgetOptions selects tree budgets by turn origin. Interactive user turns
// default to NO budget (nil InteractiveTree) because interactive long-task
// defaults must come from real task distribution evidence, not arbitrary caps.
type BudgetOptions struct {
	// Automation applies to turns admitted with InboxSourceAutomation and their
	// subagent trees. Nil uses DefaultAutomationBudget.
	Automation *BudgetLimits
	// Headless applies to turns in a headless runtime (Options.Headless, wired
	// by `artemisd run`) and their subagent trees. Nil uses DefaultHeadlessBudget.
	Headless *BudgetLimits
	// InteractiveTree applies to ordinary user turns and their subagent trees.
	// Nil or all-zero fields leave interactive trees unbounded (default).
	InteractiveTree *BudgetLimits
}

var (
	// DefaultAutomationBudget uses ZCode's TOTAL_TOKENS_BUDGET constant
	// (15,000,000, core/src/context/total-tokens.ts:2) as a runaway token
	// ceiling and a 30-minute wall ceiling (3x Artemis's 10-minute default max
	// shell timeout). Scheduled automation turns are read-only by policy
	// (tools.go filterToolDefinitions hides mutation tools), so exceeding 15M
	// tokens or 30 minutes is a runaway signal rather than a normal task shape.
	// Step and cost dimensions default off (harness.maxSteps remains separate).
	DefaultAutomationBudget = BudgetLimits{
		MaxTokens:    15_000_000,
		MaxWallClock: 30 * time.Minute,
	}
	// DefaultHeadlessBudget bounds runaway tokens per headless tree window at
	// ZCode's 15M constant while leaving wall-clock and steps to the external
	// harness (`harness.maxSteps` and Harbor's trial timeout own those) so
	// hard coding tasks are not cut off by an arbitrary wall limit.
	DefaultHeadlessBudget = BudgetLimits{
		MaxTokens: 15_000_000,
	}
)

func (l BudgetLimits) isZero() bool {
	return l.MaxSteps <= 0 && l.MaxTokens <= 0 && l.MaxCostUSD <= 0 && l.MaxWallClock <= 0
}

// treeBudget holds shared counters for one live rootSessionID window. Immutable
// fields (rt, rootSessionID, limits, start, deadline) are set before publishing
// and never mutated afterwards. Counter fields and trip flags are guarded by mu.
type treeBudget struct {
	rt            *Runtime
	rootSessionID string
	limits        BudgetLimits
	start         time.Time
	deadline      time.Time

	mu        sync.Mutex
	refs      int
	steps     int64
	tokens    int64
	tokByKind [4]int64
	costUSD   float64
	tripped   bool
	tripDim   string
}

func newTreeBudget(rt *Runtime, rootSessionID string, limits BudgetLimits, start time.Time) *treeBudget {
	tb := &treeBudget{
		rt: rt, rootSessionID: rootSessionID, limits: limits, start: start,
	}
	if limits.MaxWallClock > 0 {
		tb.deadline = start.Add(limits.MaxWallClock)
	}
	return tb
}

// tripLocked records the first trip dimension and returns true when this call
// transitioned the budget from untripped to tripped (caller emits metric
// outside tb.mu). Caller holds tb.mu.
func (tb *treeBudget) tripLocked(dim string) bool {
	if tb.tripped {
		return false
	}
	tb.tripped = true
	tb.tripDim = dim
	return true
}

func (tb *treeBudget) emitTripMetric(dim string) {
	if tb.rt != nil {
		tb.rt.opts.Telemetry.AddBudgetExceeded(dim)
	}
}

// preStep checks whether one more step may start and, if allowed, counts it.
// It never returns an error when ctx is already cancelled (caller interrupt
// takes precedence). Returns *turnFailure on budget exhaustion.
func (tb *treeBudget) preStep(ctx context.Context, now time.Time) error {
	if tb == nil || ctx.Err() != nil {
		return nil
	}
	tb.mu.Lock()
	dim := ""
	fire := false
	switch {
	case tb.tripped:
		dim = tb.tripDim
	case tb.limits.MaxWallClock > 0 && !now.Before(tb.deadline):
		fire = tb.tripLocked("wall_clock")
		dim = "wall_clock"
	case tb.limits.MaxTokens > 0 && tb.tokens >= tb.limits.MaxTokens:
		fire = tb.tripLocked("tokens")
		dim = "tokens"
	case tb.limits.MaxCostUSD > 0 && tb.costUSD >= tb.limits.MaxCostUSD:
		fire = tb.tripLocked("cost_usd")
		dim = "cost_usd"
	case tb.limits.MaxSteps > 0 && tb.steps >= int64(tb.limits.MaxSteps):
		fire = tb.tripLocked("steps")
		dim = "steps"
	default:
		tb.steps++
		tb.mu.Unlock()
		return nil
	}
	tb.mu.Unlock()
	if fire {
		tb.emitTripMetric(dim)
	}
	return tb.newTurnFailure(dim)
}

// checkNonStep verifies wall/token/cost/tripped limits without consuming a step
// (used after a step completes and inside governedStream.Next).
func (tb *treeBudget) exceededReason(now time.Time) string {
	if tb == nil {
		return ""
	}
	tb.mu.Lock()
	dim := ""
	fire := false
	switch {
	case tb.tripped:
		dim = tb.tripDim
	case tb.limits.MaxWallClock > 0 && !now.Before(tb.deadline):
		fire = tb.tripLocked("wall_clock")
		dim = "wall_clock"
	case tb.limits.MaxTokens > 0 && tb.tokens >= tb.limits.MaxTokens:
		fire = tb.tripLocked("tokens")
		dim = "tokens"
	case tb.limits.MaxCostUSD > 0 && tb.costUSD >= tb.limits.MaxCostUSD:
		fire = tb.tripLocked("cost_usd")
		dim = "cost_usd"
	}
	tb.mu.Unlock()
	if dim != "" {
		if fire {
			tb.emitTripMetric(dim)
		}
	}
	return dim
}

// recordUsage charges one settled physical stream attempt's normalized usage
// once, by request kind, into the tree budget counters.
func (tb *treeBudget) recordUsage(kind string, u *protocol.UsageData) {
	if tb == nil || u == nil {
		return
	}
	total := u.TotalTokens
	if total == 0 {
		total = u.InputTokens + u.OutputTokens
	}
	cost := 0.0
	if u.CostUSD != nil {
		if parsed, err := strconv.ParseFloat(*u.CostUSD, 64); err == nil && parsed > 0 {
			cost = parsed
		}
	}
	tb.mu.Lock()
	tb.tokens += total
	idx := requestKindIndex(kind)
	tb.tokByKind[idx] += total
	tb.costUSD += cost
	tb.mu.Unlock()

	// If usage pushed tokens or cost over the limit, trip promptly so concurrent
	// sibling branches stop at their next read instead of running to completion.
	_ = tb.exceededReason(time.Now())
}

func (tb *treeBudget) newTurnFailure(dim string) *turnFailure {
	tb.mu.Lock()
	steps, tokens, cost := tb.steps, tb.tokens, tb.costUSD
	tb.mu.Unlock()
	return &turnFailure{
		code: "budget_exceeded",
		message: fmt.Sprintf("agent tree budget exceeded (%s: steps=%d, tokens=%d, costUSD=%.6f, elapsedMs=%d)",
			dim, steps, tokens, cost, time.Since(tb.start).Milliseconds()),
	}
}

// attachTreeBudget joins (or creates) the shared window for rootKey. Returns
// nil when limits are all-zero so unlimited turns allocate nothing.
func (r *Runtime) attachTreeBudget(rootKey string, limits BudgetLimits) *treeBudget {
	if limits.isZero() || rootKey == "" {
		return nil
	}
	r.budgetMu.Lock()
	if r.budgets == nil {
		r.budgets = make(map[string]*treeBudget)
	}
	tb := r.budgets[rootKey]
	if tb == nil {
		tb = newTreeBudget(r, rootKey, limits, time.Now())
		r.budgets[rootKey] = tb
	}
	tb.mu.Lock()
	tb.refs++
	tb.mu.Unlock()
	r.budgetMu.Unlock()
	return tb
}

// detachTreeBudget releases one window reference and deletes the map entry
// when refs reaches zero (no idle memory retention on finished trees).
func (r *Runtime) detachTreeBudget(rootKey string, tb *treeBudget) {
	if tb == nil {
		return
	}
	r.budgetMu.Lock()
	tb.mu.Lock()
	if tb.refs > 0 {
		tb.refs--
	}
	empty := tb.refs == 0
	tb.mu.Unlock()
	if empty && r.budgets[rootKey] == tb {
		delete(r.budgets, rootKey)
	}
	r.budgetMu.Unlock()
}

// ActiveTreeBudgets returns a snapshot of currently attached budget windows
// sorted by root session ID. Cold-path diagnostic/testing API; allocates only
// the snapshot slice.
func (r *Runtime) ActiveTreeBudgets() []TreeBudgetSnapshot {
	r.budgetMu.Lock()
	list := make([]*treeBudget, 0, len(r.budgets))
	for _, tb := range r.budgets {
		list = append(list, tb)
	}
	r.budgetMu.Unlock()

	out := make([]TreeBudgetSnapshot, 0, len(list))
	for _, tb := range list {
		tb.mu.Lock()
		snap := TreeBudgetSnapshot{
			RootSessionID:    tb.rootSessionID,
			Limits:           tb.limits,
			ActiveTurns:      tb.refs,
			Steps:            tb.steps,
			Tokens:           tb.tokens,
			PrimaryTokens:    tb.tokByKind[0],
			CompactionTokens: tb.tokByKind[1],
			TitleTokens:      tb.tokByKind[2],
			GenerateTokens:   tb.tokByKind[3],
			CostUSD:          tb.costUSD,
			Tripped:          tb.tripped,
			TripDimension:    tb.tripDim,
		}
		tb.mu.Unlock()
		out = append(out, snap)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RootSessionID < out[j].RootSessionID })
	return out
}

// TreeBudgetSnapshot is one live tree budget window snapshot.
type TreeBudgetSnapshot struct {
	RootSessionID    string
	Limits           BudgetLimits
	ActiveTurns      int
	Steps            int64
	Tokens           int64
	PrimaryTokens    int64
	CompactionTokens int64
	TitleTokens      int64
	GenerateTokens   int64
	CostUSD          float64
	Tripped          bool
	TripDimension    string
}

// ResourceEnvelope is a point-in-time view of runtime resource envelopes:
// active executions split root vs subagent, physical model streams split by
// request kind and provider, and provider admission bucket states. Numbers are
// reported separately (never mixed into one ambiguous "active" figure).
type ResourceEnvelope struct {
	ActiveExecutions         int
	ActiveRootExecutions     int
	ActiveSubagentExecutions int
	ActiveModelStreams       int
	ActivePrimaryStreams     int
	ActiveCompactionStreams  int
	ActiveTitleStreams       int
	ActiveGenerateStreams    int
	Providers                []ProviderBucketEnvelope
	// Process envelope from jobs.Manager (zero when no ForegroundJobs attached
	// or manager does not implement ProcessStats).
	ProcessesAvailable  bool
	ForegroundProcesses int
	BackgroundProcesses int
	TotalShellProcesses int
}

// ResourceEnvelope returns a consistent-enough point-in-time snapshot of each
// subsystem (each component's internal mutex is taken separately, never
// nested, so locks never form a cross-subsystem cycle). Allocates slices/maps
// per call; intended for observability/tests, not per-token hot paths.
func (r *Runtime) ResourceEnvelope() ResourceEnvelope {
	var out ResourceEnvelope
	r.mu.Lock()
	for _, ex := range r.active {
		if ex == nil {
			continue
		}
		out.ActiveExecutions++
		if ex.sessionDepth.Load() > 0 {
			out.ActiveSubagentExecutions++
		} else {
			out.ActiveRootExecutions++
		}
	}
	r.mu.Unlock()

	if r.limiter != nil {
		out.Providers = r.limiter.snapshot()
		for _, p := range out.Providers {
			out.ActivePrimaryStreams += p.ActivePrimary
			out.ActiveCompactionStreams += p.ActiveCompaction
			out.ActiveTitleStreams += p.ActiveTitle
			out.ActiveGenerateStreams += p.ActiveGenerate
			out.ActiveModelStreams += p.InFlightTotal
		}
	}
	if st, ok := r.opts.ForegroundJobs.(interface{ ProcessStats() jobs.ProcessStats }); ok {
		ps := st.ProcessStats()
		out.ProcessesAvailable = true
		out.ForegroundProcesses = ps.ForegroundGlobal
		out.BackgroundProcesses = ps.BackgroundGlobal
		out.TotalShellProcesses = ps.TotalGlobal
	}
	return out
}
