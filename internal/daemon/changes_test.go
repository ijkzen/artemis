package daemon_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
)

// mutateTracked rewrites the workspace's tracked.txt under the session
// directory and adds one extra file, so a turn has work to diff.
func mutateTracked(t *testing.T, dir, content, extra string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte(content), 0o644); err != nil {
		t.Fatalf("write tracked.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, extra), []byte("extra content\n"), 0o644); err != nil {
		t.Fatalf("write %s: %v", extra, err)
	}
}

// changesParams builds the list-changes parameters for a session and scope.
func changesParams(sessionID, scope string) protocol.ListSessionChangesParams {
	params := protocol.ListSessionChangesParams{ID: protocol.ID(sessionID)}
	if scope != "" {
		params.Scope = protocol.NewOptListSessionChangesScope(protocol.ListSessionChangesScope(scope))
	}
	return params
}

// changeByPath indexes one changes result by file path.
func changeByPath(t *testing.T, changes *protocol.SessionChanges) map[string]protocol.SessionChangesFile {
	t.Helper()
	out := map[string]protocol.SessionChangesFile{}
	for _, file := range changes.Files {
		if _, dup := out[file.Path]; dup {
			t.Fatalf("changes list %q twice", file.Path)
		}
		out[file.Path] = file
	}
	return out
}

func TestListSessionChangesReportsTheTurnsFiles(t *testing.T) {
	t.Parallel()

	env := newSnapshotEnv(t, fake.New(fake.Step{Deltas: []string{"answer"}}))
	env.runTurn(t, "hello")
	mutateTracked(t, env.session.Directory, "original\nchanged line\n", "new.txt")

	changes, err := env.handler.ListSessionChanges(context.Background(), changesParams(env.session.ID, ""))
	if err != nil {
		t.Fatalf("ListSessionChanges: %v", err)
	}
	byPath := changeByPath(t, changes)
	if len(byPath) != 2 {
		t.Fatalf("changes list %d files, want 2: %+v", len(byPath), changes.Files)
	}
	tracked := byPath["tracked.txt"]
	if tracked.Status != "modified" || tracked.Added != 1 || tracked.Removed != 0 ||
		!strings.Contains(tracked.Diff, "+changed line") {
		t.Errorf("tracked.txt = %+v, want modified +1/-0 with its diff", tracked)
	}
	if added := byPath["new.txt"]; added.Status != "added" || added.Added != 1 ||
		!strings.Contains(added.Diff, "+++ b/new.txt") {
		t.Errorf("new.txt = %+v, want an added file with its diff", added)
	}
	if !changes.BaseSnapshotID.Set || string(changes.BaseSnapshotID.Value) == "" {
		t.Errorf("baseSnapshotID is unset, want the turn's start snapshot")
	}
}

func TestListSessionChangesScopesDifferAfterASecondTurn(t *testing.T) {
	t.Parallel()

	env := newSnapshotEnv(t, fake.New(
		fake.Step{Deltas: []string{"first"}},
		fake.Step{Deltas: []string{"second"}},
	))
	env.runTurn(t, "first")
	mutateTracked(t, env.session.Directory, "turn one\n", "first.txt")
	env.runTurn(t, "again")
	mutateTracked(t, env.session.Directory, "turn one\nturn two\n", "second.txt")

	turn, err := env.handler.ListSessionChanges(context.Background(), changesParams(env.session.ID, "turn"))
	if err != nil {
		t.Fatalf("ListSessionChanges turn: %v", err)
	}
	turnFiles := changeByPath(t, turn)
	if len(turnFiles) != 2 {
		t.Fatalf("turn changes list %d files, want 2: %+v", len(turnFiles), turn.Files)
	}
	if tracked := turnFiles["tracked.txt"]; !strings.Contains(tracked.Diff, "+turn two") {
		t.Errorf("turn diff misses the second turn's change:\n%s", tracked.Diff)
	}
	if _, ok := turnFiles["first.txt"]; ok {
		t.Errorf("turn diff includes the first turn's new file")
	}
	if _, ok := turnFiles["second.txt"]; !ok {
		t.Errorf("turn diff misses the second turn's new file")
	}

	session, err := env.handler.ListSessionChanges(context.Background(), changesParams(env.session.ID, "session"))
	if err != nil {
		t.Fatalf("ListSessionChanges session: %v", err)
	}
	sessionFiles := changeByPath(t, session)
	if len(sessionFiles) != 3 {
		t.Fatalf("session changes list %d files, want 3: %+v", len(sessionFiles), session.Files)
	}
	if tracked := sessionFiles["tracked.txt"]; !strings.Contains(tracked.Diff, "-original") {
		t.Errorf("session diff should run from the first snapshot:\n%s", tracked.Diff)
	}
	if _, ok := sessionFiles["first.txt"]; !ok {
		t.Errorf("session diff misses the first turn's new file")
	}
	if turn.BaseSnapshotID.Set && session.BaseSnapshotID.Set &&
		turn.BaseSnapshotID.Value == session.BaseSnapshotID.Value {
		t.Errorf("both scopes use the same baseline snapshot %s", turn.BaseSnapshotID.Value)
	}
}

func TestListSessionChangesWithoutChangesIsEmpty(t *testing.T) {
	t.Parallel()

	env := newSnapshotEnv(t, fake.New(fake.Step{Deltas: []string{"answer"}}))
	env.runTurn(t, "hello")
	changes, err := env.handler.ListSessionChanges(context.Background(), changesParams(env.session.ID, ""))
	if err != nil {
		t.Fatalf("ListSessionChanges: %v", err)
	}
	if len(changes.Files) != 0 {
		t.Errorf("changes list %d files, want none: %+v", len(changes.Files), changes.Files)
	}
}

func TestListSessionChangesErrorGuards(t *testing.T) {
	t.Parallel()

	env := newSnapshotEnvAt(t, t.TempDir(), fake.New())
	_, err := env.handler.ListSessionChanges(context.Background(),
		changesParams(env.session.ID, ""))
	var api *apierr.Error
	if !errors.As(err, &api) || api.Status != 409 || api.Code != "snapshots_disabled" {
		t.Fatalf("ListSessionChanges outside Git = %v, want 409 snapshots_disabled", err)
	}

	if _, err := env.handler.ListSessionChanges(context.Background(),
		changesParams("ses_0192f3a0-7b1c-7d2e-8f3a-123456789abc", "")); !errors.As(err, &api) ||
		api.Status != 404 || api.Code != "session_not_found" {
		t.Fatalf("ListSessionChanges for a missing session = %v, want 404 session_not_found", err)
	}
}
