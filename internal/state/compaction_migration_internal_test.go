package state

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/ijkzen/artemis/protocol"
)

// A schema-35 database with a legacy session.compacted row upgrades without
// deleting history, reads as a structured legacy checkpoint anchor, and replays
// cleanly into an identical shadow projection.
func TestMigrationFrom35LegacyCompactionReplaysCleanly(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	oldStore, err := openWithMigrations(ctx, dir, migrationSet(t, 35, nil))
	if err != nil {
		t.Fatalf("open schema 35: %v", err)
	}
	workspace, err := oldStore.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := oldStore.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	seedTurn := func(text string) (string, string) {
		user, item, err := oldStore.AdmitPrompt(ctx, session.ID, Prompt{Text: text, Delivery: protocol.InboxDeliveryQueue}, DefaultInboxLimit)
		if err != nil {
			t.Fatalf("AdmitPrompt: %v", err)
		}
		assistant := protocol.NewID(protocol.PrefixMessage)
		rawStarted, _ := json.Marshal(protocol.MessageStartedData{MessageID: assistant, Step: 1})
		rawCompleted, _ := json.Marshal(protocol.MessageCompletedData{MessageID: assistant, Text: "answer to " + text})
		rawConsumed, _ := json.Marshal(protocol.InboxConsumedData{ItemID: item.ID})
		if _, err := oldStore.AppendBatch(ctx, session.ID,
			EventInput{Type: protocol.EventMessageStarted, Version: protocol.EventVersion1, Data: rawStarted},
			EventInput{Type: protocol.EventMessageCompleted, Version: protocol.EventVersion1, Data: rawCompleted},
			EventInput{Type: protocol.EventInboxConsumed, Version: protocol.EventVersion1, Data: rawConsumed},
		); err != nil {
			t.Fatalf("append turn: %v", err)
		}
		return user.ID, assistant
	}
	_, firstAssistant := seedTurn("first")
	secondUser, _ := seedTurn("second")
	legacyData, _ := json.Marshal(protocol.SessionCompactedData{
		CompactionID: protocol.NewID(protocol.PrefixCompaction), Agent: "compaction",
		Trigger: protocol.CompactionTriggerManual, Summary: "## Objective\nlegacy summary",
		FirstKeptMessageID: secondUser, SummarizedThroughMessageID: firstAssistant,
		BeforeTokens: 100, AfterTokens: 40,
	})
	if _, err := oldStore.Append(ctx, session.ID, protocol.EventSessionCompacted, protocol.EventVersion1, legacyData); err != nil {
		t.Fatalf("append legacy session.compacted: %v", err)
	}
	if err := oldStore.Close(); err != nil {
		t.Fatalf("close schema 35 store: %v", err)
	}

	upgraded, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("Open upgraded schema 36: %v", err)
	}
	defer func() { _ = upgraded.Close() }()
	if upgraded.SchemaVersion != LatestSchemaVersion || upgraded.SchemaVersion < 36 {
		t.Fatalf("SchemaVersion = %d, want >=36", upgraded.SchemaVersion)
	}
	record, err := upgraded.LatestCompaction(ctx, session.ID)
	if err != nil {
		t.Fatalf("LatestCompaction: %v", err)
	}
	if record.Mode != CompactionModeStructured || record.Status != protocol.CompactionStatusCompleted ||
		record.StartSeq <= 0 || record.Recent != "" || record.Summary != "## Objective\nlegacy summary" {
		t.Fatalf("migrated compaction = %+v", record)
	}
	messages, err := upgraded.ListMessages(ctx, session.ID)
	if err != nil || len(messages) != 4 {
		t.Fatalf("messages after migration = %d (%v), want all 4 preserved", len(messages), err)
	}
	report, err := upgraded.CheckProjections(ctx, ProjectionTarget{All: true})
	if err != nil || !report.Clean {
		t.Fatalf("projection drift after migration = %+v, err=%v", report, err)
	}
}
