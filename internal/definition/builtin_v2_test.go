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

// TestBuiltinAgentsFollowOpenCodeV1194 pins the built-in profiles' mode, raw
// tool allowlist, permission rule order, prompts, and descriptions: build,
// general, and explore are non-hidden; compaction and title are hidden; plan,
// summary, and generate profiles do not exist.
func TestBuiltinAgentsFollowOpenCodeV1194(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	root := t.TempDir()
	loaded := definition.LoadAgents(definition.Options{
		Home: home, Root: root, Settings: config.DefaultSettings(),
	})
	full := definition.Load(context.Background(), definition.Options{
		Home: home, Root: root, Settings: config.DefaultSettings(),
	})
	if len(full.Agents) != 5 {
		t.Fatalf("built-in profile count = %d (%v), want exactly 5 (build/general/explore/compaction/title)", len(full.Agents), full.Agents)
	}
	for _, absent := range []string{"plan", "summary", "generate"} {
		if _, ok := loaded.Agents[absent]; ok {
			t.Errorf("removed/unexpected built-in profile %q still present", absent)
		}
	}
	for _, id := range []string{"build", "general", "explore"} {
		a, b := loaded.Agents[id], full.Agents[id]
		if len(a.Rules) != len(b.Rules) || len(a.Tools) != len(b.Tools) {
			t.Fatalf("LoadAgents and Load disagree on built-in %q: %+v vs %+v", id, a, b)
		}
	}

	build := loaded.Agents["build"]
	if build.Mode != definition.ModePrimary || build.Tools != nil || len(build.DenyTools) != 0 ||
		build.Description != "The default agent. Executes tools based on configured permissions." ||
		!sameAgentRules(build.Rules, []agentRuleSpec{{permission.ActionQuestion, "*", permission.Allow}}) {
		t.Errorf("build profile diverges: %+v", build)
	}

	general := loaded.Agents["general"]
	if general.Mode != definition.ModeSubagent || general.Tools != nil || len(general.DenyTools) != 0 ||
		general.Description != "General-purpose agent for researching complex questions and executing multi-step tasks. Use this agent to execute multiple units of work in parallel." ||
		!sameAgentRules(general.Rules, []agentRuleSpec{
			{permission.ActionQuestion, "*", permission.Deny},
			{permission.ActionSubagent, "*", permission.Deny},
		}) {
		t.Errorf("general profile diverges: %+v", general)
	}
	if general.Prompt != build.Prompt || !strings.HasPrefix(general.Prompt, "You are Artemis, an interactive CLI tool") {
		t.Errorf("general prompt must equal build default prompt verbatim (len general=%d build=%d)", len(general.Prompt), len(build.Prompt))
	}

	explore := loaded.Agents["explore"]
	if explore.Mode != definition.ModeSubagent {
		t.Errorf("explore mode = %q, want subagent", explore.Mode)
	}
	wantExploreAllow := []string{"read", "grep", "glob", "bash"}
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
		{permission.ActionShell, "*", permission.Allow},
		{permission.ActionRead, "*", permission.Allow},
		{permission.ActionRead, "*.env", permission.Ask},
		{permission.ActionRead, "*.env.*", permission.Ask},
		{permission.ActionRead, "*.env.example", permission.Allow},
		{permission.ActionSubagent, "*", permission.Deny},
		{permission.ActionExternalDirectory, "*", permission.Ask},
	}) {
		t.Errorf("explore rules diverge from v1.19.4 capability overlap: %+v", explore.Rules)
	}
	if explore.Rules[3].Action != "bash" || explore.Rules[8].Action != "task" {
		t.Errorf("explore canonical bash/task action strings = %q/%q, want bash/task", explore.Rules[3].Action, explore.Rules[8].Action)
	}
	if explore.Prompt != "You are a file search specialist. You excel at thoroughly navigating and exploring codebases.\n\nYour strengths:\n- Rapidly finding files using glob patterns\n- Searching code and text with powerful regex patterns\n- Reading and analyzing file contents\n\nGuidelines:\n- Use Glob for broad file pattern matching\n- Use Grep for searching file contents with regex\n- Use Read when you know the specific file path you need to read\n- Use Bash for file operations like copying, moving, or listing directory contents\n- Adapt your search approach based on the thoroughness level specified by the caller\n- Return file paths as absolute paths in your final response\n- For clear communication, avoid using emojis\n- Do not create any files, or run bash commands that modify the user's system state in any way\n\nComplete the user's search request efficiently and report your findings clearly." {
		t.Errorf("explore prompt is not byte-exact OpenCode v1.19.4 explore.txt:\n%q", explore.Prompt)
	}

	compaction := loaded.Agents["compaction"]
	if compaction.Prompt != "You are a context summarization agent. You are given a conversation between a user and an agent. Your goal is to produce a structured summary matching the format specified so another coding agent can continue the work.\n\nAlways follow the exact output structure requested by the user prompt. Keep every section, preserve exact file paths and identifiers when known, and prefer terse bullets over paragraphs.\n\nDo not continue the conversation. Do not respond to any questions in the conversation. Only output the structured summary in the exact format requested by the user prompt. Respond in the same language as the conversation." || !compaction.Hidden {
		t.Errorf("compaction prompt is not byte-exact OpenCode v1.19.4 compaction.txt:\n%q", compaction.Prompt)
	}
	title := loaded.Agents["title"]
	if title.Prompt != "You are a title generator. You output ONLY a thread title. Nothing else.\n\n<task>\nGenerate a brief title that would help the user find this conversation later.\n\nFollow all rules in <rules>\nUse the <examples> so you know what a good title looks like.\nYour output must be:\n- A single line\n- ≤50 characters\n- No explanations\n</task>\n\n<rules>\n- you MUST use the same language as the user message you are summarizing\n- Title must be grammatically correct and read naturally - no word salad\n- Never include tool names in the title (e.g. \"read tool\", \"bash tool\", \"edit tool\")\n- Focus on the main topic or question the user needs to retrieve\n- Vary your phrasing - avoid repetitive patterns like always starting with \"Analyzing\"\n- When a file is mentioned, focus on WHAT the user wants to do WITH the file, not just that they shared it\n- Keep exact: technical terms, numbers, filenames, HTTP codes\n- Remove: the, this, my, a, an\n- Never assume tech stack\n- Never use tools\n- NEVER respond to questions, just generate a title for the conversation\n- The title should NEVER include \"summarizing\" or \"generating\" when generating a title\n- DO NOT SAY YOU CANNOT GENERATE A TITLE OR COMPLAIN ABOUT THE INPUT\n- Always output something meaningful, even if the input is minimal.\n- If the user message is short or conversational (e.g. \"hello\", \"lol\", \"what's up\", \"hey\"):\n  → create a title that reflects the user's tone or intent (such as Greeting, Quick check-in, Light chat, Intro message, etc.)\n</rules>\n\n<examples>\n\"debug 500 errors in production\" → Debugging production 500 errors\n\"refactor user service\" → Refactoring user service\n\"why is app.js failing\" → app.js failure investigation\n\"implement rate limiting\" → Rate limiting implementation\n\"how do I connect postgres to my API\" → Postgres API connection\n\"best practices for React hooks\" → React hooks best practices\n\"@src/auth.ts can you add refresh token support\" → Auth refresh token support\n\"@utils/parser.ts this is broken\" → Parser bug fix\n\"look at @config.json\" → Config review\n\"@App.tsx add dark mode toggle\" → Dark mode toggle in App\n</examples>" || !title.Hidden {
		t.Errorf("title prompt is not byte-exact OpenCode v1.19.4 title.txt:\n%q", title.Prompt)
	}

	// Runtime permission outcomes on explore's evaluator: read and bash allowed,
	// .env still asks (agent-layer re-assert beats `read * allow`), edit/
	// subagent/task/skill all denied.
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
		{permission.ActionShell, []string{"ls -la"}, permission.Allow},
		{"bash", []string{"ls -la"}, permission.Allow},
		{permission.ActionEdit, []string{filepath.Join(root, "main.go")}, permission.Deny},
		{"task", []string{"general"}, permission.Deny},
		{permission.ActionSkill, []string{"any-skill"}, permission.Deny},
	} {
		if got := exEval.Evaluate(check.action, check.res, false).Effect; got != check.want {
			t.Errorf("explore Evaluate(%s, %v) = %v, want %v", check.action, check.res, got, check.want)
		}
	}
	if !containsAll(explore.Prompt, "Use Bash for file operations", "Do not create any files") {
		t.Errorf("explore prompt missing v1.19.4 passages")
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
