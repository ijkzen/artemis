package config_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/credential"
	"github.com/ijkzen/artemis/internal/definition"
)

// testImportOptions builds import options rooted in temporary directories.
func testImportOptions(t *testing.T) (config.OpenCodeImportOptions, string, string, string) {
	t.Helper()
	home := t.TempDir()
	artemisHome := filepath.Join(t.TempDir(), "artemis")
	opencodeHome := filepath.Join(home, ".config", "opencode")
	if err := os.MkdirAll(opencodeHome, 0o755); err != nil {
		t.Fatalf("mkdir opencode home: %v", err)
	}
	opts := config.OpenCodeImportOptions{
		Home:              home,
		ConfigHome:        artemisHome,
		OpenCodeConfigDir: opencodeHome,
	}
	return opts, home, artemisHome, opencodeHome
}

// The dry run reports the mapped and dropped definitions and writes nothing.
func TestOpenCodeImportDryRunReportsAndWritesNothing(t *testing.T) {
	t.Parallel()

	opts, _, artemisHome, opencodeHome := testImportOptions(t)
	writeTestFile(t, filepath.Join(opencodeHome, "opencode.json"), `{
		"model": "anthropic/claude-sonnet-4",
		"agent": {
			"review": {
				"description": "Review code",
				"model": "openai/gpt-5",
				"prompt": "Review the code."
			}
		},
		"command": {
			"docs": {"description": "Docs", "template": "Write docs for $ARGUMENTS"}
		},
		"permission": {"bash": "ask"},
		"provider": {
			"lmstudio": {
				"name": "LM Studio",
				"options": {"baseURL": "http://localhost:1234/v1"},
				"models": {"qwen": {}}
			}
		},
		"small_model": "openai/gpt-5-mini",
		"future_key": {"no": "equivalent"}
	}`)
	opts.Global = true
	opts.DryRun = true
	opts.ValidateDefinition = definition.ValidateDefinition

	report, err := config.ImportOpenCode(context.Background(), opts)
	if err != nil {
		t.Fatalf("ImportOpenCode: %v", err)
	}
	if !report.DryRun {
		t.Errorf("report.DryRun = false, want true")
	}

	mapped := map[string]bool{}
	for _, entry := range report.Mapped {
		mapped[entry.Kind+" "+entry.ID+" "+entry.Target] = true
	}
	want := []string{
		"agent review agents.review",
		"agent title agents.title",
		"command docs commands.docs",
		"provider lmstudio providers.lmstudio",
		"permission shell * permissions.rules",
		"setting model model",
	}
	for _, entry := range want {
		if !mapped[entry] {
			t.Errorf("dry run did not map %q; mapped=%v", entry, report.Mapped)
		}
	}
	dropped := false
	for _, diagnostic := range report.Dropped {
		if diagnostic.Code == config.CodeUnknownKey && diagnostic.Path == "future_key" {
			dropped = true
		}
	}
	if !dropped {
		t.Errorf("out-of-scope key not dropped with a diagnostic: %v", report.Dropped)
	}
	if len(report.Written) != 0 {
		t.Errorf("dry run wrote %v", report.Written)
	}
	if _, err := os.Stat(filepath.Join(artemisHome, "artemis.jsonc")); !os.IsNotExist(err) {
		t.Errorf("dry run created artemis.jsonc: err=%v", err)
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// Definition files are copied into the Artemis definition directories,
// invalid ones are dropped with diagnostics, a conflicting target requires
// --force, and --force keeps a timestamped backup.
func TestOpenCodeImportDefinitionFiles(t *testing.T) {
	t.Parallel()

	opts, _, artemisHome, opencodeHome := testImportOptions(t)
	agentDir := filepath.Join(opencodeHome, "agent")
	writeTestFile(t, filepath.Join(agentDir, "reviewer.md"), `---
description: Reviews code
mode: subagent
tools:
  write: false
---
You are in read-only mode.
`)
	writeTestFile(t, filepath.Join(agentDir, "team", "lead.md"), "---\ndescription: Leads\n---\nteam work\n")
	writeTestFile(t, filepath.Join(opencodeHome, "command", "docs.md"), "---\ndescription: Generate docs\n---\nExplain $ARGUMENTS.\n")
	writeTestFile(t, filepath.Join(agentDir, "broken.md"), "---\ndescription: No body\n")
	writeTestFile(t, filepath.Join(agentDir, "notes.txt"), "not a definition")
	secret := filepath.Join(opencodeHome, "secret.md")
	writeTestFile(t, secret, "---\ndescription: Outside\noutside\n")
	if err := os.Symlink(secret, filepath.Join(agentDir, "escape.md")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	// A target that already holds different content conflicts.
	conflicting := filepath.Join(artemisHome, "agents", "reviewer.md")
	writeTestFile(t, conflicting, "---\ndescription: Something else\nother\n")

	opts.Global = true
	opts.ValidateDefinition = definition.ValidateDefinition

	first, err := config.ImportOpenCode(context.Background(), opts)
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	if len(first.Conflicts) != 1 || first.Conflicts[0].ID != "reviewer" || first.Conflicts[0].Kind != "agent" {
		t.Fatalf("first run conflicts = %v", first.Conflicts)
	}
	if data, err := os.ReadFile(conflicting); err != nil || string(data) != "---\ndescription: Something else\nother\n" {
		t.Errorf("conflicting target was modified: %q err=%v", data, err)
	}
	copied := filepath.Join(artemisHome, "commands", "docs.md")
	if data, err := os.ReadFile(copied); err != nil || string(data) != "---\ndescription: Generate docs\n---\nExplain $ARGUMENTS.\n" {
		t.Errorf("command file not copied verbatim: %q err=%v", data, err)
	}
	if _, err := os.Stat(filepath.Join(artemisHome, "agents", "team", "lead.md")); err != nil {
		t.Errorf("nested agent file not copied: %v", err)
	}
	if _, err := os.Stat(filepath.Join(artemisHome, "agents", "broken.md")); !os.IsNotExist(err) {
		t.Errorf("invalid agent file was copied: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(artemisHome, "agents", "notes.txt")); !os.IsNotExist(err) {
		t.Errorf("unsupported file type was copied: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(artemisHome, "agents", "escape.md")); !os.IsNotExist(err) {
		t.Errorf("escaping symlink was copied: err=%v", err)
	}
	codes := map[string]int{}
	for _, diagnostic := range first.Dropped {
		codes[diagnostic.Code]++
	}
	if codes[definition.CodeDefinitionInvalid] < 1 || codes[config.CodeImportRejected] < 2 {
		t.Errorf("expected invalid and rejected drops, diagnostics=%v", first.Dropped)
	}

	opts.Force = true
	opts.Now = func() time.Time { return time.Unix(1700000000, 0).UTC() }
	second, err := config.ImportOpenCode(context.Background(), opts)
	if err != nil {
		t.Fatalf("forced import: %v", err)
	}
	if len(second.Conflicts) != 0 {
		t.Errorf("forced run still reports conflicts: %v", second.Conflicts)
	}
	data, err := os.ReadFile(conflicting)
	if err != nil {
		t.Fatalf("reread overwritten target: %v", err)
	}
	want := "---\ndescription: Reviews code\nmode: subagent\ntools:\n  write: false\n---\nYou are in read-only mode.\n"
	if string(data) != want {
		t.Errorf("forced overwrite content = %q", data)
	}
	if len(second.Backups) == 0 {
		t.Fatalf("forced overwrite made no backup: %v", second.Backups)
	}
	backup := second.Backups[0]
	if !strings.HasPrefix(backup, conflicting+".bak-") {
		t.Errorf("backup name %q is not a timestamped sibling", backup)
	}
	old, err := os.ReadFile(backup)
	if err != nil || string(old) != "---\ndescription: Something else\nother\n" {
		t.Errorf("backup content = %q err=%v", old, err)
	}

	opts.Force = false
	third, err := config.ImportOpenCode(context.Background(), opts)
	if err != nil {
		t.Fatalf("re-run: %v", err)
	}
	if len(third.Written) != 0 {
		t.Errorf("re-run wrote %v; want nothing", third.Written)
	}
	if len(third.Conflicts) != 0 {
		t.Errorf("re-run conflicts = %v", third.Conflicts)
	}
}

// Credential import happens only with --credentials and only for API-key
// entries; OAuth and other entries are dropped with diagnostics, and values
// never appear in the report. It is not parallel because it sets the
// passphrase environment variable the file store reads.
func TestOpenCodeImportCredentialsOnlyAPIKeys(t *testing.T) {
	opts, _, artemisHome, opencodeHome := testImportOptions(t)
	writeTestFile(t, filepath.Join(opencodeHome, "opencode.json"), `{"model": "anthropic/claude-sonnet-4"}`)
	dataHome := t.TempDir()
	writeTestFile(t, filepath.Join(dataHome, "opencode", "auth.json"), `{
		"openai": {"type": "api", "key": "sk-openai-123"},
		"anthropic": {"type": "oauth", "refresh": "r", "access": "a", "expires": 1},
		"wellknown-prov": {"type": "wellknown", "key": "wk", "token": "tok"},
		"empty-prov": {"type": "api", "key": ""}
	}`)
	opts.DataHome = dataHome
	t.Setenv("ARTEMIS_TEST_IMPORT_PASSPHRASE", "test-passphrase")
	store, err := credential.New(context.Background(), credential.Options{
		Mode:             credential.ModeFile,
		Path:             filepath.Join(t.TempDir(), "credentials.age"),
		PassphraseEnv:    "ARTEMIS_TEST_IMPORT_PASSPHRASE",
		ScryptWorkFactor: 10,
	})
	if err != nil {
		t.Fatalf("credential store: %v", err)
	}
	openaiKey, err := credential.NewKey(string(credential.ScopeProviders), "openai")
	if err != nil {
		t.Fatalf("key: %v", err)
	}

	// Without --credentials the auth file is never read.
	opts.Global = true
	plain, err := config.ImportOpenCode(context.Background(), opts)
	if err != nil {
		t.Fatalf("plain import: %v", err)
	}
	if len(plain.CredentialsImported) != 0 || plain.CredentialsSkipped == "" {
		t.Errorf("plain run credentials = %v skipped=%q", plain.CredentialsImported, plain.CredentialsSkipped)
	}
	if _, err := store.Get(context.Background(), openaiKey); err == nil {
		t.Errorf("credential imported without --credentials")
	}

	// The dry run reports the API key and drops the rest, storing nothing.
	opts.Credentials = true
	opts.DryRun = true
	opts.Store = store
	dry, err := config.ImportOpenCode(context.Background(), opts)
	if err != nil {
		t.Fatalf("dry import: %v", err)
	}
	var credentialEntries []config.OpenCodeImportEntry
	for _, entry := range dry.Mapped {
		if entry.Kind == "credential" {
			credentialEntries = append(credentialEntries, entry)
		}
	}
	if len(credentialEntries) != 1 || credentialEntries[0].ID != "openai" ||
		credentialEntries[0].Action != "write" {
		t.Errorf("dry run credentials mapped = %v", dry.Mapped)
	}
	if _, err := store.Get(context.Background(), openaiKey); err == nil {
		t.Errorf("dry run stored a credential")
	}

	// The real run stores only the API key.
	opts.DryRun = false
	opts.ConfigHome = artemisHome
	opts.OpenCodeConfigDir = opencodeHome
	real, err := config.ImportOpenCode(context.Background(), opts)
	if err != nil {
		t.Fatalf("real import: %v", err)
	}
	if len(real.CredentialsImported) != 1 || real.CredentialsImported[0] != "openai" {
		t.Errorf("imported credentials = %v", real.CredentialsImported)
	}
	value, err := store.Get(context.Background(), openaiKey)
	if err != nil {
		t.Fatalf("stored openai key: %v", err)
	}
	if value.Value() != "sk-openai-123" {
		t.Errorf("stored value = %q", value.Value())
	}
	for _, dropped := range []string{"anthropic", "wellknown-prov", "empty-prov"} {
		key, err := credential.NewKey(string(credential.ScopeProviders), dropped)
		if err != nil {
			t.Fatalf("key %s: %v", dropped, err)
		}
		if _, err := store.Get(context.Background(), key); err == nil {
			t.Errorf("non-API-key credential %s was stored", dropped)
		}
	}
	reportJSON, err := json.Marshal(real)
	if err != nil {
		t.Fatalf("encode report: %v", err)
	}
	if strings.Contains(string(reportJSON), "sk-openai-123") {
		t.Errorf("report leaked a credential value: %s", reportJSON)
	}
}

// A workspace import drops project-widening entries with diagnostics and
// never imports them: allow rules, remote providers, and global-only keys.
func TestOpenCodeImportWorkspaceDropsWideningEntries(t *testing.T) {
	t.Parallel()

	opts, home, _, _ := testImportOptions(t)
	root := filepath.Join(home, "project")
	writeTestFile(t, filepath.Join(root, ".opencode", "opencode.json"), `{
		"permission": {"edit": {"*.md": "allow"}, "bash": {"*": "ask"}},
		"tools": {"write": true, "read": false},
		"provider": {"remote": {"baseURL": "https://api.example.com/v1"}},
		"model": "remote/gpt",
		"shell": {"path": "/bin/zsh"}
	}`)
	opts.Workspace = root
	opts.ValidateDefinition = definition.ValidateDefinition

	report, err := config.ImportOpenCode(context.Background(), opts)
	if err != nil {
		t.Fatalf("ImportOpenCode: %v", err)
	}
	target := filepath.Join(root, ".artemis", "artemis.jsonc")
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("target not written: %v", err)
	}
	var tree map[string]any
	if err := json.Unmarshal(data, &tree); err != nil {
		t.Fatalf("decode written config: %v", err)
	}
	if _, exists := tree["shell"]; exists {
		t.Errorf("global-only shell key was imported: %s", data)
	}
	if _, exists := tree["providers"]; exists {
		t.Errorf("remote provider was imported: %s", data)
	}
	if _, exists := tree["model"]; exists {
		t.Errorf("remote model reference was imported: %s", data)
	}
	permissions, _ := tree["permissions"].(map[string]any)
	rules, _ := permissions["rules"].([]any)
	var kept []string
	for _, entry := range rules {
		rule, _ := entry.(map[string]any)
		kept = append(kept, fmt.Sprintf("%s %s %s", rule["action"], rule["resource"], rule["effect"]))
		if rule["effect"] == "allow" {
			t.Errorf("allow rule was imported: %v", rule)
		}
	}
	if len(kept) != 2 {
		t.Errorf("kept rules = %v, want the ask and deny rules", kept)
	}

	codes := map[string]int{}
	for _, diagnostic := range report.Dropped {
		codes[diagnostic.Code]++
	}
	if codes[config.CodeScopeViolation] < 2 {
		t.Errorf("expected allow and shell drops, diagnostics=%v", report.Dropped)
	}
	if codes[config.CodeRemoteProvider] < 2 {
		t.Errorf("expected provider and model drops, diagnostics=%v", report.Dropped)
	}
}

// The real run writes the mapped aliases into the global Artemis config, and
// re-running it is idempotent.
func TestOpenCodeImportGlobalIsIdempotent(t *testing.T) {
	t.Parallel()

	opts, _, artemisHome, opencodeHome := testImportOptions(t)
	writeTestFile(t, filepath.Join(opencodeHome, "opencode.json"), `{
		"model": "anthropic/claude-sonnet-4",
		"agent": {
			"review": {
				"description": "Review code",
				"model": "openai/gpt-5",
				"prompt": "Review the code."
			}
		},
		"small_model": "openai/gpt-5-mini",
		"permission": {"bash": "ask"}
	}`)
	opts.Global = true
	opts.ValidateDefinition = definition.ValidateDefinition

	first, err := config.ImportOpenCode(context.Background(), opts)
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	target := filepath.Join(artemisHome, "artemis.jsonc")
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("target not written: %v", err)
	}
	if len(first.Written) != 1 || first.Written[0] != target {
		t.Errorf("first run written = %v, want [%s]", first.Written, target)
	}

	var tree map[string]any
	if err := json.Unmarshal(data, &tree); err != nil {
		t.Fatalf("decode written config: %v", err)
	}
	if model, _ := tree["model"].(string); model != "anthropic/claude-sonnet-4" {
		t.Errorf("written model = %q", model)
	}
	agents, _ := tree["agents"].(map[string]any)
	if agents == nil {
		t.Fatalf("written config has no agents: %s", data)
	}
	title, _ := agents["title"].(map[string]any)
	if title == nil {
		t.Fatalf("small_model did not map to the title agent: %s", data)
	}
	if model, _ := title["model"].(string); model != "openai/gpt-5-mini" {
		t.Errorf("title agent model = %q, want the small-model alias", model)
	}
	permissions, _ := tree["permissions"].(map[string]any)
	rules, _ := permissions["rules"].([]any)
	if len(rules) != 1 {
		t.Fatalf("written permission rules = %v", permissions)
	}
	rule, _ := rules[0].(map[string]any)
	if rule["action"] != "shell" || rule["effect"] != "ask" {
		t.Errorf("written rule = %v, want the bash→shell alias with ask", rule)
	}

	second, err := config.ImportOpenCode(context.Background(), opts)
	if err != nil {
		t.Fatalf("second import: %v", err)
	}
	if len(second.Written) != 0 {
		t.Errorf("second run wrote %v; want nothing", second.Written)
	}
	after, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("reread target: %v", err)
	}
	if string(after) != string(data) {
		t.Errorf("re-run changed the target file")
	}
	for _, entry := range second.Mapped {
		if entry.Action != "unchanged" {
			t.Errorf("re-run mapped %s %s with action %q, want unchanged", entry.Kind, entry.ID, entry.Action)
		}
	}
}

// A project document whose entries are all dropped writes nothing.
func TestOpenCodeImportWorkspaceAllDroppedWritesNothing(t *testing.T) {
	t.Parallel()

	opts, home, _, _ := testImportOptions(t)
	root := filepath.Join(home, "project")
	writeTestFile(t, filepath.Join(root, ".opencode", "opencode.json"),
		`{"permission": {"edit": {"*": "allow"}}, "provider": {"remote": {"baseURL": "https://api.example.com/v1"}}}`)
	opts.Workspace = root
	opts.ValidateDefinition = definition.ValidateDefinition

	report, err := config.ImportOpenCode(context.Background(), opts)
	if err != nil {
		t.Fatalf("ImportOpenCode: %v", err)
	}
	if len(report.Written) != 0 {
		t.Errorf("all-dropped run wrote %v", report.Written)
	}
	if _, err := os.Stat(filepath.Join(root, ".artemis", "artemis.jsonc")); !os.IsNotExist(err) {
		t.Errorf("target file was created: err=%v", err)
	}
}
