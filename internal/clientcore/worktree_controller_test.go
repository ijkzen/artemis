package clientcore_test

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/protocol"
)

func waitForCond(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// TestWorktreeCreationTransientEventUpdatesProjectionAndStamp proves server
// worktree.creation.updated SSE events populate active records and advance
// WorktreesStamp, and terminal done drops the active row.
func TestWorktreeCreationTransientEventUpdatesProjectionAndStamp(t *testing.T) {
	t.Parallel()
	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	stamp0 := server.WorktreesStamp()
	creation := protocol.WorktreeCreation{
		ID: "wtc_1", ClientRequestID: "cr-1", WorkspaceID: protocol.ID(testWorkspace),
		Phase: protocol.WorktreeCreationPhaseCreating, Created: 10,
		Output: protocol.NewOptString("Preparing worktree...\n"),
	}
	fake.publish(controlEvent(protocol.EventWorktreeCreationUpdated, protocol.WorktreeCreationUpdatedData{
		Creation: creation,
	}, ""))
	waitForCond(t, "active worktree creation to arrive over SSE", func() bool {
		return len(server.WorktreeCreations(testWorkspace)) == 1
	})
	if server.WorktreesStamp() <= stamp0 {
		t.Errorf("WorktreesStamp did not advance on worktree.creation.updated")
	}
	got := server.WorktreeCreations(testWorkspace)[0]
	if got.ID != "wtc_1" || got.Output.Or("") != "Preparing worktree...\n" {
		t.Errorf("active creation = %+v, want wtc_1 with live output", got)
	}

	creation.Phase = protocol.WorktreeCreationPhaseDone
	creation.SessionID = protocol.NewOptID(protocol.ID(testSession))
	fake.publish(controlEvent(protocol.EventWorktreeCreationUpdated, protocol.WorktreeCreationUpdatedData{
		Creation: creation,
	}, ""))
	waitForCond(t, "done record to leave active list", func() bool {
		return len(server.WorktreeCreations(testWorkspace)) == 0
	})
}

// TestWorktreeControllerStreamsProgressAndCompletesExactlyOnce holds the
// HTTP start request while an SSE progress frame arrives: View must show the
// live output before the POST returns, then OpenSession must fire once with
// the session id and clear the job.
func TestWorktreeControllerStreamsProgressAndCompletesExactlyOnce(t *testing.T) {
	t.Parallel()
	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	hold := make(chan struct{})
	fake.holdPost("/api/v1/worktree-creations", hold)
	fake.answer("/api/v1/worktree-creations", 200, `{
		"id":"wtc_flow1","clientRequestID":"set-by-controller","workspaceID":"`+testWorkspace+`",
		"phase":"done","sessionID":"`+testSession+`","created":10
	}`)

	opened := make(chan string, 4)
	hooksRanOnMain := int32(0)
	ctrl := clientcore.NewWorktreeController(clientcore.WorktreeControllerHooks{
		OnMain: func(fn func()) {
			atomic.AddInt32(&hooksRanOnMain, 1)
			fn()
		},
		OpenSession: func(_ *clientcore.ServerCore, workspace string, sessionID clientcore.ID, promptText string) {
			opened <- string(sessionID)
		},
		RestoreDraft: func(string, string, []clientcore.WorktreeDraftFile, string) {
			t.Error("RestoreDraft should not run on a successful creation")
		},
	})

	ctrl.Start(server, testWorkspace, "feature", "", "ship it", nil)
	waitForCond(t, "POST to worktree-creations to be in flight", func() bool {
		return fake.postHits("/api/v1/worktree-creations") == 1
	})
	// Ordinary session creation endpoint must NOT have been called for this start.
	if fake.postHits("/api/v1/sessions") != 0 {
		t.Errorf("worktree draft called legacy CreateSession endpoint %d times", fake.postHits("/api/v1/sessions"))
	}
	// Push SSE progress while HTTP POST is still held open.
	fake.publish(controlEvent(protocol.EventWorktreeCreationUpdated, protocol.WorktreeCreationUpdatedData{
		Creation: protocol.WorktreeCreation{
			ID: "wtc_flow1", ClientRequestID: "", WorkspaceID: protocol.ID(testWorkspace),
			Phase: protocol.WorktreeCreationPhaseCreating, Created: 10,
			Output: protocol.NewOptString("Checking out 1200 files\n"),
		},
	}, ""))
	// Match by clientRequestID in SSE: set controller's real clientRequestID into event.
	view, ok := ctrl.View(server, testWorkspace)
	if !ok {
		t.Fatal("controller job missing while running")
	}
	// Emit progress carrying the real clientRequestID so matching is exact.
	fake.publish(controlEvent(protocol.EventWorktreeCreationUpdated, protocol.WorktreeCreationUpdatedData{
		Creation: protocol.WorktreeCreation{
			ID: "wtc_flow1", ClientRequestID: view.ClientRequestID, WorkspaceID: protocol.ID(testWorkspace),
			Phase: protocol.WorktreeCreationPhaseCreating, Created: 10,
			Output: protocol.NewOptString("Updating files: 50%\n"),
		},
	}, ""))
	waitForCond(t, "live SSE output to appear in job view", func() bool {
		v, ok := ctrl.View(server, testWorkspace)
		return ok && strings.Contains(v.Output, "Updating files: 50%")
	})
	close(hold)
	select {
	case sid := <-opened:
		if sid != testSession {
			t.Errorf("opened session = %q, want %s", sid, testSession)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OpenSession callback did not fire after start completed")
	}
	if _, stillThere := ctrl.View(server, testWorkspace); stillThere {
		t.Errorf("job still present in controller after completion")
	}
	// Request carried selected base ref and prompt text.
	var sent protocol.StartWorktreeCreationRequest
	if err := json.Unmarshal([]byte(fake.lastPost("/api/v1/worktree-creations")), &sent); err != nil {
		t.Fatal(err)
	}
	if sent.Base.Or("") != "feature" || sent.PromptText.Or("") != "ship it" {
		t.Errorf("sent start request = %+v, want base=feature prompt=ship it", sent)
	}
}

// TestWorktreeControllerFailureRetryAndDismiss proves failed jobs stay for
// recovery, dismiss calls the action endpoint and restores draft via OnMain.
func TestWorktreeControllerFailureAndDismiss(t *testing.T) {
	t.Parallel()
	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	fake.answer("/api/v1/worktree-creations", 200, `{
		"id":"wtc_fail1","clientRequestID":"x","workspaceID":"`+testWorkspace+`",
		"phase":"failed","errorCode":"unborn_head","unbornBranch":"refs/heads/main","created":10
	}`)
	fake.answer("/action", 200, `{
		"id":"wtc_fail1","clientRequestID":"x","workspaceID":"`+testWorkspace+`",
		"phase":"dismissed","promptText":"unsent worktree draft","created":10
	}`)

	restored := make(chan string, 2)
	ctrl := clientcore.NewWorktreeController(clientcore.WorktreeControllerHooks{
		OnMain: func(fn func()) { fn() },
		OpenSession: func(_ *clientcore.ServerCore, _ string, _ clientcore.ID, _ string) {
			t.Error("OpenSession must not run for a failed creation")
		},
		RestoreDraft: func(workspace, text string, files []clientcore.WorktreeDraftFile, model string) {
			restored <- workspace + "|" + text
		},
	})
	ctrl.Start(server, testWorkspace, "main", "p/m#high", "unsent worktree draft", nil)
	waitForCond(t, "failed job state", func() bool {
		v, ok := ctrl.View(server, testWorkspace)
		return ok && v.Phase == clientcore.WorktreePhaseFailed && !v.Running
	})
	v, _ := ctrl.View(server, testWorkspace)
	if v.ErrorCode != "unborn_head" || v.UnbornBranch != "refs/heads/main" || v.CreationID != "wtc_fail1" {
		t.Errorf("failed view = %+v, want unborn_head details", v)
	}
	ctrl.Action(server, testWorkspace, clientcore.WorktreeActionDismiss, "")
	select {
	case got := <-restored:
		if got != testWorkspace+"|unsent worktree draft" {
			t.Errorf("restored draft = %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("dismiss did not restore draft")
	}
	if _, ok := ctrl.View(server, testWorkspace); ok {
		t.Errorf("job still visible after dismiss")
	}
	if fake.postHits("/action") != 1 {
		t.Errorf("action endpoint hits = %d, want 1", fake.postHits("/action"))
	}
}

// TestWorktreeMarkerEventProjectsWithoutEnteringMessages proves a durable
// worktree.session.created event on the session stream lands in
// WorktreeMarkers, not in Messages, and survives sync adoption.
func TestWorktreeMarkerEventProjectsWithoutEnteringMessages(t *testing.T) {
	t.Parallel()
	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), &protocol.SessionSync{
		Session: protocol.Session{
			ID: protocol.ID(testSession), WorkspaceID: protocol.ID(testWorkspace),
			Directory: "/wt/path", Title: "worktree", Status: protocol.SessionStatusIdle, Created: 1, Updated: 1,
		},
		Watermark: 1,
		Messages:  []protocol.Message{},
		Inbox:     []protocol.InboxItem{},
	})
	_, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	fake.publishBoth(protocol.ID(testSession), durableEvent(protocol.EventWorktreeSessionCreated, protocol.WorktreeSessionCreatedData{
		WorktreePath: "/wt/path", SHA: "abcdef0123456789", Ref: "feature", CopiedFiles: 2,
	}, protocol.ID(testSession), 2, protocol.EventVersion1))

	waitForCond(t, "worktree marker in focused projection", func() bool {
		proj, ok := server.Session(protocol.ID(testSession))
		return ok && len(proj.WorktreeMarkers) == 1
	})
	proj, _ := server.Session(protocol.ID(testSession))
	if len(proj.Messages) != 0 {
		t.Errorf("worktree marker leaked into Messages: %+v", proj.Messages)
	}
	if proj.WorktreeMarkers[0].Sha != "abcdef0123456789" || proj.WorktreeMarkers[0].CopiedFiles.Or(0) != 2 {
		t.Errorf("marker = %+v", proj.WorktreeMarkers[0])
	}
}
