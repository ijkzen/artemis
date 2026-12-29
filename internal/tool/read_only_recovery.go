package tool

import (
	"encoding/json"

	"github.com/ijkzen/artemis/internal/hook"
)

// SafeForCommittedRecovery reports whether a tool call by name+input resolves
// (by the same workspace registry as Execute) to an explicit ReadOnlyTool, with
// valid JSON input and NO HookExecuteBefore hook that could rename the tool or
// mutate its input before execution (tool.go:584-601 renames after hook runs).
// Hook side effects are never re-triggered by this check: it only inspects hook
// presence conservatively (if such hooks exist it refuses recovery).
func (r *Runtime) SafeForCommittedRecovery(env *Env, name string, input []byte) bool {
	if r == nil || len(input) == 0 || !json.Valid(input) {
		return false
	}
	if env != nil && env.Hooks != nil && env.Hooks.Has(hook.DomainTool, hook.HookExecuteBefore, "") {
		return false
	}
	if r.hooks != nil && r.hooks.Has(hook.DomainTool, hook.HookExecuteBefore, "") {
		return false
	}
	var workspaceID string
	if env != nil {
		workspaceID = env.WorkspaceID
	}
	t := r.resolve(workspaceID, name)
	ro, ok := t.(ReadOnlyTool)
	return ok && ro.ReadOnly()
}
