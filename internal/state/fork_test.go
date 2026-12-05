package state_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/todo"
	"github.com/ijkzen/artemis/protocol"
)

// forkHistory builds a session with one completed turn, a compaction, a todo
// list, an active skill, a rename, a pending inbox item, and an attachment.
// It returns the session, its attachment, and the source's user prompts in
// creation order.
func forkHistory(t *testing.T, store *state.Store) (*state.Session, *state.Attachment, []*state.Message) {
	t.Helper()
	ctx := context.Background()
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "source")

	attachment, err := store.CreateAttachment(ctx, state.NewAttachment{
		SessionID: session.ID,
		Filename:  "note.txt",
		Reader:    strings.NewReader("attached bytes"),
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	first, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text: "first question", Delivery: protocol.InboxDeliveryQueue,
		AttachmentIDs: []string{attachment.ID},
	}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt first: %v", err)
	}

	execution, err := store.Append(ctx, session.ID, protocol.EventExecutionStarted, protocol.EventVersion1,
		[]byte(`{"model":"fake"}`))
	if err != nil {
		t.Fatalf("append execution.started: %v", err)
	}
	assistantID := protocol.NewID(protocol.PrefixMessage)
	startSnapshot := protocol.NewID(protocol.PrefixSnapshot)
	endSnapshot := protocol.NewID(protocol.PrefixSnapshot)
	if _, err := store.AppendBatch(ctx, session.ID,
		eventInput(t, protocol.EventInboxDelivered, &protocol.InboxDeliveredData{
			ItemID: first.ID, ExecutionID: execution.ID,
		}),
		eventInput(t, protocol.EventStepStarted, &protocol.StepStartedData{
			Step: 1, MessageID: assistantID,
			SnapshotID: startSnapshot, SnapshotTreeID: strings.Repeat("1", 40),
		}),
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{
			MessageID: assistantID, Step: 1,
		}),
		eventInput(t, protocol.EventMessageCompleted, &protocol.MessageCompletedData{
			MessageID: assistantID, Text: "first answer",
			Usage: &protocol.UsageData{InputTokens: 7, OutputTokens: 2},
		}),
		eventInput(t, protocol.EventStepEnded, &protocol.StepEndedData{
			Step: 1, SnapshotID: endSnapshot, SnapshotTreeID: strings.Repeat("2", 40),
			SnapshotFiles: []protocol.SnapshotFileData{{Path: "main.go", Status: "modified"}},
		}),
		eventInput(t, protocol.EventInboxConsumed, &protocol.InboxConsumedData{ItemID: first.ID}),
		eventInput(t, protocol.EventExecutionSucceeded, &protocol.ExecutionSucceededData{}),
	); err != nil {
		t.Fatalf("append completed turn: %v", err)
	}

	second, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text: "second question", Delivery: protocol.InboxDeliveryQueue,
	}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt second: %v", err)
	}
	if _, err := store.AppendCompaction(ctx, session.ID, state.CompactionInput{
		Agent:                      "compaction",
		Trigger:                    protocol.CompactionTriggerManual,
		Summary:                    "## Objective\nkeep the history",
		FirstKeptMessageID:         second.ID,
		SummarizedThroughMessageID: first.ID,
		BeforeTokens:               100,
		AfterTokens:                40,
	}); err != nil {
		t.Fatalf("AppendCompaction: %v", err)
	}
	if _, _, err := store.ReplaceTodos(ctx, session.ID, []todo.Input{
		{Content: "write the code", Status: todo.Completed},
		{Content: "review the code", Status: todo.InProgress},
	}); err != nil {
		t.Fatalf("ReplaceTodos: %v", err)
	}
	if _, err := store.Append(ctx, session.ID, protocol.EventSessionSkillActivated, protocol.EventVersion1,
		[]byte(`{"skillID":"go-testing"}`)); err != nil {
		t.Fatalf("append session.skill.activated: %v", err)
	}
	if _, err := store.RenameSession(ctx, session.ID, "renamed source"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	waiting, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text: "waiting question", Delivery: protocol.InboxDeliverySteer,
	}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt waiting: %v", err)
	}
	return session, attachment, []*state.Message{first, second, waiting}
}

// payloadIDs returns every prefixed ID carried by one event payload.
func payloadIDs(t *testing.T, e state.Event) []string {
	t.Helper()
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		t.Fatalf("decode %s: %v", e.Type, err)
	}
	switch typed := data.(type) {
	case *protocol.SessionCreatedData, *protocol.SessionForkedData,
		*protocol.SessionRenamedData, *protocol.SessionDeletedData,
		*protocol.SessionSkillActivatedData, *protocol.ExecutionStartedData,
		*protocol.ExecutionSucceededData, *protocol.ExecutionFailedData,
		*protocol.ExecutionInterruptedData:
		return nil
	case *protocol.MessageCreatedData:
		ids := []string{typed.MessageID}
		for _, attachment := range typed.Attachments {
			ids = append(ids, attachment.AttachmentID)
		}
		return ids
	case *protocol.MessageStartedData:
		return []string{typed.MessageID}
	case *protocol.MessageCompletedData:
		return []string{typed.MessageID}
	case *protocol.InboxEnqueuedData:
		return []string{typed.ItemID, typed.MessageID}
	case *protocol.InboxDeliveredData:
		return []string{typed.ItemID, typed.ExecutionID}
	case *protocol.InboxConsumedData:
		return []string{typed.ItemID}
	case *protocol.InboxResetData:
		return []string{typed.ItemID}
	case *protocol.StepStartedData:
		return []string{typed.MessageID, typed.SnapshotID}
	case *protocol.StepEndedData:
		return []string{typed.SnapshotID}
	case *protocol.ToolCalledData:
		return []string{typed.ToolCallID, typed.MessageID}
	case *protocol.ToolSuccessData:
		ids := []string{typed.ToolCallID}
		for _, part := range typed.Content {
			if part.AttachmentID != "" {
				ids = append(ids, part.AttachmentID)
			}
		}
		return ids
	case *protocol.ToolFailedData:
		ids := []string{typed.ToolCallID}
		for _, part := range typed.Content {
			if part.AttachmentID != "" {
				ids = append(ids, part.AttachmentID)
			}
		}
		return ids
	case *protocol.TodoUpdatedData:
		ids := make([]string, len(typed.Todos))
		for i, item := range typed.Todos {
			ids[i] = item.ID
		}
		return ids
	case *protocol.SessionCompactedData:
		return []string{typed.CompactionID, typed.FirstKeptMessageID, typed.SummarizedThroughMessageID}
	case *protocol.SessionRevertCommittedData:
		return []string{typed.SnapshotID, typed.LastMessageID}
	case *protocol.SessionRevertClearedData:
		return []string{typed.SnapshotID}
	}
	t.Fatalf("event %s carries IDs this test does not model", e.Type)
	return nil
}

// idSet collects the event IDs and payload IDs of a log.
func idSet(t *testing.T, events []state.Event) map[string]struct{} {
	t.Helper()
	ids := map[string]struct{}{}
	for _, e := range events {
		ids[e.ID] = struct{}{}
		for _, id := range payloadIDs(t, e) {
			if id != "" {
				ids[id] = struct{}{}
			}
		}
	}
	return ids
}

func TestForkCopiesTheDurableHistoryUnderFreshIdentifiers(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	session, attachment, _ := forkHistory(t, store)
	sourceLog := readLog(t, store, session.ID, 0)

	fork, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	if fork.ID == session.ID || !protocol.ValidID(fork.ID) || !strings.HasPrefix(fork.ID, protocol.PrefixSession) {
		t.Fatalf("fork ID = %q, want a fresh ses_ ID", fork.ID)
	}
	if fork.WorkspaceID != session.WorkspaceID || fork.Directory != session.Directory ||
		fork.AgentID != session.AgentID || fork.Title != "renamed source" || fork.Status != state.StatusIdle ||
		fork.ParentID != "" || fork.Depth != 0 {
		t.Errorf("fork = %+v, want a root copy of %+v", *fork, *session)
	}

	// The source log is untouched: a fork reads it, it does not rewrite it.
	if after := readLog(t, store, session.ID, 0); !reflect.DeepEqual(after, sourceLog) {
		t.Errorf("source log changed by fork: %v, want %v", eventSeqs(after), eventSeqs(sourceLog))
	}

	forkLog := readLog(t, store, fork.ID, 0)
	if len(forkLog) != len(sourceLog) {
		t.Fatalf("fork log has %d events, want the source's %d", len(forkLog), len(sourceLog))
	}
	first := forkLog[0]
	forked, err := protocol.DecodeEventData(first.Type, first.Version, first.Data)
	if err != nil {
		t.Fatalf("decode first fork event: %v", err)
	}
	forkedData, ok := forked.(*protocol.SessionForkedData)
	if !ok {
		t.Fatalf("first fork event = %s, want session.forked", first.Type)
	}
	if first.Seq != 1 || first.Type != protocol.EventSessionForked || first.SessionID != fork.ID ||
		first.WorkspaceID != session.WorkspaceID {
		t.Errorf("first fork event = %+v, want session.forked at seq 1 of %s", first, fork.ID)
	}
	if forkedData.ForkedFromSessionID != session.ID || forkedData.WorkspaceID != session.WorkspaceID ||
		forkedData.Directory != session.Directory || forkedData.AgentID != session.AgentID {
		t.Errorf("session.forked payload = %+v, want the source and the fork's fixed fields", *forkedData)
	}

	// The remaining events keep the source's order under a fresh sequence
	// space, and every ID is newly minted.
	sourceIDs := idSet(t, sourceLog)
	forkIDs := idSet(t, forkLog)
	for i := range sourceLog {
		wantType := sourceLog[i].Type
		if i == 0 {
			wantType = protocol.EventSessionForked
		}
		if forkLog[i].Type != wantType || forkLog[i].Version != sourceLog[i].Version ||
			forkLog[i].Seq != int64(i+1) || forkLog[i].CreatedMs == 0 {
			t.Errorf("fork event %d = %s v%d seq %d, want %s v%d seq %d",
				i+1, forkLog[i].Type, forkLog[i].Version, forkLog[i].Seq,
				wantType, sourceLog[i].Version, i+1)
		}
	}
	for id := range forkIDs {
		if !protocol.ValidID(id) {
			t.Errorf("fork ID %q is not a prefixed UUIDv7", id)
		}
		if _, reused := sourceIDs[id]; reused {
			t.Errorf("fork reused source ID %q", id)
		}
	}
	if len(forkIDs) != len(sourceIDs) {
		t.Errorf("fork has %d IDs, want the source's %d", len(forkIDs), len(sourceIDs))
	}

	// The replayed projections carry the same content under the new IDs.
	sourceState, err := store.SessionState(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionState source: %v", err)
	}
	forkState, err := store.SessionState(ctx, fork.ID)
	if err != nil {
		t.Fatalf("SessionState fork: %v", err)
	}
	assertSameHistory(t, sourceState, forkState)

	// The attachment row belongs to the fork, and its bytes are readable.
	if len(forkState.Messages[0].Attachments) != 1 {
		t.Fatalf("fork prompt attachments = %+v, want the copied attachment", forkState.Messages[0].Attachments)
	}
	forkAttachment := forkState.Messages[0].Attachments[0]
	if forkAttachment.ID == attachment.ID || forkAttachment.SessionID != fork.ID ||
		forkAttachment.SHA256 != attachment.SHA256 || forkAttachment.Filename != attachment.Filename {
		t.Errorf("fork attachment = %+v, want a copy of %+v in the fork", forkAttachment, *attachment)
	}
	content, metadata, err := store.OpenAttachment(ctx, forkAttachment.ID)
	if err != nil {
		t.Fatalf("OpenAttachment(fork): %v", err)
	}
	bytes, err := io.ReadAll(content)
	_ = content.Close()
	if err != nil || string(bytes) != "attached bytes" || metadata.ID != forkAttachment.ID {
		t.Errorf("fork attachment bytes = %q, %v; want the copied content", bytes, err)
	}

	// The fork is independent: deleting the source leaves it untouched. Its
	// event log, projections, snapshots, and attachments all live under the
	// fork's own session ID.
	if err := store.DeleteSession(ctx, session.ID); err != nil {
		t.Fatalf("DeleteSession(source): %v", err)
	}
	if _, err := store.GetSession(ctx, fork.ID); err != nil {
		t.Fatalf("GetSession(fork) after deleting the source: %v", err)
	}
	if afterDelete, err := store.SessionState(ctx, fork.ID); err != nil {
		t.Errorf("SessionState(fork) after deleting the source: %v", err)
	} else if len(afterDelete.Messages) != len(forkState.Messages) {
		t.Errorf("fork messages changed when the source was deleted: %d, want %d",
			len(afterDelete.Messages), len(forkState.Messages))
	}
	if _, metadata, err := store.OpenAttachment(ctx, forkAttachment.ID); err != nil || metadata.SessionID != fork.ID {
		t.Errorf("fork attachment after deleting the source = %+v, %v", metadata, err)
	}
	if snapshots, err := store.ListSnapshots(ctx, fork.ID); err != nil || len(snapshots) != 2 {
		t.Errorf("fork snapshots after deleting the source = %d, %v; want 2", len(snapshots), err)
	}

	if err := store.DeleteSession(ctx, fork.ID); err != nil {
		t.Fatalf("DeleteSession(fork): %v", err)
	}
	if _, err := store.GetSession(ctx, fork.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("GetSession(fork) after delete = %v, want ErrNotFound", err)
	}
}

// assertSameHistory compares the content of two session projections. IDs and
// timestamps are expected to differ; everything the user asked to keep is not.
func assertSameHistory(t *testing.T, source, fork *state.SessionState) {
	t.Helper()
	if len(fork.Messages) != len(source.Messages) {
		t.Fatalf("fork has %d messages, want %d", len(fork.Messages), len(source.Messages))
	}
	for i := range source.Messages {
		want, got := source.Messages[i], fork.Messages[i]
		if got.ID == want.ID {
			t.Errorf("message %d reuses the source ID %q", i, want.ID)
		}
		if got.Role != want.Role || got.Text != want.Text || got.Status != want.Status || got.Step != want.Step ||
			!reflect.DeepEqual(got.Usage, want.Usage) || len(got.Attachments) != len(want.Attachments) {
			t.Errorf("fork message %d = %+v, want the source's content %+v", i, got, want)
		}
		for j := range want.Attachments {
			if got.Attachments[j].ID == want.Attachments[j].ID {
				t.Errorf("message %d attachment %d reuses the source ID", i, j)
			}
		}
	}

	if len(fork.Todos) != len(source.Todos) {
		t.Fatalf("fork has %d todos, want %d", len(fork.Todos), len(source.Todos))
	}
	for i := range source.Todos {
		if fork.Todos[i].ID == source.Todos[i].ID || fork.Todos[i].Content != source.Todos[i].Content ||
			fork.Todos[i].Status != source.Todos[i].Status {
			t.Errorf("fork todo %d = %+v, want a copy of %+v", i, fork.Todos[i], source.Todos[i])
		}
	}

	if len(fork.Compactions) != len(source.Compactions) || len(fork.Compactions) != 1 {
		t.Fatalf("fork compactions = %+v, want the source's one compaction", fork.Compactions)
	}
	sourceCompaction, forkCompaction := source.Compactions[0], fork.Compactions[0]
	if forkCompaction.ID == sourceCompaction.ID || forkCompaction.Summary != sourceCompaction.Summary ||
		forkCompaction.Agent != sourceCompaction.Agent || forkCompaction.Trigger != sourceCompaction.Trigger ||
		forkCompaction.BeforeTokens != sourceCompaction.BeforeTokens ||
		forkCompaction.AfterTokens != sourceCompaction.AfterTokens {
		t.Errorf("fork compaction = %+v, want a copy of %+v", forkCompaction, sourceCompaction)
	}
	// The compaction's boundaries name the fork's own messages.
	if forkCompaction.FirstKeptMessageID != fork.Messages[2].ID ||
		forkCompaction.SummarizedThroughMessageID != fork.Messages[0].ID {
		t.Errorf("fork compaction boundaries = %q/%q, want the fork's messages %q/%q",
			forkCompaction.SummarizedThroughMessageID, forkCompaction.FirstKeptMessageID,
			fork.Messages[0].ID, fork.Messages[2].ID)
	}

	if len(fork.Inbox) != len(source.Inbox) || len(fork.Inbox) != 2 {
		t.Fatalf("fork inbox = %+v, want the source's two open items", fork.Inbox)
	}
	for i := range source.Inbox {
		if fork.Inbox[i].ID == source.Inbox[i].ID ||
			fork.Inbox[i].MessageID != fork.Messages[2+i].ID ||
			fork.Inbox[i].Delivery != source.Inbox[i].Delivery ||
			fork.Inbox[i].State != protocol.InboxStatePending {
			t.Errorf("fork inbox item %d = %+v, want a pending copy bound to the fork's message", i, fork.Inbox[i])
		}
	}

	if fork.Execution == nil || source.Execution == nil {
		t.Fatalf("executions = %+v/%+v, want the copied terminal execution", source.Execution, fork.Execution)
	}
	if fork.Execution.ID == source.Execution.ID || fork.Execution.Status != source.Execution.Status ||
		fork.Execution.StartedMs == 0 || fork.Execution.EndedMs == 0 {
		t.Errorf("fork execution = %+v, want a copy of %+v", *fork.Execution, *source.Execution)
	}
	if fork.Revert != nil {
		t.Errorf("fork revert = %+v, want none: a staged revert is refused", fork.Revert)
	}
}

func TestForkSnapshotsAreRemappedAndKeepTheirTrees(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	session, _, _ := forkHistory(t, store)
	sourceSnapshots, err := store.ListSnapshots(ctx, session.ID)
	if err != nil || len(sourceSnapshots) != 2 {
		t.Fatalf("ListSnapshots(source) = %d, %v; want 2", len(sourceSnapshots), err)
	}
	fork, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	forkSnapshots, err := store.ListSnapshots(ctx, fork.ID)
	if err != nil || len(forkSnapshots) != 2 {
		t.Fatalf("ListSnapshots(fork) = %d, %v; want 2", len(forkSnapshots), err)
	}
	for i := range sourceSnapshots {
		want, got := sourceSnapshots[i], forkSnapshots[i]
		if got.ID == want.ID || got.TreeID != want.TreeID || got.Kind != want.Kind ||
			got.Step != want.Step || got.MessageOrd != want.MessageOrd ||
			!reflect.DeepEqual(got.Files, want.Files) {
			t.Errorf("fork snapshot %d = %+v, want a remapped copy of %+v", i, got, want)
		}
	}
	// The copied step events name the fork's snapshots, not the source's.
	byID := map[string]bool{forkSnapshots[0].ID: true, forkSnapshots[1].ID: true}
	for _, e := range readLog(t, store, fork.ID, 0) {
		data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
		if err != nil {
			t.Fatalf("decode %s: %v", e.Type, err)
		}
		switch typed := data.(type) {
		case *protocol.StepStartedData:
			if !byID[typed.SnapshotID] {
				t.Errorf("fork step.started snapshot = %q, want a fork snapshot", typed.SnapshotID)
			}
		case *protocol.StepEndedData:
			if !byID[typed.SnapshotID] {
				t.Errorf("fork step.ended snapshot = %q, want a fork snapshot", typed.SnapshotID)
			}
		}
	}
}

func TestForkOfAForkPointsAtItsImmediateSource(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "origin")
	first, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession(first): %v", err)
	}
	if _, err := store.RenameSession(ctx, first.ID, "inherited rename"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	second, err := store.ForkSession(ctx, first.ID)
	if err != nil {
		t.Fatalf("ForkSession(second): %v", err)
	}

	log := readLog(t, store, second.ID, 0)
	if len(log) != 2 || log[0].Type != protocol.EventSessionForked || log[1].Type != protocol.EventSessionRenamed {
		t.Fatalf("second fork log = %v, want session.forked then the inherited rename", log)
	}
	data, err := protocol.DecodeEventData(log[0].Type, log[0].Version, log[0].Data)
	if err != nil {
		t.Fatalf("decode session.forked: %v", err)
	}
	if got := data.(*protocol.SessionForkedData).ForkedFromSessionID; got != first.ID {
		t.Errorf("second fork points at %q, want its immediate source %q", got, first.ID)
	}
	if second.Title != "inherited rename" {
		t.Errorf("second fork title = %q, want the inherited rename", second.Title)
	}
}

func TestForkReplaysACommittedRevertAtItsBoundary(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	kept, _ := admitPrompt(t, store, session.ID, "", "kept question", protocol.InboxDeliveryQueue)
	admitPrompt(t, store, session.ID, "", "removed question", protocol.InboxDeliveryQueue)

	// The committed revert keeps the first prompt and drops everything after
	// it. Its boundary is a message timestamp, so a copy that re-timestamps
	// events would truncate the wrong messages.
	committed, err := json.Marshal(protocol.SessionRevertCommittedData{
		SnapshotID:       protocol.NewID(protocol.PrefixSnapshot),
		Step:             1,
		BoundaryEventSeq: 1,
		LastMessageID:    kept.ID,
		LastMessageMs:    kept.CreatedMs,
	})
	if err != nil {
		t.Fatalf("encode session.revert.committed: %v", err)
	}
	if _, err := store.Append(ctx, session.ID, protocol.EventSessionRevertCommitted,
		protocol.EventVersion1, committed); err != nil {
		t.Fatalf("append session.revert.committed: %v", err)
	}
	after, _ := admitPrompt(t, store, session.ID, "", "after revert", protocol.InboxDeliveryQueue)

	source, err := store.SessionState(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionState(source): %v", err)
	}
	if len(source.Messages) != 2 || source.Messages[0].Text != "kept question" ||
		source.Messages[1].Text != "after revert" {
		t.Fatalf("source messages = %+v, want the kept and post-revert prompts", source.Messages)
	}

	fork, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	forked, err := store.SessionState(ctx, fork.ID)
	if err != nil {
		t.Fatalf("SessionState(fork): %v", err)
	}
	if len(forked.Messages) != 2 {
		t.Fatalf("fork messages = %+v, want the replay to keep the same two", forked.Messages)
	}
	if forked.Messages[0].Text != "kept question" || forked.Messages[1].Text != "after revert" ||
		forked.Messages[0].ID == kept.ID || forked.Messages[1].ID == after.ID ||
		forked.Messages[0].CreatedMs != kept.CreatedMs || forked.Messages[1].CreatedMs != after.CreatedMs {
		t.Errorf("fork messages = %+v, want the source's content and timestamps under new IDs", forked.Messages)
	}
}

func TestForkRefusesABusySession(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	if _, err := store.Append(ctx, session.ID, protocol.EventExecutionStarted, protocol.EventVersion1,
		[]byte(`{"model":"fake"}`)); err != nil {
		t.Fatalf("append execution.started: %v", err)
	}

	if _, err := store.ForkSession(ctx, session.ID); !errors.Is(err, state.ErrSessionBusy) {
		t.Fatalf("ForkSession of a busy session = %v, want ErrSessionBusy", err)
	}
	sessions, _, err := store.ListSessions(ctx, workspace.ID, "", 50)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 1 {
		t.Errorf("sessions after a refused fork = %d, want only the source", len(sessions))
	}
}

func TestForkRefusesAStagedRevert(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	original := protocol.NewID(protocol.PrefixSnapshot)
	target := protocol.NewID(protocol.PrefixSnapshot)
	if err := store.StageRevert(ctx, session.ID, state.Snapshot{
		ID: original, Kind: state.SnapshotKindRevertOriginal, TreeID: strings.Repeat("3", 40),
	}, state.StagedRevert{
		SnapshotID: target, Step: 1, BoundaryEventSeq: 1, TargetTreeID: strings.Repeat("4", 40),
		OriginalSnapshotID: original, OriginalTreeID: strings.Repeat("3", 40),
	}); err != nil {
		t.Fatalf("StageRevert: %v", err)
	}

	if _, err := store.ForkSession(ctx, session.ID); !errors.Is(err, state.ErrRevertStaged) {
		t.Fatalf("ForkSession with a staged revert = %v, want ErrRevertStaged", err)
	}
	sessions, _, err := store.ListSessions(ctx, workspace.ID, "", 50)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 1 {
		t.Errorf("sessions after a refused fork = %d, want only the source", len(sessions))
	}
}

func TestForkOfAMissingSessionIsNotFound(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	id := protocol.NewID(protocol.PrefixSession)
	if _, err := store.ForkSession(context.Background(), id); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("ForkSession(unknown) = %v, want ErrNotFound", err)
	}
}
