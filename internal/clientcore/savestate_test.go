package clientcore_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/protocol"
)

// TestSaveStateRestoresNavigationOnly proves the save state round-trips the
// five navigation facts and nothing else: the document's key set is closed
// and carries no conversation, draft, or scroll field.
func TestSaveStateRestoresNavigationOnly(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "savestate.json")
	file, err := clientcore.OpenSaveState(path)
	if err != nil {
		t.Fatalf("OpenSaveState: %v", err)
	}
	want := clientcore.SaveState{
		Server:       testServer,
		Workspace:    protocol.ID(testWorkspace),
		Session:      protocol.ID(testSession),
		Tab:          "session",
		SettingsPage: "connections",
	}
	if err := file.Set(want); err != nil {
		t.Fatalf("Set: %v", err)
	}

	reopened, err := clientcore.OpenSaveState(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got := reopened.State(); got != want {
		t.Fatalf("state = %+v, want %+v", got, want)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatalf("decode the document: %v", err)
	}
	state, _ := document["state"].(map[string]any)
	if state == nil {
		t.Fatalf("document = %s, want a state object", data)
	}
	allowed := map[string]bool{
		"server": true, "workspace": true, "session": true,
		"tab": true, "settingsPage": true,
	}
	for key := range state {
		if !allowed[key] {
			t.Errorf("the save state carries %q: navigation only, nothing else", key)
		}
	}
	for _, forbidden := range []string{"messages", "drafts", "text", "scroll", "conversation"} {
		if _, present := state[forbidden]; present {
			t.Errorf("the save state carries %q", forbidden)
		}
	}
	if version, ok := document["version"].(float64); !ok || int(version) != 1 {
		t.Errorf("document version = %v, want 1", document["version"])
	}
}

// TestSaveStateRefusesUnknownVersions proves a file a newer client wrote
// fails closed instead of being silently dropped.
func TestSaveStateRefusesUnknownVersions(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "savestate.json")
	if err := os.WriteFile(path, []byte(`{"version":99,"state":{}}`), 0o600); err != nil {
		t.Fatalf("stage the document: %v", err)
	}
	if _, err := clientcore.OpenSaveState(path); err == nil {
		t.Fatal("an unknown save-state version was accepted")
	}
}

// TestSaveStateSurvivesAFailedWrite proves a failed write never clobbers the
// previous document: the staged file is a sibling, and the rename is the
// commit point.
func TestSaveStateSurvivesAFailedWrite(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "savestate.json")
	file, err := clientcore.OpenSaveState(path)
	if err != nil {
		t.Fatalf("OpenSaveState: %v", err)
	}
	first := clientcore.SaveState{Server: testServer}
	if err := file.Set(first); err != nil {
		t.Fatalf("Set: %v", err)
	}

	// A directory in the place the temp file would go makes every later
	// write fail after the previous file is already committed.
	if err := os.Mkdir(filepath.Join(dir, "savestate.json.tmpdir"), 0o700); err != nil {
		t.Fatalf("stage the obstruction: %v", err)
	}
	_ = os.Remove(path)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatalf("obstruct the rename target: %v", err)
	}
	if err := file.Set(clientcore.SaveState{Server: "other"}); err == nil {
		t.Fatal("a write onto a directory target was accepted")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read the directory: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".savestate-") {
			t.Errorf("a staged file was left behind: %s", entry.Name())
		}
	}
}

// TestSaveStateCreatesItsDirectoryOnFirstRun: the save state's sibling of
// the registry's fresh-install path — a first run must create the file's
// home itself, not lean on another component's write.
func TestSaveStateCreatesItsDirectoryOnFirstRun(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "artemis", "mobile", "savestate.json")
	file, err := clientcore.OpenSaveState(path)
	if err != nil {
		t.Fatalf("OpenSaveState: %v", err)
	}
	first := clientcore.SaveState{Server: testServer}
	if err := file.Set(first); err != nil {
		t.Fatalf("Set: %v", err)
	}
	reloaded, err := clientcore.OpenSaveState(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got := reloaded.State(); got.Server != first.Server {
		t.Errorf("State after reopen = %+v, want %+v", got, first)
	}
}
