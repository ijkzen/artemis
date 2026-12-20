package clientcore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/ijkzen/artemis/protocol"
)

// SaveStateVersion is the on-disk document version this build writes and
// reads. Anything else fails closed, like the registry.
const SaveStateVersion = 1

// SaveState is where the user was, so the app reopens there: the active
// server, workspace, session, tab, and settings page. It is navigation only.
// There is deliberately no field for conversation content, drafts, or scroll
// positions — the server is the source of truth for those, and the client
// core persists none of them.
type SaveState struct {
	Server       string      `json:"server,omitempty"`
	Workspace    protocol.ID `json:"workspace,omitempty"`
	Session      protocol.ID `json:"session,omitempty"`
	Tab          string      `json:"tab,omitempty"`
	SettingsPage string      `json:"settingsPage,omitempty"`
}

// saveStateFile is the versioned on-disk document. Its key set is closed:
// anything else a future build adds gets a version bump, never a silent
// extra field.
type saveStateFile struct {
	Version int       `json:"version"`
	State   SaveState `json:"state"`
}

// SaveStateFile is the durable navigation save state. Writes are atomic:
// write a sibling temp file, fsync it, and rename it over the target. A
// failure anywhere before the rename leaves the previous file untouched.
type SaveStateFile struct {
	path string

	mu   sync.Mutex
	file saveStateFile
}

// OpenSaveState loads the save state at path, or starts empty when no file
// exists. A file this build does not understand is an error, not an empty
// state.
func OpenSaveState(path string) (*SaveStateFile, error) {
	file := &SaveStateFile{path: path, file: saveStateFile{Version: SaveStateVersion}}
	// The registry's sibling: create the file's home, so a first run on a
	// platform where nothing else created the config layout works.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("clientcore: create the save-state directory: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return file, nil
		}
		return nil, fmt.Errorf("clientcore: read save state: %w", err)
	}
	var document saveStateFile
	if err := json.Unmarshal(data, &document); err != nil {
		return nil, fmt.Errorf("clientcore: parse save state %s: %w", path, err)
	}
	if document.Version != SaveStateVersion {
		return nil, fmt.Errorf("clientcore: save state %s has version %d, this build reads %d",
			path, document.Version, SaveStateVersion)
	}
	file.file = document
	return file, nil
}

// State copies the saved navigation.
func (f *SaveStateFile) State() SaveState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.file.State
}

// Set replaces the saved navigation and writes the file atomically. It never
// leaves a half-written file: the previous state survives a failed write.
func (f *SaveStateFile) Set(state SaveState) error {
	f.mu.Lock()
	f.file = saveStateFile{Version: SaveStateVersion, State: state}
	err := f.writeLocked()
	f.mu.Unlock()
	return err
}

// writeLocked serializes the document and replaces the file atomically, the
// way the registry does.
func (f *SaveStateFile) writeLocked() error {
	data, err := json.MarshalIndent(f.file, "", "  ")
	if err != nil {
		return fmt.Errorf("clientcore: encode save state: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(f.path)
	tmp, err := os.CreateTemp(dir, ".savestate-*.tmp")
	if err != nil {
		return fmt.Errorf("clientcore: stage save state: %w", err)
	}
	staged := tmp.Name()
	defer func() { _ = os.Remove(staged) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("clientcore: write save state: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("clientcore: restrict save state: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("clientcore: sync save state: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("clientcore: close save state: %w", err)
	}
	if err := os.Rename(staged, f.path); err != nil {
		return fmt.Errorf("clientcore: replace save state: %w", err)
	}
	return nil
}
