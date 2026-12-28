package agent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/snapshot"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// gitCommand runs one git command in dir and returns its trimmed output.
func gitCommand(t *testing.T, dir string, args ...string) string {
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

// gitWorkspace initializes a repository with one committed tracked file.
func gitWorkspace(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitCommand(t, dir, "init", "--quiet")
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("original\n"), 0o644); err != nil {
		t.Fatalf("write tracked file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("ignored.txt\n"), 0o644); err != nil {
		t.Fatalf("write .gitignore: %v", err)
	}
	gitCommand(t, dir, "add", "tracked.txt", ".gitignore")
	gitCommand(t, dir, "commit", "--quiet", "-m", "initial")
	return dir
}

// newSnapshotManager returns a manager whose snapshots live in a temp dir.
func newSnapshotManager(t *testing.T) *snapshot.Manager {
	t.Helper()
	manager, err := snapshot.New(snapshot.Options{
		Dir:    t.TempDir(),
		Logger: slog.New(slog.NewTextHandler(&lockedWriter{}, nil)),
	})
	if err != nil {
		t.Fatalf("snapshot.New: %v", err)
	}
	return manager
}

// lockedWriter is a concurrent-safe log sink.
type lockedWriter struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *lockedWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// writeCall builds one model tool call that writes path.
func writeCall(id, path, content string) provider.ToolCall {
	input, err := json.Marshal(map[string]string{"path": path, "content": content})
	if err != nil {
		panic(err)
	}
	return provider.ToolCall{ID: id, Name: "write", Input: string(input)}
}

// workspaceSession registers a workspace at root and creates one session.
func workspaceSession(t *testing.T, store *state.Store, root string) *state.Session {
	t.Helper()
	workspace, err := store.RegisterWorkspace(context.Background(), root)
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(context.Background(), workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return session
}

// stepEvent is one decoded step boundary.
type stepEvent struct {
	seq   int64
	start *protocol.StepStartedData
	end   *protocol.StepEndedData
}

// readStepEvents returns the session's step events in sequence order.
func readStepEvents(t *testing.T, store *state.Store, sessionID string) []stepEvent {
	t.Helper()
	ctx := context.Background()
	watermark, err := store.Watermark(ctx, sessionID)
	if err != nil {
		t.Fatalf("Watermark: %v", err)
	}
	events, err := store.ReadEvents(ctx, sessionID, 0, watermark, 10_000)
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	var steps []stepEvent
	for _, event := range events {
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			t.Fatalf("decode %s: %v", event.Type, err)
		}
		switch typed := data.(type) {
		case *protocol.StepStartedData:
			steps = append(steps, stepEvent{seq: event.Seq, start: typed})
		case *protocol.StepEndedData:
			steps = append(steps, stepEvent{seq: event.Seq, end: typed})
		}
	}
	return steps
}

func TestStepsRecordStartAndEndSnapshotsWithoutTouchingTheUserRepository(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := gitWorkspace(t)
	head := gitCommand(t, root, "rev-parse", "HEAD")
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	session := workspaceSession(t, store, root)

	model := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{writeCall("call_1", "new.txt", "hello\n")}},
		fake.Step{Deltas: []string{"done"}},
	)
	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.Snapshots = newSnapshotManager(t)
		opts.Harness.VerifyEditGuard = boolPtr(false)
	})
	promptSession(t, store, runtime, session, "create a file")
	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", execution)
	}

	steps := readStepEvents(t, store, session.ID)
	var seenStart, seenEnd int
	for _, step := range steps {
		if step.start != nil {
			seenStart++
			if !protocol.ValidID(step.start.SnapshotID) || !strings.HasPrefix(step.start.SnapshotID, protocol.PrefixSnapshot) {
				t.Errorf("step %d start snapshot ID = %q, want an snp_ UUIDv7", step.start.Step, step.start.SnapshotID)
			}
			if step.start.SnapshotTreeID == "" {
				t.Errorf("step %d start snapshot has no tree ID", step.start.Step)
			}
		}
		if step.end != nil {
			seenEnd++
			if !protocol.ValidID(step.end.SnapshotID) {
				t.Errorf("step %d end snapshot ID = %q, want an snp_ UUIDv7", step.end.Step, step.end.SnapshotID)
			}
			if step.end.SnapshotTreeID == "" {
				t.Errorf("step %d end snapshot has no tree ID", step.end.Step)
			}
		}
	}
	if seenStart != 2 || seenEnd != 2 {
		t.Fatalf("step events = %d starts, %d ends; want two steps", seenStart, seenEnd)
	}
	if steps[0].start.SnapshotID == steps[1].end.SnapshotID {
		t.Error("the first step's start and end snapshots share an ID")
	}
	wantFile := protocol.SnapshotFileData{Path: "new.txt", Status: "added"}
	if len(steps[1].end.SnapshotFiles) != 1 || steps[1].end.SnapshotFiles[0] != wantFile {
		t.Errorf("first step files = %+v, want [%+v]", steps[1].end.SnapshotFiles, wantFile)
	}
	if len(steps[3].end.SnapshotFiles) != 0 {
		t.Errorf("second step files = %+v, want none", steps[3].end.SnapshotFiles)
	}

	if staged := gitCommand(t, root, "diff", "--cached", "--name-only"); staged != "" {
		t.Errorf("the user's index changed: %q", staged)
	}
	if got := gitCommand(t, root, "rev-parse", "HEAD"); got != head {
		t.Errorf("user HEAD = %q, want %q", got, head)
	}
	if refs := gitCommand(t, root, "for-each-ref", "refs/snapshots"); refs != "" {
		t.Errorf("the user's repository gained snapshot refs: %q", refs)
	}
}

func TestNonGitSessionRunsWithSnapshotsDisabled(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	session := workspaceSession(t, store, t.TempDir())
	logs := &lockedWriter{}
	runtime := startRuntime(t, store, fake.New(), func(opts *agent.Options) {
		opts.Logger = slog.New(slog.NewTextHandler(logs, nil))
		opts.Snapshots = newSnapshotManager(t)
	})
	promptSession(t, store, runtime, session, "say hello")
	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want the session to keep running", execution)
	}
	for _, step := range readStepEvents(t, store, session.ID) {
		if step.start != nil && step.start.SnapshotID != "" {
			t.Errorf("non-Git step start carries snapshot %q", step.start.SnapshotID)
		}
		if step.end != nil && step.end.SnapshotID != "" {
			t.Errorf("non-Git step end carries snapshot %q", step.end.SnapshotID)
		}
	}
	if !strings.Contains(logs.String(), "snapshots disabled") {
		t.Errorf("no disabled-snapshots diagnostic was logged:\n%s", logs.String())
	}
}

// Legacy revert_json is inert compatibility data: it never blocks execution,
// directory moves, or manual compaction, and step snapshots keep being captured.
func TestLegacyStagedRevertDoesNotBlockExecutionMoveOrCompaction(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := gitWorkspace(t)
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	session := workspaceSession(t, store, root)
	seedCompactionTurn(t, store, session.ID, "seed question one", "seed answer one")
	seedCompactionTurn(t, store, session.ID, "seed question two", "seed answer two")

	legacy := state.StagedRevert{
		SnapshotID:         protocol.NewID(protocol.PrefixSnapshot),
		Step:               1,
		TargetTreeID:       strings.Repeat("1", 40),
		OriginalSnapshotID: protocol.NewID(protocol.PrefixSnapshot),
		OriginalTreeID:     strings.Repeat("2", 40),
	}
	rawLegacy, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB.ExecContext(ctx,
		`UPDATE sessions SET revert_json = ? WHERE id = ?`, string(rawLegacy), session.ID); err != nil {
		t.Fatalf("seed legacy revert_json: %v", err)
	}

	model := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{writeCall("call_keep_1", "after.txt", "kept\n")}},
		fake.Step{Deltas: []string{"first done"}},
		fake.Step{ToolCalls: []provider.ToolCall{writeCall("call_keep_2", "after-move.txt", "moved\n")}},
		fake.Step{Deltas: []string{"second done"}},
		fake.Step{Deltas: []string{summaryWithHeadings("legacy revert is inert")}},
	)
	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.Snapshots = newSnapshotManager(t)
		opts.CompactionKeepTokens = 5
		opts.Harness.VerifyEditGuard = boolPtr(false)
	})

	promptSession(t, store, runtime, session, "write after.txt")
	firstExec := waitTerminalExecution(t, store, session.ID)
	waitAgentSessionIdle(t, runtime, session.ID)
	if firstExec.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("first execution = %+v, want succeeded", firstExec)
	}
	if data, err := os.ReadFile(filepath.Join(root, "after.txt")); err != nil || string(data) != "kept\n" {
		t.Fatalf("after.txt = %q, %v; legacy staged revert must not roll back files", data, err)
	}
	snapshotsBefore, err := store.ListSnapshots(ctx, session.ID)
	if err != nil || len(snapshotsBefore) < 4 {
		t.Fatalf("snapshots after first turn = %d, %v; want start/end step snapshots", len(snapshotsBefore), err)
	}

	dest := gitWorkspace(t)
	moved, err := store.MoveSessionDirectory(ctx, session.ID, dest)
	if err != nil || moved.Directory != dest {
		t.Fatalf("MoveSessionDirectory with legacy staged revert = %+v, %v; want %s", moved, err, dest)
	}

	promptSession(t, store, runtime, session, "write after-move.txt in the new directory")
	waitExecutionAfter(t, store, session.ID, firstExec.ID)
	waitAgentSessionIdle(t, runtime, session.ID)
	if data, err := os.ReadFile(filepath.Join(dest, "after-move.txt")); err != nil || string(data) != "moved\n" {
		t.Fatalf("after-move.txt = %q, %v; execution after move failed", data, err)
	}
	steps := readStepEvents(t, store, session.ID)
	lastStep := steps[len(steps)-1]
	if lastStep.end == nil || lastStep.end.SnapshotID == "" || lastStep.end.SnapshotTreeID == "" {
		t.Errorf("last step after move lacks end snapshot: %+v", lastStep)
	}

	record, err := runtime.CompactSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("CompactSession with legacy staged revert: %v", err)
	}
	if record.Summary == "" {
		t.Fatal("CompactSession stored an empty summary")
	}
	stillThere, err := store.StagedRevert(ctx, session.ID)
	if err != nil || stillThere.SnapshotID != legacy.SnapshotID {
		t.Errorf("legacy revert_json after execution/move/compaction = %+v, %v; want preserved", stillThere, err)
	}
}

func waitAgentSessionIdle(t *testing.T, runtime *agent.Runtime, sessionID string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for runtime.Active(sessionID) {
		if time.Now().After(deadline) {
			t.Fatalf("session %s actor stayed active", sessionID)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// waitExecutionAfter waits for a terminal execution that is not previous.
func waitExecutionAfter(t *testing.T, store *state.Store, sessionID, previous string) *state.Execution {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		latest, err := store.LatestExecution(ctx, sessionID)
		if err == nil && latest.ID != previous && latest.Status != protocol.ExecutionStatusRunning {
			return latest
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for a new execution in %s", sessionID)
	return nil
}
