package contextsnapshot_test

import (
	"slices"
	"testing"

	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/contextsnapshot"
	"github.com/ijkzen/artemis/internal/definition"
	"github.com/ijkzen/artemis/internal/permission"
)

// TestToolProfileFilterMatchesTurnDenyRules checks the settings-facing
// ToolProfileFilter against the exact deny lists turns derive: build and plan
// deny nothing from advertising (plan's edit allow in planDir keeps edit tools
// visible), general drops question and subagent, and explore drops every
// built-in tool except read, glob, and grep.
func TestToolProfileFilterMatchesTurnDenyRules(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	settings := config.DefaultSettings()
	set := definition.LoadAgents(definition.Options{Home: home, Settings: settings})

	denyFor := func(id string) ([]string, *permission.Evaluator) {
		agent, ok := set.Agents[id]
		if !ok {
			t.Fatalf("built-in %q missing", id)
		}
		return contextsnapshot.ToolProfileFilter(settings, agent)
	}

	buildDeny, _ := denyFor("build")
	if len(buildDeny) != 0 {
		t.Errorf("build denyTools = %v, want empty", buildDeny)
	}

	planDeny, planEval := denyFor("plan")
	if len(planDeny) != 0 {
		t.Errorf("plan denyTools = %v, want empty (edit stays advertised)", planDeny)
	}
	if planEval.WhollyDenied(permission.ActionEdit) || planEval.AccessSummary(permission.ActionEdit) != "partial" {
		t.Errorf("plan edit filter summary wrong: WhollyDenied=%v summary=%q",
			planEval.WhollyDenied(permission.ActionEdit), planEval.AccessSummary(permission.ActionEdit))
	}

	generalDeny, _ := denyFor("general")
	if !slices.Equal(generalDeny, []string{"question", "subagent"}) {
		t.Errorf("general denyTools = %v, want [question subagent]", generalDeny)
	}

	exploreDeny, _ := denyFor("explore")
	wantExploreDeny := []string{
		"CronCreate", "CronDelete", "CronList", "CronPauseSelf", "CronUpdate",
		"edit", "patch", "question", "shell", "skill", "subagent", "todo", "write",
	}
	slices.Sort(wantExploreDeny)
	if !slices.Equal(exploreDeny, wantExploreDeny) {
		t.Errorf("explore denyTools = %v, want %v", exploreDeny, wantExploreDeny)
	}
	for _, kept := range []string{"read", "glob", "grep"} {
		if slices.Contains(exploreDeny, kept) {
			t.Errorf("explore denyTools must not contain search tool %q", kept)
		}
	}
}
