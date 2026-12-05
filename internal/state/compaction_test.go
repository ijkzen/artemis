package state_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// appendAssistant records one complete assistant message and returns its ID.
func appendAssistant(t *testing.T, store *state.Store, sessionID, text string) string {
	t.Helper()
	id := protocol.NewID(protocol.PrefixMessage)
	_, err := store.AppendBatch(context.Background(), sessionID,
		eventInput(t, protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: id, Step: 1}),
		eventInput(t, protocol.EventMessageCompleted, &protocol.MessageCompletedData{MessageID: id, Text: text}),
	)
	if err != nil {
		t.Fatalf("AppendBatch assistant message: %v", err)
	}
	return id
}

// firstMessageIDs returns the first user message and the first assistant
// message of the session, in log order.
func firstMessageIDs(t *testing.T, store *state.Store, sessionID string) (userID, assistantID string) {
	t.Helper()
	for _, event := range readLog(t, store, sessionID, 0) {
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			t.Fatalf("decode %s: %v", event.Type, err)
		}
		switch typed := data.(type) {
		case *protocol.MessageCreatedData:
			if userID == "" {
				userID = typed.MessageID
			}
		case *protocol.MessageCompletedData:
			if assistantID == "" {
				assistantID = typed.MessageID
			}
		}
	}
	return userID, assistantID
}

// compactionFixture seeds two complete turns and returns the second user
// message, which is the natural boundary after the first turn.
func compactionFixture(t *testing.T, store *state.Store) (*state.Session, string) {
	t.Helper()
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	admitPrompt(t, store, session.ID, "", "first question", protocol.InboxDeliveryQueue)
	appendAssistant(t, store, session.ID, "first answer")
	second, _ := admitPrompt(t, store, session.ID, "", "second question", protocol.InboxDeliveryQueue)
	return session, second.ID
}

func TestCompactionProjectionSurvivesReopenAndJoinsTheSyncRead(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	session, secondUser := compactionFixture(t, store)
	firstUser, firstAnswer := firstMessageIDs(t, store, session.ID)
	record, err := store.AppendCompaction(ctx, session.ID, state.CompactionInput{
		Agent:                      "compaction",
		Trigger:                    protocol.CompactionTriggerManual,
		Summary:                    "## Objective\nShip it.\n",
		FirstKeptMessageID:         secondUser,
		SummarizedThroughMessageID: firstAnswer,
		BeforeTokens:               900,
		AfterTokens:                120,
	})
	if err != nil {
		t.Fatalf("AppendCompaction: %v", err)
	}
	if !protocol.ValidID(record.ID) || !strings.HasPrefix(record.ID, protocol.PrefixCompaction) {
		t.Errorf("compaction ID = %q, want a cmp_ UUIDv7", record.ID)
	}
	if record.FirstKeptMessageID != secondUser || record.SummarizedThroughMessageID != firstAnswer ||
		record.Trigger != protocol.CompactionTriggerManual || record.BeforeTokens != 900 || record.AfterTokens != 120 {
		t.Errorf("record = %+v, want the boundary and estimates", *record)
	}

	latest, err := store.LatestCompaction(ctx, session.ID)
	if err != nil {
		t.Fatalf("LatestCompaction: %v", err)
	}
	if latest.ID != record.ID || latest.Summary != record.Summary || latest.CreatedMs == 0 {
		t.Errorf("latest = %+v, want the stored record", *latest)
	}
	if seq, ok, err := store.LatestCompactionSeq(ctx, session.ID); err != nil || !ok || seq == 0 {
		t.Errorf("LatestCompactionSeq = %d, %v, %v; want a compaction sequence", seq, ok, err)
	}
	if seq, ok, err := store.LatestCompactionSeq(ctx, createSession(t, store, session.WorkspaceID, "").ID); err != nil || ok || seq != 0 {
		t.Errorf("LatestCompactionSeq for a fresh session = %d, %v, %v; want none", seq, ok, err)
	}
	all, err := store.ListCompactions(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListCompactions: %v", err)
	}
	if len(all) != 1 || all[0].ID != record.ID {
		t.Errorf("compactions = %+v, want the one record", all)
	}

	current, err := store.SessionState(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionState: %v", err)
	}
	if len(current.Compactions) != 1 || current.Compactions[0].ID != record.ID {
		t.Errorf("sync compactions = %+v, want the record", current.Compactions)
	}
	if len(current.Messages) != 3 || current.Messages[0].ID != firstUser {
		t.Errorf("sync messages = %+v, want the full history kept", current.Messages)
	}
	events := readLog(t, store, session.ID, 0)
	if last := events[len(events)-1]; last.Type != protocol.EventSessionCompacted {
		t.Errorf("last event = %s, want session.compacted", last.Type)
	}

	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reopened, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	latest, err = reopened.LatestCompaction(ctx, session.ID)
	if err != nil {
		t.Fatalf("LatestCompaction after reopen: %v", err)
	}
	if latest.ID != record.ID || latest.Summary != record.Summary ||
		latest.FirstKeptMessageID != secondUser || latest.SummarizedThroughMessageID != firstAnswer {
		t.Errorf("reopened record = %+v, want the durable compaction", *latest)
	}
	current, err = reopened.SessionState(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionState after reopen: %v", err)
	}
	if len(current.Compactions) != 1 || current.Compactions[0].ID != record.ID {
		t.Errorf("reopened sync compactions = %+v, want the record", current.Compactions)
	}
}

func TestAppendCompactionRejectsAnInvalidBoundary(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	session, secondUser := compactionFixture(t, store)
	other := createSession(t, store, session.WorkspaceID, "")
	elsewhere, _ := admitPrompt(t, store, other.ID, "", "elsewhere", protocol.InboxDeliveryQueue)
	firstUser, firstAnswer := firstMessageIDs(t, store, session.ID)

	valid := state.CompactionInput{
		Agent:                      "compaction",
		Trigger:                    protocol.CompactionTriggerAuto,
		Summary:                    "## Objective\nDone.\n",
		FirstKeptMessageID:         secondUser,
		SummarizedThroughMessageID: firstAnswer,
		BeforeTokens:               10,
		AfterTokens:                5,
	}

	tests := []struct {
		name   string
		mutate func(*state.CompactionInput)
	}{
		{name: "trigger", mutate: func(in *state.CompactionInput) {
			in.Trigger = protocol.CompactionTrigger("later")
		}},
		{name: "empty summary", mutate: func(in *state.CompactionInput) { in.Summary = "" }},
		{name: "assistant boundary", mutate: func(in *state.CompactionInput) { in.FirstKeptMessageID = firstAnswer }},
		{name: "boundary in another session", mutate: func(in *state.CompactionInput) {
			in.FirstKeptMessageID = elsewhere.ID
		}},
		{name: "through after boundary", mutate: func(in *state.CompactionInput) {
			in.FirstKeptMessageID = firstUser
			in.SummarizedThroughMessageID = firstAnswer
		}},
		{name: "missing through", mutate: func(in *state.CompactionInput) {
			in.SummarizedThroughMessageID = protocol.NewID(protocol.PrefixMessage)
		}},
	}
	for _, tc := range tests {
		input := valid
		tc.mutate(&input)
		if _, err := store.AppendCompaction(ctx, session.ID, input); err == nil {
			t.Errorf("%s: AppendCompaction accepted an invalid input", tc.name)
		}
	}
	if _, err := store.AppendCompaction(ctx, session.ID, valid); err != nil {
		t.Fatalf("valid AppendCompaction: %v", err)
	}

	if _, err := store.LatestCompaction(ctx, other.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("LatestCompaction on an uncompacted session = %v, want ErrNotFound", err)
	}
	if err := store.DeleteSession(ctx, session.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, err := store.LatestCompaction(ctx, session.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("LatestCompaction after delete = %v, want the record cascaded away", err)
	}
}

func TestSessionStateIncludesCompactionsInOrder(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	session, secondUser := compactionFixture(t, store)
	_, answer := firstMessageIDs(t, store, session.ID)

	var want []string
	for _, trigger := range []protocol.CompactionTrigger{
		protocol.CompactionTriggerAuto, protocol.CompactionTriggerOverflow, protocol.CompactionTriggerManual,
	} {
		record, err := store.AppendCompaction(ctx, session.ID, state.CompactionInput{
			Agent:                      "compaction",
			Trigger:                    trigger,
			Summary:                    "## Objective\n" + string(trigger) + "\n",
			FirstKeptMessageID:         secondUser,
			SummarizedThroughMessageID: answer,
		})
		if err != nil {
			t.Fatalf("AppendCompaction %s: %v", trigger, err)
		}
		want = append(want, record.ID)
	}

	current, err := store.SessionState(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionState: %v", err)
	}
	var got []string
	for _, compaction := range current.Compactions {
		got = append(got, compaction.ID)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("compaction order = %v, want %v", got, want)
	}
}
