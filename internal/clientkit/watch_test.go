package clientkit_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/go-faster/jx"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

const (
	watchSession   = "ses_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	watchWorkspace = "ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	watchEvent     = "evt_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
)

// reconnectBase spaces reconnect attempts. Equal jitter can halve a delay but
// never shorten it further, so no reconnect may come sooner than
// minReconnectDelay after the one before.
const (
	reconnectBase     = 20 * time.Millisecond
	minReconnectDelay = reconnectBase / 2
)

// fakeSessionServer is a scripted session backend. Its log endpoint streams
// whatever the test publishes until the test drops the stream. Its sync
// endpoint answers with the state at the moment the test releases it, so a
// test can change state while the client is known to be disconnected.
type fakeSessionServer struct {
	mu        sync.Mutex
	title     string
	watermark int64
	live      map[chan string]struct{}
	hold      chan struct{} // when set, the next sync read waits for it
	status    int           // when non-zero, the next sync read answers with it
	volatile  bool          // when set, every stream ends as soon as it opens
	synced    []time.Time   // when each sync read arrived
}

func newFakeSessionServer() *fakeSessionServer {
	return &fakeSessionServer{title: "first", live: map[chan string]struct{}{}}
}

// syncReads returns when each sync read arrived.
func (f *fakeSessionServer) syncReads() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Time(nil), f.synced...)
}

// endStreamsAtOnce makes every stream end as soon as it opens, as a server
// that is too overwhelmed to keep a connection does.
func (f *fakeSessionServer) endStreamsAtOnce() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.volatile = true
}

func (f *fakeSessionServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/sync":
		f.mu.Lock()
		hold, status := f.hold, f.status
		f.hold, f.status = nil, 0
		f.mu.Unlock()
		if hold != nil {
			<-hold
		}
		f.mu.Lock()
		title, watermark := f.title, f.watermark
		f.synced = append(f.synced, time.Now())
		f.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if status != 0 {
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w,
				`{"error":{"type":"unavailable","code":"try_later","message":"try later","status":%d}}`, status)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"session": map[string]any{
				"id": watchSession, "workspaceID": watchWorkspace, "directory": "/repo",
				"title": title, "status": "idle", "created": 1, "updated": 1,
			},
			"watermark": watermark,
			"messages":  []any{},
			"inbox":     []any{},
		})
	case "/log":
		events := make(chan string, 16)
		f.mu.Lock()
		volatile := f.volatile
		if !volatile {
			f.live[events] = struct{}{}
		}
		watermark := f.watermark
		f.mu.Unlock()
		defer func() {
			f.mu.Lock()
			delete(f.live, events)
			f.mu.Unlock()
		}()

		w.Header().Set("Content-Type", "text/event-stream")
		writeFrame(w, sseFrame(control(protocol.EventLogSynced, map[string]any{"watermark": watermark})))
		if volatile {
			return
		}
		for {
			select {
			case frame, ok := <-events:
				if !ok {
					return // the test dropped the stream
				}
				writeFrame(w, frame)
			case <-r.Context().Done():
				return
			}
		}
	default:
		http.NotFound(w, r)
	}
}

func writeFrame(w http.ResponseWriter, frame string) {
	_, _ = io.WriteString(w, frame)
	w.(http.Flusher).Flush()
}

// commit advances the server's durable state without notifying live streams.
func (f *fakeSessionServer) commit(title string, watermark int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.title, f.watermark = title, watermark
}

// publish sends a frame to every attached stream.
func (f *fakeSessionServer) publish(frame string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for events := range f.live {
		events <- frame
	}
}

// drop ends every attached stream. hold, when non-nil, makes the next sync
// read block until it is closed.
func (f *fakeSessionServer) drop(hold chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hold = hold
	for events := range f.live {
		close(events)
		delete(f.live, events)
	}
}

// failNextSync makes the next sync read answer with status.
func (f *fakeSessionServer) failNextSync(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = status
}

// control builds a stream-local envelope that is not in the durable log.
func control(eventType string, data any) protocol.EventEnvelope {
	raw, _ := json.Marshal(data)
	return protocol.EventEnvelope{
		ID:        protocol.ID(watchEvent),
		Created:   1,
		Type:      eventType,
		Data:      raw,
		SessionID: protocol.NewOptID(protocol.ID(watchSession)),
	}
}

// durable is a session.renamed envelope at a sequence number.
func durable(seq, version int64) protocol.EventEnvelope {
	envelope := control(protocol.EventSessionRenamed, map[string]any{"title": fmt.Sprint(seq)})
	envelope.Durable = protocol.NewOptDurableEventMeta(protocol.DurableEventMeta{
		AggregateID: protocol.ID(watchSession), Seq: seq, Version: version,
	})
	return envelope
}

func sseFrame(envelope protocol.EventEnvelope) string {
	e := new(jx.Encoder)
	envelope.Encode(e)
	return "data: " + string(e.Bytes()) + "\n\n"
}

// outcome is one delivery from a watch: an event, or the error that ended it.
type outcome struct {
	envelope protocol.EventEnvelope
	err      error
}

// describe renders a delivered event for order assertions.
func describe(e protocol.EventEnvelope) string {
	if meta, ok := e.Durable.Get(); ok {
		return fmt.Sprintf("%s:%d", e.Type, meta.Seq)
	}
	if e.Type == protocol.EventLogSynced {
		var data protocol.LogSyncedData
		_ = json.Unmarshal(e.Data, &data)
		return fmt.Sprintf("synced:%d", data.Watermark)
	}
	return e.Type
}

// startWatch runs a gap-free watcher over a scripted server in the
// background. It returns the server, what the watch delivers in order, and a
// function that ends the watch. The delivery channel closes when it ends.
func startWatch(t *testing.T, configure func(*clientkit.Watcher)) (*fakeSessionServer, <-chan outcome, func()) {
	t.Helper()
	fake := newFakeSessionServer()
	transport := clientkit.NewHandlerTransport(fake)
	client := &http.Client{Transport: transport}
	ctx, cancel := context.WithCancel(context.Background())

	w := &clientkit.Watcher{
		Sync: func(ctx context.Context) (*protocol.SessionSync, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://artemis.invalid/sync", nil)
			if err != nil {
				return nil, err
			}
			resp, err := client.Do(req)
			if err != nil {
				return nil, err
			}
			if resp.StatusCode != http.StatusOK {
				return nil, clientkit.APIErrorFromResponse(resp)
			}
			defer func() { _ = resp.Body.Close() }()
			var sync protocol.SessionSync
			if err := json.NewDecoder(resp.Body).Decode(&sync); err != nil {
				return nil, err
			}
			return &sync, nil
		},
		OpenStream: func(ctx context.Context, after int64) (*clientkit.EventStream, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet,
				fmt.Sprintf("http://artemis.invalid/log?after=%d&follow=true", after), nil)
			if err != nil {
				return nil, err
			}
			return clientkit.OpenEventStream(ctx, client, req, 0)
		},
		Backoff: clientkit.NewBackoff(reconnectBase, time.Second),
	}
	if configure != nil {
		configure(w)
	}

	out := make(chan outcome, 64)
	go func() {
		defer close(out)
		for envelope, err := range w.Watch(ctx) {
			out <- outcome{envelope, err}
		}
	}()
	stop := func() {
		cancel()
		_ = transport.Close()
	}
	t.Cleanup(stop)
	return fake, out, stop
}

// expect fails unless the watch delivers exactly this event next.
func expect(t *testing.T, out <-chan outcome, want string) {
	t.Helper()
	select {
	case o, ok := <-out:
		switch {
		case !ok:
			t.Fatalf("watch ended before delivering %s", want)
		case o.err != nil:
			t.Fatalf("watch failed with %v before delivering %s", o.err, want)
		case describe(o.envelope) != want:
			t.Fatalf("watch delivered %s, want %s", describe(o.envelope), want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", want)
	}
}

// expectEnd fails unless the watch ends now, and returns how it ended: nil
// for a clean end, or the error the caller was given.
func expectEnd(t *testing.T, out <-chan outcome) error {
	t.Helper()
	select {
	case o, ok := <-out:
		if ok && o.err == nil {
			t.Fatalf("watch kept going and delivered %s", describe(o.envelope))
		}
		if ok {
			select {
			case next, more := <-out:
				if more {
					t.Fatalf("watch delivered more after ending: %+v", next)
				}
			case <-time.After(50 * time.Millisecond):
				t.Fatal("watch did not close its delivery channel after ending")
			}
		}
		return o.err
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the watch to end")
		return nil
	}
}

func TestWatcherResyncsAndAttachesAfterADroppedStream(t *testing.T) {
	t.Parallel()

	var reads []*protocol.SessionSync
	fake, out, _ := startWatch(t, func(w *clientkit.Watcher) {
		w.OnSync = func(_ context.Context, sync *protocol.SessionSync) error {
			reads = append(reads, sync)
			return nil
		}
	})

	expect(t, out, "synced:0")
	fake.publish(sseFrame(durable(1, 1)))
	expect(t, out, "session.renamed:1")

	// Drop the stream and hold the resync while the server moves on: sequences
	// 2 and 3 are committed with no client attached.
	hold := make(chan struct{})
	fake.drop(hold)
	fake.commit("third", 3)
	close(hold)

	// The watcher comes back through a fresh sync read and attaches at its
	// watermark. The missed events are folded into the new sync read rather
	// than replayed, so the next live event is sequence 4.
	expect(t, out, "synced:3")
	fake.publish(sseFrame(durable(4, 1)))
	expect(t, out, "session.renamed:4")

	if len(reads) != 2 {
		t.Fatalf("OnSync called %d times, want 2", len(reads))
	}
	if first, second := reads[0], reads[1]; first.Watermark != 0 || first.Session.Title != "first" ||
		second.Watermark != 3 || second.Session.Title != "third" {
		t.Errorf("sync reads = (%q @%d, %q @%d), want first @0 then third @3",
			first.Session.Title, first.Watermark, second.Session.Title, second.Watermark)
	}
}

func TestWatcherResyncsOnAGap(t *testing.T) {
	t.Parallel()

	fake, out, _ := startWatch(t, nil)
	expect(t, out, "synced:0")
	fake.publish(sseFrame(durable(1, 1)))
	expect(t, out, "session.renamed:1")

	// Sequence 2 never arrives. The stream can no longer be trusted.
	fake.commit("second", 2)
	fake.publish(sseFrame(durable(3, 1)))

	// The watcher discards it, resyncs at the server's watermark, and resumes
	// from there instead of applying the out-of-order event.
	expect(t, out, "synced:2")
	fake.publish(sseFrame(durable(3, 1)))
	expect(t, out, "session.renamed:3")
}

func TestWatcherEndsWhenTheSessionIsDeleted(t *testing.T) {
	t.Parallel()

	fake, out, _ := startWatch(t, nil)
	expect(t, out, "synced:0")
	fake.publish(sseFrame(durable(1, 1)))
	expect(t, out, "session.renamed:1")

	deleted := durable(2, 1)
	deleted.Type = protocol.EventSessionDeleted
	fake.publish(sseFrame(deleted))
	expect(t, out, "session.deleted:2")

	// The session's last event is the end of its story: no resync follows.
	if err := expectEnd(t, out); err != nil {
		t.Errorf("watch ended with %v after session.deleted, want a clean end", err)
	}
}

func TestWatcherEndsOnAnUnknownDurableVersion(t *testing.T) {
	t.Parallel()

	fake, out, _ := startWatch(t, nil)
	expect(t, out, "synced:0")

	// A known event type at a version this build does not understand cannot
	// be interpreted safely, so the session is stale rather than mis-projected.
	fake.publish(sseFrame(durable(1, 9)))

	err := expectEnd(t, out)
	var unknown *clientkit.UnknownEventVersionError
	if !errors.As(err, &unknown) {
		t.Fatalf("watch ended with %v, want *UnknownEventVersionError", err)
	}
	if unknown.EventType != protocol.EventSessionRenamed || unknown.Version != 9 {
		t.Errorf("UnknownEventVersionError = %s version %d, want %s version 9",
			unknown.EventType, unknown.Version, protocol.EventSessionRenamed)
	}
}

func TestWatcherPassesThroughAnUnknownEventType(t *testing.T) {
	t.Parallel()

	fake, out, _ := startWatch(t, nil)
	expect(t, out, "synced:0")

	// An event type this build has never heard of is delivered and skipped
	// over; it is not an error and it does not break sequence tracking.
	future := durable(1, 1)
	future.Type = "session.teleported"
	fake.publish(sseFrame(future))
	expect(t, out, "session.teleported:1")

	fake.publish(sseFrame(durable(2, 1)))
	expect(t, out, "session.renamed:2")
}

func TestWatcherEndsWhenTheSessionIsGone(t *testing.T) {
	t.Parallel()

	fake, out, _ := startWatch(t, nil)
	expect(t, out, "synced:0")

	fake.failNextSync(http.StatusNotFound)
	fake.drop(nil)

	err := expectEnd(t, out)
	var api *clientkit.APIError
	if !errors.As(err, &api) || api.Status != http.StatusNotFound {
		t.Fatalf("watch ended with %v, want a 404 APIError", err)
	}
}

func TestWatcherRetriesATransientSyncFailure(t *testing.T) {
	t.Parallel()

	fake, out, _ := startWatch(t, nil)
	expect(t, out, "synced:0")

	// The server is briefly unavailable. The watch waits and comes back.
	fake.failNextSync(http.StatusServiceUnavailable)
	fake.drop(nil)
	expect(t, out, "synced:0")
}

func TestWatcherStopsWhenItsContextIsCanceled(t *testing.T) {
	t.Parallel()

	_, out, stop := startWatch(t, nil)
	expect(t, out, "synced:0")

	stop()
	if err := expectEnd(t, out); !errors.Is(err, context.Canceled) {
		t.Errorf("watch ended with %v, want context.Canceled", err)
	}
}

// Every reconnect waits for the backoff, not only the ones after a failed sync
// read: a watch that retried at once would hammer a server that is dropping
// or closing streams as fast as it can.
func TestWatcherBacksOffBeforeEveryReconnect(t *testing.T) {
	t.Parallel()

	fake, out, _ := startWatch(t, nil)
	fake.endStreamsAtOnce()
	for range 5 {
		expect(t, out, "synced:0")
	}

	reads := fake.syncReads()
	if len(reads) < 5 {
		t.Fatalf("sync read %d times, want at least 5", len(reads))
	}
	for i := 1; i < len(reads); i++ {
		if gap := reads[i].Sub(reads[i-1]); gap < minReconnectDelay {
			t.Errorf("sync reads %d and %d are %s apart, want at least %s", i-1, i, gap, minReconnectDelay)
		}
	}
}

// A gap ends the stream like a drop does, and the resync it forces waits just
// the same.
func TestWatcherBacksOffBeforeResyncingAfterAGap(t *testing.T) {
	t.Parallel()

	fake, out, _ := startWatch(t, nil)
	expect(t, out, "synced:0")
	fake.publish(sseFrame(durable(1, 1)))
	expect(t, out, "session.renamed:1")

	before := time.Now()
	fake.commit("second", 2)
	fake.publish(sseFrame(durable(3, 1))) // sequence 2 never arrives
	expect(t, out, "synced:2")

	reads := fake.syncReads()
	if len(reads) < 2 {
		t.Fatalf("sync read %d times, want a resync after the gap", len(reads))
	}
	if gap := reads[len(reads)-1].Sub(before); gap < minReconnectDelay {
		t.Errorf("resync came %s after the gap, want at least %s", gap, minReconnectDelay)
	}
}
