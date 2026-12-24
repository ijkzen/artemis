package state_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// collect reads exactly n events from a subscription, failing the test if
// they do not arrive in time.
func collect(t *testing.T, sub *state.Subscription, n int) []state.Event {
	t.Helper()
	got := make([]state.Event, 0, n)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for len(got) < n {
		e, ok := sub.Recv(ctx)
		if !ok {
			if err := ctx.Err(); err != nil {
				t.Fatalf("received %d of %d events: %+v", len(got), n, got)
			}
			t.Fatalf("subscription closed or dropped after %d of %d events: %+v", len(got), n, got)
		}
		got = append(got, e)
	}
	return got
}

// expectNoEvent asserts the subscription delivers nothing for the bounded
// wait. A regression fails promptly instead of hanging or relying on timing.
func expectNoEvent(t *testing.T, sub *state.Subscription, wait time.Duration, why string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	if e, ok := sub.Recv(ctx); ok {
		t.Fatalf("%s: received %s seq %d", why, e.Type, e.Seq)
	}
	if ctx.Err() == nil {
		t.Fatalf("%s: Recv returned false without waiting for ctx", why)
	}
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
	expectNoEvent(t, all, 20*time.Millisecond,
		"a new subscription delivered an event from before it existed")

	for _, step := range []struct{ session, title string }{
		{first.ID, "a"}, {second.ID, "b"}, {first.ID, "c"},
	} {
		if _, err := store.RenameSession(ctx, step.session, step.title); err != nil {
			t.Fatalf("RenameSession: %v", err)
		}
	}

	wantAll := []string{label(state.Event{SessionID: first.ID, Seq: 2}),
		label(state.Event{SessionID: second.ID, Seq: 2}), label(state.Event{SessionID: first.ID, Seq: 3})}
	if got := labels(collect(t, all, 3)); !reflect.DeepEqual(got, wantAll) {
		t.Errorf("global subscriber got %v, want %v", got, wantAll)
	}
	wantFirst := []string{label(state.Event{SessionID: first.ID, Seq: 2}), label(state.Event{SessionID: first.ID, Seq: 3})}
	if got := labels(collect(t, onlyFirst, 2)); !reflect.DeepEqual(got, wantFirst) {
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
	expectNoEvent(t, all, 20*time.Millisecond, "a refused append was published")
}

// TestSubscriberQueueDropsOnlyBeyondTheProtocolLimit protects the per-stream
// bound: 4,096 queued events are delivered in FIFO order without dropping, and
// the event beyond that drops the subscriber instead of delaying the publisher
// or being replayed to. A dropped subscriber's buffered queue is released and
// it receives nothing further.
func TestSubscriberQueueDropsOnlyBeyondTheProtocolLimit(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	sub := store.SubscribeAll()
	t.Cleanup(sub.Close)

	events := make([]state.Event, state.SubscriberQueue)
	for i := range events {
		events[i] = state.Event{ID: fmt.Sprintf("evt_%04d", i), Type: "test.event"}
	}
	store.PublishTransient(events...)
	select {
	case <-sub.Dropped():
		t.Fatal("subscriber dropped after exactly SubscriberQueue events")
	default:
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for i, want := range events {
		got, ok := sub.Recv(ctx)
		if !ok {
			t.Fatalf("Recv %d of %d = closed or dropped", i, len(events))
		}
		if got.ID != want.ID {
			t.Fatalf("Recv %d = %s, want %s (FIFO order)", i, got.ID, want.ID)
		}
	}

	// Fill to the bound again with no consumer reading: still no drop.
	store.PublishTransient(events...)
	select {
	case <-sub.Dropped():
		t.Fatal("subscriber dropped after exactly SubscriberQueue events refilled")
	default:
	}
	store.PublishTransient(state.Event{ID: "evt_overflow", Type: "test.event"})
	select {
	case <-sub.Dropped():
	case <-time.After(time.Second):
		t.Fatal("subscriber not dropped after SubscriberQueue+1 events")
	}

	// The drop released the queue: Recv returns false without blocking and
	// later publishes deliver nothing to the dropped subscription.
	recvDone := make(chan bool, 1)
	go func() {
		_, ok := sub.Recv(context.Background())
		recvDone <- ok
	}()
	select {
	case ok := <-recvDone:
		if ok {
			t.Fatal("Recv delivered a buffered event after the drop released the queue")
		}
	case <-time.After(time.Second):
		t.Fatal("Recv blocked after the drop")
	}
	store.PublishTransient(state.Event{ID: "evt_after_drop", Type: "test.event"})
	if _, ok := sub.Recv(ctx); ok {
		t.Fatal("a dropped subscription received a later event")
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
	recvDone := make(chan bool, 1)
	go func() {
		_, ok := all.Recv(context.Background())
		recvDone <- ok
	}()
	select {
	case ok := <-recvDone:
		if ok {
			t.Error("a closed subscription is still delivering")
		}
	case <-time.After(time.Second):
		t.Error("Recv blocked on a closed subscription")
	}
	select {
	case <-all.Dropped():
		t.Error("explicit Close must not close Dropped")
	default:
	}
	all.Close() // idempotent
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

	last := collect(t, follower, 1)[0]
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
	expectNoEvent(t, follower, 20*time.Millisecond,
		"follower received an event after the session was deleted")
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
	for _, e := range collect(t, all, 2) {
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
		t.Errorf("DeleteWorkspace: %v", err)
	}
}

// TestRecvSemanticsOnCancelAndClose protects Recv's termination contract: a
// canceled context returns false immediately, Close unblocks a Recv parked on
// an empty queue even with a background context, Close is idempotent, and
// Close never closes Dropped.
func TestRecvSemanticsOnCancelAndClose(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	sub := store.SubscribeAll()

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := sub.Recv(canceled); ok {
		t.Fatal("Recv on a canceled context returned an event")
	}

	done := make(chan bool, 1)
	go func() {
		_, ok := sub.Recv(context.Background())
		done <- ok
	}()
	time.Sleep(20 * time.Millisecond) // let the goroutine park in Recv
	sub.Close()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("Recv returned an event after Close")
		}
	case <-time.After(time.Second):
		t.Fatal("Recv did not unblock on Close")
	}
	sub.Close() // idempotent
	select {
	case <-sub.Dropped():
		t.Fatal("Close closed Dropped")
	default:
	}
	if _, ok := sub.Recv(context.Background()); ok {
		t.Fatal("Recv returned an event on a closed subscription")
	}

	open := store.SubscribeAll()
	t.Cleanup(open.Close)
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer waitCancel()
	if _, ok := open.Recv(waitCtx); ok {
		t.Fatal("Recv returned an event from an empty queue")
	}
	if waitCtx.Err() == nil {
		t.Fatal("Recv returned false without waiting for ctx")
	}
}

// TestSubscriptionConcurrentPublishAndRecvKeepOrder protects FIFO delivery
// under concurrent publishing and consuming: an ordered publisher's sequence
// reaches a concurrent Recv strictly increasing and complete, and many
// publishers each preserve their own order without loss below the bound.
func TestSubscriptionConcurrentPublishAndRecvKeepOrder(t *testing.T) {
	t.Parallel()

	store := newStore(t)

	t.Run("ordered publisher", func(t *testing.T) {
		sub := store.SubscribeAll()
		t.Cleanup(sub.Close)

		const total = 2000
		var pubWG sync.WaitGroup
		pubWG.Add(1)
		go func() {
			defer pubWG.Done()
			for seq := int64(1); seq <= total; seq++ {
				store.PublishTransient(state.Event{
					ID:   fmt.Sprintf("ordered-%d", seq),
					Seq:  seq,
					Type: "stress.event",
				})
			}
		}()

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for want := int64(1); want <= total; want++ {
			e, ok := sub.Recv(ctx)
			if !ok {
				t.Fatalf("Recv closed at seq %d of %d (ctx=%v)", want, total, ctx.Err())
			}
			if e.Seq != want {
				t.Fatalf("received seq %d, want %d (FIFO order)", e.Seq, want)
			}
		}
		pubWG.Wait()
		select {
		case <-sub.Dropped():
			t.Fatal("unexpected drop below SubscriberQueue")
		default:
		}
	})

	t.Run("many publishers", func(t *testing.T) {
		sub := store.SubscribeAll()
		t.Cleanup(sub.Close)

		const publishers = 4
		const perPublisher = 500
		var pubWG sync.WaitGroup
		for p := 0; p < publishers; p++ {
			pubWG.Add(1)
			go func(p int) {
				defer pubWG.Done()
				for i := 0; i < perPublisher; i++ {
					store.PublishTransient(state.Event{
						ID:   fmt.Sprintf("%d:%d", p, i),
						Type: "stress.event",
					})
				}
			}(p)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		next := make([]int, publishers)
		for got := 0; got < publishers*perPublisher; got++ {
			e, ok := sub.Recv(ctx)
			if !ok {
				t.Fatalf("Recv closed after %d of %d events (ctx=%v)", got, publishers*perPublisher, ctx.Err())
			}
			var p, i int
			if _, err := fmt.Sscanf(e.ID, "%d:%d", &p, &i); err != nil {
				t.Fatalf("bad event id %q: %v", e.ID, err)
			}
			if p < 0 || p >= publishers {
				t.Fatalf("bad publisher %d in %q", p, e.ID)
			}
			if i != next[p] {
				t.Fatalf("publisher %d delivered %d, want %d (FIFO order)", p, i, next[p])
			}
			next[p]++
		}
		pubWG.Wait()
		select {
		case <-sub.Dropped():
			t.Fatal("unexpected drop below SubscriberQueue")
		default:
		}
	})
}

// TestSubscriptionCloseUnblocksConcurrentRecv protects Close racing a live
// publisher and a blocked Recv: concurrent Close calls are idempotent and safe,
// Recv returns after Close, and the events it did receive stayed in order.
func TestSubscriptionCloseUnblocksConcurrentRecv(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	sub := store.SubscribeAll()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Seed one event so the consumer is provably live before Close races it.
	store.PublishTransient(state.Event{ID: "close-1", Seq: 1, Type: "stress.event"})

	type result struct {
		seqs []int64
		err  error
	}
	started := make(chan struct{})
	resCh := make(chan result, 1)
	go func() {
		var seqs []int64
		first := true
		for {
			e, ok := sub.Recv(ctx)
			if !ok {
				resCh <- result{seqs: seqs}
				return
			}
			if len(seqs) > 0 && e.Seq <= seqs[len(seqs)-1] {
				resCh <- result{seqs: seqs, err: fmt.Errorf("sequence went backwards: %d after %d", e.Seq, seqs[len(seqs)-1])}
				return
			}
			seqs = append(seqs, e.Seq)
			if first {
				first = false
				close(started)
			}
		}
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("consumer never received the seeded event")
	}

	const total = 2000
	var pubWG sync.WaitGroup
	pubWG.Add(1)
	go func() {
		defer pubWG.Done()
		for seq := int64(2); seq <= total; seq++ {
			store.PublishTransient(state.Event{ID: fmt.Sprintf("close-%d", seq), Seq: seq, Type: "stress.event"})
		}
	}()
	var closeWG sync.WaitGroup
	for i := 0; i < 4; i++ {
		closeWG.Add(1)
		go func() {
			defer closeWG.Done()
			sub.Close()
		}()
	}
	closeWG.Wait()

	select {
	case res := <-resCh:
		if res.err != nil {
			t.Fatal(res.err)
		}
		if len(res.seqs) == 0 {
			t.Fatal("consumer received no events before Close")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Recv did not return after Close")
	}
	pubWG.Wait()
	sub.Close() // idempotent after concurrent closes
	select {
	case <-sub.Dropped():
		t.Fatal("explicit Close must not close Dropped")
	default:
	}
}

// TestSubscriptionOverflowDropRacesRecv protects the bound under a consumer
// racing the event beyond SubscriberQueue: either the consumer took one first
// and all 4,097 arrive in order, or the publisher filled the queue to 4,097
// first, dropped the subscriber, released the buffered events and left Recv
// returning false. Both outcomes must be panic- and deadlock-free under -race.
func TestSubscriptionOverflowDropRacesRecv(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	const rounds = 10
	for round := 0; round < rounds; round++ {
		sub := store.SubscribeAll()
		events := make([]state.Event, state.SubscriberQueue)
		for i := range events {
			events[i] = state.Event{
				ID:   fmt.Sprintf("r%d-%d", round, i),
				Seq:  int64(i + 1),
				Type: "stress.event",
			}
		}
		store.PublishTransient(events...)
		overflow := state.Event{
			ID:   fmt.Sprintf("r%d-overflow", round),
			Seq:  int64(state.SubscriberQueue + 1),
			Type: "stress.event",
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		type outcome struct {
			received int
			err      error
		}
		resCh := make(chan outcome, 1)
		go func() {
			received := 0
			var last int64
			for i := 0; i < state.SubscriberQueue+1; i++ {
				e, ok := sub.Recv(ctx)
				if !ok {
					break
				}
				if e.Seq <= last {
					resCh <- outcome{received: received, err: fmt.Errorf("sequence not increasing: %d after %d", e.Seq, last)}
					return
				}
				last = e.Seq
				received++
			}
			resCh <- outcome{received: received}
		}()
		pubDone := make(chan struct{})
		go func() {
			store.PublishTransient(overflow)
			close(pubDone)
		}()

		<-pubDone
		res := <-resCh
		cancel()
		if res.err != nil {
			t.Fatal(res.err)
		}
		select {
		case <-sub.Dropped():
			if res.received != 0 {
				t.Errorf("round %d: drop released the queue, yet received %d events", round, res.received)
			}
			if _, ok := sub.Recv(context.Background()); ok {
				t.Errorf("round %d: Recv returned an event after drop", round)
			}
		default:
			if res.received != state.SubscriberQueue+1 {
				t.Errorf("round %d: no drop, received %d, want %d", round, res.received, state.SubscriberQueue+1)
			}
		}
		sub.Close()
	}
}
