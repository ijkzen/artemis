package state_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/jobs"
	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/todo"
	"github.com/ijkzen/artemis/internal/tool"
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
		ids := []string{typed.ItemID, typed.MessageID}
		// A command origin is a path-derived string, not a prefixed ID; a job
		// or subagent origin names a row of the source.
		if protocol.ValidID(typed.SourceID) {
			ids = append(ids, typed.SourceID)
		}
		return ids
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
		return append(ids, metadataIDs(typed.Metadata)...)
	case *protocol.ToolFailedData:
		ids := []string{typed.ToolCallID}
		for _, part := range typed.Content {
			if part.AttachmentID != "" {
				ids = append(ids, part.AttachmentID)
			}
		}
		return append(ids, metadataIDs(typed.Error.Metadata)...)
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

// metadataIDs returns the prefixed IDs a tool result recorded in its opaque
// metadata.
func metadataIDs(metadata json.RawMessage) []string {
	if len(metadata) == 0 {
		return nil
	}
	var ids []string
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(metadata, &fields); err != nil {
		return nil
	}
	for key, raw := range fields {
		switch key {
		case "attachmentID", "sessionID", "jobID":
			var id string
			if err := json.Unmarshal(raw, &id); err == nil && protocol.ValidID(id) {
				ids = append(ids, id)
			}
		case "attachmentIDs":
			var values []string
			if err := json.Unmarshal(raw, &values); err == nil {
				for _, id := range values {
					if protocol.ValidID(id) {
						ids = append(ids, id)
					}
				}
			}
		}
	}
	return ids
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
	if content, metadata, err := store.OpenAttachment(ctx, forkAttachment.ID); err != nil {
		t.Errorf("fork attachment after deleting the source = %+v, %v", metadata, err)
	} else {
		_ = content.Close()
		if metadata.SessionID != fork.ID {
			t.Errorf("fork attachment after deleting the source = %+v, %v", metadata, err)
		}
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
	// A committed revert names its boundary snapshot. The fork must point that
	// event at the fork's own remapped snapshot row.
	messages, err := store.ListMessages(ctx, session.ID)
	if err != nil || len(messages) == 0 {
		t.Fatalf("ListMessages(source) = %d, %v; want the fixture's messages", len(messages), err)
	}
	last := messages[len(messages)-1]
	sourceLog := readLog(t, store, session.ID, 0)
	committed, err := json.Marshal(protocol.SessionRevertCommittedData{
		SnapshotID:       sourceSnapshots[1].ID,
		Step:             sourceSnapshots[1].Step,
		BoundaryEventSeq: sourceLog[len(sourceLog)-1].Seq,
		LastMessageID:    last.ID,
		LastMessageMs:    last.CreatedMs,
	})
	if err != nil {
		t.Fatalf("encode session.revert.committed: %v", err)
	}
	if _, err := store.Append(ctx, session.ID, protocol.EventSessionRevertCommitted,
		protocol.EventVersion1, committed); err != nil {
		t.Fatalf("append session.revert.committed: %v", err)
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
	// The copied step and revert events name the fork's snapshots, not the
	// source's.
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
		case *protocol.SessionRevertCommittedData:
			if typed.SnapshotID != forkSnapshots[1].ID {
				t.Errorf("fork revert snapshot = %q, want the fork's %q",
					typed.SnapshotID, forkSnapshots[1].ID)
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
	// The fixture's snapshot never existed as a row (as if GC had pruned it),
	// so the copied revert event names no snapshot the fork cannot restore.
	for _, event := range readLog(t, store, fork.ID, 0) {
		if event.Type != protocol.EventSessionRevertCommitted {
			continue
		}
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			t.Fatalf("decode session.revert.committed: %v", err)
		}
		if got := data.(*protocol.SessionRevertCommittedData).SnapshotID; got != "" {
			t.Errorf("fork revert snapshot = %q, want none for a pruned snapshot", got)
		}
	}
}

func TestForkDoesNotResurrectPrunedSnapshots(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	session, _, _ := forkHistory(t, store)
	sourceSnapshots, err := store.ListSnapshots(ctx, session.ID)
	if err != nil || len(sourceSnapshots) != 2 {
		t.Fatalf("ListSnapshots(source) = %d, %v; want the step's two snapshots", len(sourceSnapshots), err)
	}
	var startID, endID string
	var endTree string
	for _, snapshot := range sourceSnapshots {
		switch snapshot.Kind {
		case state.SnapshotKindStepStart:
			startID = snapshot.ID
		case state.SnapshotKindStepEnd:
			endID, endTree = snapshot.ID, snapshot.TreeID
		}
	}
	if startID == "" || endID == "" {
		t.Fatalf("source snapshots = %+v, want one start and one end", sourceSnapshots)
	}

	// Snapshot GC deletes rows and prunes their trees. A copied step event must
	// not recreate a row for a snapshot the source no longer has: the row would
	// point at a tree the object database has already pruned, and revert would
	// offer a boundary it cannot restore.
	if err := store.DeleteSnapshots(ctx, []string{startID}); err != nil {
		t.Fatalf("DeleteSnapshots(start): %v", err)
	}
	fork, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	forkSnapshots, err := store.ListSnapshots(ctx, fork.ID)
	if err != nil || len(forkSnapshots) != 1 {
		t.Fatalf("ListSnapshots(fork) = %d, %v; want only the source's retained end snapshot",
			len(forkSnapshots), err)
	}
	if got := forkSnapshots[0]; got.ID == endID || got.Kind != state.SnapshotKindStepEnd ||
		got.TreeID != endTree {
		t.Errorf("fork snapshot = %+v, want the retained end snapshot remapped", got)
	}
	for _, event := range readLog(t, store, fork.ID, 0) {
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			t.Fatalf("decode %s: %v", event.Type, err)
		}
		switch typed := data.(type) {
		case *protocol.StepStartedData:
			if typed.SnapshotID != "" || typed.SnapshotTreeID != "" {
				t.Errorf("pruned step.started snapshot = %q/%q, want no resurrected snapshot",
					typed.SnapshotID, typed.SnapshotTreeID)
			}
		case *protocol.StepEndedData:
			if typed.SnapshotID != forkSnapshots[0].ID || typed.SnapshotTreeID != endTree {
				t.Errorf("retained step.ended snapshot = %q/%q, want the fork's %q",
					typed.SnapshotID, typed.SnapshotTreeID, forkSnapshots[0].ID)
			}
		}
	}

	// Pruning the source's last snapshot as well leaves the second fork with no
	// snapshot rows, exactly like the source's projection.
	if err := store.DeleteSnapshots(ctx, []string{endID}); err != nil {
		t.Fatalf("DeleteSnapshots(end): %v", err)
	}
	if snapshots, err := store.ListSnapshots(ctx, fork.ID); err != nil || len(snapshots) != 1 {
		t.Errorf("first fork snapshots after pruning the source = %d, %v; want its own row untouched",
			len(snapshots), err)
	}
	second, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession(second): %v", err)
	}
	if snapshots, err := store.ListSnapshots(ctx, second.ID); err != nil || len(snapshots) != 0 {
		t.Errorf("ListSnapshots(second fork) = %d, %v; want none for a fully pruned source", len(snapshots), err)
	}
	for _, event := range readLog(t, store, second.ID, 0) {
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			t.Fatalf("decode %s: %v", event.Type, err)
		}
		switch typed := data.(type) {
		case *protocol.StepStartedData:
			if typed.SnapshotID != "" || typed.SnapshotTreeID != "" {
				t.Errorf("fully pruned step.started snapshot = %q/%q, want none", typed.SnapshotID, typed.SnapshotTreeID)
			}
		case *protocol.StepEndedData:
			if typed.SnapshotID != "" || typed.SnapshotTreeID != "" || len(typed.SnapshotFiles) != 0 {
				t.Errorf("fully pruned step.ended snapshot = %+v, want none", typed)
			}
		}
	}
}

// TestForkIsSelfContainedForExport proves the fork-side precondition for the
// export criterion: every message, inbox item, execution, todo, compaction,
// snapshot, attachment, tool-call, and tool-result metadata ID its log names
// resolves within the fork. It then exports the fork while the source still
// exists and checks the archive carries only the fork, so nothing in it can
// reach back into the source.
// TestForkIsIndependentlyExportable exercises the round trip after a delete.
func TestForkIsSelfContainedForExport(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	session, _, _ := forkHistory(t, store)
	fork, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	events := readLog(t, store, fork.ID, 0)
	owned := map[string]struct{}{fork.ID: {}}
	for _, event := range events {
		owned[event.ID] = struct{}{}
		if event.Type == protocol.EventToolCalled {
			data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
			if err != nil {
				t.Fatalf("decode %s: %v", event.Type, err)
			}
			owned[data.(*protocol.ToolCalledData).ToolCallID] = struct{}{}
		}
	}
	forkState, err := store.SessionState(ctx, fork.ID)
	if err != nil {
		t.Fatalf("SessionState(fork): %v", err)
	}
	for _, message := range forkState.Messages {
		owned[message.ID] = struct{}{}
		for _, attachment := range message.Attachments {
			owned[attachment.ID] = struct{}{}
		}
	}
	for _, item := range forkState.Inbox {
		owned[item.ID] = struct{}{}
		owned[item.MessageID] = struct{}{}
	}
	for _, item := range forkState.Todos {
		owned[item.ID] = struct{}{}
	}
	for _, compaction := range forkState.Compactions {
		owned[compaction.ID] = struct{}{}
	}
	snapshots, err := store.ListSnapshots(ctx, fork.ID)
	if err != nil {
		t.Fatalf("ListSnapshots(fork): %v", err)
	}
	for _, snapshot := range snapshots {
		owned[snapshot.ID] = struct{}{}
	}
	attachments, err := store.ListAttachments(ctx, fork.ID)
	if err != nil {
		t.Fatalf("ListAttachments(fork): %v", err)
	}
	for _, attachment := range attachments {
		owned[attachment.ID] = struct{}{}
	}

	for _, event := range events {
		if event.Type == protocol.EventSessionForked {
			data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
			if err != nil {
				t.Fatalf("decode session.forked: %v", err)
			}
			if got := data.(*protocol.SessionForkedData).ForkedFromSessionID; got != session.ID {
				t.Errorf("session.forked source = %q, want the historical pointer %q", got, session.ID)
			}
			continue
		}
		for _, id := range payloadIDs(t, event) {
			if _, ok := owned[id]; !ok {
				t.Errorf("fork event %s names %q, which the fork does not own", event.Type, id)
			}
		}
	}

	// The property has to hold in the archive the export actually writes, not
	// only in the log: the fork exports while its source still exists and the
	// archive carries the fork's own rows alone.
	archive := exportArchive(t, store, fork.ID, true)
	manifest := manifestOf(t, readArchiveEntries(t, archive))
	if manifest.RootSessionID != fork.ID || len(manifest.Sessions) != 1 ||
		manifest.Sessions[0].ID != fork.ID {
		t.Fatalf("manifest = root %s sessions %+v, want the fork alone",
			manifest.RootSessionID, manifest.Sessions)
	}
	for _, attachment := range manifest.Attachments {
		if _, ok := owned[attachment.ID]; !ok {
			t.Errorf("exported attachment %s is not the fork's", attachment.ID)
		}
	}
	if _, ok := entryMap(readArchiveEntries(t, archive))["sessions/"+session.ID+"/events.ndjson"]; ok {
		t.Error("fork export carries the source's event log")
	}
}

// TestForkIsIndependentlyExportable proves the export half of the fork
// acceptance criterion end to end. After the source is deleted, the fork
// exports, imports into a fresh store and workspace, and replays without the
// source. The archive carries only the fork's own session; session.forked keeps
// the source as a historical pointer.
func TestForkIsIndependentlyExportable(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	session, _, _ := forkHistory(t, store)
	fork, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	forkLog := readLog(t, store, fork.ID, 0)
	forkState, err := store.SessionState(ctx, fork.ID)
	if err != nil {
		t.Fatalf("SessionState(fork): %v", err)
	}

	// Deleting the source must not take the fork's history, attachments, or
	// event log with it.
	if err := store.DeleteSession(ctx, session.ID); err != nil {
		t.Fatalf("DeleteSession(source): %v", err)
	}
	if _, err := store.GetSession(ctx, session.ID); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("GetSession(source) after delete = %v, want ErrNotFound", err)
	}

	archive := exportArchive(t, store, fork.ID, false)
	entries := readArchiveEntries(t, archive)
	manifest := manifestOf(t, entries)
	if manifest.RootSessionID != fork.ID || len(manifest.Sessions) != 1 ||
		manifest.Sessions[0].ID != fork.ID || manifest.Sessions[0].ParentID != "" {
		t.Fatalf("manifest = root %s sessions %+v, want only the root fork %s",
			manifest.RootSessionID, manifest.Sessions, fork.ID)
	}
	if manifest.Counts.Sessions != 1 || manifest.Counts.Messages != int64(len(forkState.Messages)) {
		t.Errorf("manifest counts = %+v, want one session and %d messages",
			manifest.Counts, len(forkState.Messages))
	}
	if _, ok := entryMap(entries)["sessions/"+session.ID+"/events.ndjson"]; ok {
		t.Error("fork export carries the deleted source's event log")
	}

	// Import into another server: the fork must replay without its source.
	target := newStore(t)
	workspace := registerDir(t, target)
	result, err := target.ImportSessions(ctx, workspace.ID, bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("ImportSessions: %v", err)
	}
	if result.RootSessionID != fork.ID || result.Created != 1 || result.Skipped != 0 {
		t.Errorf("import result = %+v, want root %s created once", *result, fork.ID)
	}
	assertImportedLog(t, forkLog, readLog(t, target, fork.ID, 0), workspace)

	imported, err := target.GetSession(ctx, fork.ID)
	if err != nil {
		t.Fatalf("GetSession(imported): %v", err)
	}
	if imported.WorkspaceID != workspace.ID || imported.Directory != workspace.Root ||
		imported.Title != fork.Title || imported.ParentID != "" || imported.Depth != 0 ||
		imported.Status != state.StatusIdle {
		t.Errorf("imported fork = %+v, want the fork rebound as a root in %s", *imported, workspace.ID)
	}
	importedState, err := target.SessionState(ctx, fork.ID)
	if err != nil {
		t.Fatalf("SessionState(imported): %v", err)
	}
	if len(importedState.Messages) != len(forkState.Messages) {
		t.Fatalf("imported messages = %d, want the fork's %d",
			len(importedState.Messages), len(forkState.Messages))
	}
	for i := range forkState.Messages {
		want, got := forkState.Messages[i], importedState.Messages[i]
		if got.ID != want.ID || got.Role != want.Role || got.Text != want.Text ||
			len(got.Attachments) != len(want.Attachments) {
			t.Errorf("imported message %d = %+v, want %+v", i, got, want)
		}
	}

	// The fork's attachment bytes survive deleting the source and importing.
	var attachmentID string
	for _, message := range forkState.Messages {
		for _, attachment := range message.Attachments {
			attachmentID = attachment.ID
		}
	}
	if attachmentID == "" {
		t.Fatal("fork has no attachment to verify")
	}
	content, metadata, err := target.OpenAttachment(ctx, attachmentID)
	if err != nil {
		t.Fatalf("OpenAttachment(imported): %v", err)
	}
	data, readErr := io.ReadAll(content)
	closeErr := content.Close()
	if readErr != nil || closeErr != nil || string(data) != "attached bytes" ||
		metadata.SessionID != fork.ID {
		t.Errorf("imported attachment = %q, %+v, %v/%v; want the fork's bytes",
			data, metadata, readErr, closeErr)
	}

	// The forked origin is a historical pointer to the deleted source; import
	// neither needs nor rejects it.
	first := readLog(t, target, fork.ID, 0)[0]
	if first.Type != protocol.EventSessionForked {
		t.Fatalf("imported first event = %s, want session.forked", first.Type)
	}
	decoded, err := protocol.DecodeEventData(first.Type, first.Version, first.Data)
	if err != nil {
		t.Fatalf("decode session.forked: %v", err)
	}
	if got := decoded.(*protocol.SessionForkedData).ForkedFromSessionID; got != session.ID {
		t.Errorf("imported session.forked source = %q, want the historical %q", got, session.ID)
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

// TestForkRemapsToolResultMetadataAttachments proves a fork's copied tool
// result names its own attachment in the opaque result metadata too. The read
// tool records the attachment it stored under "attachmentID"; a fork that
// copies only the content part leaves that metadata pointing at the source's
// row, which its session delete cascades away.
func TestForkRemapsToolResultMetadataAttachments(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "source")

	callID := protocol.NewID(protocol.PrefixToolCall)
	attachment, err := store.CreateAttachment(ctx, state.NewAttachment{
		SessionID: session.ID,
		Filename:  "diagram.png",
		Reader:    strings.NewReader("image bytes"),
		RefType:   state.AttachmentRefToolCall,
		RefID:     callID,
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	assistantID := protocol.NewID(protocol.PrefixMessage)
	metadata, err := json.Marshal(map[string]any{
		"path":         "diagram.png",
		"kind":         "image",
		"mime":         "image/png",
		"size":         attachment.Size,
		"sha256":       attachment.SHA256,
		"attachmentID": attachment.ID,
	})
	if err != nil {
		t.Fatalf("encode metadata: %v", err)
	}
	if _, err := store.AppendBatch(ctx, session.ID,
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{
			MessageID: assistantID, Step: 1,
		}),
		eventInput(t, protocol.EventToolCalled, &protocol.ToolCalledData{
			ToolCallID: callID, Tool: "read", Input: []byte(`{"path":"diagram.png"}`),
			MessageID: assistantID,
		}),
		eventInput(t, protocol.EventToolSuccess, &protocol.ToolSuccessData{
			ToolCallID: callID, Tool: "read", DurationMs: 3,
			Content: []protocol.ToolContentPart{
				{Type: "text", Text: "Image read successfully: diagram.png"},
				{Type: "file", AttachmentID: attachment.ID, MIME: "image/png", Name: "diagram.png"},
			},
			Metadata: metadata,
		}),
		eventInput(t, protocol.EventMessageCompleted, &protocol.MessageCompletedData{
			MessageID: assistantID, Text: "read the image",
		}),
	); err != nil {
		t.Fatalf("append completed turn: %v", err)
	}

	fork, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	var forkAttachment string
	for _, event := range readLog(t, store, fork.ID, 0) {
		if event.Type != protocol.EventToolSuccess {
			continue
		}
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			t.Fatalf("decode %s: %v", event.Type, err)
		}
		success := data.(*protocol.ToolSuccessData)
		var got struct {
			AttachmentID string `json:"attachmentID"`
			Path         string `json:"path"`
		}
		if err := json.Unmarshal(success.Metadata, &got); err != nil {
			t.Fatalf("decode fork tool metadata: %v", err)
		}
		if got.AttachmentID == "" {
			t.Fatalf("fork tool metadata has no attachmentID: %s", success.Metadata)
		}
		if got.AttachmentID == attachment.ID {
			t.Errorf("fork tool metadata attachmentID = %q, want the fork's own attachment", got.AttachmentID)
		}
		if got.Path != "diagram.png" {
			t.Errorf("fork tool metadata path = %q, want the copied value", got.Path)
		}
		forkAttachment = got.AttachmentID
	}
	if forkAttachment == "" {
		t.Fatal("fork log has no tool result to check")
	}
	if content, metadata, err := store.OpenAttachment(ctx, forkAttachment); err != nil {
		t.Errorf("fork tool metadata attachment = %+v, %v; want a row owned by the fork", metadata, err)
	} else {
		_ = content.Close()
		if metadata.SessionID != fork.ID {
			t.Errorf("fork tool metadata attachment = %+v, %v; want a row owned by the fork", metadata, err)
		}
	}

	// Deleting the source must not leave the fork naming a dangling ID.
	if err := store.DeleteSession(ctx, session.ID); err != nil {
		t.Fatalf("DeleteSession(source): %v", err)
	}
	if content, _, err := store.OpenAttachment(ctx, forkAttachment); err != nil {
		t.Errorf("fork attachment after deleting the source: %v", err)
	} else {
		_ = content.Close()
	}
}

// TestForkDropsToolResultMetadataThatNamesTheSourceTree proves the subagent
// and job IDs a tool result records do not survive a fork: the fork copies
// neither child sessions nor memory-only jobs, so those pointers would name
// rows it does not own.
func TestForkDropsToolResultMetadataThatNamesTheSourceTree(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "source")
	child, err := store.CreateChildSession(ctx, session.ID, "child", "")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	callID := protocol.NewID(protocol.PrefixToolCall)
	assistantID := protocol.NewID(protocol.PrefixMessage)
	metadata, err := json.Marshal(map[string]any{
		"sessionID":   child.ID,
		"state":       "completed",
		"background":  false,
		"description": "inspect the repo",
	})
	if err != nil {
		t.Fatalf("encode metadata: %v", err)
	}
	if _, err := store.AppendBatch(ctx, session.ID,
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{
			MessageID: assistantID, Step: 1,
		}),
		eventInput(t, protocol.EventToolCalled, &protocol.ToolCalledData{
			ToolCallID: callID, Tool: "subagent", Input: []byte(`{"description":"inspect the repo"}`),
			MessageID: assistantID,
		}),
		eventInput(t, protocol.EventToolSuccess, &protocol.ToolSuccessData{
			ToolCallID: callID, Tool: "subagent", DurationMs: 3,
			Content:  []protocol.ToolContentPart{{Type: "text", Text: "done"}},
			Metadata: metadata,
		}),
		eventInput(t, protocol.EventMessageCompleted, &protocol.MessageCompletedData{
			MessageID: assistantID, Text: "spawned the child",
		}),
	); err != nil {
		t.Fatalf("append completed turn: %v", err)
	}

	fork, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	for _, event := range readLog(t, store, fork.ID, 0) {
		if event.Type != protocol.EventToolSuccess {
			continue
		}
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			t.Fatalf("decode %s: %v", event.Type, err)
		}
		success := data.(*protocol.ToolSuccessData)
		var got map[string]any
		if err := json.Unmarshal(success.Metadata, &got); err != nil {
			t.Fatalf("decode fork tool metadata: %v", err)
		}
		if _, ok := got["sessionID"]; ok {
			t.Errorf("fork tool metadata still names a child session: %s", success.Metadata)
		}
		if got["state"] != "completed" || got["description"] != "inspect the repo" {
			t.Errorf("fork tool metadata = %s, want the non-ID fields preserved", success.Metadata)
		}
	}
}

// TestForkScrubsServerBlocksFromCopiedText proves a fork's server-generated
// text never names the source's child session or job. The subagent tool writes
// the child's ses_ ID into the <subagent id="…"> block of its result text, and
// the runtime reuses that block as the body of the background completion note;
// the shell tool's start text names the job in prose (`job ID: job_…` and the
// output file name), and the daemon's completion note is the same job as a
// <shell id="job_…"> block. A fork copies neither, so neither the copied tool
// results nor the note may point outside the fork, while the content stays
// intact.
func TestForkScrubsServerBlocksFromCopiedText(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "source")
	child, err := store.CreateChildSession(ctx, session.ID, "child", "")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}

	// The real producers: the subagent tool's result text, the shell tool's
	// background start text, and the background note the runtime builds from
	// the same subagent text.
	outcome := &tool.SubagentOutcome{
		SessionID: child.ID,
		State:     tool.SubagentStateCompleted,
		Text:      "Found three call sites.\n",
	}
	resultText := tool.SubagentResultText("find call sites", outcome, "")
	noteText := tool.SubagentResultText("child", outcome, "")
	startText, jobID := forkShellBackgroundText(t)
	noteBlock := `<shell id="` + jobID + `" state="exited" command="echo hi">` + "\nhi\n</shell>\n"
	if !strings.Contains(resultText, child.ID) || !strings.Contains(noteText, child.ID) {
		t.Fatalf("fixture text does not name the child: %q / %q", resultText, noteText)
	}
	if !strings.Contains(startText, "job ID: "+jobID) || !strings.Contains(startText, jobID+".log") {
		t.Fatalf("shell start text = %q, want the job named in prose", startText)
	}
	if !strings.Contains(noteBlock, `id="`+jobID+`"`) {
		t.Fatalf("completion note = %q, want the job named in a block", noteBlock)
	}

	assistantID := protocol.NewID(protocol.PrefixMessage)
	subagentCall := protocol.NewID(protocol.PrefixToolCall)
	shellCall := protocol.NewID(protocol.PrefixToolCall)
	if _, err := store.AppendBatch(ctx, session.ID,
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{
			MessageID: assistantID, Step: 1,
		}),
		eventInput(t, protocol.EventToolCalled, &protocol.ToolCalledData{
			ToolCallID: subagentCall, Tool: "subagent", Input: []byte(`{"description":"find call sites"}`),
			MessageID: assistantID,
		}),
		eventInput(t, protocol.EventToolSuccess, &protocol.ToolSuccessData{
			ToolCallID: subagentCall, Tool: "subagent", DurationMs: 3,
			Content: []protocol.ToolContentPart{{Type: "text", Text: resultText}},
		}),
		eventInput(t, protocol.EventToolCalled, &protocol.ToolCalledData{
			ToolCallID: shellCall, Tool: "shell", Input: []byte(`{"command":"echo hi","background":true}`),
			MessageID: assistantID,
		}),
		eventInput(t, protocol.EventToolSuccess, &protocol.ToolSuccessData{
			ToolCallID: shellCall, Tool: "shell", DurationMs: 3,
			Content: []protocol.ToolContentPart{
				{Type: "text", Text: startText},
				{Type: "text", Text: noteBlock},
			},
		}),
		eventInput(t, protocol.EventMessageCompleted, &protocol.MessageCompletedData{
			MessageID: assistantID, Text: "spawned the child",
		}),
	); err != nil {
		t.Fatalf("append completed turn: %v", err)
	}
	// The background note is an ordinary user message under a subagent inbox
	// origin; the server wrote it and the fork may rewrite it.
	if _, _, err := store.AdmitNote(ctx, session.ID, noteText, protocol.InboxDeliverySteer,
		state.InboxSource{Type: "subagent", ID: child.ID}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitNote: %v", err)
	}

	fork, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	for _, event := range readLog(t, store, fork.ID, 0) {
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			t.Fatalf("decode %s: %v", event.Type, err)
		}
		switch typed := data.(type) {
		case *protocol.ToolSuccessData:
			joined := strings.Join(partTexts(typed.Content), "")
			if strings.Contains(joined, child.ID) {
				t.Errorf("fork %s result still names the source's child %s: %q", typed.Tool, child.ID, joined)
			}
			if strings.Contains(joined, jobID) {
				t.Errorf("fork %s result still names the source's job %s: %q", typed.Tool, jobID, joined)
			}
			switch typed.Tool {
			case "subagent":
				if !strings.Contains(joined, "Found three call sites.") {
					t.Errorf("fork subagent result lost the copied body: %q", joined)
				}
			case "shell":
				if !strings.Contains(joined, "Command moved to the background") ||
					!strings.Contains(joined, "streaming to:") || !strings.Contains(joined, "\nhi\n") {
					t.Errorf("fork shell result lost the copied content: %q", joined)
				}
			}
		case *protocol.MessageCreatedData:
			if strings.Contains(typed.Text, child.ID) {
				t.Errorf("fork note text still names the source's child %s: %q", child.ID, typed.Text)
			}
			if !strings.Contains(typed.Text, "Found three call sites.") {
				t.Errorf("fork note lost the copied body: %q", typed.Text)
			}
		}
	}
	forkState, err := store.SessionState(ctx, fork.ID)
	if err != nil {
		t.Fatalf("SessionState(fork): %v", err)
	}
	for _, message := range forkState.Messages {
		if strings.Contains(message.Text, child.ID) || strings.Contains(message.Text, jobID) {
			t.Errorf("fork projection message still names the source: %q", message.Text)
		}
	}
}

// TestForkKeepsShellCommandOutputVerbatim proves a fork copies what a
// foreground shell command printed byte for byte. The result text is the
// command's own stdout, not server-generated text, so a block it happens to
// contain — a file the command cat'ed, say — is content, not a pointer. The
// shell tool's own background start notice is the one shell result that is
// generated, and TestForkScrubsServerBlocksFromCopiedText covers that path.
func TestForkKeepsShellCommandOutputVerbatim(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "source")
	child, err := store.CreateChildSession(ctx, session.ID, "child", "")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	jobID := protocol.NewID(protocol.PrefixJob)
	// Exactly what `cat` of a fixture file would print.
	stdout := "docs/fixture.md:\n" +
		`<subagent id="` + child.ID + `" state="failed">boom</subagent>` + "\n" +
		`<shell id="` + jobID + `" state="exited" command="make">ok</shell>` + "\n"

	callID := protocol.NewID(protocol.PrefixToolCall)
	assistantID := protocol.NewID(protocol.PrefixMessage)
	if _, err := store.AppendBatch(ctx, session.ID,
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{
			MessageID: assistantID, Step: 1,
		}),
		eventInput(t, protocol.EventToolCalled, &protocol.ToolCalledData{
			ToolCallID: callID, Tool: "shell", Input: []byte(`{"command":"cat docs/fixture.md"}`),
			MessageID: assistantID,
		}),
		eventInput(t, protocol.EventToolSuccess, &protocol.ToolSuccessData{
			ToolCallID: callID, Tool: "shell", DurationMs: 3,
			Content: []protocol.ToolContentPart{{Type: "text", Text: stdout}},
		}),
		eventInput(t, protocol.EventMessageCompleted, &protocol.MessageCompletedData{
			MessageID: assistantID, Text: "cat ran",
		}),
	); err != nil {
		t.Fatalf("append completed turn: %v", err)
	}

	fork, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	var sawShell bool
	for _, event := range readLog(t, store, fork.ID, 0) {
		if event.Type != protocol.EventToolSuccess {
			continue
		}
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			t.Fatalf("decode %s: %v", event.Type, err)
		}
		success := data.(*protocol.ToolSuccessData)
		if success.Tool != "shell" {
			continue
		}
		sawShell = true
		if got := strings.Join(partTexts(success.Content), ""); got != stdout {
			t.Errorf("fork rewrote a shell command's output:\n got %q\nwant %q", got, stdout)
		}
	}
	if !sawShell {
		t.Fatal("fork log has no copied shell result")
	}
}

// TestForkKeepsQuotedFileContentVerbatim proves a fork does not rewrite the
// text of a tool that merely quotes content. A file the read tool returns that
// happens to contain a subagent block is data, not a pointer, so the copied
// result keeps it byte for byte.
func TestForkKeepsQuotedFileContentVerbatim(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "source")
	child, err := store.CreateChildSession(ctx, session.ID, "child", "")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	jobID := protocol.NewID(protocol.PrefixJob)
	quoted := "docs/fixture.md contains:\n" +
		`<subagent id="` + child.ID + `" state="failed">boom</subagent>` + "\n" +
		"job ID: " + jobID + ".log\n"

	callID := protocol.NewID(protocol.PrefixToolCall)
	assistantID := protocol.NewID(protocol.PrefixMessage)
	if _, err := store.AppendBatch(ctx, session.ID,
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{
			MessageID: assistantID, Step: 1,
		}),
		eventInput(t, protocol.EventToolCalled, &protocol.ToolCalledData{
			ToolCallID: callID, Tool: "read", Input: []byte(`{"path":"docs/fixture.md"}`),
			MessageID: assistantID,
		}),
		eventInput(t, protocol.EventToolSuccess, &protocol.ToolSuccessData{
			ToolCallID: callID, Tool: "read", DurationMs: 3,
			Content: []protocol.ToolContentPart{{Type: "text", Text: quoted}},
		}),
		eventInput(t, protocol.EventMessageCompleted, &protocol.MessageCompletedData{
			MessageID: assistantID, Text: "read it",
		}),
	); err != nil {
		t.Fatalf("append completed turn: %v", err)
	}

	fork, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	var sawRead bool
	for _, event := range readLog(t, store, fork.ID, 0) {
		if event.Type != protocol.EventToolSuccess {
			continue
		}
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			t.Fatalf("decode %s: %v", event.Type, err)
		}
		success := data.(*protocol.ToolSuccessData)
		if success.Tool != "read" {
			continue
		}
		sawRead = true
		if got := strings.Join(partTexts(success.Content), ""); got != quoted {
			t.Errorf("fork rewrote a read result:\n got %q\nwant %q", got, quoted)
		}
	}
	if !sawRead {
		t.Fatal("fork log has no copied read result")
	}
}

// TestForkKeepsUserPromptVerbatim proves a fork does not rewrite what the user
// said. A prompt that quotes a real subagent block is the user's own words, so
// the copied message stays byte for byte identical.
func TestForkKeepsUserPromptVerbatim(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "source")
	child, err := store.CreateChildSession(ctx, session.ID, "child", "")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	prompt := `Why did this fail? <subagent id="` + child.ID + `" state="failed" description="x">boom</subagent>`
	if _, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text: prompt, Delivery: protocol.InboxDeliveryQueue,
	}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}

	fork, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	var sawPrompt bool
	for _, event := range readLog(t, store, fork.ID, 0) {
		if event.Type != protocol.EventMessageCreated {
			continue
		}
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			t.Fatalf("decode %s: %v", event.Type, err)
		}
		created := data.(*protocol.MessageCreatedData)
		if created.Role != protocol.MessageRoleUser {
			continue
		}
		if created.Text != prompt {
			t.Errorf("fork rewrote the user's prompt:\n got %q\nwant %q", created.Text, prompt)
		}
		sawPrompt = true
	}
	if !sawPrompt {
		t.Fatal("fork log has no copied user prompt")
	}
	forkState, err := store.SessionState(ctx, fork.ID)
	if err != nil {
		t.Fatalf("SessionState(fork): %v", err)
	}
	for _, message := range forkState.Messages {
		if message.Role == protocol.MessageRoleUser && message.Text != prompt {
			t.Errorf("fork projection rewrote the user's prompt: %q", message.Text)
		}
	}
}

// TestForkScrubsGeneratedAssistantAndCompactionText proves the two other text
// carriers of the durable log lose the source's pointers too: the assistant's
// final message and the compaction summary are model-generated, so a subagent
// or shell block quoted there cannot survive a fork.
func TestForkScrubsGeneratedAssistantAndCompactionText(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "source")
	child, err := store.CreateChildSession(ctx, session.ID, "child", "")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	jobID := protocol.NewID(protocol.PrefixJob)
	block := `<subagent id="` + child.ID + `" state="completed" description="x">done</subagent>`
	shellBlock := `<shell id="` + jobID + `" state="exited" command="make">ok</shell>`

	first, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text: "first question", Delivery: protocol.InboxDeliveryQueue,
	}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	second, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text: "second question", Delivery: protocol.InboxDeliveryQueue,
	}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt second: %v", err)
	}
	assistantID := protocol.NewID(protocol.PrefixMessage)
	if _, err := store.AppendBatch(ctx, session.ID,
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{
			MessageID: assistantID, Step: 1,
		}),
		eventInput(t, protocol.EventMessageCompleted, &protocol.MessageCompletedData{
			MessageID: assistantID, Text: "answer:\n" + block + "\n" + shellBlock,
		}),
	); err != nil {
		t.Fatalf("append completed turn: %v", err)
	}
	if _, err := store.AppendCompaction(ctx, session.ID, state.CompactionInput{
		Agent:                      "compaction",
		Trigger:                    protocol.CompactionTriggerManual,
		Summary:                    "## Background Work\n" + block + "\n" + shellBlock,
		FirstKeptMessageID:         second.ID,
		SummarizedThroughMessageID: first.ID,
		BeforeTokens:               100,
		AfterTokens:                40,
	}); err != nil {
		t.Fatalf("AppendCompaction: %v", err)
	}

	fork, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	forkState, err := store.SessionState(ctx, fork.ID)
	if err != nil {
		t.Fatalf("SessionState(fork): %v", err)
	}
	var sawAssistant bool
	for _, message := range forkState.Messages {
		if message.Role != protocol.MessageRoleAssistant {
			continue
		}
		sawAssistant = true
		if strings.Contains(message.Text, child.ID) || strings.Contains(message.Text, jobID) {
			t.Errorf("fork assistant message still names the source: %q", message.Text)
		}
		if !strings.Contains(message.Text, "done") || !strings.Contains(message.Text, "ok") {
			t.Errorf("fork assistant message lost the copied body: %q", message.Text)
		}
	}
	if !sawAssistant {
		t.Fatal("fork has no assistant message")
	}
	if len(forkState.Compactions) != 1 {
		t.Fatalf("fork compactions = %+v, want one", forkState.Compactions)
	}
	summary := forkState.Compactions[0].Summary
	if strings.Contains(summary, child.ID) || strings.Contains(summary, jobID) {
		t.Errorf("fork compaction summary still names the source: %q", summary)
	}
	if !strings.Contains(summary, "## Background Work") || !strings.Contains(summary, "done") {
		t.Errorf("fork compaction summary lost the copied body: %q", summary)
	}
	// The copied log must agree with the projection.
	for _, event := range readLog(t, store, fork.ID, 0) {
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			t.Fatalf("decode %s: %v", event.Type, err)
		}
		switch typed := data.(type) {
		case *protocol.MessageCompletedData:
			if strings.Contains(typed.Text, child.ID) || strings.Contains(typed.Text, jobID) {
				t.Errorf("fork message.completed text still names the source: %q", typed.Text)
			}
		case *protocol.SessionCompactedData:
			if strings.Contains(typed.Summary, child.ID) || strings.Contains(typed.Summary, jobID) {
				t.Errorf("fork session.compacted summary still names the source: %q", typed.Summary)
			}
		}
	}
}

// forkShellBackgroundText runs the real shell tool in background mode and
// returns the start text it hands the model. The fake job manager mints the job
// ID and an output path the way the daemon's manager does.
func forkShellBackgroundText(t *testing.T) (string, string) {
	t.Helper()
	shellPath := ""
	for _, name := range []string{"bash", "sh"} {
		if path, err := exec.LookPath(name); err == nil {
			if absolute, err := filepath.Abs(path); err == nil {
				shellPath = absolute
				break
			}
		}
	}
	if shellPath == "" {
		t.Skip("no bash or sh available")
	}
	root := t.TempDir()
	jail, err := pathjail.New(pathjail.Options{SessionDir: root, WorkspaceRoot: root})
	if err != nil {
		t.Fatalf("pathjail.New: %v", err)
	}
	jobID := protocol.NewID(protocol.PrefixJob)
	rt := tool.NewRuntime(tool.Options{Gate: forkGate{}})
	result, failure := rt.Execute(context.Background(), &tool.Env{
		SessionID:   protocol.NewID(protocol.PrefixSession),
		WorkspaceID: protocol.NewID(protocol.PrefixWorkspace),
		Jail:        jail,
		Tracker:     tool.NewTracker(),
		ShellPath:   shellPath,
		Jobs:        forkJobs{jobID: jobID, outputPath: filepath.Join(root, jobID+".log")},
	}, tool.Call{
		ID:    protocol.NewID(protocol.PrefixToolCall),
		Name:  "shell",
		Input: []byte(`{"command":"echo hi","background":true}`),
	})
	if failure != nil {
		t.Fatalf("shell background: %+v", failure)
	}
	if len(result.Content) == 0 || result.Content[0].Type != "text" {
		t.Fatalf("shell background result = %+v, want text content", result)
	}
	return result.Content[0].Text, jobID
}

// forkGate allows every call; the fork test only needs the tool to run.
type forkGate struct{}

func (forkGate) Authorize(context.Context, permission.Request) error { return nil }

// forkJobs is a job manager that hands back one running job.
type forkJobs struct {
	jobID      string
	outputPath string
}

func (j forkJobs) Start(req jobs.StartRequest) (*jobs.Snapshot, error) {
	return &jobs.Snapshot{
		ID: j.jobID, SessionID: req.SessionID, WorkspaceID: req.WorkspaceID,
		ToolCallID: req.ToolCallID, Command: req.Command, Workdir: req.Workdir,
		Shell: req.ShellPath, OutputPath: j.outputPath, Status: jobs.StatusRunning,
	}, nil
}

// partTexts returns the text of every text part.
func partTexts(parts []protocol.ToolContentPart) []string {
	var out []string
	for _, part := range parts {
		if part.Type == "text" {
			out = append(out, part.Text)
		}
	}
	return out
}

// TestForkDropsInboxOriginsItCannotCarry proves a pending inbox item keeps its
// origin type but loses a job or subagent pointer the fork does not own. The
// fork copies no child session and no memory-only job, so a copied origin ID
// would name a row outside the fork; a command ID is workspace configuration
// and survives.
func TestForkDropsInboxOriginsItCannotCarry(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "source")
	child, err := store.CreateChildSession(ctx, session.ID, "child", "")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	jobID := protocol.NewID(protocol.PrefixJob)
	for _, source := range []state.InboxSource{
		{Type: "subagent", ID: child.ID},
		{Type: "job", ID: jobID},
		{Type: state.InboxSourceCommand, ID: "ops/deploy"},
	} {
		if _, _, err := store.AdmitNote(ctx, session.ID, "note from "+source.Type,
			protocol.InboxDeliverySteer, source, state.DefaultInboxLimit); err != nil {
			t.Fatalf("AdmitNote(%s): %v", source.Type, err)
		}
	}

	fork, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	forkState, err := store.SessionState(ctx, fork.ID)
	if err != nil {
		t.Fatalf("SessionState(fork): %v", err)
	}
	if len(forkState.Inbox) != 3 {
		t.Fatalf("fork inbox = %+v, want the source's three notes", forkState.Inbox)
	}
	byType := map[string]state.InboxItem{}
	for _, item := range forkState.Inbox {
		byType[item.SourceType] = item
	}
	for _, origin := range []string{"subagent", "job"} {
		item, ok := byType[origin]
		if !ok {
			t.Fatalf("fork inbox has no %s item: %+v", origin, forkState.Inbox)
		}
		if item.SourceID != "" {
			t.Errorf("fork inbox %s source = %q, want no pointer into the source tree", origin, item.SourceID)
		}
	}
	if command := byType[state.InboxSourceCommand]; command.SourceID != "ops/deploy" {
		t.Errorf("fork inbox command source = %q, want the workspace command ID preserved", command.SourceID)
	}

	// The copied log must agree with the projection.
	for _, event := range readLog(t, store, fork.ID, 0) {
		if event.Type != protocol.EventInboxEnqueued {
			continue
		}
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			t.Fatalf("decode %s: %v", event.Type, err)
		}
		enqueued := data.(*protocol.InboxEnqueuedData)
		if enqueued.SourceType == "subagent" || enqueued.SourceType == "job" {
			if enqueued.SourceID != "" {
				t.Errorf("fork inbox.enqueued %s source = %q, want none", enqueued.SourceType, enqueued.SourceID)
			}
		}
	}
}

// TestForkStartsAsRecentlyActive proves the fork's session row is stamped at// the copy, not at the source's creation. updated is the last durable change,
// and the copy is one, so ListSessions' most-recently-active order must rank
// the fork above an older source.
func TestForkStartsAsRecentlyActive(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "old source")
	// Age the source, its origin event included, so any copied timestamp is
	// clearly in the past.
	if _, err := store.DB.ExecContext(ctx,
		`UPDATE events SET created_ms = created_ms - 3600000 WHERE session_id = ?`,
		session.ID); err != nil {
		t.Fatalf("age the source's events: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx,
		`UPDATE sessions SET created_ms = created_ms - 3600000, updated_ms = updated_ms - 3600000 WHERE id = ?`,
		session.ID); err != nil {
		t.Fatalf("age the source: %v", err)
	}
	aged, err := store.GetSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("GetSession(source): %v", err)
	}

	fork, err := store.ForkSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	if fork.CreatedMs <= aged.CreatedMs || fork.UpdatedMs <= aged.UpdatedMs {
		t.Errorf("fork created/updated = %d/%d, want both after the source's %d/%d",
			fork.CreatedMs, fork.UpdatedMs, aged.CreatedMs, aged.UpdatedMs)
	}
	if fork.UpdatedMs < fork.CreatedMs {
		t.Errorf("fork updated = %d, want at or after created %d", fork.UpdatedMs, fork.CreatedMs)
	}

	listed, _, err := store.ListSessions(ctx, workspace.ID, "", 50)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(listed) != 2 || listed[0].ID != fork.ID {
		t.Errorf("sessions = %v, want the fork first as the most recently active",
			[]string{listed[0].ID, listed[1].ID})
	}
}
