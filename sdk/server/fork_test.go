package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"iter"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

func TestForkCopiesTheHistoryIntoAnIndependentRoot(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	models := fake.New(
		fake.Step{Deltas: []string{"first answer"}},
		fake.Step{Deltas: []string{"second answer"}},
	)
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: models})
	workspace, session := workspaceAndSession(t, client)
	for _, question := range []string{"first question", "second question"} {
		if _, err := client.Run(ctx, session.ID, question, sdk.RunOptions{}); err != nil {
			t.Fatalf("Run(%q): %v", question, err)
		}
	}
	if _, err := client.RenameSession(ctx, session.ID, "fork source"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}

	fork, err := client.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	if fork.ID == session.ID || !strings.HasPrefix(string(fork.ID), protocol.PrefixSession) {
		t.Fatalf("fork ID = %q, want a fresh ses_ ID", fork.ID)
	}
	if fork.WorkspaceID != workspace.ID || fork.Directory != session.Directory ||
		fork.Title != "fork source" || fork.Status != protocol.SessionStatusIdle {
		t.Errorf("fork = %+v, want an idle copy of %+v", *fork, *session)
	}
	if fork.ParentID.IsSet() {
		t.Errorf("fork parentID = %+v, want none: a fork is a root session", fork.ParentID)
	}

	sourceLog := durableEvents(readLog(t, ctx, client, session.ID, 0))
	forkLog := readLog(t, ctx, client, fork.ID, 0)
	durableFork := durableEvents(forkLog)
	if len(durableFork) != len(sourceLog) {
		t.Fatalf("fork log has %d durable events, want the source's %d", len(durableFork), len(sourceLog))
	}
	first := durableFork[0]
	if first.Type != protocol.EventSessionForked || first.Durable.Value.Seq != 1 {
		t.Fatalf("first fork event = %s seq %d, want session.forked at sequence 1",
			first.Type, first.Durable.Value.Seq)
	}
	if first.ID == sourceLog[0].ID {
		t.Errorf("session.forked reuses the source event ID %q", first.ID)
	}
	var forked protocol.SessionForkedData
	if err := json.Unmarshal(first.Data, &forked); err != nil {
		t.Fatalf("decode session.forked: %v", err)
	}
	if forked.ForkedFromSessionID != string(session.ID) || forked.WorkspaceID != string(workspace.ID) ||
		forked.Directory != session.Directory {
		t.Errorf("session.forked = %+v, want it to point at %s", forked, session.ID)
	}
	for i := range sourceLog {
		wantType := sourceLog[i].Type
		if i == 0 {
			wantType = protocol.EventSessionForked
		}
		if durableFork[i].Type != wantType || durableFork[i].Durable.Value.Seq != int64(i+1) ||
			durableFork[i].ID == sourceLog[i].ID {
			t.Errorf("fork event %d = %s seq %d, want %s seq %d under a new ID",
				i+1, durableFork[i].Type, durableFork[i].Durable.Value.Seq, wantType, i+1)
		}
	}

	// The replayed projections hold the same conversation under new IDs.
	sourceSync, err := client.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync(source): %v", err)
	}
	forkSync, err := client.SessionSync(ctx, fork.ID)
	if err != nil {
		t.Fatalf("SessionSync(fork): %v", err)
	}
	if len(forkSync.Messages) != len(sourceSync.Messages) || len(forkSync.Messages) != 4 {
		t.Fatalf("fork messages = %d, want the source's %d", len(forkSync.Messages), len(sourceSync.Messages))
	}
	for i := range sourceSync.Messages {
		want, got := sourceSync.Messages[i], forkSync.Messages[i]
		if got.ID == want.ID || got.Role != want.Role || got.Text != want.Text || got.Status != want.Status {
			t.Errorf("fork message %d = %+v, want a copy of %+v", i, got, want)
		}
	}
	if forkSync.Session.Status != protocol.SessionStatusIdle || forkSync.Streaming.IsSet() {
		t.Errorf("fork status/streaming = %q/%+v, want idle with no streaming text",
			forkSync.Session.Status, forkSync.Streaming)
	}
	if len(forkSync.Questions) != 0 {
		t.Errorf("fork questions = %+v, want none: pending asks are memory-only", forkSync.Questions)
	}
	if execution, ok := forkSync.Execution.Get(); ok && execution.Status == protocol.ExecutionStatusRunning {
		t.Errorf("fork execution = %+v, want no inherited running execution", execution)
	}

	// The fork is watchable on its own log.
	out, stop := pump(t, func(ctx context.Context) iter.Seq2[protocol.EventEnvelope, error] {
		return client.SessionLog(ctx, fork.ID, 0, true)
	})
	replayed := collectUntil(t, out, protocol.EventLogSynced)
	if got, want := described(durableEvents(replayed)), described(durableFork); !reflect.DeepEqual(got, want) {
		t.Errorf("watched fork log = %v, want the copied log %v", got, want)
	}
	if _, err := client.RenameSession(ctx, fork.ID, "renamed fork"); err != nil {
		t.Fatalf("RenameSession(fork): %v", err)
	}
	expectStream(t, out, "session.renamed:"+strconv.Itoa(len(durableFork)+1))
	stop()

	// Deleting the source does not touch the fork, and the fork deletes on its
	// own.
	if err := client.DeleteSession(ctx, session.ID); err != nil {
		t.Fatalf("DeleteSession(source): %v", err)
	}
	if _, err := client.GetSession(ctx, fork.ID); err != nil {
		t.Fatalf("GetSession(fork) after deleting the source: %v", err)
	}
	if got := durableEvents(readLog(t, ctx, client, fork.ID, 0)); len(got) != len(durableFork)+1 {
		t.Errorf("fork log after deleting the source has %d events, want %d", len(got), len(durableFork)+1)
	}
	// The fork is exportable while the source is gone.
	var archive bytes.Buffer
	if err := client.ExportSession(ctx, fork.ID, false, &archive); err != nil {
		t.Fatalf("ExportSession(fork) after deleting the source: %v", err)
	}
	if archive.Len() == 0 {
		t.Fatal("ExportSession(fork) wrote an empty archive")
	}
	if err := client.DeleteSession(ctx, fork.ID); err != nil {
		t.Fatalf("DeleteSession(fork): %v", err)
	}
	_, err = client.GetSession(ctx, fork.ID)
	wantAPIError(t, err, http.StatusNotFound, "session_not_found")
}

func TestForkRejectsABusySession(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	release := make(chan struct{})
	models := fake.New(fake.Step{Deltas: []string{"held"}, Hold: func(ctx context.Context) {
		select {
		case <-release:
		case <-ctx.Done():
		}
	}})
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: models})
	_, session := workspaceAndSession(t, client)

	done := make(chan error, 1)
	go func() {
		_, err := client.Run(ctx, session.ID, "hold", sdk.RunOptions{})
		done <- err
	}()
	waitFor(t, "the execution to open", func() bool {
		sync, err := client.SessionSync(ctx, session.ID)
		return err == nil && sync.Session.Status == protocol.SessionStatusBusy
	})

	_, err := client.ForkSession(ctx, session.ID)
	wantAPIError(t, err, http.StatusConflict, "busy")
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	// The refusal left no fork behind.
	if list, err := client.ListSessions(ctx, sdk.ListSessionsRequest{}); err != nil || len(list.Items) != 1 {
		t.Errorf("sessions after a refused fork = %+v, %v; want only the source", list, err)
	}
}

func TestForkRejectsAStagedRevert(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := gitWorkspace(t)
	models := fake.New(fake.Step{Deltas: []string{"answer"}})
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: models})
	workspace, err := client.CreateWorkspace(ctx, root)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	session := createSession(t, client, workspace.ID, "")
	if _, err := client.Run(ctx, session.ID, "change something", sdk.RunOptions{}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	var snapshotID protocol.ID
	for _, event := range durableEvents(readLog(t, ctx, client, session.ID, 0)) {
		if event.Type != protocol.EventStepEnded {
			continue
		}
		var ended protocol.StepEndedData
		if err := json.Unmarshal(event.Data, &ended); err != nil {
			t.Fatalf("decode step.ended: %v", err)
		}
		snapshotID = protocol.ID(ended.SnapshotID)
	}
	if snapshotID == "" {
		t.Fatal("the turn recorded no step snapshot")
	}
	if _, err := client.StageRevert(ctx, session.ID, snapshotID); err != nil {
		t.Fatalf("StageRevert: %v", err)
	}

	_, err = client.ForkSession(ctx, session.ID)
	wantAPIError(t, err, http.StatusConflict, "revert_staged")
	if list, err := client.ListSessions(ctx, sdk.ListSessionsRequest{}); err != nil || len(list.Items) != 1 {
		t.Errorf("sessions after a refused fork = %+v, %v; want only the source", list, err)
	}
}

func TestForkOfAMissingSessionIsNotFound(t *testing.T) {
	t.Parallel()

	_, client := embedded(t)
	_, err := client.ForkSession(context.Background(), protocol.ID(protocol.NewID(protocol.PrefixSession)))
	wantAPIError(t, err, http.StatusNotFound, "session_not_found")
}

// gitWorkspace initializes a repository with one committed file and returns
// its root. Snapshots are available only in a Git work tree.
func gitWorkspace(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGitCommand(t, dir, "init", "--quiet")
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("original\n"), 0o644); err != nil {
		t.Fatalf("write tracked file: %v", err)
	}
	runGitCommand(t, dir, "add", "tracked.txt")
	runGitCommand(t, dir, "commit", "--quiet", "-m", "initial")
	return dir
}

func runGitCommand(t *testing.T, dir string, args ...string) {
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
}
