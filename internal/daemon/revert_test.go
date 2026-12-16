package daemon_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/snapshot"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// revertEnv is a handler over one store, runtime, and Git workspace.
type revertEnv struct {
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

// newRevertEnv builds a started runtime and handler over a Git workspace.
func newRevertEnv(t *testing.T, model *fake.Provider) *revertEnv {
	t.Helper()
	return newRevertEnvAt(t, gitRepo(t), model)
}

// newRevertEnvAt builds a started runtime and handler over root.
func newRevertEnvAt(t *testing.T, root string, model *fake.Provider) *revertEnv {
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
	return &revertEnv{store: store, runtime: runtime, handler: handler, session: session}
}

// runTurn admits one prompt and waits for a new terminal execution, and for
// the runtime to release the session: the execution row can turn terminal a
// moment before the reverts' busy gate opens.
func (e *revertEnv) runTurn(t *testing.T, text string) {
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

// stepSnapshotID returns the oldest step-start snapshot of the session.
func (e *revertEnv) stepSnapshotID(t *testing.T) string {
	t.Helper()
	snapshots, err := e.store.ListSnapshots(context.Background(), e.session.ID)
	if err != nil {
		t.Fatalf("ListSnapshots: %v", err)
	}
	for _, snap := range snapshots {
		if snap.Kind == state.SnapshotKindStepStart {
			return snap.ID
		}
	}
	t.Fatal("the session has no step-start snapshot")
	return ""
}

func stageParams(sessionID string) protocol.StageRevertParams {
	return protocol.StageRevertParams{ID: protocol.ID(sessionID)}
}

func TestStageCommitAndClearRevertOverTheHandler(t *testing.T) {
	t.Parallel()

	env := newRevertEnv(t, fake.New(fake.Step{Deltas: []string{"answer"}}))
	env.runTurn(t, "hello")
	target := env.stepSnapshotID(t)

	revert, err := env.handler.StageRevert(context.Background(),
		&protocol.RevertRequest{SnapshotID: protocol.ID(target)}, stageParams(env.session.ID))
	if err != nil {
		t.Fatalf("StageRevert: %v", err)
	}
	if string(revert.SnapshotID) != target || revert.Step != 1 {
		t.Errorf("revert = %+v, want snapshot %s at step 1", revert, target)
	}

	sync, err := env.handler.GetSessionSync(context.Background(),
		protocol.GetSessionSyncParams{ID: protocol.ID(env.session.ID)})
	if err != nil {
		t.Fatalf("GetSessionSync: %v", err)
	}
	staged, ok := sync.Revert.Get()
	if !ok || string(staged.SnapshotID) != target {
		t.Fatalf("sync revert = %+v/%v, want the staged revert", staged, ok)
	}
	messages, err := env.store.ListMessages(context.Background(), env.session.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(messages) != 2 {
		t.Fatalf("messages after stage = %d, want 2", len(messages))
	}

	if err := env.handler.CommitRevert(context.Background(),
		&protocol.RevertRequest{SnapshotID: protocol.ID(target)}, protocol.CommitRevertParams{ID: protocol.ID(env.session.ID)}); err != nil {
		t.Fatalf("CommitRevert: %v", err)
	}
	messages, err = env.store.ListMessages(context.Background(), env.session.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(messages) != 1 || messages[0].Role != protocol.MessageRoleUser {
		t.Errorf("messages after commit = %+v, want only the boundary prompt", messages)
	}
	if _, err := env.store.StagedRevert(context.Background(), env.session.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("staged revert after commit = %v, want ErrNotFound", err)
	}

	// Clear is safe with nothing staged.
	if err := env.handler.ClearRevert(context.Background(),
		protocol.ClearRevertParams{ID: protocol.ID(env.session.ID)}); err != nil {
		t.Fatalf("ClearRevert with nothing staged: %v", err)
	}

	// Stage the same boundary again and clear it.
	if _, err := env.handler.StageRevert(context.Background(),
		&protocol.RevertRequest{SnapshotID: protocol.ID(target)}, stageParams(env.session.ID)); err != nil {
		t.Fatalf("StageRevert again: %v", err)
	}
	if err := env.handler.ClearRevert(context.Background(),
		protocol.ClearRevertParams{ID: protocol.ID(env.session.ID)}); err != nil {
		t.Fatalf("ClearRevert: %v", err)
	}
	if _, err := env.store.StagedRevert(context.Background(), env.session.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("staged revert after clear = %v, want ErrNotFound", err)
	}
}

func TestStageRevertWhileBusyReturnsConflict(t *testing.T) {
	t.Parallel()

	hold := make(chan struct{})
	env := newRevertEnv(t, fake.New(
		fake.Step{Deltas: []string{"first"}},
		fake.Step{Hold: func(ctx context.Context) {
			select {
			case <-hold:
			case <-ctx.Done():
			}
		}},
	))
	env.runTurn(t, "first")
	target := env.stepSnapshotID(t)

	if _, _, err := env.store.AdmitPrompt(context.Background(), env.session.ID,
		state.Prompt{Text: "second", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	env.runtime.Wake(context.Background(), env.session.ID, env.session.WorkspaceID)
	deadline := time.Now().Add(10 * time.Second)
	for !env.runtime.Active(env.session.ID) {
		if time.Now().After(deadline) {
			t.Fatal("the second execution did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
	ctx := context.Background()
	_, err := env.handler.StageRevert(ctx,
		&protocol.RevertRequest{SnapshotID: protocol.ID(target)}, stageParams(env.session.ID))
	var api *apierr.Error
	if !errors.As(err, &api) {
		t.Fatalf("StageRevert while busy = %v, want an API error", err)
	}
	if api.Status != 409 || api.Code != "busy" {
		t.Errorf("busy error = %d %s, want 409 busy", api.Status, api.Code)
	}
	close(hold)
	env.runtime.Interrupt(env.session.ID)
}

func TestCommitRevertWithNothingStagedReturnsConflict(t *testing.T) {
	t.Parallel()

	env := newRevertEnv(t, fake.New())
	err := env.handler.CommitRevert(context.Background(),
		&protocol.RevertRequest{SnapshotID: protocol.ID("snp_0192f3a0-7b1c-7d2e-8f3a-123456789abc")},
		protocol.CommitRevertParams{ID: protocol.ID(env.session.ID)})
	var api *apierr.Error
	if !errors.As(err, &api) || api.Status != 409 || api.Code != "revert_not_staged" {
		t.Fatalf("CommitRevert with nothing staged = %v, want 409 revert_not_staged", err)
	}
}

func TestStageRevertBoundaryGuardsReturnConflict(t *testing.T) {
	t.Parallel()

	t.Run("crossing compaction", func(t *testing.T) {
		t.Parallel()
		env := newRevertEnv(t, fake.New(
			fake.Step{Deltas: []string{"first"}},
			fake.Step{Deltas: []string{"second"}},
		))
		env.runTurn(t, "first")
		target := env.stepSnapshotID(t)
		env.runTurn(t, "second")
		messages, err := env.store.ListMessages(context.Background(), env.session.ID)
		if err != nil {
			t.Fatalf("ListMessages: %v", err)
		}
		if len(messages) != 4 {
			t.Fatalf("messages = %d, want 4", len(messages))
		}
		if _, err := env.store.AppendCompaction(context.Background(), env.session.ID, state.CompactionInput{
			Agent:                      agent.CompactionAgentID,
			Trigger:                    protocol.CompactionTriggerManual,
			Summary:                    "## Objective\nKeep going.\n",
			FirstKeptMessageID:         messages[2].ID,
			SummarizedThroughMessageID: messages[1].ID,
			BeforeTokens:               100,
			AfterTokens:                10,
		}); err != nil {
			t.Fatalf("AppendCompaction: %v", err)
		}
		_, err = env.handler.StageRevert(context.Background(),
			&protocol.RevertRequest{SnapshotID: protocol.ID(target)}, stageParams(env.session.ID))
		var api *apierr.Error
		if !errors.As(err, &api) || api.Status != 409 || api.Code != "crossing_compaction" {
			t.Fatalf("StageRevert across a compaction = %v, want 409 crossing_compaction", err)
		}
	})

	t.Run("active children", func(t *testing.T) {
		t.Parallel()
		env := newRevertEnv(t, fake.New())
		env.runTurn(t, "first")
		target := env.stepSnapshotID(t)
		child, err := env.store.CreateChildSession(context.Background(), env.session.ID, "child", "")
		if err != nil {
			t.Fatalf("CreateChildSession: %v", err)
		}
		if _, _, err := env.store.AdmitPrompt(context.Background(), child.ID,
			state.Prompt{Text: "child work", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
			t.Fatalf("AdmitPrompt: %v", err)
		}
		_, err = env.handler.StageRevert(context.Background(),
			&protocol.RevertRequest{SnapshotID: protocol.ID(target)}, stageParams(env.session.ID))
		var api *apierr.Error
		if !errors.As(err, &api) || api.Status != 409 || api.Code != "active_children" {
			t.Fatalf("StageRevert with an active child = %v, want 409 active_children", err)
		}
	})
}

func TestStageRevertOutsideGitReturnsSnapshotsDisabled(t *testing.T) {
	t.Parallel()

	env := newRevertEnvAt(t, t.TempDir(), fake.New())
	_, err := env.handler.StageRevert(context.Background(),
		&protocol.RevertRequest{SnapshotID: protocol.ID("snp_0192f3a0-7b1c-7d2e-8f3a-123456789abc")},
		stageParams(env.session.ID))
	var api *apierr.Error
	if !errors.As(err, &api) || api.Status != 409 || api.Code != "snapshots_disabled" {
		t.Fatalf("StageRevert outside Git = %v, want 409 snapshots_disabled", err)
	}
}
