//go:build unix

package server_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("condition never met within %s: %s", timeout, desc)
}

func countSyncUserMessages(sync *protocol.SessionSync, needle string) int {
	count := 0
	for _, m := range sync.Messages {
		if m.Role == protocol.MessageRoleUser && strings.Contains(m.Text, needle) {
			count++
		}
	}
	return count
}

// Foreground shell runs through the managed job lifecycle: before conversion
// there is no marker; BackgroundSession over HTTP+SDK converts it, keeps the
// process running, lets the model continue to its next Step, injects one
// durable synthetic prompt, and delivers one completion notification carrying
// post-handoff output once the process finishes.
func TestSDKBackgroundSessionConvertsForegroundShellAndNotifiesOnce(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	release := filepath.Join(dir, "release-gate")
	ready := filepath.Join(dir, "ready")
	command := "echo READY; touch " + shellQuote(ready) + "; while [ ! -f " + shellQuote(release) +
		" ]; do sleep 0.02; done; echo AFTER_HANDOFF_OUTPUT"
	step2Entered := make(chan struct{})
	model := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{{
			ID: "call_bg_fg", Name: "bash",
			Input: mustJSON(t, map[string]any{"command": command, "timeout": 120000}),
		}}},
		fake.Step{Deltas: []string{"model continued while shell runs"}, Hold: func(context.Context) {
			select {
			case <-step2Entered:
			default:
				close(step2Entered)
			}
		}},
	)
	_, client := runtimeServerWith(t, agent.Options{Provider: model}, shellAllowed())
	workspace, err := client.CreateWorkspace(ctx, dir)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	session, err := client.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: workspace.ID, Title: "fg bg"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "run blocking command"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	waitUntil(t, 10*time.Second, "shell ready file", func() bool {
		_, statErr := os.Stat(ready)
		return statErr == nil
	})

	// Before handoff a pure foreground shell is not listed as a background job.
	if list, listErr := client.ListJobs(ctx, session.ID); listErr != nil || len(list.Items) != 0 {
		t.Fatalf("foreground shell listed as background job before handoff: %+v (%v)", list, listErr)
	}

	result, err := client.BackgroundSession(ctx, session.ID)
	if err != nil || len(result.Items) != 1 || result.Items[0].Type != protocol.BackgroundWorkItemTypeShell {
		t.Fatalf("BackgroundSession = %+v, %v; want one shell item", result, err)
	}
	jobID := protocol.ID(result.Items[0].ID)

	select {
	case <-step2Entered:
	case <-time.After(10 * time.Second):
		t.Fatal("model did not continue to Step 2 before the shell finished")
	}
	// Process has not been released: it is still alive and running in background.
	job, err := client.GetJob(ctx, session.ID, jobID)
	if err != nil || job.Status != protocol.JobStatusRunning {
		t.Fatalf("converted shell after handoff = %+v (%v), want running", job, err)
	}
	requests := model.Requests()
	if len(requests) < 2 {
		t.Fatalf("provider saw %d requests, want >= 2", len(requests))
	}
	step2Req := requests[1]
	var runningResult, syntheticPrompt bool
	for _, msg := range step2Req.Messages {
		if msg.Role == provider.RoleTool && strings.Contains(msg.Text, "Command moved to the background") {
			runningResult = true
		}
		if msg.Role == provider.RoleUser && strings.Contains(msg.Text, "Backgrounded work:") {
			syntheticPrompt = strings.Contains(msg.Text, "- shell: ") &&
				strings.Contains(msg.Text, "Do not wait, sleep, poll") &&
				strings.Contains(msg.Text, "Do not repeat")
		}
	}
	if !runningResult || !syntheticPrompt {
		t.Fatalf("Step 2 request missing running result (%v) or synthetic prompt (%v)", runningResult, syntheticPrompt)
	}
	syncView, err := client.SessionSync(ctx, session.ID)
	if err != nil || countSyncUserMessages(syncView, "User requested that active blocking work") != 1 {
		t.Fatalf("durable synthetic prompt count mismatch (%v): %+v", err, syncView)
	}

	// Repeat background with no remaining foreground blockers is a no-op.
	again, err := client.BackgroundSession(ctx, session.ID)
	if err != nil || len(again.Items) != 0 {
		t.Fatalf("second BackgroundSession = %+v, %v; want empty", again, err)
	}

	if err := os.WriteFile(release, []byte("release"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 10*time.Second, "one shell completion note carrying AFTER_HANDOFF_OUTPUT", func() bool {
		snap, syncErr := client.SessionSync(ctx, session.ID)
		if syncErr != nil || countSyncUserMessages(snap, "<shell id=") != 1 {
			return false
		}
		for _, m := range snap.Messages {
			if m.Role == protocol.MessageRoleUser && strings.Contains(m.Text, "<shell id=") {
				return strings.Contains(m.Text, "\nAFTER_HANDOFF_OUTPUT\n")
			}
		}
		return false
	})
	time.Sleep(150 * time.Millisecond)
	snap, err := client.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := countSyncUserMessages(snap, "<shell id="); got != 1 {
		t.Fatalf("shell completion note count = %d, want exactly 1", got)
	}
}

// Already-background shells are not touched or given duplicate markers, and a
// session interrupt still terminates a shell after it was converted.
func TestSDKBackgroundSessionPreservesAlreadyBackgroundAndInterruptRules(t *testing.T) {
	t.Parallel()

	t.Run("already background untouched", func(t *testing.T) {
		ctx := context.Background()
		dir := t.TempDir()
		release := filepath.Join(dir, "bg-release")
		model := fake.New(
			fake.Step{ToolCalls: []provider.ToolCall{{
				ID: "call_bg_already", Name: "bash",
				Input: mustJSON(t, map[string]any{
					"command":    "echo ALREADY_BG; while [ ! -f " + shellQuote(release) + " ]; do sleep 0.02; done; echo BG_DONE",
					"background": true,
				}),
			}}},
			fake.Step{Deltas: []string{"background started"}},
		)
		_, client := runtimeServerWith(t, agent.Options{Provider: model}, shellAllowed())
		workspace, err := client.CreateWorkspace(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		session, err := client.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: workspace.ID})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "start background"}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 10*time.Second, "background job listed running", func() bool {
			list, listErr := client.ListJobs(ctx, session.ID)
			return listErr == nil && len(list.Items) == 1 && list.Items[0].Status == protocol.JobStatusRunning
		})

		result, err := client.BackgroundSession(ctx, session.ID)
		if err != nil || len(result.Items) != 0 {
			t.Fatalf("BackgroundSession on already-background shell = %+v, %v; want empty", result, err)
		}
		if list, _ := client.ListJobs(ctx, session.ID); len(list.Items) != 1 {
			t.Fatalf("already-background job duplicated: %+v", list.Items)
		}
		snap, _ := client.SessionSync(ctx, session.ID)
		if countSyncUserMessages(snap, "User requested that active blocking work") != 0 {
			t.Fatal("already-background work produced a background synthetic prompt")
		}

		if err := os.WriteFile(release, []byte("go"), 0o600); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 10*time.Second, "one completion note for already-background job", func() bool {
			snap, syncErr := client.SessionSync(ctx, session.ID)
			return syncErr == nil && countSyncUserMessages(snap, "<shell id=") == 1 &&
				countSyncUserMessages(snap, "BG_DONE") == 1
		})
	})

	t.Run("interrupt still kills converted shell", func(t *testing.T) {
		ctx := context.Background()
		dir := t.TempDir()
		ready := filepath.Join(dir, "interrupt-ready")
		model := fake.New(fake.Step{ToolCalls: []provider.ToolCall{{
			ID: "call_interrupt_bg", Name: "bash",
			Input: mustJSON(t, map[string]any{"command": "touch " + shellQuote(ready) + "; sleep 60", "timeout": 120000}),
		}}})
		_, client := runtimeServerWith(t, agent.Options{Provider: model}, shellAllowed())
		workspace, err := client.CreateWorkspace(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		session, err := client.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: workspace.ID})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "run long foreground"}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 10*time.Second, "long shell started", func() bool {
			_, statErr := os.Stat(ready)
			return statErr == nil
		})
		res, err := client.BackgroundSession(ctx, session.ID)
		if err != nil || len(res.Items) != 1 {
			t.Fatalf("BackgroundSession = %+v, %v", res, err)
		}
		jobID := protocol.ID(res.Items[0].ID)
		if err := client.Interrupt(ctx, session.ID); err != nil {
			t.Fatalf("Interrupt: %v", err)
		}
		waitUntil(t, 10*time.Second, "converted job cancelled by user interrupt", func() bool {
			job, jobErr := client.GetJob(ctx, session.ID, jobID)
			return jobErr == nil && job.Status != protocol.JobStatusRunning
		})
	})
}

// Active MoveSessionTo over HTTP+SDK registers a durable control that executes
// after the blocking tool finishes and before the next Step. The next Step's
// system prompt, read jail, and shell cwd all use the new canonical directory;
// conflicts return 409 and legacy worktreeID calls stay compatible.
func TestSDKMoveSessionDirectoryAtStepBoundaryAndLegacyWorktree(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := gitWorkspace(t)
	ready := filepath.Join(t.TempDir(), "move-ready")
	release := filepath.Join(t.TempDir(), "move-release")
	model := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{{
			ID: "call_move_gate", Name: "bash",
			Input: mustJSON(t, map[string]any{
				"command": "touch " + shellQuote(ready) + "; while [ ! -f " + shellQuote(release) + " ]; do sleep 0.02; done; echo gate-done",
				"timeout": 120000,
			}),
		}}},
		fake.Step{ToolCalls: []provider.ToolCall{
			{ID: "call_move_read", Name: "read", Input: `{"path":"marker.txt"}`},
			{ID: "call_move_pwd", Name: "bash", Input: `{"command":"pwd"}`},
		}},
		fake.Step{Deltas: []string{"finished in new directory"}},
	)
	_, client := runtimeServerWith(t, agent.Options{Provider: model}, shellAllowed())
	workspace, err := client.CreateWorkspace(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := client.CreateWorktree(ctx, sdk.CreateWorktreeRequest{WorkspaceID: workspace.ID, Name: "move-wt"})
	if err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	session, err := client.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: workspace.ID, Title: "move me"})
	if err != nil {
		t.Fatal(err)
	}
	// Legacy SDK worktree move signature still works for an idle session.
	movedWt, err := client.MoveSessionTo(ctx, session.ID, sdk.MoveSessionRequest{WorktreeID: wt.ID})
	if err != nil || movedWt.Directory != wt.Path {
		t.Fatalf("legacy MoveSession worktree = %+v, %v; want %q", movedWt, err, wt.Path)
	}

	newDirRaw := t.TempDir()
	newDir, err := filepath.EvalSymlinks(newDirRaw)
	if err != nil {
		t.Fatal(err)
	}
	otherDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(wt.Path, "marker.txt"), []byte("OLD_WORKTREE_CONTENT"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newDir, "marker.txt"), []byte("NEW_TARGET_CONTENT"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "block then inspect cwd"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 10*time.Second, "blocking shell gate started", func() bool {
		_, statErr := os.Stat(ready)
		return statErr == nil
	})

	pending, err := client.MoveSessionTo(ctx, session.ID, sdk.MoveSessionRequest{Directory: newDir})
	if err != nil {
		t.Fatalf("active MoveSessionTo: %v", err)
	}
	if pending.Directory != wt.Path {
		t.Fatalf("active MoveSessionTo returned directory %q, want current %q before boundary", pending.Directory, wt.Path)
	}

	_, err = client.MoveSessionTo(ctx, session.ID, sdk.MoveSessionRequest{Directory: otherDir})
	wantAPIError(t, err, 409, "move_conflict")
	_, err = client.MoveSessionTo(ctx, session.ID, sdk.MoveSessionRequest{Directory: newDir})
	wantAPIError(t, err, 409, "move_conflict")
	_, err = client.MoveSessionTo(ctx, session.ID, sdk.MoveSessionRequest{WorktreeID: wt.ID, Directory: newDir})
	wantAPIError(t, err, 400, "invalid_move_target")
	_, err = client.MoveSessionTo(ctx, session.ID, sdk.MoveSessionRequest{Directory: filepath.Join(newDir, "missing")})
	wantAPIError(t, err, 400, "destination_not_found")
	_, err = client.MoveSessionTo(ctx, session.ID, sdk.MoveSessionRequest{Directory: filepath.Join(newDir, "marker.txt")})
	// marker.txt is only in newDir once created — it exists above, so expect not-directory.
	wantAPIError(t, err, 400, "destination_not_directory")

	// While the Step 1 tool is still blocked, directory and binding are unchanged.
	still, err := client.GetSession(ctx, session.ID)
	if err != nil || still.Directory != wt.Path {
		t.Fatalf("session moved during blocking tool: %+v, %v", still, err)
	}

	if err := os.WriteFile(release, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 15*time.Second, "session idle after completing in new directory", func() bool {
		current, getErr := client.GetSession(ctx, session.ID)
		return getErr == nil && current.Status == protocol.SessionStatusIdle && current.Directory == newDir
	})

	requests := model.Requests()
	if len(requests) < 3 {
		t.Fatalf("provider requests = %d, want at least 3", len(requests))
	}
	if !strings.Contains(requests[1].System, newDir) {
		t.Errorf("Step 2 system prompt does not contain new directory %q:\n%s", newDir, requests[1].System)
	}
	var toolText strings.Builder
	for _, msg := range requests[2].Messages {
		if msg.Role == provider.RoleTool {
			toolText.WriteString(msg.Text)
			toolText.WriteString("\n")
		}
	}
	if !strings.Contains(toolText.String(), "NEW_TARGET_CONTENT") ||
		strings.Contains(toolText.String(), "OLD_WORKTREE_CONTENT") ||
		!strings.Contains(toolText.String(), newDir) {
		t.Fatalf("Step 3 tool results did not use new cwd:\n%s", toolText.String())
	}

	// Plain directory move cleared the old worktree binding; the worktree can be removed.
	trees, err := client.ListWorktrees(ctx, workspace.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundUnbound := false
	for _, item := range trees.Items {
		if item.ID == wt.ID && !item.SessionID.Set {
			foundUnbound = true
		}
	}
	if !foundUnbound {
		t.Fatalf("worktree binding not cleared after directory move: %+v", trees.Items)
	}
	if err := os.Remove(filepath.Join(wt.Path, "marker.txt")); err != nil {
		t.Fatal(err)
	}
	if err := client.DeleteWorktree(ctx, wt.ID, false); err != nil {
		t.Fatalf("DeleteWorktree after directory move: %v", err)
	}

	// Idle directory move is immediate, and MoveSessionTo back to root works.
	thirdDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	idleMoved, err := client.MoveSessionTo(ctx, session.ID, sdk.MoveSessionRequest{Directory: thirdDir})
	if err != nil || idleMoved.Directory != thirdDir {
		t.Fatalf("idle MoveSessionTo = %+v, %v; want %q", idleMoved, err, thirdDir)
	}
	backRoot, err := client.MoveSessionTo(ctx, session.ID, sdk.MoveSessionRequest{})
	if err != nil || backRoot.Directory != workspace.Root {
		t.Fatalf("MoveSessionTo back to root = %+v, %v", backRoot, err)
	}

	movedEvents := 0
	for env, logErr := range client.SessionLog(ctx, session.ID, 0, false) {
		if logErr != nil {
			t.Fatalf("SessionLog: %v", logErr)
		}
		if env.Type == protocol.EventSessionMoved {
			movedEvents++
		}
	}
	// worktree bind (1) + active control directory move (1) + idle thirdDir (1) + root (1) = 4.
	if movedEvents != 4 {
		t.Fatalf("session.moved events = %d, want 4 (no duplicate control moves)", movedEvents)
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
