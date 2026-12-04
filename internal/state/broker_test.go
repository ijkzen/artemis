package state_test

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// collect reads exactly n events from a subscription, failing the test if
// they do not arrive in time.
func collect(t *testing.T, events <-chan state.Event, n int) []state.Event {
	t.Helper()
	got := make([]state.Event, 0, n)
	deadline := time.After(5 * time.Second)
	for len(got) < n {
		select {
		case e := <-events:
			got = append(got, e)
		case <-deadline:
			t.Fatalf("received %d of %d events: %+v", len(got), n, got)
		}
	}
	return got
}

// label renders an event as "<session>:<seq>" so delivery order is easy to compare.
func label(e state.Event) string {
	return e.SessionID[len(protocol.PrefixSession):len(protocol.PrefixSession)+4] + ":" +
		strconv.FormatInt(e.Seq, 10)
}

func labels(events []state.Event) []string {
	out := make([]string, len(events))
	for i, e := range events {
		out[i] = label(e)
	}
	return out
}

func TestSubscribersReceiveCommittedEventsInOrder(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	first := createSession(t, store, workspace.ID, "")
	second := createSession(t, store, workspace.ID, "")

	all := store.SubscribeAll()
	onlyFirst := store.SubscribeSession(first.ID)
	t.Cleanup(all.Close)
	t.Cleanup(onlyFirst.Close)

	// Both sessions already exist. A live subscription never replays history.
	select {
	case e := <-all.Events():
		t.Fatalf("a new subscription delivered %s seq %d from before it existed", e.Type, e.Seq)
	case <-time.After(20 * time.Millisecond):
	}

	for _, step := range []struct{ session, title string }{
		{first.ID, "a"}, {second.ID, "b"}, {first.ID, "c"},
	} {
		if _, err := store.RenameSession(ctx, step.session, step.title); err != nil {
			t.Fatalf("RenameSession: %v", err)
		}
	}

	wantAll := []string{label(state.Event{SessionID: first.ID, Seq: 2}),
		label(state.Event{SessionID: second.ID, Seq: 2}), label(state.Event{SessionID: first.ID, Seq: 3})}
	if got := labels(collect(t, all.Events(), 3)); !reflect.DeepEqual(got, wantAll) {
		t.Errorf("global subscriber got %v, want %v", got, wantAll)
	}
	wantFirst := []string{label(state.Event{SessionID: first.ID, Seq: 2}), label(state.Event{SessionID: first.ID, Seq: 3})}
	if got := labels(collect(t, onlyFirst.Events(), 2)); !reflect.DeepEqual(got, wantFirst) {
		t.Errorf("session subscriber got %v, want %v", got, wantFirst)
	}
}

func TestFailedAppendPublishesNothing(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	all := store.SubscribeAll()
	t.Cleanup(all.Close)

	if _, err := store.Append(context.Background(), session.ID, "session.teleported", 1, []byte(`{}`)); !errors.Is(err, state.ErrUnknownEvent) {
		t.Fatalf("Append: %v, want ErrUnknownEvent", err)
	}
	select {
	case e := <-all.Events():
		t.Fatalf("a refused append was published: %s", e.Type)
	case <-time.After(20 * time.Millisecond):
	}
}

func TestSubscriberQueueMatchesTheProtocolLimit(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	sub := store.SubscribeAll()
	t.Cleanup(sub.Close)
	// 4,096 events per connection; beyond that the stream is closed, not replayed to.
	if got := cap(sub.Events()); got != 4096 {
		t.Errorf("queue capacity = %d, want 4096", got)
	}
}

func TestClosedSubscriptionStopsReceiving(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")
	all := store.SubscribeAll()
	all.Close()

	if _, err := store.RenameSession(ctx, session.ID, "later"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	select {
	case _, ok := <-all.Events():
		if ok {
			t.Error("a closed subscription is still delivering")
		}
	case <-time.After(20 * time.Millisecond):
		t.Error("a closed subscription's event channel is still open")
	}
	all.Close()
}

func TestDeleteSessionPublishesItsLastEventAndRemovesIt(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "First")
	follower := store.SubscribeSession(session.ID)
	t.Cleanup(follower.Close)

	if err := store.DeleteSession(ctx, session.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}

	last := collect(t, follower.Events(), 1)[0]
	if last.Type != protocol.EventSessionDeleted || last.Seq != 2 || last.WorkspaceID != workspace.ID {
		t.Errorf("last event = %s seq %d in %q, want session.deleted seq 2 in the workspace",
			last.Type, last.Seq, last.WorkspaceID)
	}
	if _, err := store.GetSession(ctx, session.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("GetSession after delete = %v, want ErrNotFound", err)
	}
	if err := store.DeleteSession(ctx, session.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("second DeleteSession = %v, want ErrNotFound", err)
	}

	// Nothing is left to publish for a session that no longer exists.
	if _, err := store.RenameSession(ctx, session.ID, "gone"); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("RenameSession after delete = %v, want ErrNotFound", err)
	}
	select {
	case e := <-follower.Events():
		t.Fatalf("follower received %s seq %d after the session was deleted", e.Type, e.Seq)
	case <-time.After(20 * time.Millisecond):
	}
}

func TestDeleteWorkspaceCascadesOverItsSessions(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	first := createSession(t, store, workspace.ID, "first")
	second := createSession(t, store, workspace.ID, "second")
	survivor := createSession(t, store, registerDir(t, store).ID, "survivor")
	all := store.SubscribeAll()
	t.Cleanup(all.Close)

	if err := store.DeleteWorkspace(ctx, workspace.ID); err != nil {
		t.Fatalf("DeleteWorkspace: %v", err)
	}
	if err := store.DeleteWorkspace(ctx, workspace.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("second DeleteWorkspace = %v, want ErrNotFound", err)
	}

	deleted := map[string]bool{}
	for _, e := range collect(t, all.Events(), 2) {
		if e.Type != protocol.EventSessionDeleted || e.WorkspaceID != workspace.ID {
			t.Errorf("received %s in %q, want session.deleted in the deleted workspace", e.Type, e.WorkspaceID)
		}
		deleted[e.SessionID] = true
	}
	if !deleted[first.ID] || !deleted[second.ID] {
		t.Errorf("session.deleted published for %v, want both sessions of the workspace", deleted)
	}

	for _, id := range []string{workspace.ID} {
		if _, err := store.GetWorkspace(ctx, id); !errors.Is(err, state.ErrNotFound) {
			t.Errorf("GetWorkspace after delete = %v, want ErrNotFound", err)
		}
	}
	for _, id := range []string{first.ID, second.ID} {
		if _, err := store.GetSession(ctx, id); !errors.Is(err, state.ErrNotFound) {
			t.Errorf("GetSession(%s) after its workspace was deleted = %v, want ErrNotFound", id, err)
		}
	}
	if _, err := store.GetSession(ctx, survivor.ID); err != nil {
		t.Errorf("GetSession in another workspace = %v, want it untouched", err)
	}

	// Deletion cascades over Artemis data only. The registered root and the
	// user's files in it are never removed.
	if _, err := os.Stat(workspace.Root); err != nil {
		t.Errorf("workspace root after delete: %v, want the directory untouched", err)
	}
	if err := store.DeleteWorkspace(ctx, survivor.WorkspaceID); err != nil {
		t.Fatalf("DeleteWorkspace: %v", err)
	}
}
