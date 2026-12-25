package definition_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/definition"
	"github.com/ijkzen/artemis/internal/permission"
)

type agentRuleSpec struct {
	action   string
	resource string
	effect   permission.Effect
}

func sameAgentRules(got []permission.Rule, want []agentRuleSpec) bool {
	if len(got) != len(want) {
		return false
	}
	for i, rule := range got {
		if rule.Action != want[i].action || rule.Resource != want[i].resource ||
			rule.Effect != want[i].effect || rule.Layer != permission.LayerAgent {
			return false
		}
	}
	return true
}

// TestBuiltinAgentsFollowOpenCodeV2 pins the built-in profiles' mode, raw tool
// allowlist, permission rule order, and descriptions to OpenCode V2's agent.ts
// and plan.ts (mapped to Artemis's permission actions). Rule order matters
// because both V2 and Artemis evaluate rules last-match-wins per layer.
func TestBuiltinAgentsFollowOpenCodeV2(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	root := t.TempDir()
	planDir := definition.PlanDirectory(home)
	planGlob := filepath.ToSlash(planDir) + "/*"
	// PlanDirectory must resolve symlinks so it matches pathjail canonical paths.
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		if wantPrefix := filepath.Join(resolved, ".artemis", "plan"); planDir != wantPrefix {
			t.Fatalf("PlanDirectory = %q, want symlink-resolved %q", planDir, wantPrefix)
		}
	}

	loaded := definition.LoadAgents(definition.Options{
		Home: home, Root: root, Settings: config.DefaultSettings(),
	})
	full := definition.Load(context.Background(), definition.Options{
		Home: home, Root: root, Settings: config.DefaultSettings(),
	})
	for _, id := range []string{"build", "plan", "general", "explore"} {
		a, b := loaded.Agents[id], full.Agents[id]
		if len(a.Rules) != len(b.Rules) || len(a.Tools) != len(b.Tools) {
			t.Fatalf("LoadAgents and Load disagree on built-in %q: %+v vs %+v", id, a, b)
		}
	}

	build := loaded.Agents["build"]
	if build.Mode != definition.ModePrimary || build.Tools != nil || len(build.DenyTools) != 0 ||
		build.Description != "The default agent. Executes tools based on configured permissions." ||
		!sameAgentRules(build.Rules, []agentRuleSpec{{permission.ActionQuestion, "*", permission.Allow}}) {
		t.Errorf("build profile diverges from V2: %+v", build)
	}

	plan := loaded.Agents["plan"]
	if plan.Mode != definition.ModePrimary || plan.Tools != nil ||
		plan.Description != "Read-only agent for exploring the codebase and planning work before implementation." ||
		!sameAgentRules(plan.Rules, []agentRuleSpec{
			{permission.ActionQuestion, "*", permission.Allow},
			{permission.ActionEdit, "*", permission.Deny},
			{permission.ActionEdit, planGlob, permission.Allow},
			{permission.ActionExternalDirectory, planGlob, permission.Allow},
		}) {
		t.Errorf("plan profile rules diverge from V2: %+v", plan.Rules)
	}
	if !containsAll(plan.Prompt, filepath.ToSlash(planDir),
		"Do not modify any other files or ask a subagent to do so.",
		"If the user asks you to implement changes, do not do so.") {
		t.Errorf("plan prompt missing V2 plan-mode instructions: %q", plan.Prompt)
	}

	general := loaded.Agents["general"]
	if general.Mode != definition.ModeSubagent || general.Tools != nil || len(general.DenyTools) != 0 ||
		general.Description != "General-purpose agent for researching complex questions and executing multi-step tasks. Use this agent to execute multiple units of work in parallel." ||
		!sameAgentRules(general.Rules, []agentRuleSpec{
			{permission.ActionQuestion, "*", permission.Deny},
			{permission.ActionSubagent, "*", permission.Deny},
		}) {
		t.Errorf("general profile diverges from V2: %+v", general)
	}

	explore := loaded.Agents["explore"]
	if explore.Mode != definition.ModeSubagent {
		t.Errorf("explore mode = %q, want subagent", explore.Mode)
	}
	wantExploreAllow := []string{"read", "grep", "glob", "webfetch", "websearch"}
	if len(explore.Tools) != len(wantExploreAllow) {
		t.Errorf("explore Tools = %v, want %v", explore.Tools, wantExploreAllow)
	} else {
		for i := range explore.Tools {
			if explore.Tools[i] != wantExploreAllow[i] {
				t.Errorf("explore Tools = %v, want %v", explore.Tools, wantExploreAllow)
				break
			}
		}
	}
	if !sameAgentRules(explore.Rules, []agentRuleSpec{
		{permission.ActionAll, "*", permission.Deny},
		{permission.ActionGrep, "*", permission.Allow},
		{permission.ActionGlob, "*", permission.Allow},
		{"webfetch", "*", permission.Allow},
		{"websearch", "*", permission.Allow},
		{permission.ActionRead, "*", permission.Allow},
		{permission.ActionRead, "*.env", permission.Ask},
		{permission.ActionRead, "*.env.*", permission.Ask},
		{permission.ActionRead, "*.env.example", permission.Allow},
		{permission.ActionSubagent, "*", permission.Deny},
		{permission.ActionExternalDirectory, "*", permission.Ask},
	}) {
		t.Errorf("explore rules diverge from V2: %+v", explore.Rules)
	}
	if !containsAll(explore.Prompt, "You are a file search specialist.", "Do not create any files") {
		t.Errorf("explore prompt is not V2 PROMPT_EXPLORE: %q", explore.Prompt)
	}

	// Runtime permission outcomes on explore's evaluator: read allowed, .env
	// still asks (agent-layer re-assert beats `read * allow`), shell/edit/
	// subagent/skill all denied.
	exEval := permission.NewEvaluator(permission.Config{Agent: explore.Rules})
	for _, check := range []struct {
		action string
		res    []string
		want   permission.Effect
	}{
		{permission.ActionRead, []string{filepath.Join(root, "main.go")}, permission.Allow},
		{permission.ActionRead, []string{filepath.Join(root, ".env")}, permission.Ask},
		{permission.ActionRead, []string{filepath.Join(root, ".env.local")}, permission.Ask},
		{permission.ActionRead, []string{filepath.Join(root, ".env.example")}, permission.Allow},
		{permission.ActionShell, []string{"ls -la"}, permission.Deny},
		{permission.ActionEdit, []string{filepath.Join(root, "main.go")}, permission.Deny},
		{permission.ActionSubagent, []string{"general"}, permission.Deny},
		{permission.ActionSkill, []string{"any-skill"}, permission.Deny},
	} {
		if got := exEval.Evaluate(check.action, check.res, false).Effect; got != check.want {
			t.Errorf("explore Evaluate(%s, %v) = %v, want %v", check.action, check.res, got, check.want)
		}
	}

	// Runtime permission outcomes on plan's evaluator: edit allowed only inside
	// planDir and still advertised (not wholly denied), shell allowed like V2.
	planEval := permission.NewEvaluator(permission.Config{Agent: plan.Rules})
	if planEval.WhollyDenied(permission.ActionEdit) {
		t.Errorf("plan edit must stay advertised (WhollyDenied false)")
	}
	insidePlan := filepath.Join(planDir, "note.md")
	outsidePlan := filepath.Join(root, "note.md")
	if got := planEval.Evaluate(permission.ActionEdit, []string{insidePlan}, false).Effect; got != permission.Allow {
		t.Errorf("plan edit inside plan dir = %v, want allow", got)
	}
	if got := planEval.Evaluate(permission.ActionEdit, []string{outsidePlan}, false).Effect; got != permission.Deny {
		t.Errorf("plan edit outside plan dir = %v, want deny", got)
	}
	if got := planEval.Evaluate(permission.ActionShell, []string{"go test ./..."}, false).Effect; got != permission.Allow {
		t.Errorf("plan shell = %v, want allow per OpenCode V2 base policy", got)
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if sub == "" || !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}
