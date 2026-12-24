package daemon_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/snapshot"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// snapshotEnv is a handler over one store, runtime, and Git workspace.
type snapshotEnv struct {
	store   *state.Store
	runtime *agent.Runtime
	handler *daemon.Handler
	session *state.Session
}

// gitRepo initializes a repository with one committed file.
func gitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "--quiet")
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("original\n"), 0o644); err != nil {
		t.Fatalf("write tracked file: %v", err)
	}
	runGit(t, dir, "add", "tracked.txt")
	runGit(t, dir, "commit", "--quiet", "-m", "initial")
	return dir
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// newSnapshotEnv builds a started runtime and handler over a Git workspace.
func newSnapshotEnv(t *testing.T, model *fake.Provider) *snapshotEnv {
	t.Helper()
	return newSnapshotEnvAt(t, gitRepo(t), model)
}

// newSnapshotEnvAt builds a started runtime and handler over root.
func newSnapshotEnvAt(t *testing.T, root string, model *fake.Provider) *snapshotEnv {
	t.Helper()
	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, root)
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	manager, err := snapshot.New(snapshot.Options{
		Dir:    t.TempDir(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("snapshot.New: %v", err)
	}
	runtime := agent.New(store, agent.Options{
		Provider:   model,
		Snapshots:  manager,
		RetryDelay: func(int) time.Duration { return time.Millisecond },
	})
	runtime.Start(ctx)
	t.Cleanup(func() { _ = runtime.Shutdown(context.Background()) })
	handler := daemon.NewHandler(store, protocol.Meta{}, nil, runtime, nil, false)
	return &snapshotEnv{store: store, runtime: runtime, handler: handler, session: session}
}

// runTurn admits one prompt and waits for a new terminal execution and for the
// runtime to release the session's actor.
func (e *snapshotEnv) runTurn(t *testing.T, text string) {
	t.Helper()
	ctx := context.Background()
	previous := ""
	if latest, err := e.store.LatestExecution(ctx, e.session.ID); err == nil {
		previous = latest.ID
	}
	if _, _, err := e.store.AdmitPrompt(ctx, e.session.ID,
		state.Prompt{Text: text, Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	e.runtime.Wake(ctx, e.session.ID, e.session.WorkspaceID)
	// Git snapshots and the race detector make a Windows CI turn slower than
	// a local one; give the turn room to finish.
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		latest, err := e.store.LatestExecution(ctx, e.session.ID)
		if err == nil && latest.ID != previous && latest.Status != protocol.ExecutionStatusRunning &&
			!e.runtime.Active(e.session.ID) {
			if latest.Status != protocol.ExecutionStatusSucceeded {
				t.Fatalf("execution = %+v, want succeeded", latest)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the turn did not finish")
}
