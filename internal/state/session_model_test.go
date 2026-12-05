package state_test

import (
	"context"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// TestSessionModelSelectionIsDurable proves an exact selection survives a
// restart and is rebuilt from the event log.
func TestSessionModelSelectionIsDurable(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	store := openStore(t, dir)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "Selection")

	updated, err := store.SetSessionModel(context.Background(), session.ID, "anthropic/claude-sonnet-5#high")
	if err != nil {
		t.Fatalf("SetSessionModel: %v", err)
	}
	if updated.Model != "anthropic/claude-sonnet-5#high" {
		t.Errorf("Model = %q, want the exact selection", updated.Model)
	}
	events := readLog(t, store, session.ID, 0)
	if len(events) != 2 || events[1].Type != protocol.EventSessionModelChanged {
		t.Fatalf("log = %+v, want session.created then session.model.changed", events)
	}
	decoded, err := protocol.DecodeEventData(events[1].Type, events[1].Version, events[1].Data)
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if got := decoded.(*protocol.SessionModelChangedData).Model; got != "anthropic/claude-sonnet-5#high" {
		t.Errorf("payload model = %q", got)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	restarted := openStore(t, dir)
	stored, err := restarted.GetSession(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("GetSession after restart: %v", err)
	}
	if stored.Model != "anthropic/claude-sonnet-5#high" {
		t.Errorf("Model after restart = %q, want the durable selection", stored.Model)
	}
	report, err := restarted.CheckProjections(context.Background(), state.ProjectionTarget{SessionID: session.ID})
	if err != nil {
		t.Fatalf("CheckProjections: %v", err)
	}
	if !report.Clean {
		t.Errorf("projection drift after a model change: %+v", report.Drift)
	}
}
