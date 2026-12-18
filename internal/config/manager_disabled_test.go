package config_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/config"
)

// disabledListContains reports whether a settings slice names the ID.
func disabledListContains(settings config.Settings, id string) bool {
	for _, entry := range settings.Disabled {
		if entry == id {
			return true
		}
	}
	return false
}

// SetAgentDisabled splices the global document's disabled list, keeps the
// document's other keys, and is a no-op when the list already matches.
func TestSetAgentDisabledSplicesTheGlobalDocument(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.jsonc"),
		`{"model": "local/main", "disabled": ["other"], "shell": {"path": "/bin/zsh"}}`)
	manager := newManager(t, f, config.Options{})
	if manager.Global() == nil {
		t.Fatal("Global failed")
	}

	if err := manager.SetAgentDisabled("reviewer", true); err != nil {
		t.Fatalf("disable reviewer: %v", err)
	}
	tree := readJSONC(t, filepath.Join(f.configHome, "artemis.jsonc"))
	if got := tree["model"]; got != "local/main" {
		t.Errorf("model = %v, want it kept", got)
	}
	if got := tree["shell"]; got == nil {
		t.Errorf("shell = nil, want it kept")
	}
	if got := stringList(t, tree["disabled"]); len(got) != 2 || got[0] != "other" || got[1] != "reviewer" {
		t.Errorf("disabled = %v, want [other reviewer] sorted", got)
	}
	if !disabledListContains(manager.Global().Settings, "reviewer") {
		t.Errorf("the resolution does not carry the disabled entry: %v", manager.Global().Settings.Disabled)
	}

	// A changeless call writes nothing.
	before := modTime(t, filepath.Join(f.configHome, "artemis.jsonc"))
	if err := manager.SetAgentDisabled("reviewer", true); err != nil {
		t.Fatalf("re-disable: %v", err)
	}
	if after := modTime(t, filepath.Join(f.configHome, "artemis.jsonc")); !after.Equal(before) {
		t.Errorf("a changeless call rewrote the document")
	}

	if err := manager.SetAgentDisabled("reviewer", false); err != nil {
		t.Fatalf("enable reviewer: %v", err)
	}
	tree = readJSONC(t, filepath.Join(f.configHome, "artemis.jsonc"))
	if got := stringList(t, tree["disabled"]); len(got) != 1 || got[0] != "other" {
		t.Errorf("disabled = %v, want [other]", got)
	}

	// An entry that was never listed is a changeless call too.
	before = modTime(t, filepath.Join(f.configHome, "artemis.jsonc"))
	if err := manager.SetAgentDisabled("reviewer", false); err != nil {
		t.Fatalf("enable again: %v", err)
	}
	if after := modTime(t, filepath.Join(f.configHome, "artemis.jsonc")); !after.Equal(before) {
		t.Errorf("removing an absent entry rewrote the document")
	}
}

// The disabled list is monotonic: a lower layer's entry survives, and the
// global splice only manages the highest document.
func TestSetAgentDisabledLeavesLowerLayersAlone(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.jsonc"), `{"disabled": ["one"]}`)
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{"disabled": ["one"]}`)
	manager := newManager(t, f, config.Options{})
	manager.WatchWorkspace(f.root)
	if manager.Global() == nil {
		t.Fatal("Global failed")
	}

	if err := manager.SetAgentDisabled("two", true); err != nil {
		t.Fatalf("disable two: %v", err)
	}
	resolved := manager.Resolve(f.root)
	if !disabledListContains(resolved.Settings, "two") {
		t.Errorf("the workspace resolution lost the global entry: %v", resolved.Settings.Disabled)
	}
	tree := readJSONC(t, filepath.Join(f.root, "artemis.json"))
	if got := stringList(t, tree["disabled"]); len(got) != 1 || got[0] != "one" {
		t.Errorf("the project document changed: %v", got)
	}
}

// The disabled entry must be a bare definition ID. Command IDs are
// path-like, so a slash is a segment separator; every other path escape is
// still refused, and a refused ID writes no document.
func TestSetAgentDisabledRefusesPathLikes(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	manager := newManager(t, f, config.Options{})
	for _, id := range []string{
		"", "..", "\\ops", "ops\\deploy", "a\nb", "/ops", "ops/", "ops//deploy", "a/../b",
	} {
		if err := manager.SetAgentDisabled(id, true); err == nil {
			t.Errorf("SetAgentDisabled(%q) = nil, want an error", id)
		}
	}
	tree, err := os.ReadFile(filepath.Join(f.configHome, "artemis.jsonc"))
	if err == nil && len(tree) > 0 {
		t.Errorf("a refused ID wrote a document: %s", tree)
	}
}

// A nested command ID is a legal disabled entry: the file discovery names
// commands by their relative path without the extension.
func TestSetAgentDisabledAcceptsNestedCommandID(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	manager := newManager(t, f, config.Options{})
	if err := manager.SetAgentDisabled("ops/deploy", true); err != nil {
		t.Fatalf("SetAgentDisabled(ops/deploy) = %v, want nil", err)
	}
	resolved := manager.Resolve("")
	if !disabledListContains(resolved.Settings, "ops/deploy") {
		t.Errorf("the resolution lost the nested entry: %v", resolved.Settings.Disabled)
	}
	if err := manager.SetAgentDisabled("ops/deploy", false); err != nil {
		t.Fatalf("SetAgentDisabled(ops/deploy, false) = %v, want nil", err)
	}
	if resolved := manager.Resolve(""); disabledListContains(resolved.Settings, "ops/deploy") {
		t.Errorf("the resolution kept the removed entry: %v", resolved.Settings.Disabled)
	}
}

func readJSONC(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	parsed, err := config.ParseDocument(data)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return parsed
}

func stringList(t *testing.T, value any) []string {
	t.Helper()
	list, ok := value.([]any)
	if !ok {
		t.Fatalf("disabled = %#v, want an array", value)
	}
	out := make([]string, 0, len(list))
	for _, entry := range list {
		text, ok := entry.(string)
		if !ok {
			t.Fatalf("disabled entry = %#v, want a string", entry)
		}
		out = append(out, text)
	}
	return out
}

func modTime(t *testing.T, path string) time.Time {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return info.ModTime()
}

// SetAgentOverride splices the global document's inline agents map: an
// override merges over a hand-written entry, an emptied entry disappears,
// and an emptied map takes the key with it.
func TestSetAgentOverrideSplicesTheInlineAgents(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.jsonc"),
		`{"agents": {"solo": {"description": "Works alone", "prompt": "Work alone."}}}`)
	manager := newManager(t, f, config.Options{})
	if manager.Global() == nil {
		t.Fatal("Global failed")
	}

	if err := manager.SetAgentOverride("build", "local/main", "high"); err != nil {
		t.Fatalf("override build: %v", err)
	}
	tree := readJSONC(t, filepath.Join(f.configHome, "artemis.jsonc"))
	agents, _ := tree["agents"].(map[string]any)
	build, _ := agents["build"].(map[string]any)
	if build == nil || build["model"] != "local/main" || build["thoughtLevel"] != "high" {
		t.Errorf("the builtin override entry = %v, want model and thoughtLevel", build)
	}

	if err := manager.SetAgentOverride("solo", "local/small", ""); err != nil {
		t.Fatalf("override solo: %v", err)
	}
	tree = readJSONC(t, filepath.Join(f.configHome, "artemis.jsonc"))
	agents, _ = tree["agents"].(map[string]any)
	solo, _ := agents["solo"].(map[string]any)
	if solo == nil || solo["description"] != "Works alone" || solo["prompt"] != "Work alone." ||
		solo["model"] != "local/small" {
		t.Errorf("the inline override merged = %v, want the fields kept and the model added", solo)
	}

	if err := manager.SetAgentOverride("solo", "", ""); err != nil {
		t.Fatalf("clear solo: %v", err)
	}
	tree = readJSONC(t, filepath.Join(f.configHome, "artemis.jsonc"))
	agents, _ = tree["agents"].(map[string]any)
	solo, _ = agents["solo"].(map[string]any)
	if solo == nil || solo["model"] != nil {
		t.Errorf("the cleared model key survived: %v", solo)
	}
}

// An override must name a bare profile ID.
func TestSetAgentOverrideRefusesPathLikes(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	manager := newManager(t, f, config.Options{})
	for _, id := range []string{"", "ops/deploy", ".."} {
		if err := manager.SetAgentOverride(id, "m", ""); err == nil {
			t.Errorf("SetAgentOverride(%q) = nil, want an error", id)
		}
	}
}
