package tool

import (
	"github.com/ijkzen/artemis/internal/hook"
)

// SideEffectScope classifies the broad resource domain a tool affects, used
// only for concurrency scheduling (ADR-0037, ZCode ToolMetadata sideEffectScope).
type SideEffectScope string

const (
	ScopeNone        SideEffectScope = "none"
	ScopeSession     SideEffectScope = "session"
	ScopeWorkspace   SideEffectScope = "workspace"
	ScopeSystem      SideEffectScope = "system"
	ScopeNetwork     SideEffectScope = "network"
	ScopeInteraction SideEffectScope = "userInteraction"
)

// SafetyInfo is per-call tool safety metadata for concurrency scheduling
// (distinct from both the permission gate and P1-3's ReadOnlyTool crash-replay
// eligibility). Parallel-safe scheduling NEVER authorizes a tool call and never
// bypasses permission checks.
type SafetyInfo struct {
	// ReadOnly reports no external mutation side effect (metadata classification).
	ReadOnly bool
	// Destructive vetoes parallel execution regardless of other fields (ZCode
	// scheduler.ts:91 `if (tool.destructive) return false`).
	Destructive bool
	// ConcurrentSafe and ConcurrentSafeSet form a tri-state: when
	// ConcurrentSafeSet is true its value decides after Destructive (ZCode
	// `if (tool.concurrentSafe === true/false)` before readOnly fallback).
	ConcurrentSafe    bool
	ConcurrentSafeSet bool
	// SideEffectScope is the side-effect domain; ScopeNone allows parallel
	// fallback when nothing explicit decided.
	SideEffectScope SideEffectScope
}

// ParallelSafe implements ZCode scheduler.ts:85-107 canRunInParallel decision
// order (with ConcurrentSafeSet modelling `concurrentSafe !== undefined`):
// destructive -> false; explicit concurrentSafe -> value; readOnly -> true;
// otherwise sideEffectScope == "none".
func (s SafetyInfo) ParallelSafe() bool {
	if s.Destructive {
		return false
	}
	if s.ConcurrentSafeSet {
		return s.ConcurrentSafe
	}
	if s.ReadOnly {
		return true
	}
	return s.SideEffectScope == ScopeNone
}

// SafetyProvider is an optional Tool capability declaring explicit concurrency
// safety metadata. Kept separate from ReadOnlyTool so concurrency scheduling
// never widens P1-3 committed-result stream recovery eligibility (and vice versa).
type SafetyProvider interface {
	ToolSafety() SafetyInfo
}

var (
	safetyParallelNone = SafetyInfo{
		ConcurrentSafe: true, ConcurrentSafeSet: true, SideEffectScope: ScopeNone,
	}
	safetyBarrierSystem = SafetyInfo{
		ConcurrentSafe: false, ConcurrentSafeSet: true, SideEffectScope: ScopeSystem,
	}
	safetyBarrierNetwork = SafetyInfo{
		ConcurrentSafe: false, ConcurrentSafeSet: true, SideEffectScope: ScopeNetwork,
	}
)

// ConcurrencySafety resolves concurrency metadata for `name` in workspace
// using the SAME resolve(workspaceID, name) order as Execute (built-ins win over
// dynamic tools, matching Execute's resolution).
//
// Precedence and defaults (ADR-0037):
//  1. If an `execute.before` tool hook is registered, return a serial barrier:
//     hooks may rename a tool or rewrite its input after scheduling (P1-3
//     SafeForCommittedRecovery uses the same conservative hook guard).
//  2. Explicit SafetyProvider metadata wins (all 16 built-ins, MCP adapters).
//  3. Legacy ReadOnlyTool (`ReadOnly() == true`) without SafetyProvider is
//     parallel read-only.
//  4. Built-in/static `Options.Tools` custom tools WITHOUT metadata keep legacy
//     parallel behavior for compatibility (daemon only installs Builtins() in
//     static Tools, all of which implement SafetyProvider; production custom
//     `agent.Options.Tools` direct Go callers retain prior semantics).
//  5. Dynamic tools (MCP connectors) WITHOUT metadata fail closed to serial
//     barriers (external side-effect connectors must explicitly opt into parallel).
//  6. Unknown tool names (will fail as unknown_tool with no side effects) are
//     treated parallel so failure feedback is not needlessly serialized.
func (r *Runtime) ConcurrencySafety(workspaceID, name string) SafetyInfo {
	if r == nil {
		return safetyParallelNone
	}
	if r.hooks != nil && r.hooks.Has(hook.DomainTool, hook.HookExecuteBefore, "") {
		return safetyBarrierSystem
	}
	if _, static := r.builtins[name]; static {
		t := r.builtins[name]
		if sp, ok := t.(SafetyProvider); ok {
			return sp.ToolSafety()
		}
		if ro, ok := t.(ReadOnlyTool); ok && ro.ReadOnly() {
			return SafetyInfo{ReadOnly: true, ConcurrentSafe: true, ConcurrentSafeSet: true, SideEffectScope: ScopeNone}
		}
		// Custom non-metadata static Options.Tools entry -> legacy parallel.
		return safetyParallelNone
	}
	if r.dynamic != nil {
		for _, dt := range r.dynamic.Tools(workspaceID) {
			if dt == nil || dt.Name() != name {
				continue
			}
			if sp, ok := dt.(SafetyProvider); ok {
				return sp.ToolSafety()
			}
			if ro, ok := dt.(ReadOnlyTool); ok && ro.ReadOnly() {
				return SafetyInfo{ReadOnly: true, ConcurrentSafe: true, ConcurrentSafeSet: true, SideEffectScope: ScopeNetwork}
			}
			return safetyBarrierNetwork
		}
	}
	// Unknown tool: fails without side effects.
	return safetyParallelNone
}
