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
// ToolProfileFilter against the exact deny lists turns derive: build denies
// nothing from advertising, general drops question and task, and explore drops
// every built-in tool except read, glob, grep, and bash.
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
	if _, ok := set.Agents["plan"]; ok {
		t.Fatal("built-in plan profile still present in LoadAgents")
	}

	generalDeny, _ := denyFor("general")
	if !slices.Equal(generalDeny, []string{"question", "task"}) {
		t.Errorf("general denyTools = %v, want [question task]", generalDeny)
	}

	exploreDeny, exploreEval := denyFor("explore")
	wantExploreDeny := []string{
		"CronCreate", "CronDelete", "CronList", "CronPauseSelf", "CronUpdate",
		"edit", "patch", "question", "skill", "task", "todo", "write",
	}
	slices.Sort(wantExploreDeny)
	if !slices.Equal(exploreDeny, wantExploreDeny) {
		t.Errorf("explore denyTools = %v, want %v", exploreDeny, wantExploreDeny)
	}
	for _, kept := range []string{"read", "glob", "grep", "bash"} {
		if slices.Contains(exploreDeny, kept) {
			t.Errorf("explore denyTools must not contain %q", kept)
		}
	}
	if exploreEval.WhollyDenied(permission.ActionShell) || exploreEval.Evaluate(permission.ActionShell, []string{"ls"}, false).Effect != permission.Allow {
		t.Errorf("explore bash must be allowed by evaluator")
	}
}
