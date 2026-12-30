package definition_test

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/definition"
	"github.com/ijkzen/artemis/internal/permission"
)

// agentSpec is a spec with every field the renderer writes, for the
// round-trip tests to mutate.
func agentSpec() definition.AgentFileSpec {
	return definition.AgentFileSpec{
		Name:        "reviewer",
		Description: "Reviews the working tree before every submit",
		Model:       "local/main",
		Mode:        definition.ModeSubagent,
		Tools:       []string{"read", "grep"},
		DenyTools:   []string{"bash"},
		Rules: []permission.Rule{
			{Action: permission.ActionEdit, Resource: "*", Effect: permission.Deny, Layer: permission.LayerAgent},
			{Action: permission.ActionShell, Resource: "git status", Effect: permission.Ask, Layer: permission.LayerAgent},
		},
		Prompt: "You review changes. Inspect before commenting.",
	}
}

// loadRendered parses one rendered spec back through the file loader, the
// acceptance path a save uses.
func loadRendered(t *testing.T, spec definition.AgentFileSpec) definition.Agent {
	t.Helper()
	markdown, err := definition.RenderAgentMarkdown(spec)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	file := filepath.Join(t.TempDir(), definition.AgentFileName(spec.Name))
	if err := os.WriteFile(file, []byte(markdown), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	agent, err := definition.LoadAgent(config.Definition{
		ID: strings.ToLower(spec.Name), Kind: config.DefinitionAgent,
		Scope: config.ScopeGlobal, Path: file,
	})
	if err != nil {
		t.Fatalf("load rendered markdown: %v\n%s", err, markdown)
	}
	return agent
}

// ruleSet is the semantic form of a rule list, keyed by action.
type ruleSet map[string]map[string]string

func rulesOf(rules []permission.Rule) ruleSet {
	set := ruleSet{}
	for _, rule := range rules {
		byAction, ok := set[rule.Action]
		if !ok {
			byAction = map[string]string{}
			set[rule.Action] = byAction
		}
		byAction[rule.Resource] = string(rule.Effect)
	}
	return set
}

func TestRenderAgentMarkdownParsesBackToTheSameProfile(t *testing.T) {
	t.Parallel()
	spec := agentSpec()
	agent := loadRendered(t, spec)
	if agent.ID != "reviewer" || agent.Name != "reviewer" {
		t.Errorf("identity = %q/%q, want reviewer/reviewer", agent.ID, agent.Name)
	}
	if agent.Description != spec.Description || agent.Model != spec.Model {
		t.Errorf("description/model = %q/%q, want %q/%q", agent.Description, agent.Model, spec.Description, spec.Model)
	}
	if agent.Mode != definition.ModeSubagent {
		t.Errorf("mode = %q, want subagent", agent.Mode)
	}
	if agent.Hidden {
		t.Errorf("hidden = true, want the spec's default")
	}
	if agent.Prompt != spec.Prompt {
		t.Errorf("prompt = %q, want %q", agent.Prompt, spec.Prompt)
	}
	if strings.Join(agent.Tools, ",") != "grep,read" {
		t.Errorf("tools = %v, want the spec's allowlist sorted", agent.Tools)
	}
	if strings.Join(agent.DenyTools, ",") != "bash" {
		t.Errorf("denyTools = %v, want [shell]", agent.DenyTools)
	}
	if got, want := rulesOf(agent.Rules), rulesOf(spec.Rules); !rulesEqual(got, want) {
		t.Errorf("rules = %v, want %v", got, want)
	}
}

func rulesEqual(left, right ruleSet) bool {
	if len(left) != len(right) {
		return false
	}
	for action, effects := range left {
		other, ok := right[action]
		if !ok || len(other) != len(effects) {
			return false
		}
		for resource, effect := range effects {
			if other[resource] != effect {
				return false
			}
		}
	}
	return true
}

// A hidden spec carries hidden: true, and the loader reads it back.
func TestRenderAgentMarkdownCarriesHidden(t *testing.T) {
	t.Parallel()
	spec := agentSpec()
	spec.Hidden = true
	if agent := loadRendered(t, spec); !agent.Hidden {
		t.Errorf("hidden = false, want true")
	}
}

// The tools section is a list while only the allowlist is set, and a map
// once a deny exists; both parse back to the same profile.
func TestRenderAgentMarkdownToolsFormsRoundTrip(t *testing.T) {
	t.Parallel()
	allowOnly := agentSpec()
	allowOnly.DenyTools = nil
	agent := loadRendered(t, allowOnly)
	if strings.Join(agent.Tools, ",") != "grep,read" || len(agent.DenyTools) != 0 {
		t.Errorf("list form parsed to %v/%v, want [grep read]/[]", agent.Tools, agent.DenyTools)
	}

	none := agentSpec()
	none.Tools = []string{}
	none.DenyTools = nil
	agent = loadRendered(t, none)
	if agent.Tools == nil || len(agent.Tools) != 0 {
		t.Errorf("empty allowlist parsed to %v, want an empty non-nil allowlist", agent.Tools)
	}

	denyOnly := agentSpec()
	denyOnly.Tools = nil
	agent = loadRendered(t, denyOnly)
	if agent.Tools != nil {
		t.Errorf("deny-only parsed to allowlist %v, want nil", agent.Tools)
	}
	if strings.Join(agent.DenyTools, ",") != "bash" {
		t.Errorf("deny-only parsed to %v, want [shell]", agent.DenyTools)
	}
}

// Awkward scalars — quotes, comments, newlines — survive the quote and parse
// back to the same strings.
func TestRenderAgentMarkdownQuotesAwkwardScalars(t *testing.T) {
	t.Parallel()
	spec := agentSpec()
	spec.Description = "Handles \"quotes\", # comments, and\nmultiple lines"
	spec.Model = "1"
	agent := loadRendered(t, spec)
	if agent.Description != spec.Description {
		t.Errorf("description = %q, want %q", agent.Description, spec.Description)
	}
	if agent.Model != "1" {
		t.Errorf("model = %q, want the quoted string 1, not a number", agent.Model)
	}
}

// A create never overwrites an existing file, and a remove is idempotent.
func TestWriteAgentAndRemoveAgent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	markdown, err := definition.RenderAgentMarkdown(agentSpec())
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if err := definition.WriteAgent(dir, "reviewer", markdown, false); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := definition.WriteAgent(dir, "reviewer", markdown, false); !errors.Is(err, definition.ErrAgentFileExists) {
		t.Errorf("second create = %v, want ErrAgentFileExists", err)
	}
	if err := definition.WriteAgent(dir, "reviewer", markdown, true); err != nil {
		t.Errorf("replace = %v, want nil", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "reviewer.md")); err != nil {
		t.Fatalf("the replaced file is missing: %v", err)
	}
	if err := definition.RemoveAgent(dir, "reviewer"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if err := definition.RemoveAgent(dir, "reviewer"); err != nil {
		t.Errorf("second remove = %v, want nil", err)
	}
}

// The name rules: bounds, the character set, and the built-in IDs, case
// insensitively.
func TestCheckAgentName(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		wantErr bool
		wantRes bool
	}{
		{"reviewer", false, false},
		{"Build", true, true},
		{"GENERAL", true, true},
		{"plan", false, false},
		{"summary", false, false},
		{"ab", true, false},
		{"has space", true, false},
		{"has_dot", true, false},
		{"ok-name-2", false, false},
	}
	for _, tc := range cases {
		err := definition.CheckAgentName(tc.name)
		if gotErr := err != nil; gotErr != tc.wantErr {
			t.Errorf("CheckAgentName(%q) = %v, wantErr %v", tc.name, err, tc.wantErr)
		}
		if got := definition.IsReservedAgentName(tc.name); got != tc.wantRes {
			t.Errorf("IsReservedAgentName(%q) = %v, want %v", tc.name, got, tc.wantRes)
		}
	}
	if err := definition.CheckAgentName("build"); !errors.Is(err, definition.ErrAgentNameReserved) {
		t.Errorf("a reserved name = %v, want ErrAgentNameReserved", err)
	}
}

// LoadAgents merges the built-ins, the files, and the inline agents by ID,
// and leaves the disabled files out.
func TestLoadAgentsMergesTheLayers(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "reviewer.md")
	if err := os.WriteFile(file, []byte("---\nname: reviewer\ndescription: Reviews changes\n---\n\nInspect first.\n"), 0o600); err != nil {
		t.Fatalf("write reviewer: %v", err)
	}
	settings := config.Settings{
		Providers: map[string]config.Provider{},
		Agents: map[string]config.Agent{
			"reviewer": {ID: "reviewer", Model: "local/main"},
			"solo":     {ID: "solo", Description: "Works alone", Prompt: "Work alone."},
		},
	}
	set := definition.LoadAgents(definition.Options{
		Root:     "",
		Settings: settings,
		Definitions: []config.Definition{
			{ID: "reviewer", Kind: config.DefinitionAgent, Scope: config.ScopeGlobal, Path: file},
		},
	})
	if set.Agents["build"].ID != "build" || set.Agents["general"].ID != "general" || set.Agents["explore"].ID != "explore" {
		t.Fatalf("the built-in profiles are missing: %v", keysOf(set.Agents))
	}
	reviewer := set.Agents["reviewer"]
	if reviewer.Model != "local/main" || reviewer.Prompt != "Inspect first." {
		t.Errorf("merged reviewer = %q/%q, want the inline model over the file prompt",
			reviewer.Model, reviewer.Prompt)
	}
	if solo := set.Agents["solo"]; solo.Prompt != "Work alone." || solo.Description != "Works alone" {
		t.Errorf("inline solo = %+v, want its own prompt and description", solo)
	}
}

// LoadAgents skips the command and skill loading: a set without them and no
// diagnostics about either.
func TestLoadAgentsLeavesCommandsAndSkillsOut(t *testing.T) {
	t.Parallel()
	settings := config.Settings{Skills: []string{"/nowhere/skill.md"}}
	set := definition.LoadAgents(definition.Options{Settings: settings})
	if len(set.Skills) != 0 || len(set.Commands) != 0 {
		t.Errorf("LoadAgents loaded %d skills and %d commands, want none", len(set.Skills), len(set.Commands))
	}
}

// AgentFileName lowercases the name, so two spellings are one profile.
func TestAgentFileNameLowercases(t *testing.T) {
	t.Parallel()
	if got := definition.AgentFileName("My-Agent"); got != "my-agent.md" {
		t.Errorf("AgentFileName = %q, want my-agent.md", got)
	}
}

func keysOf[V any](values map[string]V) []string {
	out := make([]string, 0, len(values))
	for key := range values {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}
