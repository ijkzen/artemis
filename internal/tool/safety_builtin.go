package tool

// Built-in concurrency safety metadata (Phase 3 P2-2, ADR-0037), cross-checked
// against ZCode's verified tool metadata table (tool/handlers/*.ts) with
// explicit Artemis-specific notes. Implementing SafetyProvider (NOT
// ReadOnlyTool) keeps P1-3 committed-result stream recovery scope unchanged.

// Read: pure read-only, shared PathLocks RLock (ZCode Read true/true/none).
func (*Read) ToolSafety() SafetyInfo {
	return SafetyInfo{ReadOnly: true, ConcurrentSafe: true, ConcurrentSafeSet: true, SideEffectScope: ScopeNone}
}

// Glob: read-only filesystem search via rg (ZCode Glob true/true/none).
func (*Glob) ToolSafety() SafetyInfo {
	return SafetyInfo{ReadOnly: true, ConcurrentSafe: true, ConcurrentSafeSet: true, SideEffectScope: ScopeNone}
}

// Grep: read-only content search via rg (ZCode Grep true/true/none).
func (*Grep) ToolSafety() SafetyInfo {
	return SafetyInfo{ReadOnly: true, ConcurrentSafe: true, ConcurrentSafeSet: true, SideEffectScope: ScopeNone}
}

// CronList: read-only scheduled-task listing (ZCode CronList true/true/none).
func (*CronList) ToolSafety() SafetyInfo {
	return SafetyInfo{ReadOnly: true, ConcurrentSafe: true, ConcurrentSafeSet: true, SideEffectScope: ScopeNone}
}

// Subagent: spawns child sessions; ZCode Agent is concurrentSafe=true. Child
// turns themselves obey subagent depth/fan-out caps and provider admission.
func (*Subagent) ToolSafety() SafetyInfo {
	return SafetyInfo{ReadOnly: false, ConcurrentSafe: true, ConcurrentSafeSet: true, SideEffectScope: ScopeSession}
}

// Write: workspace file mutation -> serial barrier so model-ordered writes do
// not apply out of order (ZCode Write false/false/workspace). PathLocks remains
// as the inner per-file lock during execution.
func (*Write) ToolSafety() SafetyInfo {
	return SafetyInfo{ReadOnly: false, Destructive: false, ConcurrentSafe: false, ConcurrentSafeSet: true, SideEffectScope: ScopeWorkspace}
}

// Edit: workspace file mutation -> serial barrier (ZCode Edit false/false/workspace).
func (*Edit) ToolSafety() SafetyInfo {
	return SafetyInfo{ReadOnly: false, Destructive: false, ConcurrentSafe: false, ConcurrentSafeSet: true, SideEffectScope: ScopeWorkspace}
}

// Patch: multi-path workspace mutation -> serial barrier (ZCode ApplyPatch false/false/workspace).
func (*Patch) ToolSafety() SafetyInfo {
	return SafetyInfo{ReadOnly: false, Destructive: false, ConcurrentSafe: false, ConcurrentSafeSet: true, SideEffectScope: ScopeWorkspace}
}

// Shell: arbitrary process/file/network side effects invisible to PathLocks ->
// always a serial barrier regardless of command text (ZCode Bash false/false/system;
// ZCode's bash read-only analyzer is NOT used by its scheduler, so we do not
// guess command read-only either). Codex marks exec_command parallel=true, an
// explicit documented non-choice (ADR-0037).
func (*Shell) ToolSafety() SafetyInfo {
	return SafetyInfo{ReadOnly: false, Destructive: false, ConcurrentSafe: false, ConcurrentSafeSet: true, SideEffectScope: ScopeSystem}
}

// Todo: mutates the shared session todo list (ZCode TodoWrite true/false/session).
func (*Todo) ToolSafety() SafetyInfo {
	return SafetyInfo{ReadOnly: false, ConcurrentSafe: false, ConcurrentSafeSet: true, SideEffectScope: ScopeSession}
}

// Skill: env.Skills.Activate mutates session skill activation state (Artemis
// skill.go:103), unlike a pure read -> serial barrier (deliberate divergence
// from ZCode Skill concurrentSafe=true, documented in ADR-0037).
func (*Skill) ToolSafety() SafetyInfo {
	return SafetyInfo{ReadOnly: false, ConcurrentSafe: false, ConcurrentSafeSet: true, SideEffectScope: ScopeSession}
}

// Question: user-interaction prompt -> serial barrier so multiple questions and
// permission prompts never interleave on the user (conservative vs ZCode
// AskUserQuestion concurrentSafe=true; documented in ADR-0037).
func (*Question) ToolSafety() SafetyInfo {
	return SafetyInfo{ReadOnly: false, ConcurrentSafe: false, ConcurrentSafeSet: true, SideEffectScope: ScopeInteraction}
}

// CronCreate: session/workspace schedule mutation (ZCode cron create concurrentSafe=false).
func (*CronCreate) ToolSafety() SafetyInfo {
	return SafetyInfo{ReadOnly: false, ConcurrentSafe: false, ConcurrentSafeSet: true, SideEffectScope: ScopeWorkspace}
}

// CronUpdate: schedule mutation (ZCode CronUpdate false/false/workspace).
func (*CronUpdate) ToolSafety() SafetyInfo {
	return SafetyInfo{ReadOnly: false, ConcurrentSafe: false, ConcurrentSafeSet: true, SideEffectScope: ScopeWorkspace}
}

// CronPauseSelf: schedule pause mutation (ZCode CronPauseSelf concurrentSafe=false).
func (*CronPauseSelf) ToolSafety() SafetyInfo {
	return SafetyInfo{ReadOnly: false, ConcurrentSafe: false, ConcurrentSafeSet: true, SideEffectScope: ScopeWorkspace}
}

// CronDelete: destructive schedule deletion (ZCode CronDelete false/true/workspace).
func (*CronDelete) ToolSafety() SafetyInfo {
	return SafetyInfo{ReadOnly: false, Destructive: true, ConcurrentSafe: false, ConcurrentSafeSet: true, SideEffectScope: ScopeWorkspace}
}
