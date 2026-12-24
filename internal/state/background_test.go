package state_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

func shellBackgroundRec(id, sessionID, command string, status state.BackgroundStatus) state.BackgroundNotification {
	return state.BackgroundNotification{
		NotificationID: id,
		JobID:          "job_" + id,
		Kind:           state.BackgroundKindShell,
		SessionID:      sessionID,
		Command:        command,
		Status:         status,
	}
}

func subagentBackgroundRec(id, parentID, childID string, status state.BackgroundStatus) state.BackgroundNotification {
	return state.BackgroundNotification{
		NotificationID: id,
		JobID:          childID,
		Kind:           state.BackgroundKindSubagent,
		SessionID:      parentID,
		ParentID:       parentID,
		ChildID:        childID,
		Agent:          protocol.DefaultAgentID,
		Description:    "child task",
		Status:         status,
	}
}

// Background markers are keyed uniquely by notificationID, list shell before
// subagent, and are dropped by FK cascade when any referenced session or its
// workspace is deleted.
func TestBackgroundNotificationLifecycleAndCascade(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	owner := createSession(t, store, workspace.ID, "owner")
	parent := createSession(t, store, workspace.ID, "parent")
	child, err := store.CreateChildSession(ctx, parent.ID, "child", "")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	childOther, err := store.CreateChildSession(ctx, owner.ID, "child other", "")
	if err != nil {
		t.Fatalf("CreateChildSession other: %v", err)
	}

	subID := protocol.NewID(protocol.PrefixMessage)
	shID := protocol.NewID(protocol.PrefixMessage)
	if err := store.PutBackgroundNotification(ctx, subagentBackgroundRec(subID, parent.ID, child.ID, state.BackgroundStatusRunning)); err != nil {
		t.Fatalf("Put subagent: %v", err)
	}
	if err := store.PutBackgroundNotification(ctx, shellBackgroundRec(shID, owner.ID, "sleep 5", state.BackgroundStatusRunning)); err != nil {
		t.Fatalf("Put shell: %v", err)
	}

	// Upsert on the same unique notificationID replaces rather than duplicating.
	updated := shellBackgroundRec(shID, owner.ID, "sleep 5", state.BackgroundStatusCompleted)
	updated.Output = "finished"
	if err := store.PutBackgroundNotification(ctx, updated); err != nil {
		t.Fatalf("Put upsert: %v", err)
	}

	// Valid running subagent row -> recoverable child; mismatched parent/child
	// rows are not recoverable child claims. childOther belongs to owner, not parent.
	mismatchID := protocol.NewID(protocol.PrefixMessage)
	if err := store.PutBackgroundNotification(ctx, subagentBackgroundRec(mismatchID, parent.ID, childOther.ID, state.BackgroundStatusRunning)); err != nil {
		t.Fatalf("Put mismatch: %v", err)
	}
	ids, err := store.RecoverableBackgroundChildIDs(ctx)
	if err != nil || len(ids) != 1 || ids[0] != child.ID {
		t.Fatalf("RecoverableBackgroundChildIDs = %v, %v; want [%s]", ids, err, child.ID)
	}

	list, err := store.ListBackgroundNotifications(ctx)
	if err != nil || len(list) != 3 {
		t.Fatalf("ListBackgroundNotifications = %d, %v; want 3", len(list), err)
	}
	if list[0].NotificationID != shID {
		t.Fatalf("first marker = %s, want shell marker %s before subagent", list[0].NotificationID, shID)
	}
	got, err := store.BackgroundNotification(ctx, shID)
	if err != nil || got.Status != state.BackgroundStatusCompleted || got.Output != "finished" {
		t.Fatalf("BackgroundNotification = %+v, %v", got, err)
	}

	// Deleting the child session cascades the subagent marker.
	if err := store.DeleteSession(ctx, child.ID); err != nil {
		t.Fatalf("DeleteSession child: %v", err)
	}
	if _, err := store.BackgroundNotification(ctx, subID); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("marker after child delete = %v, want ErrNotFound", err)
	}

	// Deleting childOther cascades the mismatch marker via child_id FK.
	if err := store.DeleteSession(ctx, childOther.ID); err != nil {
		t.Fatalf("DeleteSession childOther: %v", err)
	}
	if _, err := store.BackgroundNotification(ctx, mismatchID); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("mismatch marker after child_id delete = %v, want ErrNotFound", err)
	}

	// Deleting the shell owner session drops its shell marker.
	if err := store.DeleteSession(ctx, owner.ID); err != nil {
		t.Fatalf("DeleteSession owner: %v", err)
	}
	if _, err := store.BackgroundNotification(ctx, shID); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("shell marker after owner delete = %v, want ErrNotFound", err)
	}

	// Workspace deletion cascades sessions and their markers too.
	wsMarker := protocol.NewID(protocol.PrefixMessage)
	if err := store.PutBackgroundNotification(ctx, shellBackgroundRec(wsMarker, parent.ID, "make test", state.BackgroundStatusRunning)); err != nil {
		t.Fatalf("Put workspace marker: %v", err)
	}
	if err := store.DeleteWorkspace(ctx, workspace.ID); err != nil {
		t.Fatalf("DeleteWorkspace: %v", err)
	}
	if _, err := store.BackgroundNotification(ctx, wsMarker); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("marker after workspace delete = %v, want ErrNotFound", err)
	}
}

// ReleaseChildExecutionClaims releases non-recoverable child claims while
// keeping the named recoverable child claims.
func TestReleaseChildExecutionClaimsKeepsRecoverable(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	root := createSession(t, store, workspace.ID, "root")
	childA, err := store.CreateChildSession(ctx, root.ID, "a", "")
	if err != nil {
		t.Fatalf("CreateChildSession a: %v", err)
	}
	childB, err := store.CreateChildSession(ctx, root.ID, "b", "")
	if err != nil {
		t.Fatalf("CreateChildSession b: %v", err)
	}
	for _, id := range []string{root.ID, childA.ID, childB.ID} {
		if _, err := store.AppendClaimedBatch(ctx, id,
			eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
		); err != nil {
			t.Fatalf("AppendClaimedBatch %s: %v", id, err)
		}
	}

	released, err := store.ReleaseChildExecutionClaims(ctx, childA.ID)
	if err != nil || released != 1 {
		t.Fatalf("ReleaseChildExecutionClaims = %d, %v; want 1 released", released, err)
	}
	if _, err := store.ExecutionClaim(ctx, childA.ID); err != nil {
		t.Fatalf("kept child claim: %v", err)
	}
	if _, err := store.ExecutionClaim(ctx, childB.ID); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("unkept child claim = %v, want ErrNotFound", err)
	}
	if _, err := store.ExecutionClaim(ctx, root.ID); err != nil {
		t.Fatalf("root claim untouched: %v", err)
	}
}

// Admission and marker deletion commit or roll back together. A failure in
// the DELETE step leaves neither message nor inbox item; a repeat admission
// after commit is idempotent on notificationID.
func TestAdmitBackgroundNotificationAtomicAndIdempotent(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "s")

	id1 := protocol.NewID(protocol.PrefixMessage)
	rec := shellBackgroundRec(id1, session.ID, "echo hi", state.BackgroundStatusCompleted)
	rec.Output = "hi"
	if err := store.PutBackgroundNotification(ctx, rec); err != nil {
		t.Fatalf("Put: %v", err)
	}

	msg, item, err := store.AdmitBackgroundNotification(ctx, session.ID, id1, "<shell>hi</shell>",
		protocol.InboxDeliverySteer, state.InboxSource{Type: "job", ID: rec.JobID}, 10)
	if err != nil {
		t.Fatalf("AdmitBackgroundNotification: %v", err)
	}
	if msg.ID != id1 || item.ID != id1 || item.SourceType != "job" || item.SourceID != rec.JobID {
		t.Fatalf("admitted message/item = %+v / %+v, want IDs %s and job source", msg, item, id1)
	}
	if _, err := store.BackgroundNotification(ctx, id1); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("marker after admission = %v, want cleared", err)
	}

	// A repeated admission with the same notificationID never adds a message.
	msg2, item2, err := store.AdmitBackgroundNotification(ctx, session.ID, id1, "<shell>hi</shell>",
		protocol.InboxDeliverySteer, state.InboxSource{Type: "job", ID: rec.JobID}, 10)
	if err != nil || msg2.ID != msg.ID || item2.ID != item.ID {
		t.Fatalf("idempotent repeat = %+v, %+v, %v", msg2, item2, err)
	}
	messages, err := store.ListMessages(ctx, session.ID)
	if err != nil || len(messages) != 1 {
		t.Fatalf("ListMessages after repeat = %d, %v; want 1", len(messages), err)
	}
	openItems, err := store.ListInbox(ctx, session.ID)
	if err != nil || len(openItems) != 1 {
		t.Fatalf("ListInbox after repeat = %d, %v; want 1", len(openItems), err)
	}

	// Fault injection on the marker DELETE must roll back the message.created
	// and inbox.enqueued inserts in the same transaction.
	id2 := protocol.NewID(protocol.PrefixMessage)
	if err := store.PutBackgroundNotification(ctx, shellBackgroundRec(id2, session.ID, "echo two", state.BackgroundStatusCompleted)); err != nil {
		t.Fatalf("Put second: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx, `
		CREATE TRIGGER fail_background_clear BEFORE DELETE ON background_notifications
		BEGIN SELECT RAISE(ABORT, 'injected marker clear failure'); END`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	_, _, err = store.AdmitBackgroundNotification(ctx, session.ID, id2, "<shell>two</shell>",
		protocol.InboxDeliverySteer, state.InboxSource{Type: "job", ID: "job_two"}, 10)
	if err == nil {
		t.Fatal("AdmitBackgroundNotification succeeded despite DELETE trigger failure")
	}
	if _, err := store.BackgroundNotification(ctx, id2); err != nil {
		t.Fatalf("marker after rolled-back clear must remain: %v", err)
	}
	if _, err := store.GetInboxItem(ctx, id2); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("inbox item after rollback = %v, want ErrNotFound", err)
	}
	messages, err = store.ListMessages(ctx, session.ID)
	if err != nil || len(messages) != 1 {
		t.Fatalf("messages after rollback = %d, %v; want still 1 (no orphan message)", len(messages), err)
	}
	openItems, err = store.ListInbox(ctx, session.ID)
	if err != nil || len(openItems) != 1 {
		t.Fatalf("inbox after rollback = %d, %v; want still 1", len(openItems), err)
	}

	if _, err := store.DB.ExecContext(ctx, `DROP TRIGGER fail_background_clear`); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}
	if _, _, err := store.AdmitBackgroundNotification(ctx, session.ID, id2, "<shell>two</shell>",
		protocol.InboxDeliverySteer, state.InboxSource{Type: "job", ID: "job_two"}, 10); err != nil {
		t.Fatalf("retry after trigger drop: %v", err)
	}
	if _, err := store.BackgroundNotification(ctx, id2); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("marker after retry = %v, want cleared", err)
	}

	// A full inbox also rolls back without clearing the marker.
	id3 := protocol.NewID(protocol.PrefixMessage)
	if err := store.PutBackgroundNotification(ctx, shellBackgroundRec(id3, session.ID, "echo three", state.BackgroundStatusCompleted)); err != nil {
		t.Fatalf("Put third: %v", err)
	}
	_, _, err = store.AdmitBackgroundNotification(ctx, session.ID, id3, "<shell>three</shell>",
		protocol.InboxDeliverySteer, state.InboxSource{Type: "job", ID: "job_three"}, 1)
	if !errors.Is(err, state.ErrInboxFull) {
		t.Fatalf("full inbox error = %v, want ErrInboxFull", err)
	}
	if _, err := store.BackgroundNotification(ctx, id3); err != nil {
		t.Fatalf("marker after ErrInboxFull must remain for retry: %v", err)
	}

	// Admission into a deleted session fails closed and never admits.
	if err := store.DeleteSession(ctx, session.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	// Seed marker cannot exist after cascade; admit for deleted session anyway.
	_, _, err = store.AdmitBackgroundNotification(ctx, session.ID, protocol.NewID(protocol.PrefixMessage), "note",
		protocol.InboxDeliverySteer, state.InboxSource{Type: "job", ID: "job_x"}, 10)
	if !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("admit to deleted session = %v, want ErrNotFound", err)
	}
}
