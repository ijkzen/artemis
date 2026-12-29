package tool_test

import (
	"encoding/json"
	"testing"

	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/tool"
)

// Invariant: all 16 built-in tools declare explicit SafetyProvider metadata
// (5 parallel-capable, 11 serial barriers per ADR-0037 table), while P1-3's
// ReadOnlyTool recovery capability remains strictly unchanged (only *Read).
func TestBuiltInSafetyMetadataTableAndReadOnlyRecoveryIsolation(t *testing.T) {
	t.Parallel()
	wantParallel := map[string]bool{
		"read": true, "glob": true, "grep": true, "CronList": true, "subagent": true,
		"write": false, "edit": false, "patch": false, "shell": false, "todo": false,
		"skill": false, "question": false,
		"CronCreate": false, "CronUpdate": false, "CronDelete": false, "CronPauseSelf": false,
	}

	builtins := tool.Builtins()
	if len(builtins) != 16 {
		t.Fatalf("Builtins() count = %d, want 16", len(builtins))
	}
	seen := make(map[string]bool)
	for _, b := range builtins {
		seen[b.Name()] = true
		sp, ok := b.(tool.SafetyProvider)
		if !ok {
			t.Errorf("built-in %s does not implement SafetyProvider", b.Name())
			continue
		}
		got := sp.ToolSafety().ParallelSafe()
		want, inTable := wantParallel[b.Name()]
		if !inTable || got != want {
			t.Errorf("built-in %s ParallelSafe = %v (inTable=%v), want %v", b.Name(), got, inTable, want)
		}
		// P1-3 ReadOnlyTool isolation: ONLY read may satisfy ReadOnlyTool.
		_, isRO := b.(tool.ReadOnlyTool)
		if isRO != (b.Name() == "read") {
			t.Errorf("built-in %s ReadOnlyTool = %v, want %v (P1-3 recovery scope must not change with concurrency metadata)",
				b.Name(), isRO, b.Name() == "read")
		}
	}
	if len(seen) != 16 {
		t.Fatalf("expected 16 unique built-in names, got %d", len(seen))
	}
}

// Invariant: ParallelSafe() implements ZCode scheduler.ts:85-107 decision order
// (destructive veto first, explicit concurrentSafe tri-state second, readOnly
// third, scope none last).
func TestSafetyInfoParallelSafeTruthTable(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   tool.SafetyInfo
		want bool
	}{
		{"destructive vetoes concurrentSafe true and readOnly", tool.SafetyInfo{ReadOnly: true, Destructive: true, ConcurrentSafe: true, ConcurrentSafeSet: true, SideEffectScope: tool.ScopeNone}, false},
		{"explicit concurrentSafe false overrides readOnly", tool.SafetyInfo{ReadOnly: true, ConcurrentSafe: false, ConcurrentSafeSet: true}, false},
		{"explicit concurrentSafe true allows non-none scope", tool.SafetyInfo{ReadOnly: false, ConcurrentSafe: true, ConcurrentSafeSet: true, SideEffectScope: tool.ScopeSession}, true},
		{"unset concurrentSafe falls back to readOnly", tool.SafetyInfo{ReadOnly: true, SideEffectScope: tool.ScopeNetwork}, true},
		{"unset concurrentSafe non-readonly scope none", tool.SafetyInfo{ReadOnly: false, SideEffectScope: tool.ScopeNone}, true},
		{"unset concurrentSafe non-readonly network scope", tool.SafetyInfo{ReadOnly: false, SideEffectScope: tool.ScopeNetwork}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.in.ParallelSafe(); got != tc.want {
				t.Errorf("ParallelSafe() = %v, want %v", got, tc.want)
			}
		})
	}
}

type safetyStubTool struct {
	name  string
	roOpt bool
}

func (s *safetyStubTool) Name() string                 { return s.name }
func (s *safetyStubTool) Description() string          { return "stub" }
func (s *safetyStubTool) InputSchema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (s *safetyStubTool) Prepare(json.RawMessage, *tool.Env) (*tool.Plan, error) {
	return &tool.Plan{}, nil
}
func (s *safetyStubTool) ReadOnly() bool { return s.roOpt }

type plainCustomTool struct{ name string }

func (p *plainCustomTool) Name() string                 { return p.name }
func (p *plainCustomTool) Description() string          { return "plain" }
func (p *plainCustomTool) InputSchema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (p *plainCustomTool) Prepare(json.RawMessage, *tool.Env) (*tool.Plan, error) {
	return &tool.Plan{}, nil
}

type stubDynamic struct{ tools []tool.Tool }

func (d stubDynamic) Tools(string) []tool.Tool { return d.tools }

// Invariant: ConcurrencySafety resolution distinguishes explicit SafetyProvider,
// ReadOnlyTool fallback, static custom legacy parallel default, dynamic fail-closed
// default, and HookExecuteBefore conservative barrier.
func TestRuntimeConcurrencySafetyResolutionAndHookGuard(t *testing.T) {
	t.Parallel()
	safePar := tool.SafetyInfo{ConcurrentSafe: true, ConcurrentSafeSet: true, SideEffectScope: tool.ScopeNone}
	safeBar := tool.SafetyInfo{ConcurrentSafe: false, ConcurrentSafeSet: true, SideEffectScope: tool.ScopeWorkspace}
	rt := tool.NewRuntime(tool.Options{
		Tools: []tool.Tool{
			tool.Builtins()[0], // read
			&namedSafetyTool{name: "decl_par", s: safePar},
			&namedSafetyTool{name: "decl_bar", s: safeBar},
			&safetyStubTool{name: "ro_legacy", roOpt: true},
			&plainCustomTool{name: "plain_custom"},
		},
		Dynamic: stubDynamic{tools: []tool.Tool{
			&plainCustomTool{name: "mcp_no_meta"},
			&namedSafetyTool{name: "mcp_decl_par", s: safePar},
		}},
	})
	if !rt.ConcurrencySafety("w", "decl_par").ParallelSafe() {
		t.Error("decl_par should be parallel")
	}
	if rt.ConcurrencySafety("w", "decl_bar").ParallelSafe() {
		t.Error("decl_bar should be barrier")
	}
	if !rt.ConcurrencySafety("w", "ro_legacy").ParallelSafe() {
		t.Error("ReadOnlyTool legacy fallback should be parallel")
	}
	if !rt.ConcurrencySafety("w", "plain_custom").ParallelSafe() {
		t.Error("custom static Options.Tools without metadata should retain legacy parallel")
	}
	if rt.ConcurrencySafety("w", "mcp_no_meta").ParallelSafe() {
		t.Error("dynamic tool without metadata must fail closed to serial barrier")
	}
	if !rt.ConcurrencySafety("w", "mcp_decl_par").ParallelSafe() {
		t.Error("dynamic tool with explicit SafetyProvider parallel should be parallel")
	}

	// Register execute.before hook on runtime's hooks -> everything conservative barrier.
	reg := hook.NewRegistry()
	reg.OnToolExecuteBefore(func(*hook.ToolExecuteBefore) error { return nil })
	rtHooked := tool.NewRuntime(tool.Options{
		Hooks: reg,
		Tools: []tool.Tool{&namedSafetyTool{name: "decl_par", s: safePar}},
	})
	if rtHooked.ConcurrencySafety("w", "decl_par").ParallelSafe() {
		t.Error("with HookExecuteBefore registered, ConcurrencySafety must return non-parallel (hook rename guard)")
	}
}

type namedSafetyTool struct {
	name string
	s    tool.SafetyInfo
}

func (n *namedSafetyTool) Name() string                 { return n.name }
func (n *namedSafetyTool) Description() string          { return "ns" }
func (n *namedSafetyTool) InputSchema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (n *namedSafetyTool) Prepare(json.RawMessage, *tool.Env) (*tool.Plan, error) {
	return &tool.Plan{}, nil
}
func (n *namedSafetyTool) ToolSafety() tool.SafetyInfo { return n.s }
