package state_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/todo"
	"github.com/ijkzen/artemis/protocol"
)

// appendStep records a step boundary with its snapshot metadata and returns
// the stored event.
func appendStep(t *testing.T, store *state.Store, sessionID string, data protocol.EventData) state.Event {
	t.Helper()
	eventType := protocol.EventStepStarted
	if _, ok := data.(*protocol.StepEndedData); ok {
		eventType = protocol.EventStepEnded
	}
	events, err := store.AppendBatch(context.Background(), sessionID, eventInput(t, eventType, data))
	if err != nil {
		t.Fatalf("AppendBatch %s: %v", eventType, err)
	}
	return events[0]
}

func TestStepSnapshotsAreProjectedFromTheLogAndSurviveReopen(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")

	start := appendStep(t, store, session.ID, &protocol.StepStartedData{
		Step:           1,
		MessageID:      protocol.NewID(protocol.PrefixMessage),
		SnapshotID:     protocol.NewID(protocol.PrefixSnapshot),
		SnapshotTreeID: "1111111111111111111111111111111111111111",
	})
	end := appendStep(t, store, session.ID, &protocol.StepEndedData{
		Step:           1,
		SnapshotID:     protocol.NewID(protocol.PrefixSnapshot),
		SnapshotTreeID: "2222222222222222222222222222222222222222",
		SnapshotFiles: []protocol.SnapshotFileData{
			{Path: "main.go", Status: "modified"},
			{Path: "new.txt", Status: "added"},
		},
	})

	startSnapshot, err := store.GetSnapshot(ctx, eventSnapshotID(t, start))
	if err != nil {
		t.Fatalf("GetSnapshot start: %v", err)
	}
	if startSnapshot.Kind != state.SnapshotKindStepStart || startSnapshot.Step != 1 ||
		startSnapshot.TreeID != "1111111111111111111111111111111111111111" ||
		startSnapshot.EventSeq != start.Seq || startSnapshot.MessageOrd != 0 {
		t.Errorf("start snapshot = %+v, want step_start step 1 at seq %d", startSnapshot, start.Seq)
	}

	endSnapshot, err := store.GetSnapshot(ctx, eventSnapshotID(t, end))
	if err != nil {
		t.Fatalf("GetSnapshot end: %v", err)
	}
	if endSnapshot.Kind != state.SnapshotKindStepEnd || endSnapshot.TreeID != "2222222222222222222222222222222222222222" {
		t.Errorf("end snapshot = %+v, want step_end with its tree", endSnapshot)
	}
	wantFiles := []state.SnapshotFile{
		{Path: "main.go", Status: "modified"},
		{Path: "new.txt", Status: "added"},
	}
	if !reflect.DeepEqual(endSnapshot.Files, wantFiles) {
		t.Errorf("files = %+v, want %+v", endSnapshot.Files, wantFiles)
	}

	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reopened, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if _, err := reopened.GetSnapshot(ctx, endSnapshot.ID); err != nil {
		t.Fatalf("GetSnapshot after reopen: %v", err)
	}
}

// eventSnapshotID returns the snapshot ID carried by a step event payload.
func eventSnapshotID(t *testing.T, e state.Event) string {
	t.Helper()
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		t.Fatalf("decode %s: %v", e.Type, err)
	}
	switch typed := data.(type) {
	case *protocol.StepStartedData:
		return typed.SnapshotID
	case *protocol.StepEndedData:
		return typed.SnapshotID
	}
	t.Fatalf("event %s carries no snapshot ID", e.Type)
	return ""
}

func TestRevertCommitTruncatesMessagesInboxAndTodosAtTheBoundary(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")

	first, firstItem := admitPrompt(t, store, session.ID, "", "first question", protocol.InboxDeliveryQueue)
	firstAnswer := protocol.NewID(protocol.PrefixMessage)
	if _, err := store.AppendBatch(ctx, session.ID,
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: firstAnswer, Step: 1}),
		eventInput(t, protocol.EventMessageCompleted, &protocol.MessageCompletedData{MessageID: firstAnswer, Text: "first answer"}),
		eventInput(t, protocol.EventInboxConsumed, &protocol.InboxConsumedData{ItemID: firstItem.ID}),
	); err != nil {
		t.Fatalf("first turn: %v", err)
	}
	if _, _, err := store.ReplaceTodos(ctx, session.ID, []todo.Input{{Content: "keep the boundary todo", Status: todo.Pending}}); err != nil {
		t.Fatalf("ReplaceTodos: %v", err)
	}
	if _, err := store.AppendBatch(ctx, session.ID, eventInput(t, protocol.EventSessionSkillActivated,
		&protocol.SessionSkillActivatedData{SkillID: "skill_keep"})); err != nil {
		t.Fatalf("activate skill_keep: %v", err)
	}

	// The boundary keeps the first user and assistant message.
	boundary, err := store.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(boundary) != 2 {
		t.Fatalf("boundary messages = %d, want 2", len(boundary))
	}
	boundaryEvent := appendStep(t, store, session.ID, &protocol.StepStartedData{
		Step:           2,
		MessageID:      protocol.NewID(protocol.PrefixMessage),
		SnapshotID:     protocol.NewID(protocol.PrefixSnapshot),
		SnapshotTreeID: "3333333333333333333333333333333333333333",
	})

	second, _ := admitPrompt(t, store, session.ID, "", "second question", protocol.InboxDeliveryQueue)
	secondAnswer := protocol.NewID(protocol.PrefixMessage)
	if _, err := store.AppendBatch(ctx, session.ID,
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: secondAnswer, Step: 3}),
		eventInput(t, protocol.EventMessageCompleted, &protocol.MessageCompletedData{MessageID: secondAnswer, Text: "second answer"}),
	); err != nil {
		t.Fatalf("second turn: %v", err)
	}
	if _, _, err := store.ReplaceTodos(ctx, session.ID, []todo.Input{{Content: "later todo", Status: todo.Pending}}); err != nil {
		t.Fatalf("ReplaceTodos: %v", err)
	}
	if _, err := store.AppendBatch(ctx, session.ID, eventInput(t, protocol.EventSessionSkillActivated,
		&protocol.SessionSkillActivatedData{SkillID: "skill_drop"})); err != nil {
		t.Fatalf("activate skill_drop: %v", err)
	}
	// A step beyond the boundary records its own snapshots; the commit must
	// drop their rows so they are no longer revert targets.
	postBoundary := appendStep(t, store, session.ID, &protocol.StepEndedData{
		Step:           3,
		SnapshotID:     protocol.NewID(protocol.PrefixSnapshot),
		SnapshotTreeID: "7777777777777777777777777777777777777777",
	})

	staged := state.StagedRevert{
		SnapshotID:         eventSnapshotID(t, boundaryEvent),
		Step:               2,
		BoundaryEventSeq:   boundaryEvent.Seq,
		TargetTreeID:       "3333333333333333333333333333333333333333",
		OriginalSnapshotID: protocol.NewID(protocol.PrefixSnapshot),
		OriginalTreeID:     "4444444444444444444444444444444444444444",
		MessageOrd:         2,
		Files:              []state.SnapshotFile{{Path: "main.go", Status: "modified"}},
		Diff:               "diff --git a/main.go b/main.go\n",
	}
	if err := store.StageRevert(ctx, session.ID, state.Snapshot{
		ID:        staged.OriginalSnapshotID,
		SessionID: session.ID,
		Step:      staged.Step,
		Kind:      state.SnapshotKindRevertOriginal,
		TreeID:    staged.OriginalTreeID,
		Files:     staged.Files,
	}, staged); err != nil {
		t.Fatalf("StageRevert: %v", err)
	}

	event, err := store.CommitRevert(ctx, session.ID, staged, protocol.SessionRevertCommittedData{
		SnapshotID:       staged.SnapshotID,
		Step:             staged.Step,
		BoundaryEventSeq: staged.BoundaryEventSeq,
		LastMessageID:    firstAnswer,
		LastMessageMs:    boundary[1].CreatedMs,
	})
	if err != nil {
		t.Fatalf("CommitRevert: %v", err)
	}
	if event.Type != protocol.EventSessionRevertCommitted {
		t.Errorf("event type = %s, want %s", event.Type, protocol.EventSessionRevertCommitted)
	}

	messages, err := store.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(messages) != 2 || messages[0].ID != first.ID || messages[1].ID != firstAnswer {
		t.Errorf("messages after commit = %+v, want the boundary pair", messages)
	}
	if messages, err := store.GetMessage(ctx, second.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("post-boundary message survived revert (%v, %v)", messages, err)
	}
	inbox, err := store.ListInbox(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListInbox: %v", err)
	}
	for _, item := range inbox {
		if item.ID == firstItem.ID {
			continue
		}
		t.Errorf("post-boundary inbox item survived revert: %+v", item)
	}

	todos, err := store.ListTodos(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListTodos: %v", err)
	}
	if len(todos) != 1 || todos[0].Content != "keep the boundary todo" {
		t.Errorf("todos after revert = %+v, want the boundary list", todos)
	}

	if _, err := store.StagedRevert(ctx, session.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("staged revert after commit = %v, want ErrNotFound", err)
	}
	if _, err := store.GetSnapshot(ctx, staged.OriginalSnapshotID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("original snapshot after commit = %v, want it removed", err)
	}
	if _, err := store.GetSnapshot(ctx, eventSnapshotID(t, postBoundary)); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("post-boundary snapshot after commit = %v, want it removed", err)
	}
	skills, err := store.ListSessionSkills(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListSessionSkills: %v", err)
	}
	if len(skills) != 1 || skills[0].SkillID != "skill_keep" {
		t.Errorf("skills after commit = %+v, want only skill_keep", skills)
	}
	if _, err := store.GetSnapshot(ctx, staged.SnapshotID); err != nil {
		t.Errorf("boundary snapshot after commit = %v, want it kept", err)
	}

	synced, err := store.SessionState(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionState: %v", err)
	}
	if len(synced.Messages) != 2 || len(synced.Todos) != 1 {
		t.Errorf("sync read = %d messages, %d todos, want the truncated state", len(synced.Messages), len(synced.Todos))
	}
}

func TestStagedRevertRoundTripsAndClearRestoresTheState(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")

	staged := state.StagedRevert{
		SnapshotID:         protocol.NewID(protocol.PrefixSnapshot),
		Step:               1,
		BoundaryEventSeq:   2,
		TargetTreeID:       "5555555555555555555555555555555555555555",
		OriginalSnapshotID: protocol.NewID(protocol.PrefixSnapshot),
		OriginalTreeID:     "6666666666666666666666666666666666666666",
		MessageOrd:         0,
		Files:              []state.SnapshotFile{{Path: "gone.txt", Status: "deleted"}},
		Diff:               "diff --git a/gone.txt b/gone.txt\n",
	}
	if err := store.StageRevert(ctx, session.ID, state.Snapshot{
		ID:        staged.OriginalSnapshotID,
		SessionID: session.ID,
		Step:      staged.Step,
		Kind:      state.SnapshotKindRevertOriginal,
		TreeID:    staged.OriginalTreeID,
	}, staged); err != nil {
		t.Fatalf("StageRevert: %v", err)
	}

	read, err := store.StagedRevert(ctx, session.ID)
	if err != nil {
		t.Fatalf("StagedRevert: %v", err)
	}
	if !reflect.DeepEqual(read, &staged) {
		// StageRevert stamps the record with its creation time.
		staged.CreatedMs = read.CreatedMs
		if read.CreatedMs == 0 || !reflect.DeepEqual(read, &staged) {
			t.Errorf("staged revert = %+v, want %+v", read, staged)
		}
	}
	synced, err := store.SessionState(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionState: %v", err)
	}
	if synced.Revert == nil || synced.Revert.SnapshotID != staged.SnapshotID {
		t.Errorf("sync revert = %+v, want the staged revert", synced.Revert)
	}

	if _, err := store.ClearRevert(ctx, session.ID, staged.SnapshotID); err != nil {
		t.Fatalf("ClearRevert: %v", err)
	}
	if _, err := store.StagedRevert(ctx, session.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("staged revert after clear = %v, want ErrNotFound", err)
	}
	if _, err := store.GetSnapshot(ctx, staged.OriginalSnapshotID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("original snapshot after clear = %v, want it removed", err)
	}
}

func TestActiveDescendantsCreatedAfterTheBoundary(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	parent := createSession(t, store, workspace.ID, "")
	child, err := store.CreateChildSession(ctx, parent.ID, "child", "")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	admitPrompt(t, store, child.ID, "", "do work", protocol.InboxDeliveryQueue)

	active, err := store.ActiveDescendantsCreatedAfter(ctx, parent.ID, parent.CreatedMs-1)
	if err != nil {
		t.Fatalf("ActiveDescendantsCreatedAfter: %v", err)
	}
	if len(active) != 1 || active[0] != child.ID {
		t.Errorf("active descendants = %v, want [%s]", active, child.ID)
	}
	active, err = store.ActiveDescendantsCreatedAfter(ctx, parent.ID, child.CreatedMs)
	if err != nil {
		t.Fatalf("ActiveDescendantsCreatedAfter later: %v", err)
	}
	if len(active) != 0 {
		t.Errorf("active descendants after the child = %v, want none", active)
	}
}
