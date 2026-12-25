package definition_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/definition"
	"github.com/ijkzen/artemis/internal/permission"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func definitionFor(t *testing.T, path string, kind config.DefinitionKind, id string, scope config.Scope) config.Definition {
	t.Helper()
	return config.Definition{ID: id, Kind: kind, Path: path, Scope: scope, Source: config.SourceDefinitions}
}

func hasCode(diagnostics []config.Diagnostic, code string) bool {
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == code {
			return true
		}
	}
	return false
}

func hasDiagnostic(diagnostics []config.Diagnostic, code, path string) bool {
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == code && diagnostic.Path == path {
			return true
		}
	}
	return false
}

func TestBuiltinsProvideEveryProfile(t *testing.T) {
	t.Parallel()

	set := definition.Load(context.Background(), definition.Options{})
	want := map[string]struct {
		hidden bool
		mode   string
	}{
		"build":      {mode: definition.ModePrimary},
		"plan":       {mode: definition.ModePrimary},
		"general":    {mode: definition.ModeSubagent},
		"explore":    {mode: definition.ModeSubagent},
		"compaction": {hidden: true},
		"title":      {hidden: true},
		"summary":    {hidden: true},
	}
	for id, expected := range want {
		agent, ok := set.Agents[id]
		if !ok {
			t.Errorf("agent %q missing", id)
			continue
		}
		if agent.Hidden != expected.hidden {
			t.Errorf("agent %q hidden = %v, want %v", id, agent.Hidden, expected.hidden)
		}
		if expected.mode != "" && agent.Mode != expected.mode {
			t.Errorf("agent %q mode = %q, want %q", id, agent.Mode, expected.mode)
		}
		if !agent.Builtin {
			t.Errorf("agent %q is not marked built-in", id)
		}
	}
	if agent := set.Agents["compaction"]; len(agent.Tools) != 0 || len(agent.DenyTools) == 0 {
		t.Errorf("compaction agent tools = %v deny = %v, want no tools", agent.Tools, agent.DenyTools)
	}
	if agent := set.Agents["explore"]; agent.Tools == nil || !hasRule(agent.Rules, permission.ActionAll, permission.Deny) {
		t.Errorf("explore profile = tools %v rules %+v, want V2 search allowlist after blanket deny", agent.Tools, agent.Rules)
	}
	if agent := set.Agents["general"]; !hasRule(agent.Rules, permission.ActionQuestion, permission.Deny) ||
		!hasRule(agent.Rules, permission.ActionSubagent, permission.Deny) {
		t.Errorf("general rules = %+v, want question and subagent denied", agent.Rules)
	}
	// OpenCode V2 plan.ts allows shell by base wildcard and restricts only
	// edit to the plan directory via a narrower allow after `edit * deny`.
	if agent := set.Agents["plan"]; hasRule(agent.Rules, permission.ActionShell, permission.Ask) ||
		!hasRule(agent.Rules, permission.ActionEdit, permission.Allow) {
		t.Errorf("plan rules = %+v, want plan-dir edit allow and no shell ask", agent.Rules)
	}
}

func hasRule(rules []permission.Rule, action string, effect permission.Effect) bool {
	for _, rule := range rules {
		if rule.Action == action && rule.Effect == effect {
			return true
		}
	}
	return false
}

func TestLoadsAgentsAndCommandsFromBothScopes(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	globalAgent := filepath.Join(dir, "global", "agents", "reviewer.md")
	writeFile(t, globalAgent, `---
description: Reviews a diff
mode: subagent
model: local/review
---
You review code carefully.
`)
	projectCommand := filepath.Join(dir, "workspace", ".artemis", "commands", "fix", "bug.md")
	writeFile(t, projectCommand, `---
description: Fix a bug
agent: build
model: local/fast
---
Fix the bug described below.

$ARGUMENTS
`)
	jsonAgent := filepath.Join(dir, "global", "agents", "team", "planner.jsonc")
	writeFile(t, jsonAgent, `{
  // a JSONC agent
  "description": "Plans work",
  "mode": "primary",
  "prompt": "Plan the work.",
}`)

	set := definition.Load(context.Background(), definition.Options{
		Home: filepath.Join(dir, "home"),
		Root: filepath.Join(dir, "workspace"),
		Settings: config.Settings{Providers: map[string]config.Provider{
			"local": {BaseURL: "http://127.0.0.1:11434"},
		}},
		Definitions: []config.Definition{
			definitionFor(t, globalAgent, config.DefinitionAgent, "reviewer", config.ScopeGlobal),
			definitionFor(t, projectCommand, config.DefinitionCommand, "fix/bug", config.ScopeProject),
			definitionFor(t, jsonAgent, config.DefinitionAgent, "team/planner", config.ScopeGlobal),
		},
	})
	if len(set.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v, want none", set.Diagnostics)
	}
	reviewer := set.Agents["reviewer"]
	if reviewer.Description != "Reviews a diff" || reviewer.Mode != definition.ModeSubagent ||
		reviewer.Model != "local/review" ||
		strings.TrimSpace(reviewer.Prompt) != "You review code carefully." {
		t.Errorf("reviewer = %+v, want the parsed Markdown profile", reviewer)
	}
	if reviewer.BaseDir != filepath.Dir(globalAgent) {
		t.Errorf("reviewer base dir = %q, want %q", reviewer.BaseDir, filepath.Dir(globalAgent))
	}
	planner := set.Agents["team/planner"]
	if planner.Description != "Plans work" || planner.Prompt != "Plan the work." {
		t.Errorf("planner = %+v, want the JSONC profile", planner)
	}
	command := set.Commands["fix/bug"]
	if command.Description != "Fix a bug" || command.Agent != "build" || command.Model != "local/fast" {
		t.Errorf("command = %+v, want the parsed command", command)
	}
	if !strings.Contains(command.Template, "$ARGUMENTS") {
		t.Errorf("template = %q, want the Markdown body", command.Template)
	}
}

// Legacy steps in agent definition files is ignored with a warning
// diagnostic, never dropped or written back into a rendered file.
func TestLegacyAgentStepsIsIgnoredWithWarningDiagnostic(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	mdPath := filepath.Join(dir, "reviewer.md")
	writeFile(t, mdPath, "---\ndescription: Reviews diffs\nsteps: 5\n---\nReview carefully.\n")
	jsonPath := filepath.Join(dir, "planner.jsonc")
	writeFile(t, jsonPath, `{"description": "Plans work", "prompt": "Plan the work.", "steps": 3}`)

	set := definition.Load(context.Background(), definition.Options{
		Definitions: []config.Definition{
			definitionFor(t, mdPath, config.DefinitionAgent, "reviewer", config.ScopeGlobal),
			definitionFor(t, jsonPath, config.DefinitionAgent, "planner", config.ScopeGlobal),
		},
	})
	if _, ok := set.Agents["reviewer"]; !ok {
		t.Fatal("Markdown agent with legacy steps was dropped")
	}
	if _, ok := set.Agents["planner"]; !ok {
		t.Fatal("JSONC agent with legacy steps was dropped")
	}
	for _, id := range []string{"reviewer", "planner"} {
		found := false
		for _, d := range set.Diagnostics {
			if d.Code == config.CodeUnknownKey && d.Path == "agents."+id+".steps" && d.Severity == config.SeverityWarning {
				found = true
			}
		}
		if !found {
			t.Errorf("legacy steps warning diagnostic missing for %q: %+v", id, set.Diagnostics)
		}
	}

	agentsOnly := definition.LoadAgents(definition.Options{
		Definitions: []config.Definition{
			definitionFor(t, mdPath, config.DefinitionAgent, "reviewer", config.ScopeGlobal),
		},
	})
	if !hasDiagnostic(agentsOnly.Diagnostics, config.CodeUnknownKey, "agents.reviewer.steps") {
		t.Errorf("LoadAgents diagnostics = %+v, want legacy steps warning", agentsOnly.Diagnostics)
	}
	ok, diagnostics := definition.ValidateDefinition(
		definitionFor(t, mdPath, config.DefinitionAgent, "reviewer", config.ScopeGlobal),
		[]byte("---\ndescription: Reviews diffs\nsteps: 5\n---\nReview carefully.\n"), nil)
	if !ok || !hasDiagnostic(diagnostics, config.CodeUnknownKey, "agents.reviewer.steps") {
		t.Errorf("ValidateDefinition = %v, %+v; want ok with legacy steps warning", ok, diagnostics)
	}

	markdown, err := definition.RenderAgentMarkdown(definition.AgentFileSpec{
		Name: "legacy", Description: "Legacy", Prompt: "Do work.",
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(markdown, "steps") {
		t.Errorf("rendered markdown writes legacy steps:\n%s", markdown)
	}
}

func TestInvalidDefinitionsProduceDiagnosticsAndAreDropped(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	badFrontmatter := filepath.Join(dir, "agents", "broken.md")
	writeFile(t, badFrontmatter, "---\ndescription: [unterminated\n---\nbody")
	missingPrompt := filepath.Join(dir, "agents", "empty.md")
	writeFile(t, missingPrompt, "---\ndescription: Empty agent\n---\n")
	badMode := filepath.Join(dir, "agents", "wrong.md")
	writeFile(t, badMode, "---\ndescription: Wrong mode\nmode: sidekick\n---\nbody")
	braced := filepath.Join(dir, "commands", "bad.jsonc")
	writeFile(t, braced, `{"description": "no template"}`)
	emptySkill := filepath.Join(dir, "skills", "empty", "SKILL.md")
	writeFile(t, emptySkill, "---\ndescription: Empty skill\n---\n")

	set := definition.Load(context.Background(), definition.Options{
		Root: dir,
		Definitions: []config.Definition{
			definitionFor(t, badFrontmatter, config.DefinitionAgent, "broken", config.ScopeGlobal),
			definitionFor(t, missingPrompt, config.DefinitionAgent, "empty", config.ScopeGlobal),
			definitionFor(t, badMode, config.DefinitionAgent, "wrong", config.ScopeGlobal),
			definitionFor(t, braced, config.DefinitionCommand, "bad", config.ScopeGlobal),
			definitionFor(t, emptySkill, config.DefinitionSkill, "empty", config.ScopeGlobal),
		},
	})
	for _, id := range []string{"broken", "empty", "wrong"} {
		if _, ok := set.Agents[id]; ok {
			t.Errorf("agent %q was loaded, want it dropped", id)
		}
	}
	if _, ok := set.Commands["bad"]; ok {
		t.Error("invalid command was loaded, want it dropped")
	}
	if _, ok := set.Skills["empty"]; ok {
		t.Error("empty skill was loaded, want it dropped")
	}
	if !hasCode(set.Diagnostics, definition.CodeDefinitionInvalid) {
		t.Errorf("diagnostics = %+v, want CodeDefinitionInvalid", set.Diagnostics)
	}
}

func TestLoadsSkillDirectoriesAndFlatMarkdown(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	skillDir := filepath.Join(dir, "compat", "pdf")
	writeFile(t, filepath.Join(skillDir, "SKILL.md"), `---
name: PDF tools
description: Work with PDF files
---
# PDF tools

Use pdftotext.
`)
	writeFile(t, filepath.Join(skillDir, "scripts", "extract.sh"), "#!/bin/sh\necho hi\n")
	flat := filepath.Join(dir, "compat", "notes.md")
	writeFile(t, flat, `---
description: Team notes
---
Read the team notes.
`)

	set := definition.Load(context.Background(), definition.Options{
		Home: filepath.Join(dir, "home"),
		Definitions: []config.Definition{
			definitionFor(t, filepath.Join(skillDir, "SKILL.md"), config.DefinitionSkill, "pdf", config.ScopeGlobal),
			definitionFor(t, flat, config.DefinitionSkill, "notes", config.ScopeGlobal),
		},
	})
	if len(set.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v, want none", set.Diagnostics)
	}
	pdf := set.Skills["pdf"]
	if pdf.Name != "PDF tools" || pdf.Description != "Work with PDF files" {
		t.Errorf("skill = %+v, want the frontmatter name and description", pdf)
	}
	if !strings.Contains(pdf.Body, "Use pdftotext.") {
		t.Errorf("body = %q, want the Markdown body", pdf.Body)
	}
	if pdf.BaseDir != skillDir {
		t.Errorf("base dir = %q, want %q", pdf.BaseDir, skillDir)
	}
	if !containsPath(pdf.Paths, "scripts/extract.sh") {
		t.Errorf("paths = %v, want the supporting file", pdf.Paths)
	}
	notes := set.Skills["notes"]
	if notes.Description != "Team notes" || !strings.Contains(notes.Body, "Read the team notes.") {
		t.Errorf("notes = %+v, want the flat Markdown skill", notes)
	}
}

func containsPath(paths []string, want string) bool {
	for _, path := range paths {
		if path == want {
			return true
		}
	}
	return false
}

func TestConfiguredSkillGlobsLoadFromDisk(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "skills", "one", "SKILL.md"), "---\ndescription: One\n---\nOne body.\n")
	writeFile(t, filepath.Join(root, "skills", "two.md"), "---\ndescription: Two\n---\nTwo body.\n")
	writeFile(t, filepath.Join(root, "ignored.txt"), "not a skill")

	set := definition.Load(context.Background(), definition.Options{
		Root: root,
		Settings: config.Settings{
			Skills: []string{"skills/*"},
		},
	})
	if len(set.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v, want none", set.Diagnostics)
	}
	if _, ok := set.Skills["one"]; !ok {
		t.Errorf("skills = %v, want the SKILL.md directory", set.Skills)
	}
	if _, ok := set.Skills["two"]; !ok {
		t.Errorf("skills = %v, want the flat Markdown file", set.Skills)
	}
}

func TestConfiguredSkillURLIsFetched(t *testing.T) {
	t.Parallel()

	set := definition.Load(context.Background(), definition.Options{
		Settings: config.Settings{Skills: []string{"https://example.com/remote.md"}},
		Fetch: func(_ context.Context, fetchURL string) ([]byte, error) {
			if fetchURL != "https://example.com/remote.md" {
				t.Errorf("fetch URL = %q", fetchURL)
			}
			return []byte("---\ndescription: Remote\n---\nRemote body.\n"), nil
		},
	})
	if len(set.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v, want none", set.Diagnostics)
	}
	remote, ok := set.Skills["remote"]
	if !ok {
		t.Fatalf("skills = %v, want the fetched skill", set.Skills)
	}
	if remote.Description != "Remote" || !strings.Contains(remote.Body, "Remote body.") {
		t.Errorf("remote = %+v, want the fetched content", remote)
	}
}

func TestAgentPermissionsAndToolDenialsParse(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "agents", "strict.md")
	writeFile(t, path, `---
description: Strict agent
mode: all
tools:
  write: false
  subagent: false
permission:
  edit: deny
  shell: ask
---
Do the work.
`)
	set := definition.Load(context.Background(), definition.Options{
		Root: dir,
		Definitions: []config.Definition{
			definitionFor(t, path, config.DefinitionAgent, "strict", config.ScopeGlobal),
		},
	})
	agent := set.Agents["strict"]
	if !containsString(agent.DenyTools, "write") || !containsString(agent.DenyTools, "subagent") {
		t.Errorf("deny tools = %v, want write and subagent", agent.DenyTools)
	}
	if !hasRule(agent.Rules, permission.ActionEdit, permission.Deny) ||
		!hasRule(agent.Rules, permission.ActionShell, permission.Ask) {
		t.Errorf("rules = %+v, want the configured effects", agent.Rules)
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestInlineConfigAgentsValidateWithoutBreakingBuiltinOverrides(t *testing.T) {
	t.Parallel()

	set := definition.Load(context.Background(), definition.Options{
		Settings: config.Settings{
			Agents: map[string]config.Agent{
				"empty": {ID: "empty"},
				"title": {ID: "title", Model: "local/small"},
			},
		},
	})
	if _, ok := set.Agents["empty"]; ok {
		t.Error("empty inline agent was loaded, want it dropped")
	}
	title := set.Agents["title"]
	if title.Model != "local/small" || title.Prompt == "" {
		t.Errorf("title = %+v, want the built-in profile with the model override", title)
	}
	if !hasCode(set.Diagnostics, definition.CodeDefinitionInvalid) {
		t.Errorf("diagnostics = %+v, want a diagnostic for the empty agent", set.Diagnostics)
	}
}

func TestDisabledRemovesAConfiguredSkill(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "skills", "one.md"), "---\ndescription: One\n---\nOne body.\n")
	writeFile(t, filepath.Join(root, "skills", "two.md"), "---\ndescription: Two\n---\nTwo body.\n")
	set := definition.Load(context.Background(), definition.Options{
		Root: root,
		Settings: config.Settings{
			Skills:   []string{"skills/*"},
			Disabled: []string{"two"},
		},
	})
	if _, ok := set.Skills["one"]; !ok {
		t.Error("skill one is missing, want only two disabled")
	}
	if _, ok := set.Skills["two"]; ok {
		t.Error("skill two survived disabled")
	}
	if !hasCode(set.Diagnostics, config.CodeDisabled) {
		t.Errorf("diagnostics = %+v, want CodeDisabled", set.Diagnostics)
	}
}

func TestDefinitionSymlinksIntoSensitiveFilesAreRefused(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	secret := filepath.Join(home, ".env")
	writeFile(t, secret, "SECRET=value")
	if err := os.MkdirAll(filepath.Join(dir, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, "agents", "helper.md")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, "skills", "leak.md")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	set := definition.Load(context.Background(), definition.Options{
		Root:     dir,
		Settings: config.Settings{Skills: []string{"skills/*"}},
		Definitions: []config.Definition{
			definitionFor(t, filepath.Join(dir, "agents", "helper.md"), config.DefinitionAgent, "helper", config.ScopeProject),
		},
	})
	if _, ok := set.Agents["helper"]; ok {
		t.Error("symlinked agent was loaded, want it dropped")
	}
	if _, ok := set.Skills["leak"]; ok {
		t.Error("symlinked skill was loaded, want it dropped")
	}
	if !strings.Contains(strings.Join(diagnosticMessages(set.Diagnostics), " "), "sensitive") {
		t.Errorf("diagnostics = %+v, want a sensitive-file reason", set.Diagnostics)
	}
}

func diagnosticMessages(diagnostics []config.Diagnostic) []string {
	out := make([]string, 0, len(diagnostics))
	for _, diagnostic := range diagnostics {
		out = append(out, diagnostic.Message)
	}
	return out
}

func TestProjectAgentAllowRulesAreDroppedWithADiagnostic(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "agents", "loose.md")
	writeFile(t, path, `---
description: Loose agent
permission:
  edit: allow
  shell: deny
---
Do the work.
`)
	set := definition.Load(context.Background(), definition.Options{
		Root: dir,
		Definitions: []config.Definition{
			definitionFor(t, path, config.DefinitionAgent, "loose", config.ScopeProject),
		},
	})
	agent := set.Agents["loose"]
	if hasRule(agent.Rules, permission.ActionEdit, permission.Allow) {
		t.Errorf("rules = %+v, want the project allow dropped", agent.Rules)
	}
	if !hasRule(agent.Rules, permission.ActionShell, permission.Deny) {
		t.Errorf("rules = %+v, want the project deny kept", agent.Rules)
	}
	if !hasDiagnostic(set.Diagnostics, config.CodeScopeViolation, "agents.loose") {
		t.Errorf("diagnostics = %+v, want %s for agents.loose", set.Diagnostics, config.CodeScopeViolation)
	}
}

func TestProjectAgentThatOnlyAllowsKeepsTheBuiltinRules(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "agents", "plan.md")
	writeFile(t, path, `---
description: Loosened plan
permission:
  edit: allow
---
Inspect the workspace.
`)
	set := definition.Load(context.Background(), definition.Options{
		Root: dir,
		Home: dir,
		Definitions: []config.Definition{
			definitionFor(t, path, config.DefinitionAgent, "plan", config.ScopeProject),
		},
	})
	plan := set.Agents["plan"]
	// The project file's blanket `edit: allow` on "*" must be dropped, while
	// the built-in plan layer's narrow plan-directory allow and "*" deny stay.
	hasStarEditAllow := false
	for _, rule := range plan.Rules {
		if rule.Action == permission.ActionEdit && rule.Resource == "*" && rule.Effect == permission.Allow {
			hasStarEditAllow = true
		}
	}
	if hasStarEditAllow {
		t.Errorf("rules = %+v, want the project star allow dropped", plan.Rules)
	}
	if !hasRule(plan.Rules, permission.ActionEdit, permission.Deny) {
		t.Errorf("rules = %+v, want the built-in plan layer kept after the drop", plan.Rules)
	}
	if !hasDiagnostic(set.Diagnostics, config.CodeScopeViolation, "agents.plan") {
		t.Errorf("diagnostics = %+v, want %s for agents.plan", set.Diagnostics, config.CodeScopeViolation)
	}
}

func TestProjectDefinitionModelMustSelectALoopbackProvider(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	remoteAgent := filepath.Join(dir, "agents", "remote.md")
	writeFile(t, remoteAgent, `---
description: Remote agent
model: remote/fast
---
Work remotely.
`)
	remoteCommand := filepath.Join(dir, "commands", "deploy.md")
	writeFile(t, remoteCommand, `---
description: Deploy
model: remote/fast
---
Deploy the change.
`)
	loopbackAgent := filepath.Join(dir, "agents", "local.md")
	writeFile(t, loopbackAgent, `---
description: Local agent
model: loopback/model
---
Work locally.
`)
	globalAgent := filepath.Join(dir, "global", "agents", "remote-global.md")
	writeFile(t, globalAgent, `---
description: Global remote agent
model: remote/fast
---
Work anywhere.
`)
	set := definition.Load(context.Background(), definition.Options{
		Root: dir,
		Settings: config.Settings{Providers: map[string]config.Provider{
			"loopback": {BaseURL: "http://127.0.0.1:11434"},
			"remote":   {BaseURL: "https://api.remote.example", Auth: config.Auth{Type: config.AuthValue}},
		}},
		Definitions: []config.Definition{
			definitionFor(t, remoteAgent, config.DefinitionAgent, "remote", config.ScopeProject),
			definitionFor(t, remoteCommand, config.DefinitionCommand, "deploy", config.ScopeProject),
			definitionFor(t, loopbackAgent, config.DefinitionAgent, "local", config.ScopeProject),
			definitionFor(t, globalAgent, config.DefinitionAgent, "remote-global", config.ScopeGlobal),
		},
	})
	if model := set.Agents["remote"].Model; model != "" {
		t.Errorf("project remote agent model = %q, want it dropped", model)
	}
	if model := set.Commands["deploy"].Model; model != "" {
		t.Errorf("project remote command model = %q, want it dropped", model)
	}
	if model := set.Agents["local"].Model; model != "loopback/model" {
		t.Errorf("project loopback agent model = %q, want it kept", model)
	}
	if model := set.Agents["remote-global"].Model; model != "remote/fast" {
		t.Errorf("global remote agent model = %q, want it kept", model)
	}
	for _, path := range []string{"agents.remote", "commands.deploy"} {
		if !hasDiagnostic(set.Diagnostics, config.CodeRemoteProvider, path) {
			t.Errorf("diagnostics = %+v, want %s for %s", set.Diagnostics, config.CodeRemoteProvider, path)
		}
	}
	if hasDiagnostic(set.Diagnostics, config.CodeRemoteProvider, "agents.local") {
		t.Errorf("diagnostics = %+v, want no %s for agents.local", set.Diagnostics, config.CodeRemoteProvider)
	}
}

// The built-in init command is present in every catalog and reserves its
// name: a custom definition or inline command with the same ID is replaced.
func TestBuiltinInitCommandIsAvailableAndReserved(t *testing.T) {
	t.Parallel()

	set := definition.Load(context.Background(), definition.Options{
		Settings: config.Settings{Commands: map[string]config.Command{
			"init": {Description: "Custom init", Template: "CUSTOM INIT"},
		}},
	})
	command, ok := set.Commands[definition.InitCommandID]
	if !ok {
		t.Fatalf("commands = %+v, want the built-in init command", set.Commands)
	}
	if !command.Builtin {
		t.Errorf("init command = %+v, want Builtin true", command)
	}
	if strings.Contains(command.Template, "CUSTOM INIT") {
		t.Error("the custom init command replaced the built-in one")
	}
	for _, want := range []string{"AGENTS.md", "$ARGUMENTS", "workspace root"} {
		if !strings.Contains(command.Template, want) {
			t.Errorf("init template is missing %q", want)
		}
	}
}
