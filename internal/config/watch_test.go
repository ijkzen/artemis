package config_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/config"
)

// watchTimeout is generous so the race-instrumented gate never flakes on a
// slow machine while still failing promptly when a notification is lost.
const watchTimeout = 10 * time.Second

func waitEvent(t *testing.T, events <-chan config.Event, match func(config.Event) bool) config.Event {
	t.Helper()
	deadline := time.After(watchTimeout)
	for {
		select {
		case event := <-events:
			if match == nil || match(event) {
				return event
			}
		case <-deadline:
			t.Fatal("timed out waiting for a config.updated event")
		}
	}
}

func expectNoEvent(t *testing.T, events <-chan config.Event, window time.Duration) {
	t.Helper()
	select {
	case event := <-events:
		t.Fatalf("unexpected config.updated event: %+v", event)
	case <-time.After(window):
	}
}

func hasDefinition(settings config.Settings, kind, id string) bool {
	for _, definition := range settings.Definitions {
		if string(definition.Kind) == kind && definition.ID == id {
			return true
		}
	}
	return false
}

// TestWatcherReloadsEditedGlobalConfig proves a plain edit of an existing
// global config file publishes a new revision without any manual refresh.
func TestWatcherReloadsEditedGlobalConfig(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	path := filepath.Join(f.configHome, "artemis.json")
	writeFile(t, path, `{"model":"local/one"}`)

	events := make(chan config.Event, 16)
	manager := newManager(t, f, config.Options{
		Debounce: 60 * time.Millisecond,
		Publish:  func(event config.Event) { events <- event },
	})
	if got := manager.Global().Settings.Model; got != "local/one" {
		t.Fatalf("initial model = %q, want local/one", got)
	}

	writeFile(t, path, `{"model":"local/two"}`)
	event := waitEvent(t, events, func(event config.Event) bool {
		return event.Scope == config.ScopeGlobal && event.WorkspaceRoot == ""
	})
	if !strings.HasPrefix(event.Revision, "cfg_") {
		t.Errorf("event revision = %q, want a cfg_ identifier", event.Revision)
	}
	if got := manager.Global().Settings.Model; got != "local/two" {
		t.Errorf("model = %q, want local/two", got)
	}
	expectNoEvent(t, events, 300*time.Millisecond)
}

// TestWatcherDetectsAtomicRenameSave proves the editor save shape (write a
// temp file in the same directory, then rename it over the target) is seen.
func TestWatcherDetectsAtomicRenameSave(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	path := filepath.Join(f.root, "artemis.json")
	writeFile(t, path, `{"defaultAgent":"build"}`)

	events := make(chan config.Event, 16)
	manager := newManager(t, f, config.Options{
		Debounce: 60 * time.Millisecond,
		Publish:  func(event config.Event) { events <- event },
	})
	manager.WatchWorkspace(f.root)
	if got := manager.Resolve(f.root).Settings.DefaultAgent; got != "build" {
		t.Fatalf("initial defaultAgent = %q, want build", got)
	}

	temp := filepath.Join(f.root, ".artemis-save.tmp")
	writeFile(t, temp, `{"defaultAgent":"plan"}`)
	if err := os.Rename(temp, path); err != nil {
		t.Fatalf("rename temp over config: %v", err)
	}
	event := waitEvent(t, events, func(event config.Event) bool {
		return event.WorkspaceRoot == f.root && event.Scope == config.ScopeProject
	})
	if !strings.HasPrefix(event.Revision, "cfg_") {
		t.Errorf("event revision = %q, want a cfg_ identifier", event.Revision)
	}
	if got := manager.Resolve(f.root).Settings.DefaultAgent; got != "plan" {
		t.Errorf("defaultAgent = %q, want plan", got)
	}
	expectNoEvent(t, events, 300*time.Millisecond)
}

// TestWatcherDetectsNewDefinitionAndSkillDirectories proves creating a new
// skill directory, a nested command directory, and an agent file under the
// watched definition trees each trigger an update.
func TestWatcherDetectsNewDefinitionAndSkillDirectories(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	events := make(chan config.Event, 32)
	manager := newManager(t, f, config.Options{
		Debounce: 60 * time.Millisecond,
		Publish:  func(event config.Event) { events <- event },
	})

	writeFile(t, filepath.Join(f.configHome, "skills", "fresh-skill", "SKILL.md"), "fresh skill body")
	waitEvent(t, events, func(event config.Event) bool {
		return event.Scope == config.ScopeGlobal && event.WorkspaceRoot == ""
	})
	if !hasDefinition(manager.Global().Settings, "skill", "fresh-skill") {
		t.Errorf("definitions = %+v, want skill:fresh-skill", manager.Global().Settings.Definitions)
	}

	writeFile(t, filepath.Join(f.configHome, "commands", "ops", "deploy.md"), "deploy body")
	waitEvent(t, events, func(event config.Event) bool {
		return event.Scope == config.ScopeGlobal && event.WorkspaceRoot == ""
	})
	if !hasDefinition(manager.Global().Settings, "command", "ops/deploy") {
		t.Errorf("definitions = %+v, want command:ops/deploy", manager.Global().Settings.Definitions)
	}

	writeFile(t, filepath.Join(f.configHome, "agents", "helper.md"), "helper body")
	waitEvent(t, events, func(event config.Event) bool {
		return event.Scope == config.ScopeGlobal && event.WorkspaceRoot == ""
	})
	if !hasDefinition(manager.Global().Settings, "agent", "helper") {
		t.Errorf("definitions = %+v, want agent:helper", manager.Global().Settings.Definitions)
	}
}

// TestWatcherDetectsRemovedSource proves deleting a watched config file and a
// definition file each publish the resulting resolution.
func TestWatcherDetectsRemovedSource(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	configPath := filepath.Join(f.configHome, "artemis.json")
	writeFile(t, configPath, `{"model":"local/present"}`)
	writeFile(t, filepath.Join(f.configHome, "agents", "helper.md"), "helper body")

	events := make(chan config.Event, 32)
	manager := newManager(t, f, config.Options{
		Debounce: 60 * time.Millisecond,
		Publish:  func(event config.Event) { events <- event },
	})
	if got := manager.Global().Settings.Model; got != "local/present" {
		t.Fatalf("initial model = %q, want local/present", got)
	}

	if err := os.Remove(configPath); err != nil {
		t.Fatalf("remove config: %v", err)
	}
	waitEvent(t, events, func(event config.Event) bool {
		return event.Scope == config.ScopeGlobal && event.WorkspaceRoot == ""
	})
	if got := manager.Global().Settings.Model; got == "local/present" {
		t.Errorf("model = %q, want the removed document to disappear", got)
	}

	if err := os.Remove(filepath.Join(f.configHome, "agents", "helper.md")); err != nil {
		t.Fatalf("remove agent: %v", err)
	}
	waitEvent(t, events, func(event config.Event) bool {
		return event.Scope == config.ScopeGlobal && event.WorkspaceRoot == ""
	})
	if hasDefinition(manager.Global().Settings, "agent", "helper") {
		t.Error("the removed agent survived the resolution")
	}
}

// TestWatcherProjectConfigRespectsTightening proves a live project config edit
// updates that project's own resolution and still cannot turn a global deny
// into an allow.
func TestWatcherProjectConfigRespectsTightening(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"permissions": {"rules": [{"action":"shell","resource":"*","effect":"deny"}]}
	}`)
	writeFile(t, filepath.Join(f.root, "artemis.json"), `{"defaultAgent":"build"}`)

	events := make(chan config.Event, 16)
	manager := newManager(t, f, config.Options{
		Debounce: 60 * time.Millisecond,
		Publish:  func(event config.Event) { events <- event },
	})
	manager.WatchWorkspace(f.root)
	if got := manager.Resolve(f.root).Settings.DefaultAgent; got != "build" {
		t.Fatalf("initial defaultAgent = %q, want build", got)
	}

	writeFile(t, filepath.Join(f.root, "artemis.json"), `{
		"defaultAgent": "plan",
		"permissions": {"rules": [{"action":"shell","resource":"*","effect":"allow"}]}
	}`)
	event := waitEvent(t, events, func(event config.Event) bool {
		return event.WorkspaceRoot == f.root && event.Scope == config.ScopeProject
	})
	if !strings.HasPrefix(event.Revision, "cfg_") {
		t.Errorf("event revision = %q, want a cfg_ identifier", event.Revision)
	}
	resolved := manager.Resolve(f.root)
	if got := resolved.Settings.DefaultAgent; got != "plan" {
		t.Errorf("defaultAgent = %q, want plan", got)
	}
	if hasRule(resolved.Settings.Permissions, "shell", "*", "allow") {
		t.Error("live project config widening turned a global deny into an allow")
	}
	if !hasRule(resolved.Settings.Permissions, "shell", "*", "deny") {
		t.Errorf("permissions = %+v, want the global shell deny preserved", resolved.Settings.Permissions)
	}
}

// TestWatcherCoalescesBurstToFinalContent proves rapid consecutive writes
// converge to the last written document and publish once.
func TestWatcherCoalescesBurstToFinalContent(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	path := filepath.Join(f.configHome, "artemis.json")
	writeFile(t, path, `{"model":"local/0"}`)

	events := make(chan config.Event, 16)
	manager := newManager(t, f, config.Options{
		Debounce: 150 * time.Millisecond,
		Publish:  func(event config.Event) { events <- event },
	})

	for i := 1; i <= 10; i++ {
		writeFile(t, path, `{"model":"local/`+strconv.Itoa(i)+`"}`)
	}
	waitEvent(t, events, func(event config.Event) bool {
		return event.Scope == config.ScopeGlobal && event.WorkspaceRoot == ""
	})
	if got := manager.Global().Settings.Model; got != "local/10" {
		t.Errorf("model = %q, want the last written document", got)
	}
	expectNoEvent(t, events, 400*time.Millisecond)
}

// TestWatcherNoSpuriousPublishOnUnchangedOrTempWrites proves rewrites that do
// not change the resolved content and temporary file noise publish nothing,
// while a real content change still publishes exactly once.
func TestWatcherNoSpuriousPublishOnUnchangedOrTempWrites(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	path := filepath.Join(f.configHome, "artemis.json")
	writeFile(t, path, `{"model":"local/same"}`)

	events := make(chan config.Event, 32)
	manager := newManager(t, f, config.Options{
		Debounce: 40 * time.Millisecond,
		Publish:  func(event config.Event) { events <- event },
	})
	manager.Global()

	for i := 0; i < 10; i++ {
		writeFile(t, path, `{"model":"local/same"}`)
		if i%3 == 0 {
			time.Sleep(15 * time.Millisecond)
		}
	}
	temp := filepath.Join(f.configHome, ".artemis-temp")
	for i := 0; i < 5; i++ {
		writeFile(t, temp, `{"model":"local/scratch"}`)
	}
	if err := os.Remove(temp); err != nil {
		t.Fatalf("remove temp file: %v", err)
	}
	expectNoEvent(t, events, 400*time.Millisecond)

	writeFile(t, path, `{"model":"local/changed"}`)
	waitEvent(t, events, func(event config.Event) bool {
		return event.Scope == config.ScopeGlobal && event.WorkspaceRoot == ""
	})
	if got := manager.Global().Settings.Model; got != "local/changed" {
		t.Errorf("model = %q, want local/changed", got)
	}
	expectNoEvent(t, events, 300*time.Millisecond)
}

// TestWatcherRecoversWhenWatchedTreeIsRecreated proves removing a watched
// definitions tree and creating a new one publishes both states.
func TestWatcherRecoversWhenWatchedTreeIsRecreated(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "skills", "old-skill", "SKILL.md"), "old body")

	events := make(chan config.Event, 32)
	manager := newManager(t, f, config.Options{
		Debounce: 60 * time.Millisecond,
		Publish:  func(event config.Event) { events <- event },
	})
	if !hasDefinition(manager.Global().Settings, "skill", "old-skill") {
		t.Fatalf("initial definitions = %+v, want skill:old-skill", manager.Global().Settings.Definitions)
	}

	if err := os.RemoveAll(filepath.Join(f.configHome, "skills")); err != nil {
		t.Fatalf("remove skills tree: %v", err)
	}
	waitEvent(t, events, func(event config.Event) bool {
		return event.Scope == config.ScopeGlobal && event.WorkspaceRoot == ""
	})
	if hasDefinition(manager.Global().Settings, "skill", "old-skill") {
		t.Error("the removed skill survived the resolution")
	}

	writeFile(t, filepath.Join(f.configHome, "skills", "new-skill", "SKILL.md"), "new body")
	waitEvent(t, events, func(event config.Event) bool {
		return event.Scope == config.ScopeGlobal && event.WorkspaceRoot == ""
	})
	if !hasDefinition(manager.Global().Settings, "skill", "new-skill") {
		t.Errorf("definitions = %+v, want skill:new-skill", manager.Global().Settings.Definitions)
	}
}

// TestWatcherWatchesWorkspaceRegisteredAfterStart proves a workspace added
// after the manager started gets event watches immediately rather than
// waiting for the reconcile fallback tick.
func TestWatcherWatchesWorkspaceRegisteredAfterStart(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	events := make(chan config.Event, 16)
	manager := newManager(t, f, config.Options{
		Debounce:          60 * time.Millisecond,
		ReconcileInterval: time.Hour,
		Publish:           func(event config.Event) { events <- event },
	})
	manager.WatchWorkspace(f.root)

	writeFile(t, filepath.Join(f.root, "artemis.json"), `{"defaultAgent":"plan"}`)
	waitEvent(t, events, func(event config.Event) bool {
		return event.WorkspaceRoot == f.root && event.Scope == config.ScopeProject
	})
	if got := manager.Resolve(f.root).Settings.DefaultAgent; got != "plan" {
		t.Errorf("defaultAgent = %q, want plan", got)
	}
}
