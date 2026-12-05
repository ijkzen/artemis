package state_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// createSession creates a session in workspace and returns it.
func createSession(t *testing.T, store *state.Store, workspaceID, title string) *state.Session {
	t.Helper()
	session, err := store.CreateSession(context.Background(), workspaceID, title)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return session
}

// readLog returns every durable event of a session after seq, in order.
func readLog(t *testing.T, store *state.Store, sessionID string, after int64) []state.Event {
	t.Helper()
	events, err := store.ReadEvents(context.Background(), sessionID, after, math.MaxInt64, math.MaxInt64)
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	return events
}

func TestCreateSessionAppendsACreatedEvent(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "First")

	if !protocol.ValidID(session.ID) || session.ID[:4] != protocol.PrefixSession {
		t.Errorf("ID = %q, want a ses_ prefixed UUIDv7", session.ID)
	}
	if session.WorkspaceID != workspace.ID {
		t.Errorf("WorkspaceID = %q, want %q", session.WorkspaceID, workspace.ID)
	}
	if session.Directory != workspace.Root {
		t.Errorf("Directory = %q, want the workspace root %q", session.Directory, workspace.Root)
	}
	if session.Title != "First" || session.Status != state.StatusIdle {
		t.Errorf("session = %q/%q, want First/idle", session.Title, session.Status)
	}

	events := readLog(t, store, session.ID, 0)
	if len(events) != 1 {
		t.Fatalf("log has %d events, want 1: %+v", len(events), events)
	}
	created := events[0]
	if created.Seq != 1 || created.Type != protocol.EventSessionCreated || created.Version != protocol.EventVersion1 {
		t.Errorf("first event = %s v%d seq %d, want session.created v1 seq 1", created.Type, created.Version, created.Seq)
	}
	if created.SessionID != session.ID || created.WorkspaceID != workspace.ID {
		t.Errorf("event scope = %s/%s, want %s/%s", created.SessionID, created.WorkspaceID, session.ID, workspace.ID)
	}
	if !protocol.ValidID(created.ID) || created.ID[:4] != protocol.PrefixEvent {
		t.Errorf("event ID = %q, want an evt_ prefixed UUIDv7", created.ID)
	}
	decoded, err := protocol.DecodeEventData(created.Type, created.Version, created.Data)
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	want := protocol.SessionCreatedData{
		WorkspaceID: workspace.ID,
		Directory:   workspace.Root,
		Title:       "First",
		AgentID:     protocol.DefaultAgentID,
	}
	if got, ok := decoded.(*protocol.SessionCreatedData); !ok || *got != want {
		t.Errorf("payload = %#v, want %+v", decoded, want)
	}
}

func TestCreateSessionRequiresARegisteredWorkspace(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	_, err := store.CreateSession(context.Background(), protocol.NewID(protocol.PrefixWorkspace), "")
	if !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("CreateSession in an unknown workspace = %v, want ErrNotFound", err)
	}
}

func TestGetSessionAndSyncReportUnknownIDs(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	id := protocol.NewID(protocol.PrefixSession)
	if _, err := store.GetSession(context.Background(), id); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("GetSession(unknown) = %v, want ErrNotFound", err)
	}
	if _, _, err := store.SessionSync(context.Background(), id); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("SessionSync(unknown) = %v, want ErrNotFound", err)
	}
}

func TestSessionSyncReturnsTheSessionAndItsWatermark(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")

	synced, watermark, err := store.SessionSync(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("SessionSync: %v", err)
	}
	if *synced != *session {
		t.Errorf("session = %+v, want %+v", *synced, *session)
	}
	if watermark != 1 {
		t.Errorf("watermark = %d, want 1: the sequence of session.created", watermark)
	}
}

// eventSeqs returns the sequence numbers of a log, in order.
func eventSeqs(events []state.Event) []int64 {
	seqs := make([]int64, len(events))
	for i, e := range events {
		seqs[i] = e.Seq
	}
	return seqs
}

func TestRenameSessionAppendsMonotonicEvents(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "First")

	for _, title := range []string{"Second", "Third"} {
		renamed, err := store.RenameSession(context.Background(), session.ID, title)
		if err != nil {
			t.Fatalf("RenameSession(%q): %v", title, err)
		}
		if renamed.Title != title {
			t.Errorf("after rename, Title = %q, want %q", renamed.Title, title)
		}
	}

	events := readLog(t, store, session.ID, 0)
	wantTypes := []string{
		protocol.EventSessionCreated, protocol.EventSessionRenamed, protocol.EventSessionRenamed,
	}
	if len(events) != len(wantTypes) {
		t.Fatalf("log has %d events, want %d", len(events), len(wantTypes))
	}
	for i, e := range events {
		if e.Type != wantTypes[i] || e.Version != protocol.EventVersion1 {
			t.Errorf("event %d = %s v%d, want %s v1", i+1, e.Type, e.Version, wantTypes[i])
		}
	}
	if got, want := eventSeqs(events), []int64{1, 2, 3}; !reflect.DeepEqual(got, want) {
		t.Errorf("sequence numbers = %v, want %v", got, want)
	}

	decoded, err := protocol.DecodeEventData(events[2].Type, events[2].Version, events[2].Data)
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if got := decoded.(*protocol.SessionRenamedData).Title; got != "Third" {
		t.Errorf("last rename payload = %q, want Third", got)
	}

	stored, err := store.GetSession(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if stored.Title != "Third" || stored.Directory != workspace.Root || stored.WorkspaceID != workspace.ID {
		t.Errorf("stored session = %+v, want Third in the original workspace and directory", *stored)
	}
	if stored.UpdatedMs < stored.CreatedMs {
		t.Errorf("UpdatedMs = %d, want at or after CreatedMs %d", stored.UpdatedMs, stored.CreatedMs)
	}
	if _, watermark, err := store.SessionSync(context.Background(), session.ID); err != nil || watermark != 3 {
		t.Errorf("watermark = %d, %v, want 3", watermark, err)
	}
}

func TestSequencesArePerSession(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	first := createSession(t, store, workspace.ID, "")
	second := createSession(t, store, workspace.ID, "")
	if _, err := store.RenameSession(context.Background(), first.ID, "renamed"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}

	if got, want := eventSeqs(readLog(t, store, first.ID, 0)), []int64{1, 2}; !reflect.DeepEqual(got, want) {
		t.Errorf("first session sequences = %v, want %v", got, want)
	}
	if got, want := eventSeqs(readLog(t, store, second.ID, 0)), []int64{1}; !reflect.DeepEqual(got, want) {
		t.Errorf("second session sequences = %v, want %v", got, want)
	}
}

func TestReadEventsReturnsOnlyTheMissingRange(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "First")
	for _, title := range []string{"Two", "Three", "Four"} {
		if _, err := store.RenameSession(context.Background(), session.ID, title); err != nil {
			t.Fatalf("RenameSession: %v", err)
		}
	}

	events, err := store.ReadEvents(context.Background(), session.ID, 2, 3, math.MaxInt64)
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	if got, want := eventSeqs(events), []int64{3}; !reflect.DeepEqual(got, want) {
		t.Errorf("after=2 upto=3 returned %v, want %v", got, want)
	}
	events, err = store.ReadEvents(context.Background(), session.ID, 0, 4, 2)
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	if got, want := eventSeqs(events), []int64{1, 2}; !reflect.DeepEqual(got, want) {
		t.Errorf("limit=2 returned %v, want %v", got, want)
	}
	if events, err = store.ReadEvents(context.Background(), session.ID, 4, 4, math.MaxInt64); err != nil || len(events) != 0 {
		t.Errorf("after=4 upto=4 returned %d events, %v; want none", len(events), err)
	}
	// Reading a log always pages: a caller that cannot say how much it wants
	// is refused instead of handed the whole log.
	if _, err := store.ReadEvents(context.Background(), session.ID, 0, 4, 0); err == nil {
		t.Error("ReadEvents with a zero limit = nil error, want a refusal")
	}
}

func TestSessionLogSurvivesARestart(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	before := openStore(t, dir)
	workspace := registerDir(t, before)
	session := createSession(t, before, workspace.ID, "First")
	if _, err := before.RenameSession(ctx, session.ID, "Second"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	wantEvents := readLog(t, before, session.ID, 0)
	if err := before.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	after := openStore(t, dir)
	stored, err := after.GetSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("GetSession after restart: %v", err)
	}
	if stored.Title != "Second" || stored.WorkspaceID != workspace.ID || stored.Directory != workspace.Root {
		t.Errorf("session after restart = %+v, want the renamed session in its workspace", *stored)
	}
	replayed := readLog(t, after, session.ID, 0)
	if !reflect.DeepEqual(replayed, wantEvents) {
		t.Errorf("log after restart = %+v, want %+v", replayed, wantEvents)
	}

	// The projection is what the log says it is: reducing the replayed events
	// here gives exactly the stored session, so the log alone would rebuild it.
	var created protocol.SessionCreatedData
	title := ""
	for _, e := range replayed {
		data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
		if err != nil {
			t.Fatalf("decode %s after restart: %v", e.Type, err)
		}
		switch data := data.(type) {
		case *protocol.SessionCreatedData:
			created = *data
		case *protocol.SessionRenamedData:
			title = data.Title
		}
	}
	if stored.Title != title || stored.WorkspaceID != created.WorkspaceID || stored.Directory != created.Directory {
		t.Errorf("session after restart = %+v, want what the log says: %q in %s at %s",
			*stored, title, created.WorkspaceID, created.Directory)
	}

	// The sequence counter is durable too: numbering continues, it never restarts.
	if _, err := after.RenameSession(ctx, session.ID, "Third"); err != nil {
		t.Fatalf("RenameSession after restart: %v", err)
	}
	if got, want := eventSeqs(readLog(t, after, session.ID, 0)), []int64{1, 2, 3}; !reflect.DeepEqual(got, want) {
		t.Errorf("sequence numbers after restart = %v, want %v", got, want)
	}
	if _, watermark, err := after.SessionSync(ctx, session.ID); err != nil || watermark != 3 {
		t.Errorf("watermark after restart = %d, %v, want 3", watermark, err)
	}
}

func TestAppendRejectsEventsTheServerCannotProject(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "First")

	for name, tc := range map[string]struct {
		eventType string
		version   int64
		data      []byte
		want      error
	}{
		"unknown type":    {"session.teleported", protocol.EventVersion1, []byte(`{}`), state.ErrUnknownEvent},
		"unknown version": {protocol.EventSessionRenamed, 2, []byte(`{"title":"x"}`), state.ErrUnknownEvent},
		"oversized data":  {protocol.EventSessionRenamed, protocol.EventVersion1, make([]byte, state.MaxEventDataBytes+1), state.ErrEventDataTooLarge},
	} {
		if _, err := store.Append(ctx, session.ID, tc.eventType, tc.version, tc.data); !errors.Is(err, tc.want) {
			t.Errorf("Append(%s) = %v, want %v", name, err, tc.want)
		}
	}

	// A refused append consumes nothing: no event, and no sequence number.
	if got, want := eventSeqs(readLog(t, store, session.ID, 0)), []int64{1}; !reflect.DeepEqual(got, want) {
		t.Errorf("log after refused appends = %v, want %v", got, want)
	}
	if _, err := store.RenameSession(ctx, session.ID, "Second"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	if got, want := eventSeqs(readLog(t, store, session.ID, 0)), []int64{1, 2}; !reflect.DeepEqual(got, want) {
		t.Errorf("sequence numbers = %v, want %v: a refused append must not leave a gap", got, want)
	}
}

func TestAppendToAMissingSessionLeavesNothingBehind(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	registerDir(t, store)
	id := protocol.NewID(protocol.PrefixSession)

	_, err := store.Append(ctx, id, protocol.EventSessionRenamed, protocol.EventVersion1, []byte(`{"title":"x"}`))
	if !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("Append to a missing session = %v, want ErrNotFound", err)
	}
	if _, err := store.GetSession(ctx, id); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("GetSession after the failed append = %v, want ErrNotFound", err)
	}
}

func TestAppendRollsBackWhenTheProjectionFails(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	registerDir(t, store)
	id := protocol.NewID(protocol.PrefixSession)
	data, err := json.Marshal(protocol.SessionCreatedData{
		WorkspaceID: protocol.NewID(protocol.PrefixWorkspace), Directory: "/nowhere",
	})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	// The projection references a workspace that does not exist, so the
	// foreign key rejects the session row and the event with it.
	if _, err := store.Append(ctx, id, protocol.EventSessionCreated, protocol.EventVersion1, data); err == nil {
		t.Fatal("Append with an unknown workspace succeeded, want a projection failure")
	}
	if _, err := store.GetSession(ctx, id); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("GetSession after the failed append = %v, want ErrNotFound", err)
	}

	// The identifier is free again: the rolled-back append left no session row.
	valid, err := json.Marshal(protocol.SessionCreatedData{
		WorkspaceID: registerDir(t, store).ID, Directory: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if _, err := store.Append(ctx, id, protocol.EventSessionCreated, protocol.EventVersion1, valid); err != nil {
		t.Errorf("Append after a rolled-back append = %v, want success", err)
	}
}

// Storage and the wire name a session's status the same way, or every session
// the API returned would fail to encode.
func TestSessionStatusesMatchTheWire(t *testing.T) {
	t.Parallel()

	if state.StatusIdle != protocol.SessionStatusIdle || state.StatusBusy != protocol.SessionStatusBusy {
		t.Errorf("storage statuses %q and %q differ from the wire's %q and %q",
			state.StatusIdle, state.StatusBusy, protocol.SessionStatusIdle, protocol.SessionStatusBusy)
	}
}
