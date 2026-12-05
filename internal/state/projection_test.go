package state_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// projectionDrifts indexes a report's drift by "table/field" for assertions.
func projectionDrifts(report state.ProjectionReport) map[string]state.ProjectionDrift {
	out := map[string]state.ProjectionDrift{}
	for _, drift := range report.Drift {
		key := drift.Table
		if drift.Field != "" {
			key += "/" + drift.Field
		}
		out[key] = drift
	}
	return out
}

func TestCheckProjectionsReportsDriftWithoutMutatingLive(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "Original")

	message, item := admitPrompt(t, store, session.ID, "", "hello", protocol.InboxDeliveryQueue)
	execution, err := store.Append(ctx, session.ID, protocol.EventExecutionStarted, protocol.EventVersion1,
		mustJSON(t, &protocol.ExecutionStartedData{Model: "test/model"}))
	if err != nil {
		t.Fatalf("append execution.started: %v", err)
	}
	if _, err := store.Append(ctx, session.ID, protocol.EventExecutionSucceeded, protocol.EventVersion1,
		mustJSON(t, &protocol.ExecutionSucceededData{})); err != nil {
		t.Fatalf("append execution.succeeded: %v", err)
	}

	// Three shapes of drift: a changed field, a missing row, and a stale
	// counter/title on the session row.
	if _, err := store.DB.ExecContext(ctx,
		`UPDATE messages SET text = 'tampered' WHERE id = ?`, message.ID); err != nil {
		t.Fatalf("tamper message: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx,
		`DELETE FROM inbox_items WHERE id = ?`, item.ID); err != nil {
		t.Fatalf("delete inbox item: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx,
		`UPDATE sessions SET title = 'drifted', next_event_seq = next_event_seq + 7 WHERE id = ?`,
		session.ID); err != nil {
		t.Fatalf("tamper session: %v", err)
	}

	report, err := store.CheckProjections(ctx, state.ProjectionTarget{SessionID: session.ID})
	if err != nil {
		t.Fatalf("CheckProjections: %v", err)
	}
	if report.Mode != state.ProjectionModeCheck || report.Sessions != 1 {
		t.Errorf("report = %+v, want one checked session in check mode", report)
	}
	if report.Clean {
		t.Errorf("Clean = true despite drift: %+v", report)
	}
	drifts := projectionDrifts(report)
	if got, ok := drifts["messages/text"]; !ok || got.Kind != state.ProjectionDriftChanged ||
		got.LiveValue != "tampered" || got.RebuiltValue != "hello" {
		t.Errorf("message drift = %+v, want changed tampered -> hello", got)
	}
	if got, ok := drifts["inbox_items"]; !ok || got.Kind != state.ProjectionDriftMissing {
		t.Errorf("inbox drift = %+v, want a missing row", got)
	}
	if got, ok := drifts["sessions/title"]; !ok || got.RebuiltValue != "Original" {
		t.Errorf("session title drift = %+v, want the durable title", got)
	}
	if _, ok := drifts["sessions/next_event_seq"]; !ok {
		t.Errorf("missing next_event_seq drift in %+v", drifts)
	}

	// Check never mutates the live projection.
	var text, title string
	var nextSeq int64
	if err := store.Read.QueryRowContext(ctx,
		`SELECT text FROM messages WHERE id = ?`, message.ID).Scan(&text); err != nil {
		t.Fatalf("read tampered message: %v", err)
	}
	if err := store.Read.QueryRowContext(ctx,
		`SELECT title, next_event_seq FROM sessions WHERE id = ?`, session.ID).Scan(&title, &nextSeq); err != nil {
		t.Fatalf("read tampered session: %v", err)
	}
	if text != "tampered" || title != "drifted" || nextSeq != execution.Seq+9 {
		t.Errorf("check mutated live rows: text=%q title=%q next=%d", text, title, nextSeq)
	}

	rebuilt, err := store.RebuildProjections(ctx, state.ProjectionTarget{All: true})
	if err != nil {
		t.Fatalf("RebuildProjections: %v", err)
	}
	if rebuilt.Mode != state.ProjectionModeRebuild || rebuilt.Repaired != 1 || !rebuilt.Clean {
		t.Errorf("rebuild report = %+v, want one repaired clean session", rebuilt)
	}
	if len(rebuilt.Failures) != 0 || len(rebuilt.Skipped) != 0 {
		t.Errorf("rebuild failures/skips = %+v/%+v, want none", rebuilt.Failures, rebuilt.Skipped)
	}

	if err := store.Read.QueryRowContext(ctx,
		`SELECT text FROM messages WHERE id = ?`, message.ID).Scan(&text); err != nil {
		t.Fatalf("read rebuilt message: %v", err)
	}
	if text != "hello" {
		t.Errorf("rebuilt message text = %q, want hello", text)
	}
	var inbox int
	if err := store.Read.QueryRowContext(ctx,
		`SELECT count(*) FROM inbox_items WHERE id = ?`, item.ID).Scan(&inbox); err != nil {
		t.Fatalf("read rebuilt inbox: %v", err)
	}
	if inbox != 1 {
		t.Errorf("rebuilt inbox rows = %d, want 1", inbox)
	}
	if err := store.Read.QueryRowContext(ctx,
		`SELECT title, next_event_seq FROM sessions WHERE id = ?`, session.ID).Scan(&title, &nextSeq); err != nil {
		t.Fatalf("read rebuilt session: %v", err)
	}
	if title != "Original" || nextSeq != 6 {
		t.Errorf("rebuilt session = %q/%d, want Original/6", title, nextSeq)
	}

	// The rebuilt projections replay clean.
	clean, err := store.CheckProjections(ctx, state.ProjectionTarget{SessionID: session.ID})
	if err != nil {
		t.Fatalf("CheckProjections after rebuild: %v", err)
	}
	if !clean.Clean || len(clean.Drift) != 0 {
		t.Errorf("post-rebuild check = %+v, want clean", clean)
	}
}

func TestCheckProjectionsLeavesPrunedSnapshotsPruned(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")

	if _, err := store.Append(ctx, session.ID, protocol.EventStepStarted, protocol.EventVersion1,
		mustJSON(t, &protocol.StepStartedData{
			Step: 1, MessageID: protocol.NewID(protocol.PrefixMessage),
			SnapshotID: "snp_pruned", SnapshotTreeID: "tree-pruned",
		})); err != nil {
		t.Fatalf("append pruned step: %v", err)
	}
	if _, err := store.Append(ctx, session.ID, protocol.EventStepStarted, protocol.EventVersion1,
		mustJSON(t, &protocol.StepStartedData{
			Step: 2, MessageID: protocol.NewID(protocol.PrefixMessage),
			SnapshotID: "snp_kept", SnapshotTreeID: "tree-kept",
		})); err != nil {
		t.Fatalf("append kept step: %v", err)
	}

	// Snapshot GC removes rows without truncating the log; the step event
	// still names the pruned snapshot. Replay must not resurrect it.
	if _, err := store.DB.ExecContext(ctx,
		`DELETE FROM snapshots WHERE id = 'snp_pruned'`); err != nil {
		t.Fatalf("prune snapshot row: %v", err)
	}
	report, err := store.CheckProjections(ctx, state.ProjectionTarget{SessionID: session.ID})
	if err != nil {
		t.Fatalf("CheckProjections: %v", err)
	}
	if !report.Clean {
		t.Errorf("check reported drift for a retention-pruned snapshot: %+v", report.Drift)
	}

	if _, err := store.DB.ExecContext(ctx,
		`UPDATE snapshots SET tree_id = 'tampered' WHERE id = 'snp_kept'`); err != nil {
		t.Fatalf("tamper snapshot: %v", err)
	}
	report, err = store.CheckProjections(ctx, state.ProjectionTarget{SessionID: session.ID})
	if err != nil {
		t.Fatalf("CheckProjections after tamper: %v", err)
	}
	if got := projectionDrifts(report)["snapshots/tree_id"]; got.Kind != state.ProjectionDriftChanged {
		t.Errorf("snapshot drift = %+v, want a changed tree_id", got)
	}

	rebuilt, err := store.RebuildProjections(ctx, state.ProjectionTarget{SessionID: session.ID})
	if err != nil {
		t.Fatalf("RebuildProjections: %v", err)
	}
	if rebuilt.Repaired != 1 || !rebuilt.Clean {
		t.Errorf("rebuild = %+v, want one clean repair", rebuilt)
	}
	var count int
	if err := store.Read.QueryRowContext(ctx,
		`SELECT count(*) FROM snapshots WHERE id = 'snp_pruned'`).Scan(&count); err != nil {
		t.Fatalf("count pruned snapshot: %v", err)
	}
	if count != 0 {
		t.Error("rebuild resurrected a snapshot retention had pruned")
	}
}

func TestRebuildProjectionsSkipsABusySession(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	message, _ := admitPrompt(t, store, session.ID, "", "hello", protocol.InboxDeliveryQueue)
	if _, err := store.Append(ctx, session.ID, protocol.EventExecutionStarted, protocol.EventVersion1,
		mustJSON(t, &protocol.ExecutionStartedData{Model: "test/model"})); err != nil {
		t.Fatalf("append execution.started: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx,
		`UPDATE messages SET text = 'tampered' WHERE id = ?`, message.ID); err != nil {
		t.Fatalf("tamper message: %v", err)
	}

	report, err := store.RebuildProjections(ctx, state.ProjectionTarget{All: true})
	if err != nil {
		t.Fatalf("RebuildProjections: %v", err)
	}
	if report.Repaired != 0 || len(report.Skipped) != 1 ||
		report.Skipped[0].Reason != state.ProjectionSkipBusy || report.Clean {
		t.Errorf("rebuild report = %+v, want the busy session skipped", report)
	}
	var text string
	if err := store.Read.QueryRowContext(ctx,
		`SELECT text FROM messages WHERE id = ?`, message.ID).Scan(&text); err != nil {
		t.Fatalf("read message: %v", err)
	}
	if text != "tampered" {
		t.Errorf("busy session was repaired behind its back: %q", text)
	}

	// Once idle, the same rebuild repairs it.
	if _, err := store.Append(ctx, session.ID, protocol.EventExecutionInterrupted, protocol.EventVersion1,
		mustJSON(t, &protocol.ExecutionInterruptedData{Reason: protocol.InterruptReasonUser})); err != nil {
		t.Fatalf("append execution.interrupted: %v", err)
	}
	report, err = store.RebuildProjections(ctx, state.ProjectionTarget{All: true})
	if err != nil {
		t.Fatalf("RebuildProjections idle: %v", err)
	}
	if report.Repaired != 1 || !report.Clean {
		t.Errorf("idle rebuild = %+v, want one clean repair", report)
	}
}

func TestRebuildProjectionsRecomputesMessageAttachmentRefs(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")

	attachment, err := store.CreateAttachment(ctx, state.NewAttachment{
		SessionID: session.ID,
		Filename:  "note.txt",
		Reader:    strings.NewReader("attached"),
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	toolAttachment, err := store.CreateAttachment(ctx, state.NewAttachment{
		SessionID: session.ID,
		Filename:  "tool.txt",
		Reader:    strings.NewReader("tool"),
		RefType:   state.AttachmentRefToolCall,
		RefID:     "call_tool",
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	if _, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text:          "with file",
		Delivery:      protocol.InboxDeliveryQueue,
		AttachmentIDs: []string{attachment.ID},
	}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}

	// A message reference is a projection of message.created; losing it makes
	// the attachment look unreferenced to the retention sweep.
	if _, err := store.DB.ExecContext(ctx,
		`DELETE FROM attachment_refs WHERE attachment_id = ?`, attachment.ID); err != nil {
		t.Fatalf("delete attachment ref: %v", err)
	}
	report, err := store.CheckProjections(ctx, state.ProjectionTarget{SessionID: session.ID})
	if err != nil {
		t.Fatalf("CheckProjections: %v", err)
	}
	if got := projectionDrifts(report)["attachment_refs"]; got.Kind != state.ProjectionDriftMissing {
		t.Errorf("attachment ref drift = %+v, want a missing reference", got)
	}
	rebuilt, err := store.RebuildProjections(ctx, state.ProjectionTarget{SessionID: session.ID})
	if err != nil {
		t.Fatalf("RebuildProjections: %v", err)
	}
	if rebuilt.Repaired != 1 || !rebuilt.Clean {
		t.Errorf("rebuild = %+v, want one clean repair", rebuilt)
	}
	var refs int
	if err := store.Read.QueryRowContext(ctx,
		`SELECT count(*) FROM attachment_refs WHERE attachment_id = ? AND ref_type = 'message'`,
		attachment.ID).Scan(&refs); err != nil {
		t.Fatalf("count refs: %v", err)
	}
	if refs != 1 {
		t.Errorf("message refs = %d, want 1", refs)
	}
	// A tool-result reference is administrative: it is created while the tool
	// runs, not replayed from the log, and a rebuild must preserve it because
	// it is a GC root.
	var toolRefs int
	if err := store.Read.QueryRowContext(ctx,
		`SELECT count(*) FROM attachment_refs WHERE attachment_id = ? AND ref_type = 'tool_call'`,
		toolAttachment.ID).Scan(&toolRefs); err != nil {
		t.Fatalf("count tool refs: %v", err)
	}
	if toolRefs != 1 {
		t.Errorf("tool refs after rebuild = %d, want 1", toolRefs)
	}
}

func TestProjectionTargetValidatesExactlyOneScope(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	ctx := context.Background()

	if _, err := store.CheckProjections(ctx, state.ProjectionTarget{}); !errors.Is(err, state.ErrInvalidProjectionTarget) {
		t.Errorf("empty target = %v, want ErrInvalidProjectionTarget", err)
	}
	if _, err := store.CheckProjections(ctx, state.ProjectionTarget{SessionID: "ses_x", All: true}); !errors.Is(err, state.ErrInvalidProjectionTarget) {
		t.Errorf("dual target = %v, want ErrInvalidProjectionTarget", err)
	}
}

// mustJSON encodes an event payload for Append.
func mustJSON(t *testing.T, data protocol.EventData) []byte {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("encode %T: %v", data, err)
	}
	return raw
}

func TestCheckProjectionsIgnoresAdministrativeRevertFields(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "Original")
	if _, err := store.DB.ExecContext(ctx, `
		UPDATE sessions SET revert_json = '{}', updated_ms = updated_ms + 60000 WHERE id = ?`,
		session.ID); err != nil {
		t.Fatalf("stage administrative revert: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO snapshots (id, session_id, step, kind, tree_id, message_ord,
		                       event_seq, files_json, created_ms)
		VALUES ('snp_revert_original', ?, 0, 'revert_original', 'tree', 0, 0, '[]', 1)`,
		session.ID); err != nil {
		t.Fatalf("insert revert_original snapshot: %v", err)
	}
	report, err := store.CheckProjections(ctx, state.ProjectionTarget{SessionID: session.ID})
	if err != nil {
		t.Fatalf("CheckProjections: %v", err)
	}
	if !report.Clean || len(report.Drift) != 0 {
		t.Errorf("administrative revert state was reported as drift: %+v", report.Drift)
	}
}

func TestCheckProjectionsIsCleanOnARichSession(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "Rich")
	userMessage, _ := admitPrompt(t, store, session.ID, "", "hello", protocol.InboxDeliveryQueue)
	assistant := protocol.NewID(protocol.PrefixMessage)
	toolCall := protocol.NewID(protocol.PrefixToolCall)

	inputs := []state.EventInput{
		eventInput(t, protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "test/model"}),
		eventInput(t, protocol.EventStepStarted, &protocol.StepStartedData{
			Step: 1, MessageID: assistant, SnapshotID: "snp_start", SnapshotTreeID: "tree-start",
		}),
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{
			MessageID: assistant, Step: 1,
		}),
		eventInput(t, protocol.EventToolCalled, &protocol.ToolCalledData{
			ToolCallID: toolCall, Tool: "read", Input: []byte(`{"path":"a"}`), MessageID: assistant,
		}),
		eventInput(t, protocol.EventToolSuccess, &protocol.ToolSuccessData{
			ToolCallID: toolCall, Tool: "read",
			Content: []protocol.ToolContentPart{{Type: "text", Text: "contents"}},
		}),
		eventInput(t, protocol.EventMessageCompleted, &protocol.MessageCompletedData{
			MessageID: assistant, Text: "done",
			Usage: &protocol.UsageData{InputTokens: 1, OutputTokens: 2},
		}),
		eventInput(t, protocol.EventStepEnded, &protocol.StepEndedData{
			Step: 1, SnapshotID: "snp_end", SnapshotTreeID: "tree-end",
			SnapshotFiles: []protocol.SnapshotFileData{{Path: "a", Status: "modified"}},
		}),
		eventInput(t, protocol.EventTodoUpdated, &protocol.TodoUpdatedData{
			Todos: []protocol.TodoItemData{
				{ID: protocol.NewID(protocol.PrefixTodo), Content: "first", Status: "completed"},
			},
		}),
		eventInput(t, protocol.EventSessionSkillActivated, &protocol.SessionSkillActivatedData{SkillID: "go"}),
		eventInput(t, protocol.EventSessionCompacted, &protocol.SessionCompactedData{
			CompactionID: protocol.NewID(protocol.PrefixCompaction),
			Agent:        "compaction", Trigger: protocol.CompactionTriggerAuto,
			Summary: "summary", FirstKeptMessageID: userMessage.ID,
			SummarizedThroughMessageID: userMessage.ID,
		}),
		eventInput(t, protocol.EventSessionMoved, &protocol.SessionMovedData{Directory: workspace.Root}),
		eventInput(t, protocol.EventExecutionSucceeded, &protocol.ExecutionSucceededData{}),
	}
	if _, err := store.AppendBatch(ctx, session.ID, inputs...); err != nil {
		t.Fatalf("AppendBatch: %v", err)
	}

	report, err := store.CheckProjections(ctx, state.ProjectionTarget{SessionID: session.ID})
	if err != nil {
		t.Fatalf("CheckProjections: %v", err)
	}
	if !report.Clean || len(report.Drift) != 0 || len(report.Failures) != 0 {
		t.Errorf("rich session drift: %+v failures: %+v", report.Drift, report.Failures)
	}
}

func TestRebuildProjectionsRemovesUnexpectedStepSnapshots(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	if _, err := store.Append(ctx, session.ID, protocol.EventStepStarted, protocol.EventVersion1,
		mustJSON(t, &protocol.StepStartedData{
			Step: 1, MessageID: protocol.NewID(protocol.PrefixMessage),
			SnapshotID: "snp_expected", SnapshotTreeID: "tree-expected",
		})); err != nil {
		t.Fatalf("append step.started: %v", err)
	}
	// A step snapshot row no event rebuilds: this is real drift, not a row
	// retention pruned, and a rebuild must remove it.
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO snapshots (id, session_id, step, step_ord, kind, tree_id,
		                       message_ord, event_seq, files_json, created_ms)
		VALUES ('snp_orphan', ?, 2, 2, 'step_start', 'tree-orphan', 0, 0, '[]', 1)`,
		session.ID); err != nil {
		t.Fatalf("insert unexpected snapshot: %v", err)
	}
	// A revert_original row is administrative and must survive.
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO snapshots (id, session_id, step, step_ord, kind, tree_id,
		                       message_ord, event_seq, files_json, created_ms)
		VALUES ('snp_revert_original', ?, 0, 0, 'revert_original', 'tree-pinned', 0, 0, '[]', 1)`,
		session.ID); err != nil {
		t.Fatalf("insert revert_original snapshot: %v", err)
	}

	check, err := store.CheckProjections(ctx, state.ProjectionTarget{SessionID: session.ID})
	if err != nil {
		t.Fatalf("CheckProjections: %v", err)
	}
	found := false
	for _, drift := range check.Drift {
		if drift.Table == "snapshots" && drift.Key == "snp_orphan" &&
			drift.Kind == state.ProjectionDriftUnexpected {
			found = true
		}
	}
	if !found {
		t.Fatalf("check did not report the unexpected snapshot: %+v", check.Drift)
	}

	rebuilt, err := store.RebuildProjections(ctx, state.ProjectionTarget{SessionID: session.ID})
	if err != nil {
		t.Fatalf("RebuildProjections: %v", err)
	}
	if rebuilt.Repaired != 1 || !rebuilt.Clean || len(rebuilt.Skipped) != 0 || len(rebuilt.Failures) != 0 {
		t.Errorf("rebuild report = %+v, want one clean repair", rebuilt)
	}
	var unexpected, expected, pinned int
	for _, id := range []string{"snp_orphan", "snp_expected", "snp_revert_original"} {
		var count int
		if err := store.Read.QueryRowContext(ctx,
			`SELECT count(*) FROM snapshots WHERE id = ?`, id).Scan(&count); err != nil {
			t.Fatalf("count snapshot %s: %v", id, err)
		}
		switch id {
		case "snp_orphan":
			unexpected = count
		case "snp_expected":
			expected = count
		default:
			pinned = count
		}
	}
	if unexpected != 0 {
		t.Error("rebuild left the unexpected step snapshot in place")
	}
	if expected != 1 {
		t.Error("rebuild removed the snapshot its log describes")
	}
	if pinned != 1 {
		t.Error("rebuild removed the administrative revert_original snapshot")
	}

	after, err := store.CheckProjections(ctx, state.ProjectionTarget{SessionID: session.ID})
	if err != nil {
		t.Fatalf("CheckProjections after rebuild: %v", err)
	}
	if !after.Clean || len(after.Drift) != 0 {
		t.Errorf("drift remains after rebuild: %+v", after.Drift)
	}
}
