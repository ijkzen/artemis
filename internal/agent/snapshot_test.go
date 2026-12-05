package agent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

// firstStepSnapshot returns the first step-start snapshot ID the session
// recorded.
func firstStepSnapshot(t *testing.T, store *state.Store, sessionID string) string {
	t.Helper()
	for _, step := range readStepEvents(t, store, sessionID) {
		if step.start != nil && step.start.SnapshotID != "" {
			return step.start.SnapshotID
		}
	}
	t.Fatalf("session %s has no step-start snapshot", sessionID)
	return ""
}

// userMessageSeq returns the sequence of the message.created event for id.
func userMessageSeq(t *testing.T, store *state.Store, sessionID, id string) int64 {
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
	for _, event := range events {
		if event.Type != protocol.EventMessageCreated {
			continue
		}
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			t.Fatalf("decode message.created: %v", err)
		}
		if data.(*protocol.MessageCreatedData).MessageID == id {
			return event.Seq
		}
	}
	t.Fatalf("no message.created event for %s", id)
	return 0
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

func TestRevertStagesRestoresAndCommitsAtTheBoundary(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := gitWorkspace(t)
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	session := workspaceSession(t, store, root)

	model := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{writeCall("call_1", "one.txt", "one\n")}},
		fake.Step{Deltas: []string{"first done"}},
		fake.Step{ToolCalls: []provider.ToolCall{writeCall("call_2", "two.txt", "two\n")}},
		fake.Step{Deltas: []string{"second done"}},
		fake.Step{ToolCalls: []provider.ToolCall{writeCall("call_3", "three.txt", "three\n")}},
		fake.Step{Deltas: []string{"third done"}},
	)
	snapshots := newSnapshotManager(t)
	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.Snapshots = snapshots
	})

	promptSession(t, store, runtime, session, "first prompt")
	firstExecution := waitTerminalExecution(t, store, session.ID)
	_, secondUser, err := store.AdmitPrompt(ctx, session.ID,
		state.Prompt{Text: "second prompt", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	runtime.Wake(ctx, session.ID, session.WorkspaceID)
	waitExecutionAfter(t, store, session.ID, firstExecution.ID)

	// The first step of the second turn saw one.txt but not two.txt.
	boundarySeq := userMessageSeq(t, store, session.ID, secondUser.MessageID)
	var target string
	var boundaryMessages int
	for _, step := range readStepEvents(t, store, session.ID) {
		if step.seq > boundarySeq && step.start != nil && step.start.SnapshotID != "" {
			target = step.start.SnapshotID
			break
		}
	}
	if target == "" {
		t.Fatal("no step-start snapshot after the second prompt")
	}
	boundary, err := store.GetSnapshot(ctx, target)
	if err != nil {
		t.Fatalf("GetSnapshot: %v", err)
	}
	boundaryMessages = int(boundary.MessageOrd)
	if boundaryMessages != 4 {
		t.Fatalf("boundary ord = %d, want 4", boundaryMessages)
	}
	messagesBeforeStage, err := store.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(messagesBeforeStage) != 6 {
		t.Fatalf("messages before the stage = %d, want 6", len(messagesBeforeStage))
	}
	if _, err := os.Stat(filepath.Join(root, "two.txt")); err != nil {
		t.Fatalf("two.txt is missing before the revert: %v", err)
	}

	staged, err := runtime.StageRevert(ctx, session.ID, target)
	if err != nil {
		t.Fatalf("StageRevert: %v", err)
	}
	if staged.SnapshotID != target || staged.Step == 0 || len(staged.Files) != 1 ||
		staged.Files[0].Path != "two.txt" || staged.Files[0].Status != "deleted" {
		t.Errorf("staged revert = %+v, want two.txt deleted", staged)
	}
	if !strings.Contains(staged.Diff, "two.txt") {
		t.Errorf("staged diff does not name two.txt:\n%s", staged.Diff)
	}
	if _, err := os.Stat(filepath.Join(root, "two.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("two.txt survived the stage (%v)", err)
	}
	if _, err := os.Stat(filepath.Join(root, "one.txt")); err != nil {
		t.Errorf("one.txt was removed by the stage: %v", err)
	}
	// Stage only applies the file plan; projections stay until commit.
	afterStage, err := store.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(afterStage) != len(messagesBeforeStage) {
		t.Errorf("messages after stage = %d, want the unchanged %d", len(afterStage), len(messagesBeforeStage))
	}
	synced, err := store.SessionState(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionState: %v", err)
	}
	if synced.Revert == nil || synced.Revert.SnapshotID != target {
		t.Fatalf("sync revert = %+v, want the staged revert", synced.Revert)
	}

	if err := runtime.CommitRevert(ctx, session.ID, target); err != nil {
		t.Fatalf("CommitRevert: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "two.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("two.txt survived the commit (%v)", err)
	}
	afterCommit, err := store.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(afterCommit) != boundaryMessages {
		t.Errorf("messages after commit = %d, want the %d at the boundary", len(afterCommit), boundaryMessages)
	}
	if _, err := store.StagedRevert(ctx, session.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("staged revert after commit = %v, want ErrNotFound", err)
	}

	// A later turn can be staged and cleared: clear restores the files the
	// stage removed.
	previous := previousExecutionID(t, store, session.ID)
	_, thirdMessage, err := store.AdmitPrompt(ctx, session.ID,
		state.Prompt{Text: "third prompt", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt third: %v", err)
	}
	runtime.Wake(ctx, session.ID, session.WorkspaceID)
	waitExecutionAfter(t, store, session.ID, previous)
	if _, err := os.Stat(filepath.Join(root, "three.txt")); err != nil {
		t.Fatalf("three.txt is missing before the clear: %v", err)
	}
	thirdBoundarySeq := userMessageSeq(t, store, session.ID, thirdMessage.MessageID)
	thirdTarget := ""
	for _, step := range readStepEvents(t, store, session.ID) {
		if step.seq > thirdBoundarySeq && step.start != nil && step.start.SnapshotID != "" {
			thirdTarget = step.start.SnapshotID
			break
		}
	}
	if thirdTarget == "" {
		t.Fatal("no step-start snapshot after the third prompt")
	}
	if _, err := runtime.StageRevert(ctx, session.ID, thirdTarget); err != nil {
		t.Fatalf("StageRevert third turn: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "three.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("three.txt survived the third stage (%v)", err)
	}
	if err := runtime.ClearRevert(ctx, session.ID); err != nil {
		t.Fatalf("ClearRevert: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "three.txt")); err != nil {
		t.Errorf("clear did not restore three.txt: %v", err)
	}
	if _, err := store.StagedRevert(ctx, session.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("staged revert after clear = %v, want ErrNotFound", err)
	}
}

func TestRevertRefusesBusySessions(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := gitWorkspace(t)
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	session := workspaceSession(t, store, root)

	hold := make(chan struct{})
	model := fake.New(
		fake.Step{Deltas: []string{"answer"}},
		fake.Step{Hold: func(ctx context.Context) {
			select {
			case <-hold:
			case <-ctx.Done():
			}
		}},
	)
	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.Snapshots = newSnapshotManager(t)
	})
	promptSession(t, store, runtime, session, "first")
	waitTerminalExecution(t, store, session.ID)
	target := firstStepSnapshot(t, store, session.ID)

	promptSession(t, store, runtime, session, "second")
	deadline := time.Now().Add(10 * time.Second)
	for !runtime.Active(session.ID) {
		if time.Now().After(deadline) {
			t.Fatal("the second execution did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := runtime.StageRevert(ctx, session.ID, target); !errors.Is(err, agent.ErrSessionBusy) {
		t.Errorf("StageRevert while busy = %v, want ErrSessionBusy", err)
	}
	close(hold)
	runtime.Interrupt(session.ID)
	waitTerminalExecution(t, store, session.ID)
}

func TestRevertRefusesBoundariesCrossingACompaction(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := gitWorkspace(t)
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	session := workspaceSession(t, store, root)

	model := fake.New(
		fake.Step{Deltas: []string{"first answer"}},
		fake.Step{Deltas: []string{"second answer"}},
	)
	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.Snapshots = newSnapshotManager(t)
	})
	promptSession(t, store, runtime, session, "first prompt")
	firstExecution := waitTerminalExecution(t, store, session.ID)
	target := firstStepSnapshot(t, store, session.ID)
	_, secondUser, err := store.AdmitPrompt(ctx, session.ID,
		state.Prompt{Text: "second prompt", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	runtime.Wake(ctx, session.ID, session.WorkspaceID)
	waitExecutionAfter(t, store, session.ID, firstExecution.ID)

	messages, err := store.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(messages) < 3 {
		t.Fatalf("messages = %d, want at least 3", len(messages))
	}
	if _, err := store.AppendCompaction(ctx, session.ID, state.CompactionInput{
		Agent:                      agent.CompactionAgentID,
		Trigger:                    protocol.CompactionTriggerManual,
		Summary:                    "## Objective\nKeep going.\n",
		FirstKeptMessageID:         secondUser.MessageID,
		SummarizedThroughMessageID: messages[1].ID,
		BeforeTokens:               100,
		AfterTokens:                10,
	}); err != nil {
		t.Fatalf("AppendCompaction: %v", err)
	}
	if _, err := runtime.StageRevert(ctx, session.ID, target); !errors.Is(err, agent.ErrRevertCrossesCompaction) {
		t.Errorf("StageRevert across a compaction = %v, want ErrRevertCrossesCompaction", err)
	}
}

func TestRevertRefusesWithAnActiveChildCreatedAfterTheBoundary(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := gitWorkspace(t)
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	session := workspaceSession(t, store, root)

	runtime := startRuntime(t, store, fake.New(), func(opts *agent.Options) {
		opts.Snapshots = newSnapshotManager(t)
	})
	promptSession(t, store, runtime, session, "first")
	waitTerminalExecution(t, store, session.ID)
	target := firstStepSnapshot(t, store, session.ID)

	child, err := store.CreateChildSession(ctx, session.ID, "child", "")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	if _, _, err := store.AdmitPrompt(ctx, child.ID,
		state.Prompt{Text: "child work", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt child: %v", err)
	}
	if _, err := runtime.StageRevert(ctx, session.ID, target); !errors.Is(err, agent.ErrActiveChildren) {
		t.Errorf("StageRevert with an active child = %v, want ErrActiveChildren", err)
	}
}

// waitExecutionAfter waits for a terminal execution that is not previous.
func waitExecutionAfter(t *testing.T, store *state.Store, sessionID, previous string) *state.Execution {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(10 * time.Second)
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

// previousExecutionID returns the latest execution ID, or "".
func previousExecutionID(t *testing.T, store *state.Store, sessionID string) string {
	t.Helper()
	latest, err := store.LatestExecution(context.Background(), sessionID)
	if err != nil {
		return ""
	}
	return latest.ID
}
