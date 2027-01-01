package state_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// TestHistoricalSessionForkedEventStillReplays proves stored logs from older
// builds that begin with session.forked can still be appended/replayed and
// pass projection checks, even though ForkSession creation is removed.
func TestHistoricalSessionForkedEventStillReplays(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	payload, err := json.Marshal(protocol.SessionForkedData{
		WorkspaceID:         workspace.ID,
		Directory:           workspace.Root,
		Title:               "historical fork",
		AgentID:             "build",
		ForkedFromSessionID: "ses_historical_source",
	})
	if err != nil {
		t.Fatal(err)
	}
	id := protocol.NewID(protocol.PrefixSession)
	if _, err := store.Append(ctx, id, protocol.EventSessionForked, protocol.EventVersion1, payload); err != nil {
		t.Fatalf("Append historical session.forked for replay: %v", err)
	}
	got, err := store.GetSession(ctx, id)
	if err != nil || got.Title != "historical fork" {
		t.Fatalf("GetSession = %+v, %v; want replayed historical row", got, err)
	}
	report, err := store.CheckProjections(ctx, state.ProjectionTarget{SessionID: id})
	if err != nil || !report.Clean {
		t.Fatalf("CheckProjections = %+v, %v; want clean replay of session.forked", report, err)
	}
}
