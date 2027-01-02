package daemon_test

import (
	"encoding/json"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/protocol"
	"net/http"
	"strings"
	"testing"
	"time"
)

// The queue-management endpoints behind the composer's queue panel: remove,
// edit under the lock, promote, reorder, and resume, with the conflicts the
// panel's buttons map to toasts.

func admitInboxPrompt(t *testing.T, srv *daemon.Server, sessionID, text string) *protocol.Prompt {
	t.Helper()
	resp, raw := doJSONBody(t, testClient(t), http.MethodPost,
		srv.Endpoint()+"/api/v1/sessions/"+sessionID+"/prompt", srv.LocalToken(),
		map[string]any{"text": text, "delivery": "queue"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("prompt status = %d (%s)", resp.StatusCode, raw)
	}
	var prompt protocol.Prompt
	if err := json.Unmarshal(raw, &prompt); err != nil {
		t.Fatalf("decode prompt: %v (%s)", err, raw)
	}
	return &prompt
}

func createDaemonSession(t *testing.T, srv *daemon.Server) string {
	t.Helper()
	client := testClient(t)
	resp, raw := doJSONBody(t, client, http.MethodPost, srv.Endpoint()+"/api/v1/workspaces",
		srv.LocalToken(), map[string]any{"root": t.TempDir()})
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		t.Fatalf("workspace status = %d (%s)", resp.StatusCode, raw)
	}
	var workspace struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &workspace); err != nil {
		t.Fatalf("decode workspace: %v", err)
	}
	resp, raw = doJSONBody(t, client, http.MethodPost, srv.Endpoint()+"/api/v1/sessions",
		srv.LocalToken(), map[string]any{"workspaceID": workspace.ID})
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		t.Fatalf("session status = %d (%s)", resp.StatusCode, raw)
	}
	var session struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &session); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	return session.ID
}

// waitQueuePaused waits for the warm-up prompt's execution to fail against
// the placeholder provider, which pauses the queue while another warm-up
// prompt is still pending (ZCode-aligned pauseOnError only holds a queue that
// actually has other work). Items admitted to a paused queue stay pending no
// matter how slowly the test process runs, so the management endpoints race nothing.
func waitQueuePaused(t *testing.T, srv *daemon.Server, sessionID string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, raw := doJSON(t, testClient(t), http.MethodGet,
			srv.Endpoint()+"/api/v1/sessions/"+sessionID, srv.LocalToken())
		if resp.StatusCode == http.StatusOK {
			var session protocol.Session
			if err := json.Unmarshal(raw, &session); err == nil {
				if paused, _ := session.InboxPaused.Get(); paused {
					return
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the queue never paused: %s", raw)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRemoveInboxItemWithdrawsThePrompt(t *testing.T) {
	t.Parallel()

	srv := startTestServer(t, daemon.Options{StateDir: t.TempDir(), Listen: "127.0.0.1:0"})
	sessionID := createDaemonSession(t, srv)
	admitInboxPrompt(t, srv, sessionID, "runs and fails")
	admitInboxPrompt(t, srv, sessionID, "warm-up remainder that holds the pause")
	waitQueuePaused(t, srv, sessionID)
	first := admitInboxPrompt(t, srv, sessionID, "keep")
	second := admitInboxPrompt(t, srv, sessionID, "drop me")

	itemURL := srv.Endpoint() + "/api/v1/sessions/" + sessionID + "/inbox/" + string(second.Inbox.ID)
	resp, _ := doJSON(t, testClient(t), http.MethodDelete, itemURL, srv.LocalToken())
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("remove status = %d, want 204", resp.StatusCode)
	}

	// The sync read no longer carries the item or its message.
	resp, raw := doJSON(t, testClient(t), http.MethodGet,
		srv.Endpoint()+"/api/v1/sessions/"+sessionID+"/sync", srv.LocalToken())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sync status = %d", resp.StatusCode)
	}
	var sync protocol.SessionSync
	if err := json.Unmarshal(raw, &sync); err != nil {
		t.Fatalf("decode sync: %v", err)
	}
	if len(sync.Inbox) != 2 {
		t.Errorf("inbox length = %d, want the warm-up holder plus first (second removed)", len(sync.Inbox))
	}
	foundFirst := false
	for _, item := range sync.Inbox {
		if string(item.ID) == string(first.Inbox.ID) {
			foundFirst = true
		}
		if string(item.ID) == string(second.Inbox.ID) {
			t.Error("the withdrawn item is still in sync.Inbox")
		}
	}
	if !foundFirst {
		t.Error("first prompt missing from inbox after withdrawing second")
	}
	for _, message := range sync.Messages {
		if string(message.ID) == string(second.Inbox.ID) {
			t.Error("the withdrawn message is still in the conversation")
		}
	}

	// A second remove is gone.
	resp, raw = doJSON(t, testClient(t), http.MethodDelete, itemURL, srv.LocalToken())
	if code := decodeErrorCode(t, raw); resp.StatusCode != http.StatusNotFound || code != "item_not_found" {
		t.Errorf("second remove = %d %q, want 404 item_not_found", resp.StatusCode, code)
	}
}

func TestInboxEditLockGuardsTheEdit(t *testing.T) {
	t.Parallel()

	srv := startTestServer(t, daemon.Options{StateDir: t.TempDir(), Listen: "127.0.0.1:0"})
	sessionID := createDaemonSession(t, srv)
	// The queue pauses on a warm-up failure while its sibling warm-up item is
	// still pending, so the item the test edits stays pending.
	admitInboxPrompt(t, srv, sessionID, "warm-up failure")
	admitInboxPrompt(t, srv, sessionID, "warm-up holder")
	waitQueuePaused(t, srv, sessionID)
	prompt := admitInboxPrompt(t, srv, sessionID, "first draft")
	itemURL := srv.Endpoint() + "/api/v1/sessions/" + sessionID + "/inbox/" + string(prompt.Inbox.ID)

	// An edit without the lock is refused.
	resp, raw := doJSONBody(t, testClient(t), http.MethodPatch, itemURL, srv.LocalToken(),
		map[string]any{"editor": "ed_a", "text": "nope"})
	if code := decodeErrorCode(t, raw); resp.StatusCode != http.StatusConflict || code != "edit_not_held" {
		t.Fatalf("unlocked edit = %d %q, want 409 edit_not_held", resp.StatusCode, code)
	}

	// The lock lands, and a second editor's lock is refused.
	resp, raw = doJSONBody(t, testClient(t), http.MethodPost, itemURL+"/lock", srv.LocalToken(),
		map[string]any{"editor": "ed_a"})
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("lock status = %d (%s)", resp.StatusCode, raw)
	}
	resp, raw = doJSONBody(t, testClient(t), http.MethodPost, itemURL+"/lock", srv.LocalToken(),
		map[string]any{"editor": "ed_b"})
	if code := decodeErrorCode(t, raw); resp.StatusCode != http.StatusConflict || code != "edit_locked" {
		t.Fatalf("second lock = %d %q, want 409 edit_locked", resp.StatusCode, code)
	}

	// The holder edits in place; the lock leaves with the edit.
	resp, raw = doJSONBody(t, testClient(t), http.MethodPatch, itemURL, srv.LocalToken(),
		map[string]any{"editor": "ed_a", "text": "second draft"})
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("edit status = %d (%s)", resp.StatusCode, raw)
	}
	_, raw = doJSON(t, testClient(t), http.MethodGet,
		srv.Endpoint()+"/api/v1/sessions/"+sessionID+"/sync", srv.LocalToken())
	var sync protocol.SessionSync
	if err := json.Unmarshal(raw, &sync); err != nil {
		t.Fatalf("decode sync: %v", err)
	}
	for _, message := range sync.Messages {
		if string(message.ID) == string(prompt.Inbox.ID) && message.Text != "second draft" {
			t.Errorf("message text = %q, want the replacement", message.Text)
		}
	}
	for _, item := range sync.Inbox {
		if string(item.ID) == string(prompt.Inbox.ID) {
			if _, locked := item.EditLock.Get(); locked {
				t.Error("the edit lock survived its edit")
			}
		}
	}

	// The release is always safe, even with nothing held.
	resp, _ = doJSON(t, testClient(t), http.MethodPost, itemURL+"/release", srv.LocalToken())
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("release status = %d, want 204", resp.StatusCode)
	}
}

func TestInboxPromoteReorderAndResume(t *testing.T) {
	t.Parallel()

	srv := startTestServer(t, daemon.Options{StateDir: t.TempDir(), Listen: "127.0.0.1:0"})
	sessionID := createDaemonSession(t, srv)
	// The queue pauses on a warm-up failure while its sibling warm-up item is
	// still pending, so the two items the test manages stay pending.
	admitInboxPrompt(t, srv, sessionID, "warm-up failure")
	holder := admitInboxPrompt(t, srv, sessionID, "warm-up holder")
	waitQueuePaused(t, srv, sessionID)
	first := admitInboxPrompt(t, srv, sessionID, "one")
	second := admitInboxPrompt(t, srv, sessionID, "two")

	// Promote the second: it becomes the queue's head.
	resp, _ := doJSON(t, testClient(t), http.MethodPost,
		srv.Endpoint()+"/api/v1/sessions/"+sessionID+"/inbox/"+string(second.Inbox.ID)+"/promote",
		srv.LocalToken())
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("promote status = %d, want 202", resp.StatusCode)
	}

	// Reorder back to the admitted order (all pending items named).
	resp, _ = doJSONBody(t, testClient(t), http.MethodPost,
		srv.Endpoint()+"/api/v1/sessions/"+sessionID+"/inbox/reorder", srv.LocalToken(),
		map[string]any{"items": []string{string(first.Inbox.ID), string(second.Inbox.ID), string(holder.Inbox.ID)}})
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("reorder status = %d, want 204", resp.StatusCode)
	}

	// The resume unpauses the queue, and a second resume is idempotent on
	// the unpaused queue.
	resp, _ = doJSON(t, testClient(t), http.MethodPost,
		srv.Endpoint()+"/api/v1/sessions/"+sessionID+"/inbox/resume", srv.LocalToken())
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resume status = %d, want 204", resp.StatusCode)
	}
	resp, _ = doJSON(t, testClient(t), http.MethodPost,
		srv.Endpoint()+"/api/v1/sessions/"+sessionID+"/inbox/resume", srv.LocalToken())
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("second resume status = %d, want 204", resp.StatusCode)
	}
	// Assert on one consistent durable log snapshot: resume must durably append
	// inbox.resumed after the warm-up's inbox.paused. Instantaneous
	// session.InboxPaused is not asserted because a resumed pending item can
	// legitimately fail again and re-pause (pauseOnError) before any GET lands.
	_, logRaw := doJSON(t, testClient(t), http.MethodGet,
		srv.Endpoint()+"/api/v1/sessions/"+sessionID+"/log?after=0&follow=false", srv.LocalToken())
	firstPause, lastResume, count := -1, -1, 0
	for _, line := range strings.Split(string(logRaw), "\n") {
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		var env struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &env); err != nil || env.Type == "" {
			continue
		}
		if env.Type == protocol.EventInboxPaused && firstPause < 0 {
			firstPause = count
		}
		if env.Type == protocol.EventInboxResumed {
			lastResume = count
		}
		count++
	}
	if firstPause < 0 || lastResume <= firstPause {
		t.Fatalf("durable log lacks inbox.paused followed by inbox.resumed (firstPause=%d lastResume=%d raw=%s)",
			firstPause, lastResume, logRaw)
	}
}
