package state_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

func appendPredMessage(t *testing.T, store *state.Store, sessionID, role, text, notice, source string) string {
	t.Helper()
	id := protocol.NewID(protocol.PrefixMessage)
	raw, err := json.Marshal(protocol.MessageCreatedData{
		MessageID: id,
		Role:      protocol.MessageRole(role),
		Text:      text,
		Notice:    notice,
		Source:    source,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, err := store.Append(context.Background(), sessionID, protocol.EventMessageCreated, protocol.EventVersion1, raw); err != nil {
		t.Fatalf("Append message.created: %v", err)
	}
	return id
}

// TestListPromptPredictionMessagesFiltersNoticesAndAutomation proves the
// bounded store query returns only complete, non-empty, non-automation
// messages with their creation notices in chronological order and respects
// its row limit (ADR-0020 memory bound).
func TestListPromptPredictionMessagesFiltersNoticesAndAutomation(t *testing.T) {
	t.Parallel()

	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ws, err := store.RegisterWorkspace(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	ses, err := store.CreateSession(context.Background(), ws.ID, "pred")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	other, err := store.CreateSession(context.Background(), ws.ID, "other")
	if err != nil {
		t.Fatalf("CreateSession other: %v", err)
	}

	appendPredMessage(t, store, ses.ID, "user", "ordinary one", "", "")
	appendPredMessage(t, store, ses.ID, "assistant", "answer one", "", "")
	appendPredMessage(t, store, ses.ID, "user", "hidden reminder", protocol.MessageNoticeSynthetic, "")
	appendPredMessage(t, store, ses.ID, "user", "automation prompt", "", protocol.AutomationMessageSourcePrefix+"run_1")
	appendPredMessage(t, store, ses.ID, "user", "", "", "") // empty prompt excluded
	appendPredMessage(t, store, other.ID, "user", "different session", "", "")

	// Recent limit keeps only the newest 2 qualifying rows.
	latest, err := store.ListPromptPredictionMessages(context.Background(), ses.ID, 2)
	if err != nil {
		t.Fatalf("ListPromptPredictionMessages: %v", err)
	}
	if len(latest) != 2 || latest[0].Text != "answer one" || latest[1].Text != "hidden reminder" || latest[1].Notice != protocol.MessageNoticeSynthetic {
		t.Fatalf("limit=2 rows = %+v, want [answer one, hidden reminder(synthetic)]", latest)
	}

	all, err := store.ListPromptPredictionMessages(context.Background(), ses.ID, 100)
	if err != nil {
		t.Fatalf("ListPromptPredictionMessages all: %v", err)
	}
	var texts []string
	notices := map[string]string{}
	for _, m := range all {
		texts = append(texts, m.Text)
		notices[m.Text] = m.Notice
	}
	joined := strings.Join(texts, "|")
	for _, forbidden := range []string{"automation prompt", "different session"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("query returned forbidden row %q: %s", forbidden, joined)
		}
	}
	// SQL substr cap keeps one huge row bounded.
	huge := strings.Repeat("汉", 9000)
	appendPredMessage(t, store, ses.ID, "user", huge, "", "")
	capped, err := store.ListPromptPredictionMessages(context.Background(), ses.ID, 100)
	if err != nil {
		t.Fatalf("ListPromptPredictionMessages capped: %v", err)
	}
	last := capped[len(capped)-1].Text
	if len([]rune(last)) != 8000 {
		t.Fatalf("capped rune length = %d, want 8000", len([]rune(last)))
	}
	if notices["hidden reminder"] != protocol.MessageNoticeSynthetic {
		t.Fatalf("synthetic row notice = %q, want %q surfaced for pairing filter", notices["hidden reminder"], protocol.MessageNoticeSynthetic)
	}
}
