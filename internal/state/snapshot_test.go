package state_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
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

// TestStepSnapshotsAreProjectedFromTheLogAndSurviveReopen protects step
// snapshot rows as durable projections of step events.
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

// Historical session.revert.committed events from older databases still replay
// their projection exactly, including clearing legacy revert_json.
func TestHistoricalRevertCommitEventProjectsBoundaryTruncation(t *testing.T) {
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
	postBoundary := appendStep(t, store, session.ID, &protocol.StepEndedData{
		Step:           3,
		SnapshotID:     protocol.NewID(protocol.PrefixSnapshot),
		SnapshotTreeID: "7777777777777777777777777777777777777777",
	})

	if _, err := store.DB.ExecContext(ctx,
		`UPDATE sessions SET revert_json = ? WHERE id = ?`,
		`{"snapshotID":"legacy"}`, session.ID); err != nil {
		t.Fatalf("seed legacy revert_json: %v", err)
	}
	committed, err := json.Marshal(protocol.SessionRevertCommittedData{
		SnapshotID:       eventSnapshotID(t, boundaryEvent),
		Step:             2,
		BoundaryEventSeq: boundaryEvent.Seq,
		LastMessageID:    firstAnswer,
		LastMessageMs:    boundary[1].CreatedMs,
	})
	if err != nil {
		t.Fatal(err)
	}
	event, err := store.Append(ctx, session.ID, protocol.EventSessionRevertCommitted, protocol.EventVersion1, committed)
	if err != nil {
		t.Fatalf("append historical session.revert.committed: %v", err)
	}
	if event.Type != protocol.EventSessionRevertCommitted {
		t.Errorf("event type = %s, want %s", event.Type, protocol.EventSessionRevertCommitted)
	}

	messages, err := store.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(messages) != 2 || messages[0].ID != first.ID || messages[1].ID != firstAnswer {
		t.Errorf("messages after replay = %+v, want the boundary pair", messages)
	}
	if messages, err := store.GetMessage(ctx, second.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("post-boundary message survived historical projection (%v, %v)", messages, err)
	}
	inbox, err := store.ListInbox(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListInbox: %v", err)
	}
	for _, item := range inbox {
		if item.ID != firstItem.ID {
			t.Errorf("post-boundary inbox item survived historical projection: %+v", item)
		}
	}
	todos, err := store.ListTodos(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListTodos: %v", err)
	}
	if len(todos) != 1 || todos[0].Content != "keep the boundary todo" {
		t.Errorf("todos after historical projection = %+v, want the boundary list", todos)
	}
	if _, err := store.StagedRevert(ctx, session.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("legacy revert_json after historical clear projection = %v, want ErrNotFound", err)
	}
	if _, err := store.GetSnapshot(ctx, eventSnapshotID(t, postBoundary)); err != nil {
		t.Errorf("post-boundary snapshot row must not be pruned by replay: %v", err)
	}
	skills, err := store.ListSessionSkills(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListSessionSkills: %v", err)
	}
	if len(skills) != 1 || skills[0].SkillID != "skill_keep" {
		t.Errorf("skills after historical projection = %+v, want only skill_keep", skills)
	}
}

// Legacy revert_json and revert_original rows survive untouched as data, and
// never block immediate move, move controls, or fork.
func TestLegacyStagedRevertDoesNotBlockMoveOrFork(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")

	legacy := state.StagedRevert{
		SnapshotID:         protocol.NewID(protocol.PrefixSnapshot),
		Step:               1,
		TargetTreeID:       "5555555555555555555555555555555555555555",
		OriginalSnapshotID: protocol.NewID(protocol.PrefixSnapshot),
		OriginalTreeID:     "6666666666666666666666666666666666666666",
		CreatedMs:          12345,
	}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB.ExecContext(ctx,
		`UPDATE sessions SET revert_json = ? WHERE id = ?`, string(raw), session.ID); err != nil {
		t.Fatalf("seed revert_json: %v", err)
	}
	if err := store.RecordSnapshot(ctx, state.Snapshot{
		ID: legacy.OriginalSnapshotID, SessionID: session.ID, Kind: state.SnapshotKindRevertOriginal,
		TreeID: legacy.OriginalTreeID,
	}); err != nil {
		t.Fatalf("RecordSnapshot legacy revert_original: %v", err)
	}

	read, err := store.StagedRevert(ctx, session.ID)
	if err != nil || !reflect.DeepEqual(read, &legacy) {
		t.Fatalf("StagedRevert = %+v, %v; want %+v", read, err, &legacy)
	}
	if _, err := store.SessionState(ctx, session.ID); err != nil {
		t.Fatalf("SessionState with legacy staged revert: %v", err)
	}

	target := t.TempDir()
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.PutSessionMoveControl(ctx, session.ID, resolved, ""); err != nil {
		t.Fatalf("PutSessionMoveControl with legacy staged revert: %v", err)
	}
	moved, applied, err := store.ApplySessionMoveControl(ctx, session.ID, "")
	if err != nil || !applied || moved.Directory != resolved {
		t.Fatalf("ApplySessionMoveControl = %+v, %v, %v", moved, applied, err)
	}

	otherTarget := t.TempDir()
	if _, err := store.MoveSessionDirectory(ctx, session.ID, otherTarget); err != nil {
		t.Fatalf("MoveSessionDirectory with legacy staged revert: %v", err)
	}
	fork, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession with legacy staged revert: %v", err)
	}
	if _, err := store.StagedRevert(ctx, fork.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("fork inherited legacy revert_json = %v, want ErrNotFound", err)
	}
	stillThere, err := store.StagedRevert(ctx, session.ID)
	if err != nil || !reflect.DeepEqual(stillThere, &legacy) {
		t.Errorf("source legacy revert_json after move/fork = %+v, %v; want unchanged %+v", stillThere, err, &legacy)
	}
	if _, err := store.GetSnapshot(ctx, legacy.OriginalSnapshotID); err != nil {
		t.Errorf("legacy revert_original snapshot row was removed: %v", err)
	}
}
