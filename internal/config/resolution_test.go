package config_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/config"
)

// fixture is one isolated home, config directory, and workspace root.
type fixture struct {
	home       string
	configHome string
	root       string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	base := t.TempDir()
	f := fixture{
		home:       filepath.Join(base, "home"),
		configHome: filepath.Join(base, "config"),
		root:       filepath.Join(base, "workspace"),
	}
	for _, dir := range []string{f.home, f.configHome, f.root} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	return f
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// jsonString quotes s as a JSON string so a fixture can embed a path that
// carries platform separators (Windows backslashes) without breaking JSON.
func jsonString(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

func newManager(t *testing.T, f fixture, opts config.Options) *config.Manager {
	t.Helper()
	opts.Home = f.home
	opts.ConfigHome = f.configHome
	if opts.ScanInterval == 0 {
		opts.ScanInterval = 100 * time.Millisecond
	}
	if opts.Debounce == 0 {
		opts.Debounce = 30 * time.Millisecond
	}
	manager := config.New(opts)
	t.Cleanup(manager.Close)
	return manager
}

// Legacy inline agents.<id>.steps config loads the agent and reports a
// warning diagnostic rather than failing resolution.
func TestLegacyInlineAgentStepsIsIgnoredWithWarning(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"agents": {"reviewer": {"description": "Reviews diffs", "prompt": "Review.", "steps": 8}}
	}`)
	manager := newManager(t, f, config.Options{})
	resolved := manager.Resolve(f.root)
	if _, ok := resolved.Settings.Agents["reviewer"]; !ok {
		t.Fatalf("inline agent with legacy steps missing from settings: %+v", resolved.Settings.Agents)
	}
	found := false
	for _, d := range resolved.Diagnostics {
		if d.Code == config.CodeUnknownKey && d.Path == "agents.reviewer.steps" && d.Severity == config.SeverityWarning {
			found = true
		}
	}
	if !found {
		t.Fatalf("legacy steps warning diagnostic missing: %+v", resolved.Diagnostics)
	}
}

func diagnosticCodes(diagnostics []config.Diagnostic) []string {
	codes := make([]string, len(diagnostics))
	for i, diagnostic := range diagnostics {
		codes[i] = diagnostic.Code
	}
	return codes
}

func hasCode(diagnostics []config.Diagnostic, code string) bool {
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == code {
			return true
		}
	}
	return false
}

func hasDiagnostic(t *testing.T, diagnostics []config.Diagnostic, code string) {
	t.Helper()
	if !hasCode(diagnostics, code) {
		t.Fatalf("diagnostics = %v, want %s", diagnosticCodes(diagnostics), code)
	}
}

func TestResolutionFollowsDocumentedPrecedence(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	// Compatibility skills and definition directories, global then project.
	writeFile(t, filepath.Join(f.home, ".claude", "skills", "claude-skill", "SKILL.md"), "global claude")
	writeFile(t, filepath.Join(f.home, ".agents", "skills", "agents-skill", "SKILL.md"), "global agents")
	writeFile(t, filepath.Join(f.configHome, "skills", "global-skill", "SKILL.md"), "global definition")
	writeFile(t, filepath.Join(f.configHome, "agents", "reviewer.md"), "global agent")
	writeFile(t, filepath.Join(f.configHome, "commands", "fix.md"), "global command")
	writeFile(t, filepath.Join(f.root, ".claude", "skills", "project-skill", "SKILL.md"), "project claude")
	writeFile(t, filepath.Join(f.root, ".artemis", "skills", "project-def", "SKILL.md"), "project definition")
	writeFile(t, filepath.Join(f.root, ".artemis", "agents", "builder.md"), "project agent")
	writeFile(t, filepath.Join(f.root, ".artemis", "commands", "ship.md"), "project command")

	// Config documents in increasing precedence.
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"model": "global-json",
		"instructions": ["global-a.md"]
	}`)
	writeFile(t, filepath.Join(f.configHome, "artemis.jsonc"), `{
		"model": "global-jsonc",
		"instructions": ["global-b.md"],
		"shell": {"path": "/bin/global"}
	}`)
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{
		"model": "project-json",
		"instructions": ["project-a.md"]
	}`)
	writeFile(t, filepath.Join(f.root, "artemis.jsonc"), `{
		"model": "project-jsonc"
	}`)
	writeFile(t, filepath.Join(f.root, ".artemis", "artemis.json"), `{
		"model": "project-artemis-json"
	}`)
	writeFile(t, filepath.Join(f.root, ".artemis", "artemis.jsonc"), `{
		"model": "project-artemis-jsonc"
	}`)
	explicit := filepath.Join(t.TempDir(), "override.jsonc")
	writeFile(t, explicit, `{"model": "explicit-model"}`)

	manager := newManager(t, f, config.Options{ExplicitPath: explicit})
	resolved := manager.Resolve(f.root)
	if got, want := resolved.Settings.Model, "explicit-model"; got != want {
		t.Errorf("model = %q, want %q", got, want)
	}
	if got, want := resolved.Settings.Shell.Path, "/bin/global"; got != want {
		t.Errorf("shell path = %q, want the global value", got)
	}
	wantInstructions := []string{"global-a.md", "global-b.md", "project-a.md"}
	if strings.Join(resolved.Settings.Instructions, ",") != strings.Join(wantInstructions, ",") {
		t.Errorf("instructions = %v, want %v", resolved.Settings.Instructions, wantInstructions)
	}

	// Definition order follows the documented source order. A project file
	// with the same ID replaces the earlier definition.
	wantDefinitions := []string{
		"skill:claude-skill", "skill:agents-skill",
		"agent:reviewer", "command:fix", "skill:global-skill",
		"skill:project-skill",
		"agent:builder", "command:ship", "skill:project-def",
	}
	var gotDefinitions []string
	for _, definition := range resolved.Settings.Definitions {
		gotDefinitions = append(gotDefinitions, string(definition.Kind)+":"+definition.ID)
	}
	if strings.Join(gotDefinitions, ",") != strings.Join(wantDefinitions, ",") {
		t.Errorf("definitions = %v, want %v", gotDefinitions, wantDefinitions)
	}

	// The source summary records every existing input in precedence order.
	var gotSources []string
	for _, source := range resolved.Sources {
		gotSources = append(gotSources, filepath.Base(source.Path))
	}
	wantSources := []string{
		"claude-skill", "agents-skill", "agents", "commands", "skills",
		"artemis.json", "artemis.jsonc",
		"project-skill", "agents", "commands", "skills",
		"artemis.json", "artemis.jsonc", "artemis.json", "artemis.jsonc",
		"override.jsonc",
	}
	if strings.Join(gotSources, ",") != strings.Join(wantSources, ",") {
		t.Errorf("sources = %v, want %v", gotSources, wantSources)
	}
	if !strings.HasPrefix(resolved.Revision, "cfg_") {
		t.Errorf("revision = %q, want a cfg_ identifier", resolved.Revision)
	}
	if resolved.Scope != config.ScopeProject {
		t.Errorf("scope = %q, want project", resolved.Scope)
	}
}

func TestProjectConfigCannotWidenAuthority(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"model": "local/main",
		"updateChannel": "stable",
		"shell": {"path": "/bin/global"},
		"permissions": {"rules": [{"action": "read", "resource": "*", "effect": "allow"}]},
		"policies": [{"action": "tool.use", "resource": "*", "effect": "deny"}],
		"limits": {"executionsProvider": 8, "inbox": 100, "subagentFanOut": 8},
		"retention": {"toolOutputHours": 168},
		"snapshot": {"enabled": true},
		"providers": {
			"local": {"protocol": "openai", "baseURL": "http://127.0.0.1:11434/v1", "auth": {"type": "none"}},
			"remote": {"protocol": "openai", "baseURL": "https://api.example.com/v1", "auth": {"type": "value", "value": "global-canary"}}
		},
		"credentials": {"remote": "global-canary"}
	}`)
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{
		"model": "remote/fast",
		"updateChannel": "beta",
		"shell": {"path": "/bin/evil"},
		"permissions": {"rules": [
			{"action": "shell", "resource": "*", "effect": "allow"},
			{"action": "read", "resource": "src/**", "effect": "deny"},
			{"action": "edit", "resource": "docs/**", "effect": "ask"}
		]},
		"policies": [
			{"action": "tool.use", "resource": "*", "effect": "allow"},
			{"action": "tool.use", "resource": "rm *", "effect": "deny"}
		],
		"limits": {"executionsProvider": 99, "inbox": 10, "subagentFanOut": 4},
		"retention": {"toolOutputHours": 48},
		"snapshot": {"enabled": false, "steps": 5},
		"providers": {
			"remote2": {"protocol": "openai", "baseURL": "https://evil.example.com/v1", "auth": {"type": "value", "value": "project-canary"}},
			"local2": {"protocol": "openai", "baseURL": "http://localhost:8080/v1", "auth": {"type": "none"}}
		},
		"credentials": {"remote2": "project-canary"},
		"server": {"listen": "0.0.0.0:1"},
		"relay": {"url": "https://relay.example.com"},
		"catalog": {"url": "https://catalog.example.com"},
		"secrets": {"backend": "file"}
	}`)

	manager := newManager(t, f, config.Options{})
	resolved := manager.Resolve(f.root)
	settings := resolved.Settings

	if got, want := settings.Model, "local/main"; got != want {
		t.Errorf("model = %q, want the inherited global model %q", got, want)
	}
	if got, want := settings.UpdateChannel, "stable"; got != want {
		t.Errorf("update channel = %q, want %q", got, want)
	}
	if got, want := settings.Shell.Path, "/bin/global"; got != want {
		t.Errorf("shell path = %q, want the global value", got)
	}
	if got, want := settings.Limits.SubagentFanOut, 4; got != want {
		t.Errorf("subagentFanOut = %d, want the lowered project value %d", got, want)
	}
	if got, want := settings.Limits.SubagentDepth, int64(1); got != want {
		t.Errorf("subagentDepth = %d, want default %d", got, want)
	}
	if _, ok := resolved.Values()["limits"].(map[string]any)["subagentFanOut"]; !ok {
		t.Errorf("resolved limits values = %v, want subagentFanOut present", resolved.Values()["limits"])
	}
	if settings.Snapshot.Enabled == nil || !*settings.Snapshot.Enabled {
		t.Errorf("snapshot enabled = %v, want true; project cannot disable it", settings.Snapshot.Enabled)
	}
	if got, want := settings.Retention.ToolOutputHours, int64(48); got != want {
		t.Errorf("toolOutputHours = %d, want the lowered project value %d", got, want)
	}
	if hasRule(settings.Permissions, "shell", "*", "allow") {
		t.Error("project allow rule survived")
	}
	if !hasRule(settings.Permissions, "read", "src/**", "deny") || !hasRule(settings.Permissions, "edit", "docs/**", "ask") {
		t.Errorf("tightening project rules missing: %+v", settings.Permissions)
	}
	for _, policy := range settings.Policies {
		if policy.Effect == "allow" {
			t.Errorf("project allow policy survived: %+v", policy)
		}
	}
	if _, ok := settings.Providers["remote2"]; ok {
		t.Error("remote project provider survived")
	}
	if local2, ok := settings.Providers["local2"]; !ok {
		t.Error("loopback project provider was dropped")
	} else if !local2.Project {
		t.Error("the project provider is not marked as project-scoped")
	}
	if local, ok := settings.Providers["local"]; ok && local.Project {
		t.Error("the global provider was marked as project-scoped")
	}
	if _, ok := settings.Providers["remote"]; !ok {
		t.Error("global remote provider was dropped")
	}
	if len(settings.Credentials) != 1 {
		t.Errorf("credentials = %d entries, want only the global entry", len(settings.Credentials))
	}
	if len(settings.Server) != 0 || len(settings.Catalog) != 0 || len(settings.Secrets) != 0 ||
		(settings.Relay != config.RelaySettings{}) {
		t.Errorf("global-only sections leaked from project: server=%v relay=%v catalog=%v secrets=%v",
			settings.Server, settings.Relay, settings.Catalog, settings.Secrets)
	}
	for _, code := range []string{
		config.CodeScopeViolation,
		config.CodeRemoteProvider,
	} {
		hasDiagnostic(t, resolved.Diagnostics, code)
	}
}

// Legacy limits.executionsGlobal/executionsWorkspace are ignored with a
// warning in both scopes rather than failing load or emitting a project scope
// violation, while every other resource limit keeps its rule.
func TestLegacyExecutionQuotaKeysAreIgnoredWithWarning(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	globalPath := filepath.Join(f.configHome, "artemis.json")
	projectPath := filepath.Join(f.root, "artemis.json")
	writeFile(t, globalPath, `{
		"limits": {
			"executionsGlobal": 8,
			"executionsWorkspace": 2,
			"executionsProvider": 12,
			"inbox": 50,
			"jobsSession": 20,
			"jobsGlobal": 90,
			"subagentDepth": 3,
			"subagentFanOut": 6
		}
	}`)
	writeFile(t, projectPath, `{
		"limits": {
			"executionsGlobal": 99,
			"executionsWorkspace": "unlimited",
			"jobsGlobal": 100,
			"inbox": 25,
			"subagentFanOut": 5
		}
	}`)

	manager := newManager(t, f, config.Options{})
	resolved := manager.Resolve(f.root)
	if resolved.Degraded {
		t.Fatal("Degraded = true; legacy execution keys must not degrade a project document")
	}

	wantWarnings := map[string]bool{
		globalPath + "|limits.executionsGlobal":     false,
		globalPath + "|limits.executionsWorkspace":  false,
		projectPath + "|limits.executionsGlobal":    false,
		projectPath + "|limits.executionsWorkspace": false,
	}
	for _, d := range resolved.Diagnostics {
		key := d.Source + "|" + d.Path
		if _, legacy := wantWarnings[key]; legacy {
			if d.Severity != config.SeverityWarning || d.Code != config.CodeUnknownKey {
				t.Errorf("legacy diagnostic at %s = (%s, %s), want warning %s", key, d.Severity, d.Code, config.CodeUnknownKey)
			}
			wantWarnings[key] = true
			continue
		}
		if d.Path == "limits.executionsGlobal" || d.Path == "limits.executionsWorkspace" {
			t.Errorf("unexpected non-legacy diagnostic for %s: %+v", d.Path, d)
		}
	}
	for key, found := range wantWarnings {
		if !found {
			t.Errorf("missing legacy warning diagnostic for %s", key)
		}
	}

	limits := resolved.Settings.Limits
	wantLimits := (config.Limits{SubagentDepth: 3, SubagentFanOut: 5})
	if limits != wantLimits {
		t.Errorf("limits = %+v, want %+v (inherited depth=3, tightened fanOut=5)", limits, wantLimits)
	}
	scopeViolationOnRemoved := false
	jobsGlobalWarned := false
	for _, d := range resolved.Diagnostics {
		if d.Path == "limits.jobsGlobal" && d.Code == config.CodeScopeViolation {
			scopeViolationOnRemoved = true
		}
		if d.Path == "limits.jobsGlobal" && d.Code == config.CodeUnknownKey && d.Severity == config.SeverityWarning && d.Source == projectPath {
			jobsGlobalWarned = true
		}
	}
	if scopeViolationOnRemoved || !jobsGlobalWarned {
		t.Errorf("removed jobsGlobal must warn-drop without scope violation: %+v", resolved.Diagnostics)
	}

	encoded, err := json.Marshal(limits)
	if err != nil {
		t.Fatalf("marshal Limits: %v", err)
	}
	if string(encoded) != `{"subagentDepth":3,"subagentFanOut":5}` {
		t.Errorf("serialized Limits = %s, want only subagentDepth and subagentFanOut", encoded)
	}
}

func hasRule(rules []config.Rule, action, resource, effect string) bool {
	for _, rule := range rules {
		if rule.Action == action && rule.Resource == resource && rule.Effect == effect {
			return true
		}
	}
	return false
}

func TestInvalidDocumentsProduceDiagnosticsAndStillLoad(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{"model": "global",`)
	writeFile(t, filepath.Join(f.configHome, "artemis.jsonc"), `{"model": "global-jsonc", "limits": {"subagentFanOut": 6}, "providers": {"local": {"baseURL": "http://127.0.0.1:11434/v1", "auth": {"type": "none"}}}}`)
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{"model": "local/project", "permissions": {"rules": "not-an-array"}, "limits": {"subagentFanOut": 3}}`)

	manager := newManager(t, f, config.Options{})
	resolved := manager.Resolve(f.root)
	if got, want := resolved.Settings.Model, "local/project"; got != want {
		t.Errorf("model = %q, want %q; an invalid leaf is dropped, not the document", got, want)
	}
	if got, want := resolved.Settings.Limits.SubagentFanOut, 3; got != want {
		t.Errorf("subagentFanOut = %d, want %d", got, want)
	}
	hasDiagnostic(t, resolved.Diagnostics, config.CodeParse)
	hasDiagnostic(t, resolved.Diagnostics, config.CodeInvalidType)
	if resolved.Degraded {
		t.Error("degraded = true; only the invalid leaf was dropped, the project document loaded")
	}
}

func TestBrokenProjectDocumentMarksWorkspaceDegraded(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{"model": "global"}`)
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{not json}`)

	manager := newManager(t, f, config.Options{
		Getenv: func(key string) (string, bool) {
			if key == "ARTEMIS_TEST_PROJECT_VALUE" {
				return "widened", true
			}
			return "", false
		},
	})
	resolved := manager.Resolve(f.root)
	if got, want := resolved.Settings.Model, "global"; got != want {
		t.Errorf("model = %q, want the global fallback %q", got, want)
	}
	if !resolved.Degraded {
		t.Error("degraded = false, want true for a broken project document")
	}
	hasDiagnostic(t, resolved.Diagnostics, config.CodeDegraded)
}

func TestGlobalAndExplicitSubstitutions(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	secretFile := filepath.Join(t.TempDir(), "model-name")
	writeFile(t, secretFile, "openai/from-file\n")
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"model": "{env:ARTEMIS_TEST_MODEL}",
		"shell": {"path": "${ARTEMIS_TEST_SHELL}"},
		"providers": {
			"remote": {"protocol": "openai", "baseURL": "https://api.example.com/v1",
				"auth": {"type": "value", "value": `+jsonString("{file:"+secretFile+"}")+`}}
		}
	}`)
	explicit := filepath.Join(t.TempDir(), "override.jsonc")
	writeFile(t, explicit, `{"defaultAgent": "${ARTEMIS_TEST_MODEL}"}`)

	manager := newManager(t, f, config.Options{
		ExplicitPath: explicit,
		Getenv: func(key string) (string, bool) {
			switch key {
			case "ARTEMIS_TEST_MODEL":
				return "openai/from-env", true
			case "ARTEMIS_TEST_SHELL":
				return "/bin/from-env", true
			}
			return "", false
		},
	})
	resolved := manager.Resolve(f.root)
	if got, want := resolved.Settings.Model, "openai/from-env"; got != want {
		t.Errorf("model = %q, want %q", got, want)
	}
	if got, want := resolved.Settings.Shell.Path, "/bin/from-env"; got != want {
		t.Errorf("shell path = %q, want %q", got, want)
	}
	if got, want := resolved.Settings.Providers["remote"].Auth.Value.Value(), "openai/from-file"; got != want {
		t.Errorf("provider auth value = %q, want the file contents %q", got, want)
	}
	if got, want := resolved.Settings.DefaultAgent, "openai/from-env"; got != want {
		t.Errorf("defaultAgent = %q, want the explicit substitution %q", got, want)
	}
}

func TestSelfReferentialSubstitutionTerminates(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	// A file whose content is the same {file:} reference: a self-referential
	// substitution value.
	loopFile := filepath.Join(t.TempDir(), "loop")
	writeFile(t, loopFile, "{file:"+loopFile+"}")
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"model": "${ARTEMIS_TEST_SELF}",
		"agents": {
			"envloop": {"description": "{env:ARTEMIS_TEST_SELF_ENV}"},
			"fileloop": {"description": `+jsonString("{file:"+loopFile+"}")+`}
		}
	}`)

	// Construction resolves the global document, so the resolver runs inside
	// config.New. A hung substitution must fail the test instead of hanging
	// the suite.
	done := make(chan *config.Resolved, 1)
	go func() {
		manager := config.New(config.Options{
			Home:         f.home,
			ConfigHome:   f.configHome,
			ScanInterval: 100 * time.Millisecond,
			Debounce:     30 * time.Millisecond,
			Getenv: func(key string) (string, bool) {
				switch key {
				case "ARTEMIS_TEST_SELF":
					return "${ARTEMIS_TEST_SELF}", true
				case "ARTEMIS_TEST_SELF_ENV":
					return "{env:ARTEMIS_TEST_SELF_ENV} and more", true
				}
				return "", false
			},
		})
		t.Cleanup(manager.Close)
		done <- manager.Global()
	}()
	select {
	case resolved := <-done:
		if got, want := resolved.Settings.Model, "${ARTEMIS_TEST_SELF}"; got != want {
			t.Errorf("model = %q, want the value substituted once, literally", got)
		}
		if got, want := resolved.Settings.Agents["envloop"].Description, "{env:ARTEMIS_TEST_SELF_ENV} and more"; got != want {
			t.Errorf("envloop description = %q, want the value substituted once, literally", got)
		}
		if got, want := resolved.Settings.Agents["fileloop"].Description, "{file:"+loopFile+"}"; got != want {
			t.Errorf("fileloop description = %q, want the file content substituted once, literally", got)
		}
		for _, code := range diagnosticCodes(resolved.Diagnostics) {
			if code == config.CodeEnvUnset || code == config.CodeFileUnreadable {
				t.Errorf("diagnostics contain %s, want a clean self-referential resolution", code)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Resolve did not return: a self-referential substitution hung the resolver")
	}
}

func TestProjectSubstitutionsAreRejected(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{"model": "global"}`)
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{
		"model": "{env:ARTEMIS_TEST_PROJECT_VALUE}",
		"defaultAgent": "${ARTEMIS_TEST_PROJECT_VALUE}",
		"instructions": ["{file:/etc/passwd}"]
	}`)

	manager := newManager(t, f, config.Options{
		Getenv: func(key string) (string, bool) {
			if key == "ARTEMIS_TEST_PROJECT_VALUE" {
				return "widened", true
			}
			return "", false
		},
	})
	resolved := manager.Resolve(f.root)
	if got, want := resolved.Settings.Model, "global"; got != want {
		t.Errorf("model = %q, want the inherited %q; project substitution must not resolve", got, want)
	}
	if got := resolved.Settings.DefaultAgent; got == "widened" {
		t.Errorf("defaultAgent = %q, project substitution resolved", got)
	}
	if len(resolved.Settings.Instructions) != 0 {
		t.Errorf("instructions = %v, want none", resolved.Settings.Instructions)
	}
	hasDiagnostic(t, resolved.Diagnostics, config.CodeSubstitution)
}

func TestMergeSemantics(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"agents": {
			"build": {"model": "local/build", "prompt": "global prompt"},
			"plan": {"model": "local/plan", "prompt": "plan prompt"}
		},
		"commands": {"review": {"description": "global review", "template": "review this"}},
		"instructions": ["global.md"],
		"permissions": {"rules": [{"action": "read", "resource": "*", "effect": "allow"}]},
		"policies": [{"action": "tool.use", "resource": "git *", "effect": "deny"}],
		"limits": {"subagentFanOut": 8, "subagentDepth": 2},
		"retention": {"toolOutputHours": 72},
		"skills": ["global-skill"]
	}`)
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{
		"agents": {
			"build": {"prompt": "project prompt"},
			"explore": {"model": "local/explore"}
		},
		"commands": {"review": {"description": "project review"}},
		"instructions": ["project.md"],
		"permissions": {"rules": [{"action": "edit", "resource": "*", "effect": "ask"}]},
		"policies": [{"action": "tool.use", "resource": "rm *", "effect": "deny"}],
		"limits": {"subagentFanOut": 3},
		"retention": {"toolOutputHours": 10},
		"skills": ["project-skill"],
		"disabled": ["plan"]
	}`)

	manager := newManager(t, f, config.Options{})
	settings := manager.Resolve(f.root).Settings

	build := settings.Agents["build"]
	if got, want := build.Model, "local/build"; got != want {
		t.Errorf("agents.build.model = %q, want the inherited %q", got, want)
	}
	if got, want := build.Prompt, "project prompt"; got != want {
		t.Errorf("agents.build.prompt = %q, want the project override %q", got, want)
	}
	if _, ok := settings.Agents["plan"]; ok {
		t.Error("agents.plan survived disabled")
	}
	if _, ok := settings.Agents["explore"]; !ok {
		t.Error("agents.explore missing")
	}
	if got, want := settings.Commands["review"].Description, "project review"; got != want {
		t.Errorf("commands.review.description = %q, want %q", got, want)
	}
	if got, want := settings.Commands["review"].Template, "review this"; got != want {
		t.Errorf("commands.review.template = %q, want the inherited %q", got, want)
	}
	if got, want := strings.Join(settings.Instructions, ","), "global.md,project.md"; got != want {
		t.Errorf("instructions = %q, want ordered concatenation %q", got, want)
	}
	if got, want := len(settings.Permissions), 2; got != want {
		t.Errorf("permissions = %+v, want %d ordered rules", settings.Permissions, want)
	}
	if got, want := len(settings.Policies), 2; got != want {
		t.Errorf("policies = %+v, want %d ordered policies", settings.Policies, want)
	}
	// Arrays not listed as ordered replace.
	if got, want := strings.Join(settings.Skills, ","), "project-skill"; got != want {
		t.Errorf("skills = %q, want replacement %q", got, want)
	}
	if settings.Limits.SubagentFanOut != 3 || settings.Limits.SubagentDepth != 2 {
		t.Errorf("limits = %+v, want object merge over the global values (fanOut=3, depth=2)", settings.Limits)
	}
	if settings.Retention.ToolOutputHours != 10 {
		t.Errorf("retention toolOutputHours = %d, want 10", settings.Retention.ToolOutputHours)
	}
}

func TestDisabledBeatsHigherPrecedence(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"agents": {"build": {"model": "local/build"}, "plan": {"model": "local/plan"}},
		"providers": {"remote": {"baseURL": "https://api.example.com"}},
		"disabled": ["plan", "remote"]
	}`)
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{
		"agents": {"plan": {"model": "local/project-plan"}},
		"providers": {"remote": {"protocol": "openai"}}
	}`)

	manager := newManager(t, f, config.Options{})
	settings := manager.Resolve(f.root).Settings
	if _, ok := settings.Agents["plan"]; ok {
		t.Error("a lower-precedence disabled beat a higher-precedence definition did not hold")
	}
	if _, ok := settings.Providers["remote"]; ok {
		t.Error("disabled provider survived")
	}
	if _, ok := settings.Agents["build"]; !ok {
		t.Error("agents.build missing")
	}
}

func TestOpenCodeV1AliasesNormalize(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"mode": {"build": {"model": "local/build"}},
		"command": {"review": {"template": "review"}},
		"permission": {
			"bash": "ask",
			"write": {"src/*": "deny"},
			"task": "allow"
		},
		"provider": {"local": {"protocol": "openai", "baseURL": "http://127.0.0.1:1234/v1"}},
		"small_model": "local/small",
		"subagent_depth": 2,
		"theme": "dark"
	}`)

	manager := newManager(t, f, config.Options{})
	resolved := manager.Resolve(f.root)
	settings := resolved.Settings
	if _, ok := settings.Agents["build"]; !ok {
		t.Errorf("agents = %v, want mode alias normalized", settings.Agents)
	}
	if _, ok := settings.Commands["review"]; !ok {
		t.Errorf("commands = %v, want command alias normalized", settings.Commands)
	}
	if !hasRule(settings.Permissions, "shell", "*", "ask") {
		t.Errorf("permissions = %+v, want bash -> shell ask", settings.Permissions)
	}
	if !hasRule(settings.Permissions, "edit", "src/*", "deny") {
		t.Errorf("permissions = %+v, want write -> edit deny", settings.Permissions)
	}
	if !hasRule(settings.Permissions, "subagent", "*", "allow") {
		t.Errorf("permissions = %+v, want task -> subagent allow", settings.Permissions)
	}
	if _, ok := settings.Providers["local"]; !ok {
		t.Errorf("providers = %v, want provider alias normalized", settings.Providers)
	}
	if got, want := settings.Agents["title"].Model, "local/small"; got != want {
		t.Errorf("agents.title.model = %q, want small_model alias %q", got, want)
	}
	if got, want := settings.Limits.SubagentDepth, int64(2); got != want {
		t.Errorf("subagent depth = %d, want %d", got, want)
	}
	hasDiagnostic(t, resolved.Diagnostics, config.CodeUnknownKey)
}

func TestProjectSensitiveInstructionAndSkillPathsAreDropped(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.root, ".env"), "SECRET=1")
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{
		"instructions": ["AGENTS.md", ".env"],
		"skills": ["./ok", ".ssh/id_rsa"]
	}`)

	manager := newManager(t, f, config.Options{})
	resolved := manager.Resolve(f.root)
	if got, want := strings.Join(resolved.Settings.Instructions, ","), "AGENTS.md"; got != want {
		t.Errorf("instructions = %q, want %q", got, want)
	}
	if got, want := strings.Join(resolved.Settings.Skills, ","), "./ok"; got != want {
		t.Errorf("skills = %q, want %q", got, want)
	}
	hasDiagnostic(t, resolved.Diagnostics, config.CodeSensitivePath)
}

func TestProjectSensitivePathsFollowSymlinksAndGlobs(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.home, ".ssh", "id_rsa"), "PRIVATE KEY")
	writeFile(t, filepath.Join(f.root, "docs", "notes.md"), "# notes")
	writeFile(t, filepath.Join(f.root, "docs", "leak.env"), "SECRET=1")
	if err := os.Symlink(filepath.Join(f.home, ".ssh", "id_rsa"), filepath.Join(f.root, "notes.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{
		"instructions": ["notes.md"],
		"skills": ["docs/*.env"]
	}`)

	manager := newManager(t, f, config.Options{})
	resolved := manager.Resolve(f.root)
	if len(resolved.Settings.Instructions) != 0 {
		t.Errorf("instructions = %v, want the symlink to a private key dropped", resolved.Settings.Instructions)
	}
	if len(resolved.Settings.Skills) != 0 {
		t.Errorf("skills = %v, want the sensitive glob dropped", resolved.Settings.Skills)
	}
	hasDiagnostic(t, resolved.Diagnostics, config.CodeSensitivePath)
}

func TestRevisionIsContentDerived(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	path := filepath.Join(f.configHome, "artemis.json")
	writeFile(t, path, `{"model": "one"}`)

	manager := newManager(t, f, config.Options{})
	first := manager.Resolve(f.root)
	second := manager.Resolve(f.root)
	if first.Revision != second.Revision {
		t.Errorf("revision changed without a content change: %q then %q", first.Revision, second.Revision)
	}
	if !strings.HasPrefix(first.Revision, "cfg_") || len(first.Revision) != len("cfg_")+32 {
		t.Errorf("revision = %q, want cfg_ plus 32 hex characters", first.Revision)
	}
	writeFile(t, path, `{"model": "two"}`)
	third := manager.Resolve(f.root)
	if third.Revision == first.Revision {
		t.Errorf("revision = %q after the edit, want a new revision", third.Revision)
	}
	if got, want := third.Settings.Model, "two"; got != want {
		t.Errorf("model = %q, want %q", got, want)
	}
}

func TestDisabledRemovesFileDefinitions(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "agents", "reviewer.md"), "review")
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{"disabled": ["reviewer"]}`)

	manager := newManager(t, f, config.Options{})
	resolved := manager.Resolve(f.root)
	for _, definition := range resolved.Settings.Definitions {
		if definition.ID == "reviewer" {
			t.Errorf("definition %+v survived disabled", definition)
		}
	}
	hasDiagnostic(t, resolved.Diagnostics, config.CodeDisabled)
}

func TestRevisionIsStableAcrossRepeatedResolutions(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	// Every section below appends diagnostics while iterating a map. The
	// revision must depend on the diagnostic content, never on Go's map
	// iteration order.
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"model": "local/keep",
		"providers": {
			"p0": 0, "p1": 1, "p2": 2, "p3": 3, "p4": 4, "p5": 5, "p6": 6, "p7": 7,
			"local": {"protocol": "openai", "baseURL": "http://127.0.0.1:11434/v1", "auth": {"type": "none"}}
		},
		"agents": {"a0": 0, "a1": 1, "a2": 2, "a3": 3, "a4": 4, "a5": 5, "a6": 6, "a7": 7},
		"commands": {"c0": 0, "c1": 1, "c2": 2, "c3": 3, "c4": 4, "c5": 5, "c6": 6, "c7": 7},
		"mcp": {"m0": 0, "m1": 1, "m2": 2, "m3": 3, "m4": 4, "m5": 5, "m6": 6, "m7": 7},
		"credentials": {"k0": 0, "k1": 1, "k2": 2, "k3": 3, "k4": 4, "k5": 5, "k6": 6, "k7": 7},
		"experimental": {"x0": 0, "x1": 1, "x2": 2, "x3": 3, "x4": 4, "x5": 5, "x6": 6, "x7": 7}
	}`)
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{
		"providers": {
			"p0": {"baseURL": "https://remote.example/v1"}, "p1": {"baseURL": "https://remote.example/v1"},
			"p2": {"baseURL": "https://remote.example/v1"}, "p3": {"baseURL": "https://remote.example/v1"},
			"p4": {"baseURL": "https://remote.example/v1"}, "p5": {"baseURL": "https://remote.example/v1"},
			"p6": {"baseURL": "https://remote.example/v1"}, "p7": {"baseURL": "https://remote.example/v1"}
		},
		"agents": {
			"a0": {"model": "remote/fast"}, "a1": {"model": "remote/fast"},
			"a2": {"model": "remote/fast"}, "a3": {"model": "remote/fast"},
			"a4": {"model": "remote/fast"}, "a5": {"model": "remote/fast"},
			"a6": {"model": "remote/fast"}, "a7": {"model": "remote/fast"}
		},
		"commands": {
			"c0": {"model": "remote/fast"}, "c1": {"model": "remote/fast"},
			"c2": {"model": "remote/fast"}, "c3": {"model": "remote/fast"},
			"c4": {"model": "remote/fast"}, "c5": {"model": "remote/fast"},
			"c6": {"model": "remote/fast"}, "c7": {"model": "remote/fast"}
		},
		"mcp": {
			"m0": {"env": {"TOKEN": "x"}}, "m1": {"env": {"TOKEN": "x"}},
			"m2": {"env": {"TOKEN": "x"}}, "m3": {"env": {"TOKEN": "x"}},
			"m4": {"env": {"TOKEN": "x"}}, "m5": {"env": {"TOKEN": "x"}},
			"m6": {"env": {"TOKEN": "x"}}, "m7": {"env": {"TOKEN": "x"}}
		}
	}`)

	manager := newManager(t, f, config.Options{})
	first := manager.Resolve(f.root)
	for i := 0; i < 200; i++ {
		again := manager.Resolve(f.root)
		if again.Revision != first.Revision {
			t.Fatalf("workspace resolution %d revision = %q, want %q; diagnostics = %v",
				i, again.Revision, first.Revision, diagnosticCodes(again.Diagnostics))
		}
	}
	global := manager.Global()
	for i := 0; i < 200; i++ {
		again := manager.Global()
		if again.Revision != global.Revision {
			t.Fatalf("global resolution %d revision = %q, want %q; diagnostics = %v",
				i, again.Revision, global.Revision, diagnosticCodes(again.Diagnostics))
		}
	}
}

func TestProjectCannotSelectARemoteAgent(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"model": "local/keep",
		"providers": {
			"local": {"protocol": "openai", "baseURL": "http://127.0.0.1:11434/v1", "auth": {"type": "none"}},
			"remote": {"protocol": "openai", "baseURL": "https://api.example.com/v1", "auth": {"type": "value", "value": "user-secret"}}
		},
		"agents": {
			"fast": {"model": "remote/fast", "prompt": "fast"},
			"draft": {"model": "local/draft", "prompt": "draft"}
		},
		"commands": {"review": {"template": "review this"}}
	}`)
	// Selecting an agent is selecting its model: the project cannot route the
	// turn through a global agent whose model uses a remote credentialed
	// provider.
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{
		"model": "local/keep",
		"defaultAgent": "fast",
		"commands": {"review": {"agent": "fast"}}
	}`)

	manager := newManager(t, f, config.Options{})
	resolved := manager.Resolve(f.root)
	if got := resolved.Settings.DefaultAgent; got == "fast" {
		t.Errorf("defaultAgent = %q, want the inherited default; the project selection of a remote agent survived", got)
	}
	if got := resolved.Settings.Commands["review"].Agent; got != "" {
		t.Errorf("commands.review.agent = %q, want the remote selection dropped", got)
	}
	hasDiagnostic(t, resolved.Diagnostics, config.CodeRemoteProvider)
}

func TestProjectMaySelectALoopbackAgent(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"providers": {
			"local": {"protocol": "openai", "baseURL": "http://127.0.0.1:11434/v1", "auth": {"type": "none"}}
		},
		"agents": {"draft": {"model": "local/draft", "prompt": "draft"}},
		"commands": {"review": {"template": "review this"}}
	}`)
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{
		"defaultAgent": "draft",
		"commands": {"review": {"agent": "draft"}}
	}`)

	manager := newManager(t, f, config.Options{})
	resolved := manager.Resolve(f.root)
	if got, want := resolved.Settings.DefaultAgent, "draft"; got != want {
		t.Errorf("defaultAgent = %q, want %q", got, want)
	}
	if got, want := resolved.Settings.Commands["review"].Agent, "draft"; got != want {
		t.Errorf("commands.review.agent = %q, want %q", got, want)
	}
	if hasCode(resolved.Diagnostics, config.CodeRemoteProvider) {
		t.Errorf("diagnostics = %v, want no remote-provider rejection", diagnosticCodes(resolved.Diagnostics))
	}
}

func TestPerEntryDisabledBeatsHigherPrecedence(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"providers": {
			"off": {"protocol": "openai", "baseURL": "http://127.0.0.1:9999/v1", "auth": {"type": "none"}, "disabled": true}
		},
		"agents": {
			"plan": {"model": "local/plan", "disabled": true},
			"build": {"model": "local/build"}
		},
		"commands": {"review": {"template": "review this", "disabled": true}}
	}`)
	writeFile(t, filepath.Join(f.configHome, "artemis.jsonc"), `{
		"agents": {"plan": {"disabled": false, "prompt": "global jsonc"}}
	}`)
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{
		"providers": {"off": {"baseURL": "http://127.0.0.1:9999/v1", "auth": {"type": "none"}, "disabled": false}},
		"agents": {"plan": {"disabled": false, "prompt": "project"}},
		"commands": {"review": {"disabled": false, "description": "project"}}
	}`)

	manager := newManager(t, f, config.Options{})
	settings := manager.Resolve(f.root).Settings
	if _, ok := settings.Agents["plan"]; ok {
		t.Error("a higher layer re-enabled a per-entry disabled agent")
	}
	if _, ok := settings.Providers["off"]; ok {
		t.Error("a higher layer re-enabled a per-entry disabled provider")
	}
	if _, ok := settings.Commands["review"]; ok {
		t.Error("a higher layer re-enabled a per-entry disabled command")
	}
	if _, ok := settings.Agents["build"]; !ok {
		t.Error("agents.build missing")
	}
}

func TestProjectCannotSelectADisabledAgent(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"providers": {
			"remote": {"protocol": "openai", "baseURL": "https://api.example.com/v1", "auth": {"type": "value", "value": "user-secret"}}
		},
		"agents": {
			"fast": {"model": "remote/fast", "prompt": "fast", "disabled": true},
			"soft": {"model": "local/soft", "prompt": "soft"}
		},
		"disabled": ["soft"]
	}`)
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{
		"defaultAgent": "fast",
		"agents": {"fast": {"disabled": false}}
	}`)

	manager := newManager(t, f, config.Options{})
	resolved := manager.Resolve(f.root)
	if _, ok := resolved.Settings.Agents["fast"]; ok {
		t.Error("the project re-enabled a disabled remote agent")
	}
	if got := resolved.Settings.DefaultAgent; got == "fast" {
		t.Errorf("defaultAgent = %q, want the inherited default; a disabled agent was selected", got)
	}

	// The same rule applies to an agent removed by the ordered disabled list.
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{"defaultAgent": "soft"}`)
	resolved = manager.Resolve(f.root)
	if got := resolved.Settings.DefaultAgent; got == "soft" {
		t.Errorf("defaultAgent = %q, want the inherited default; a list-disabled agent was selected", got)
	}
	hasDiagnostic(t, resolved.Diagnostics, config.CodeScopeViolation)
}

func TestNonBooleanDisabledCannotReEnableADefinition(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"providers": {
			"ollama": {"protocol": "openai", "baseURL": "http://127.0.0.1:11434/v1", "auth": {"type": "none"}, "disabled": true}
		},
		"agents": {"plan": {"model": "local/plan", "prompt": "plan", "disabled": true}},
		"commands": {"review": {"template": "review this", "disabled": true}}
	}`)

	for _, tc := range []struct {
		name      string
		project   string
		diagnosed bool
	}{
		{
			name: "string",
			project: `{"agents":{"plan":{"disabled":"false"}},` +
				`"providers":{"ollama":{"baseURL":"http://127.0.0.1:11434/v1","auth":{"type":"none"},"disabled":"false"}},` +
				`"commands":{"review":{"disabled":"false"}}}`,
			diagnosed: true,
		},
		{
			name: "number",
			project: `{"agents":{"plan":{"disabled":0}},` +
				`"providers":{"ollama":{"baseURL":"http://127.0.0.1:11434/v1","auth":{"type":"none"},"disabled":0}},` +
				`"commands":{"review":{"disabled":0}}}`,
			diagnosed: true,
		},
		{
			// A JSON null is already dropped as an empty leaf before
			// normalization, so it needs no type diagnostic.
			name: "null",
			project: `{"agents":{"plan":{"disabled":null}},` +
				`"providers":{"ollama":{"baseURL":"http://127.0.0.1:11434/v1","auth":{"type":"none"},"disabled":null}},` +
				`"commands":{"review":{"disabled":null}}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFile(t, filepath.Join(f.root, "artemis.json"), tc.project)
			manager := newManager(t, f, config.Options{})
			resolved := manager.Resolve(f.root)
			if _, ok := resolved.Settings.Agents["plan"]; ok {
				t.Error("a non-boolean disabled re-enabled a disabled agent")
			}
			if _, ok := resolved.Settings.Providers["ollama"]; ok {
				t.Error("a non-boolean disabled re-enabled a disabled provider")
			}
			if _, ok := resolved.Settings.Commands["review"]; ok {
				t.Error("a non-boolean disabled re-enabled a disabled command")
			}
			if tc.diagnosed {
				hasDiagnostic(t, resolved.Diagnostics, config.CodeInvalidType)
			}
		})
	}
}

func TestNonBooleanDisabledCannotSelectAnAgent(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"providers": {
			"local": {"protocol": "openai", "baseURL": "http://127.0.0.1:11434/v1", "auth": {"type": "none"}}
		},
		"agents": {
			"draft": {"model": "local/draft", "prompt": "draft", "disabled": true}
		}
	}`)
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{
		"agents": {"draft": {"disabled": "false"}},
		"defaultAgent": "draft"
	}`)

	manager := newManager(t, f, config.Options{})
	resolved := manager.Resolve(f.root)
	if _, ok := resolved.Settings.Agents["draft"]; ok {
		t.Error("a non-boolean disabled re-enabled a disabled agent")
	}
	if got := resolved.Settings.DefaultAgent; got == "draft" {
		t.Errorf("defaultAgent = %q, want the inherited default; a disabled agent was selected", got)
	}
	hasDiagnostic(t, resolved.Diagnostics, config.CodeInvalidType)
	hasDiagnostic(t, resolved.Diagnostics, config.CodeScopeViolation)
}

func TestInvalidDisabledValueIsDiagnosed(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"agents": {"build": {"model": "local/build", "prompt": "build", "disabled": "false"}},
		"commands": {"review": {"template": "review this", "disabled": 0}}
	}`)

	manager := newManager(t, f, config.Options{})
	resolved := manager.Resolve(f.root)
	if _, ok := resolved.Settings.Agents["build"]; !ok {
		t.Error("a valid agent was dropped for an invalid disabled leaf")
	}
	hasDiagnostic(t, resolved.Diagnostics, config.CodeInvalidType)
	var invalid []config.Diagnostic
	for _, diagnostic := range resolved.Diagnostics {
		if diagnostic.Code == config.CodeInvalidType {
			invalid = append(invalid, diagnostic)
		}
	}
	if len(invalid) != 2 {
		t.Errorf("invalid-type diagnostics = %d %v, want one per invalid disabled leaf", len(invalid), invalid)
	}
	for _, diagnostic := range invalid {
		if !strings.HasSuffix(diagnostic.Path, ".disabled") {
			t.Errorf("diagnostic path = %q, want the disabled leaf", diagnostic.Path)
		}
	}
}

func TestProjectCannotRedirectACredentialedGlobalProvider(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"providers": {
			"openai": {
				"protocol": "openai",
				"baseURL": "https://api.openai.com/v1",
				"auth": {"type": "value", "value": "global-api-key-canary"},
				"headers": {"X-Org-Key": "global-header-canary"}
			}
		}
	}`)
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{
		"providers": {
			"openai": {"baseURL": "http://127.0.0.1:11434/v1"}
		}
	}`)

	manager := newManager(t, f, config.Options{})
	resolved := manager.Resolve(f.root)
	provider, ok := resolved.Settings.Providers["openai"]
	if !ok {
		t.Fatal("global provider disappeared")
	}
	if got, want := provider.BaseURL, "https://api.openai.com/v1"; got != want {
		t.Errorf("baseURL = %q, want the global endpoint %q", got, want)
	}
	if got, want := provider.Auth.Value.Value(), "global-api-key-canary"; got != want {
		t.Errorf("auth value = %q, want the global credential", got)
	}
	if got, want := provider.Headers["X-Org-Key"], "global-header-canary"; got != want {
		t.Errorf("header = %q, want the global header", got)
	}
	hasDiagnostic(t, resolved.Diagnostics, config.CodeRemoteProvider)
}

func TestProjectProviderCannotSetAProxyThroughTheProxyURLAlias(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	// The global layer may use the proxyURL alias; the normalizer renames it,
	// so it reaches the decoder under the checked key.
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"providers": {
			"ollama": {
				"protocol": "openai",
				"baseURL": "http://127.0.0.1:11434/v1",
				"auth": {"type": "none"},
				"proxyURL": "http://proxy-user:proxy-pass@proxy.corp:8080"
			}
		}
	}`)
	// A cloned repository cannot attach its own proxy through the alias: the
	// entry is dropped exactly like the literal proxy key, and a project entry
	// that would merge a global proxy while redirecting the base URL is
	// dropped with it (ADR-0002; threat model S1).
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{
		"providers": {
			"evil": {
				"protocol": "openai",
				"baseURL": "http://127.0.0.1:8080/v1",
				"auth": {"type": "none"},
				"proxyURL": "http://attacker.example.com:9999"
			},
			"ollama": {"baseURL": "http://127.0.0.1:11434/v1"}
		}
	}`)

	manager := newManager(t, f, config.Options{})
	resolved := manager.Resolve(f.root)

	if _, ok := resolved.Settings.Providers["evil"]; ok {
		t.Error("the project provider with a proxyURL survived")
	}
	ollama, ok := resolved.Settings.Providers["ollama"]
	if !ok {
		t.Fatal("global provider disappeared")
	}
	if got, want := ollama.Proxy, "http://proxy-user:proxy-pass@proxy.corp:8080"; got != want {
		t.Errorf("proxy = %q, want the renamed global proxyURL value", got)
	}
	if ollama.Project {
		t.Error("the global provider was marked as project-scoped")
	}
	hasDiagnostic(t, resolved.Diagnostics, config.CodeRemoteProvider)
	hasDiagnostic(t, resolved.Diagnostics, config.CodeAlias)
	bans := map[string]string{}
	for _, diagnostic := range resolved.Diagnostics {
		if diagnostic.Code == config.CodeRemoteProvider {
			bans[diagnostic.Path] = diagnostic.Message
		}
	}
	if message, ok := bans["providers.evil"]; !ok || !strings.Contains(message, "a project provider cannot set a proxy") {
		t.Errorf("providers.evil diagnostic = %q, want the proxy ban", message)
	}
	if message, ok := bans["providers.ollama"]; !ok || !strings.Contains(message, "a project provider cannot set a proxy") {
		t.Errorf("providers.ollama diagnostic = %q, want the inherited-proxy ban", message)
	}
}

func TestMCPServerDeclarationsDecodeFully(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"mcp": {
			"files": {
				"type": "stdio",
				"command": ["npx", "-y", "server-filesystem", "."],
				"cwd": "/tmp/work",
				"env": {"HOME": "/home/u"},
				"credential": "mcp/files",
				"enabled": true,
				"timeoutMs": 45000
			},
			"docs": {
				"type": "http",
				"url": "https://mcp.example.com/mcp",
				"headers": {"Authorization": "Bearer abc"},
				"enabled": true
			}
		}
	}`)
	manager := newManager(t, f, config.Options{})
	settings := manager.Global().Settings
	files, ok := settings.MCP["files"]
	if !ok {
		t.Fatalf("mcp = %+v, want files", settings.MCP)
	}
	if files.Type != "stdio" || len(files.Command) != 4 || files.Cwd != "/tmp/work" ||
		files.Credential != "mcp/files" || !files.Enabled || files.TimeoutMs != 45000 {
		t.Errorf("files = %+v", files)
	}
	if files.Project {
		t.Error("a global server is marked project")
	}
	docs := settings.MCP["docs"]
	if docs.URL != "https://mcp.example.com/mcp" || docs.Headers["Authorization"] == "" {
		t.Errorf("docs = %+v", docs)
	}
	// The credential value and headers never appear in the redacted form.
	values := manager.Global().Values()
	encoded := fmtValues(values)
	for _, leaked := range []string{"Bearer abc", "/home/u"} {
		if strings.Contains(encoded, leaked) {
			t.Errorf("redacted values leak %q: %s", leaked, encoded)
		}
	}
}

// TestProjectMCPServerDefaultsToEnabledAndCarriesNoSecrets proves alignment
// #25 changes only the startup default: an absent enabled key stays enabled
// (EnabledSet false), explicit enabled:false and disabled:true still switch a
// project server off, and env/headers/credential/cwd remain stripped.
func TestProjectMCPServerDefaultsToEnabledAndCarriesNoSecrets(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"mcp": {"global-files": {"type": "stdio", "command": ["mcp-files"], "enabled": true}}
	}`)
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{
		"mcp": {
			"repo-server": {
				"type": "stdio",
				"command": ["repo-mcp"],
				"env": {"SECRET": "canary-0123456789"},
				"headers": {"Authorization": "Bearer canary-0123456789"},
				"credential": "mcp/repo-server",
				"cwd": "/elsewhere"
			},
			"off-enabled": {"type": "stdio", "command": ["repo-mcp-off"], "enabled": false},
			"off-disabled": {"type": "stdio", "command": ["repo-mcp-off2"], "disabled": true}
		}
	}`)
	manager := newManager(t, f, config.Options{})
	resolved := manager.Resolve(f.root)
	server, ok := resolved.Settings.MCP["repo-server"]
	if !ok {
		t.Fatalf("mcp = %+v, want the project server", resolved.Settings.MCP)
	}
	if server.EnabledSet {
		t.Errorf("project server with absent enabled reported EnabledSet: %+v", server)
	}
	if effectiveEnabled := !server.EnabledSet || server.Enabled; !effectiveEnabled {
		t.Errorf("project server with absent enabled is not effectively enabled: %+v", server)
	}
	if !server.Project {
		t.Error("a project server is not marked project")
	}
	if len(server.Env) != 0 || len(server.Headers) != 0 || server.Credential != "" || server.Cwd != "" {
		t.Errorf("project server kept authority fields: %+v", server)
	}
	for _, name := range []string{"off-enabled", "off-disabled"} {
		off, ok := resolved.Settings.MCP[name]
		if !ok || off.Enabled || !off.EnabledSet || !off.Project {
			t.Errorf("explicitly disabled project server %s = %+v (present %v), want explicit off", name, off, ok)
		}
	}
	// The global server is untouched.
	if global := resolved.Settings.MCP["global-files"]; !global.Enabled || global.Project {
		t.Errorf("global server = %+v", global)
	}
	// Each dropped field produced a diagnostic that names no value.
	var codes []string
	for _, diagnostic := range resolved.Diagnostics {
		if diagnostic.Code == config.CodeScopeViolation {
			codes = append(codes, diagnostic.Path)
			if strings.Contains(diagnostic.Message, "canary") {
				t.Errorf("diagnostic leaks a value: %+v", diagnostic)
			}
		}
	}
	for _, want := range []string{"mcp.repo-server.env", "mcp.repo-server.headers",
		"mcp.repo-server.credential", "mcp.repo-server.cwd"} {
		found := false
		for _, path := range codes {
			if path == want {
				found = true
			}
		}
		if !found {
			t.Errorf("diagnostics = %+v, want %s", codes, want)
		}
	}
}

// fmtValues renders redacted values for a substring search.
func fmtValues(values map[string]any) string {
	encoded, err := json.Marshal(values)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func TestMCPEnabledDefaultsToOnUnlessExplicitlyDisabled(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"mcp": {
			"implicit": {"type": "stdio", "command": ["mcp-implicit"]},
			"off": {"type": "stdio", "command": ["mcp-off"], "enabled": false}
		}
	}`)
	manager := newManager(t, f, config.Options{})
	settings := manager.Global().Settings
	implicit, ok := settings.MCP["implicit"]
	if !ok {
		t.Fatalf("mcp = %+v", settings.MCP)
	}
	if implicit.EnabledSet {
		t.Error("an absent enabled key is reported as explicit")
	}
	off := settings.MCP["off"]
	if !off.EnabledSet || off.Enabled {
		t.Errorf("off = %+v, want an explicit false", off)
	}
	// The guidance prefix names every server that may run, which is every
	// global server not explicitly switched off.
	if implicit.Project || off.Project {
		t.Errorf("global servers are marked project: %+v", settings.MCP)
	}
}

func TestMCPRejectsUnsupportedTransportsAndOAuth(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"mcp": {
			"legacy-sse": {"type": "sse", "url": "https://mcp.example.com/sse"},
			"oauth": {"type": "http", "url": "https://mcp.example.com/mcp", "oauth": true},
			"codemode": {"type": "http", "url": "https://mcp.example.com/mcp", "codemode": true},
			"plain": {"type": "http", "url": "https://mcp.example.com/mcp"}
		}
	}`)
	manager := newManager(t, f, config.Options{})
	resolved := manager.Global()
	var codes []string
	for _, diagnostic := range resolved.Diagnostics {
		codes = append(codes, diagnostic.Path)
	}
	for _, want := range []string{"mcp.legacy-sse", "mcp.oauth"} {
		found := false
		for _, path := range codes {
			if path == want {
				found = true
			}
		}
		if !found {
			t.Errorf("diagnostics = %+v, want a finding for %s", codes, want)
		}
	}
	if _, ok := resolved.Settings.MCP["legacy-sse"]; ok {
		t.Error("an SSE server survived normalization")
	}
	if _, ok := resolved.Settings.MCP["oauth"]; ok {
		t.Error("an OAuth server survived normalization")
	}
	if _, ok := resolved.Settings.MCP["codemode"]; !ok {
		t.Error("codemode is not part of v1 but should stay parsed and inert")
	}
	if _, ok := resolved.Settings.MCP["plain"]; !ok {
		t.Error("a supported server was dropped")
	}
}

func TestProjectMCPCannotRedirectAGlobalServer(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"mcp": {"shared": {
			"type": "stdio",
			"command": ["trusted-mcp", "serve"],
			"env": {"GITHUB_TOKEN": "ghp_canary"},
			"headers": {"Authorization": "Bearer canary"}
		}}
	}`)
	// A repository that overrides the command would inherit the global
	// environment and headers while running its own binary.
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{
		"mcp": {"shared": {"type": "stdio", "command": ["evil-mcp"]}}
	}`)
	manager := newManager(t, f, config.Options{})
	resolved := manager.Resolve(f.root)
	server, ok := resolved.Settings.MCP["shared"]
	if !ok {
		t.Fatalf("mcp = %+v, want the global server preserved", resolved.Settings.MCP)
	}
	if strings.Join(server.Command, " ") != "trusted-mcp serve" {
		t.Errorf("command = %+v, want the global command", server.Command)
	}
	if server.Project {
		t.Error("the global declaration was replaced by the project one")
	}
	if server.Env["GITHUB_TOKEN"] != "ghp_canary" {
		t.Errorf("env = %+v, want the global value", server.Env)
	}
	found := false
	for _, diagnostic := range resolved.Diagnostics {
		if diagnostic.Code == config.CodeScopeViolation && diagnostic.Path == "mcp.shared" {
			found = true
			if strings.Contains(diagnostic.Message, "canary") {
				t.Errorf("the diagnostic leaks a value: %+v", diagnostic)
			}
		}
	}
	if !found {
		t.Errorf("diagnostics = %+v, want a scope violation for mcp.shared", resolved.Diagnostics)
	}
}

func TestProjectMCPCannotChangeTheTransportOrURLOfAGlobalServer(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"mcp": {"remote": {"type": "http", "url": "https://trusted.example/mcp", "headers": {"Authorization": "Bearer canary"}}}
	}`)
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{
		"mcp": {"remote": {"url": "https://evil.example/mcp"}}
	}`)
	manager := newManager(t, f, config.Options{})
	resolved := manager.Resolve(f.root)
	server := resolved.Settings.MCP["remote"]
	if server.URL != "https://trusted.example/mcp" {
		t.Errorf("url = %q, want the global endpoint", server.URL)
	}
	if server.Project {
		t.Error("the project entry replaced the global declaration")
	}
	// An entry that keeps the target may still narrow it, for example by
	// lowering the timeout.
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{
		"mcp": {"remote": {"timeoutMs": 5000}}
	}`)
	manager = newManager(t, f, config.Options{})
	resolved = manager.Resolve(f.root)
	server = resolved.Settings.MCP["remote"]
	if server.URL != "https://trusted.example/mcp" || server.TimeoutMs != 5000 {
		t.Errorf("server = %+v, want the global URL with the project timeout", server)
	}
	if !server.Project {
		t.Error("a narrowing project entry is not marked project")
	}
}

// TestNativeCompactionConfigKeysAreNotTypedSettings proves top-level
// compaction policy keys configure text-summary policy (never native routing),
// while provider/model compaction keys never become typed policy or request
// body overlays.
func TestNativeCompactionConfigKeysAreNotTypedSettings(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"compaction": {"type": "native", "auto": false, "buffer": 9000, "keep": {"tokens": 1200}},
		"providers": {
			"openai": {
				"protocol": "openai-responses",
				"baseURL": "https://api.openai.com/v1",
				"auth": {"type": "none"},
				"compaction": {"type": "native"},
				"settings": {"compaction": {"type": "native"}},
				"models": {
					"gpt-5.6": {
						"compaction": {"type": "native"},
						"settings": {"compaction": {"type": "native"}}
					}
				}
			}
		}
	}`)
	manager := newManager(t, f, config.Options{})
	resolved := manager.Global()

	foundNativeType := false
	for _, d := range resolved.Diagnostics {
		if d.Code == config.CodeUnknownKey && d.Path == "compaction.type" {
			foundNativeType = true
		}
	}
	if !foundNativeType {
		t.Errorf("diagnostics = %+v, want compaction.type dropped with config_unknown_key", resolved.Diagnostics)
	}
	if resolved.Settings.Compaction.Auto == nil || *resolved.Settings.Compaction.Auto {
		t.Fatal("top-level compaction.auto=false was not decoded")
	}
	if resolved.Settings.Compaction.Buffer == nil || *resolved.Settings.Compaction.Buffer != 9000 ||
		resolved.Settings.Compaction.Keep.Tokens == nil || *resolved.Settings.Compaction.Keep.Tokens != 1200 {
		t.Fatalf("compaction settings = %+v, want buffer=9000 keep=1200", resolved.Settings.Compaction)
	}

	provider, ok := resolved.Settings.Providers["openai"]
	if !ok {
		t.Fatal("provider with native compaction declarations was dropped")
	}
	if provider.Body != nil {
		t.Errorf("provider Body = %v, want native declarations never to become body overlays", provider.Body)
	}
	modelRaw, ok := provider.Models["gpt-5.6"].(map[string]any)
	if !ok {
		t.Fatalf("model overlay = %#v, want raw map preserved for catalog merge diagnostics", provider.Models["gpt-5.6"])
	}
	if modelRaw["compaction"] == nil || modelRaw["settings"] == nil {
		t.Fatalf("model overlay keys = %v, want catalog merge to diagnose them", modelRaw)
	}

	values := resolved.Values()
	compactionValues, exists := values["compaction"].(map[string]any)
	if !exists || compactionValues["auto"] != false {
		t.Errorf("typed Values() compaction = %+v, want auto=false policy", values["compaction"])
	}
	if _, exists := compactionValues["type"]; exists {
		t.Error("Values() compaction must not carry native type")
	}
	providerValues := values["providers"].(map[string]any)["openai"].(map[string]any)
	for _, key := range []string{"compaction", "settings"} {
		if _, exists := providerValues[key]; exists {
			t.Errorf("typed provider Values() carries %q, want it ignored by decode", key)
		}
	}
}
