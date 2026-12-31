package agent

import (
	"sync"

	"github.com/ijkzen/artemis/internal/hook"
)

// Streaming-safe tool scheduling (Phase 3 P2-2, ADR-0037).
//
// Artemis starts tools while the model stream is still open (readStream calls
// stepTools.start per ToolCalls event). Unlike ZCode's whole-batch
// groupByParallel (which emits groups after collecting the turn's calls), we
// apply the EXACT same grouping rule INCREMENTALLY in provider emission order
// and chain groups with completion channels:
//
//   - Each maximal run of parallel-safe calls is chunked into groups of at most
//     maxConcurrency calls (ZCode scheduler.ts:185-190).
//   - Each non-parallel call forms a singleton barrier group and cuts grouping
//     (later parallel calls start a fresh parallel group after the barrier —
//     ZCode scheduler.ts:194-195).
//   - Group i's tool bodies only start after group i-1's doneCh closes (or the
//     attempt ctx is cancelled, in which case worker passes the already-cancelled
//     ctx into executeToolCall which settles the standard "aborted" terminal).
//
// Because group i only depends on strictly earlier groups, the dependency graph
// is a DAG by construction (no cycles). At most one group executes tool bodies at
// a time and its size <= maxConcurrency, so peak concurrent tool bodies never
// exceeds maxConcurrency by construction. Group membership and prevDone links
// are pure functions of provider emission order (deterministic, independent of
// goroutine scheduling timing). Tool goroutines release their group via defer
// AFTER slot terminal commit/recover, so doneCh closes on every normal, error,
// and panic exit path. Durable tool.called order (written in start loop) and
// t.slots order (provider order used by outcomes() and conversation) are unchanged.

type toolGroup struct {
	parallel bool
	prevDone <-chan struct{}
	doneCh   chan struct{}
	// pending and closed are guarded by stepTools.schedMu; doneCh closes on the
	// exact 1->0 transition and a closed group is never reopened by assign.
	pending int
	closed  bool
}

type toolGroupPlanner struct {
	maxConcurrency int
	capOnly        bool
	// Fields below are touched ONLY by the execution actor goroutine in start().
	curParallel *toolGroup
	curPlanned  int
	tailDone    <-chan struct{}
}

func newToolGroupPlanner(maxConcurrency int, capOnly bool) *toolGroupPlanner {
	if maxConcurrency <= 0 {
		maxConcurrency = DefaultToolMaxConcurrency
	}
	closed := make(chan struct{})
	close(closed)
	return &toolGroupPlanner{
		maxConcurrency: maxConcurrency,
		capOnly:        capOnly,
		tailDone:       closed,
	}
}

// assign plans `parallel` for one call and increments its group's pending
// counter atomically before the caller spawns the worker goroutine (mu is
// stepTools.schedMu). Planner fields are only touched from start()'s single
// goroutine, and closed/pending decisions happen under mu because earlier
// workers in a still-open parallel group can finish while the model stream is
// still emitting later ToolCalls chunks. A group whose doneCh already closed
// is never reused (reusing it would increment pending 0->1 and close doneCh a
// second time, panicking with "close of closed channel"); a fresh group is
// chained after it via prevDone instead. Returned group has non-nil doneCh
// and prevDone and pending >= 1.
func (p *toolGroupPlanner) assign(parallel bool, mu *sync.Mutex) *toolGroup {
	if p.capOnly {
		parallel = true
	}
	mu.Lock()
	defer mu.Unlock()
	var g *toolGroup
	if parallel {
		if p.curParallel == nil || p.curParallel.closed || p.curPlanned >= p.maxConcurrency {
			g := &toolGroup{parallel: true, prevDone: p.tailDone, doneCh: make(chan struct{})}
			p.curParallel = g
			p.curPlanned = 0
			p.tailDone = g.doneCh
		}
		g = p.curParallel
		p.curPlanned++
	} else {
		g = &toolGroup{parallel: false, prevDone: p.tailDone, doneCh: make(chan struct{})}
		p.curParallel = nil
		p.curPlanned = 0
		p.tailDone = g.doneCh
	}
	g.pending++
	return g
}

// releaseGroup decrements a group's pending count and closes doneCh exactly
// once on the 1->0 transition. Nil-safe and never panics on double-defer.
func (t *stepTools) releaseGroup(g *toolGroup) {
	if g == nil {
		return
	}
	t.schedMu.Lock()
	if g.pending > 1 {
		g.pending--
	} else if g.pending == 1 {
		g.pending = 0
		g.closed = true
		close(g.doneCh)
	}
	t.schedMu.Unlock()
}

// toolCallParallelSafe resolves concurrency metadata through the tool
// runtime's registry (same resolve order as Execute), with an additional guard
// on agent-level hooks (tool.Runtime also checks its own hooks field).
func (r *Runtime) toolCallParallelSafe(name, workspaceID string) bool {
	if r.opts.Tools == nil {
		return true
	}
	if r.opts.Hooks != nil && r.opts.Hooks.Has(hook.DomainTool, hook.HookExecuteBefore, "") {
		return false
	}
	return r.opts.Tools.ConcurrencySafety(workspaceID, name).ParallelSafe()
}
