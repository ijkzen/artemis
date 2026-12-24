package daemon_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// newUnreadEnv builds a handler wired to its store's transient publisher, so
// a marker change can be watched on the live feed the way real clients watch
// it.
func newUnreadEnv(t *testing.T) (*state.Store, *daemon.Handler, *state.Session) {
	t.Helper()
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
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	handler := daemon.NewHandler(store, protocol.Meta{}, nil, nil, nil, false,
		daemon.WithPublisher(func(eventType, sessionID, workspaceID string, data protocol.EventData) {
			raw, err := json.Marshal(data)
			if err != nil {
				return
			}
			store.PublishTransient(state.NewTransientEvent(eventType, sessionID, workspaceID,
				protocol.EventVersion1, raw))
		}))
	return store, handler, session
}

// awaitUnreadChanged drains the subscription until a session.unread.changed
// event for the session arrives and returns its marker.
func awaitUnreadChanged(t *testing.T, sub *state.Subscription, sessionID string) int64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for {
		event, ok := sub.Recv(ctx)
		if !ok {
			if ctx.Err() != nil {
				t.Fatal("the transient unread change never arrived")
			}
			select {
			case <-sub.Dropped():
				t.Fatal("the subscription dropped")
			default:
				t.Fatal("the subscription closed before the unread change arrived")
			}
		}
		if event.Type != protocol.EventSessionUnreadChanged || event.SessionID != sessionID {
			continue
		}
		data, err := protocol.DecodeEventData(event.Type, event.Version, event.Data)
		if err != nil {
			t.Fatalf("decode the unread change: %v", err)
		}
		changed, ok := data.(*protocol.SessionUnreadChangedData)
		if !ok {
			t.Fatalf("the unread change decoded as %T", data)
		}
		return changed.UnreadAt
	}
}

// TestMarkSessionUnreadWritesTheMarkerAndBroadcasts protects the unread
// endpoint's two effects: the marker lands on the session the listing reads,
// and every live client learns the change without polling.
func TestMarkSessionUnreadWritesTheMarkerAndBroadcasts(t *testing.T) {
	store, handler, session := newUnreadEnv(t)
	sub := store.SubscribeAll()
	defer sub.Close()

	unread, err := handler.MarkSessionUnread(context.Background(),
		&protocol.SessionUnreadRequest{At: protocol.NewOptInt64(5_000)},
		protocol.MarkSessionUnreadParams{ID: protocol.ID(session.ID)})
	if err != nil {
		t.Fatalf("MarkSessionUnread: %v", err)
	}
	if !unread.UnreadAt.Set || unread.UnreadAt.Value != 5_000 {
		t.Fatalf("reply unreadAt = %+v, want 5000", unread.UnreadAt)
	}
	if at := awaitUnreadChanged(t, sub, session.ID); at != 5_000 {
		t.Fatalf("broadcast marker = %d, want 5000", at)
	}
	stored, err := store.GetSession(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if stored.UnreadAt != 5_000 {
		t.Fatalf("stored marker = %d, want 5000", stored.UnreadAt)
	}
}

// TestMarkSessionReadClearsAndBroadcasts protects the clear: a matching
// compare-and-clear empties the marker, broadcasts zero, and the session the
// wire then carries names no marker at all.
func TestMarkSessionReadClearsAndBroadcasts(t *testing.T) {
	store, handler, session := newUnreadEnv(t)
	sub := store.SubscribeAll()
	defer sub.Close()

	if _, err := handler.MarkSessionUnread(context.Background(),
		&protocol.SessionUnreadRequest{At: protocol.NewOptInt64(5_000)},
		protocol.MarkSessionUnreadParams{ID: protocol.ID(session.ID)}); err != nil {
		t.Fatalf("MarkSessionUnread: %v", err)
	}
	if at := awaitUnreadChanged(t, sub, session.ID); at != 5_000 {
		t.Fatalf("first broadcast marker = %d, want 5000", at)
	}

	read, err := handler.MarkSessionRead(context.Background(),
		&protocol.SessionReadRequest{ExpectedUnreadAt: protocol.NewOptInt64(5_000)},
		protocol.MarkSessionReadParams{ID: protocol.ID(session.ID)})
	if err != nil {
		t.Fatalf("MarkSessionRead: %v", err)
	}
	if read.UnreadAt.Set {
		t.Fatalf("cleared reply still carries a marker: %+v", read.UnreadAt)
	}
	if at := awaitUnreadChanged(t, sub, session.ID); at != 0 {
		t.Fatalf("clear broadcast marker = %d, want 0", at)
	}

	// A stale marker clears nothing: the request is a no-op that keeps the
	// newer marker the client never saw.
	if _, err := handler.MarkSessionUnread(context.Background(),
		&protocol.SessionUnreadRequest{At: protocol.NewOptInt64(7_000)},
		protocol.MarkSessionUnreadParams{ID: protocol.ID(session.ID)}); err != nil {
		t.Fatalf("second MarkSessionUnread: %v", err)
	}
	awaitUnreadChanged(t, sub, session.ID)
	stale, err := handler.MarkSessionRead(context.Background(),
		&protocol.SessionReadRequest{ExpectedUnreadAt: protocol.NewOptInt64(5_000)},
		protocol.MarkSessionReadParams{ID: protocol.ID(session.ID)})
	if err != nil {
		t.Fatalf("stale MarkSessionRead: %v", err)
	}
	if !stale.UnreadAt.Set || stale.UnreadAt.Value != 7_000 {
		t.Fatalf("stale clear left unreadAt = %+v, want the newer marker kept", stale.UnreadAt)
	}
}

// TestMarkSessionUnreadRejectsAMissingSession protects the endpoint's 404.
func TestMarkSessionUnreadRejectsAMissingSession(t *testing.T) {
	_, handler, _ := newUnreadEnv(t)
	_, err := handler.MarkSessionUnread(context.Background(),
		&protocol.SessionUnreadRequest{},
		protocol.MarkSessionUnreadParams{ID: "ses_missing"})
	var apiErr *apierr.Error
	if !errors.As(err, &apiErr) || apiErr.Status != 404 {
		t.Fatalf("MarkSessionUnread on a missing session = %v, want a 404", err)
	}
}
