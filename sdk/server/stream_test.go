package server_test

import (
	"context"
	"fmt"
	"iter"
	"net"
	"net/http"
	"net/http/httptrace"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

// outcome is one delivery from an event stream.
type outcome struct {
	envelope protocol.EventEnvelope
	err      error
}

// pump opens an event stream in the background and reads it until it ends or
// stop is called. It returns what the stream delivers in order, and a function
// that ends the stream and returns everything delivered so far. Ending a
// stream is the test's doing, so the cancellation that ends it is not kept.
func pump(t *testing.T, open func(context.Context) iter.Seq2[protocol.EventEnvelope, error]) (<-chan outcome, func() []outcome) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan outcome, 256)
	delivered := make(chan []outcome, 1)
	go func() {
		var all []outcome
		for envelope, err := range open(ctx) {
			if ctx.Err() != nil {
				break
			}
			all = append(all, outcome{envelope, err})
			select {
			case out <- outcome{envelope, err}:
			case <-ctx.Done():
			}
		}
		delivered <- all
		close(out)
	}()
	t.Cleanup(cancel)

	var once sync.Once
	var got []outcome
	stop := func() []outcome {
		once.Do(func() {
			cancel()
			got = <-delivered
		})
		return got
	}
	return out, stop
}

// expectStream fails unless the stream delivers exactly this event next.
func expectStream(t *testing.T, out <-chan outcome, want string) protocol.EventEnvelope {
	t.Helper()
	select {
	case o, ok := <-out:
		switch {
		case !ok:
			t.Fatalf("stream ended before delivering %s", want)
		case o.err != nil:
			t.Fatalf("stream failed with %v before delivering %s", o.err, want)
		case describe(o.envelope) != want:
			t.Fatalf("stream delivered %s, want %s", describe(o.envelope), want)
		}
		return o.envelope
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", want)
		return protocol.EventEnvelope{}
	}
}

// expectStreamEnd fails unless the stream ends now, and returns how it ended.
func expectStreamEnd(t *testing.T, out <-chan outcome) error {
	t.Helper()
	select {
	case o, ok := <-out:
		if ok && o.err == nil {
			t.Fatalf("stream kept going and delivered %s", describe(o.envelope))
		}
		return o.err
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the stream to end")
		return nil
	}
}

func envelopes(delivered []outcome) []protocol.EventEnvelope {
	out := make([]protocol.EventEnvelope, len(delivered))
	for i, o := range delivered {
		out[i] = o.envelope
	}
	return out
}

func TestSessionLogFollowsLiveEventsAndEndsOnDelete(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	_, client := embedded(t)
	workspace := createWorkspace(t, client)
	session := createSession(t, client, workspace.ID, "")

	out, stop := pump(t, func(ctx context.Context) iter.Seq2[protocol.EventEnvelope, error] {
		return client.SessionLog(ctx, session.ID, 0, true)
	})
	// The replay comes first, then exactly one watermark, then live events.
	expectStream(t, out, "session.created:1")
	synced := expectStream(t, out, "log.synced:1")
	if synced.Durable.IsSet() || synced.SessionID.Value != session.ID {
		t.Errorf("log.synced = %+v, want a stream control event scoped to the session", synced)
	}

	for i, title := range []string{"live one", "live two"} {
		if _, err := client.RenameSession(ctx, session.ID, title); err != nil {
			t.Fatalf("RenameSession: %v", err)
		}
		envelope := expectStream(t, out, fmt.Sprintf("session.renamed:%d", i+2))
		if envelope.WorkspaceID.Value != workspace.ID || envelope.Durable.Value.AggregateID != session.ID {
			t.Errorf("live event = %+v, want it scoped to the session's workspace", envelope)
		}
	}

	// The session's last durable event is delivered, then the stream ends.
	if err := client.DeleteSession(ctx, session.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	expectStream(t, out, "session.deleted:4")
	if err := expectStreamEnd(t, out); err != nil {
		t.Errorf("stream after session.deleted ended with %v, want a clean end", err)
	}
	want := []string{"session.created:1", "log.synced:1", "session.renamed:2", "session.renamed:3", "session.deleted:4"}
	if got := described(envelopes(stop())); !reflect.DeepEqual(got, want) {
		t.Errorf("delivered = %v, want %v", got, want)
	}
}

func TestGlobalFeedIsVolatileAndNeverReplays(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	client, transport := wired(t)
	workspace := createWorkspace(t, client)
	session := createSession(t, client, workspace.ID, "")
	if _, err := client.RenameSession(ctx, session.ID, "before the feed"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	feed := func(ctx context.Context) iter.Seq2[protocol.EventEnvelope, error] { return client.Events(ctx) }

	// Opening the feed does not replay anything that already happened.
	out, _ := pump(t, feed)
	waitAttached(t, transport)
	if _, err := client.RenameSession(ctx, session.ID, "first live"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	first := expectStream(t, out, "session.renamed:3")
	if first.WorkspaceID.Value != workspace.ID || first.SessionID.Value != session.ID {
		t.Errorf("feed event = %+v, want it scoped to its workspace and session", first)
	}
	// A second session's events arrive on the same feed, scoped to it.
	other := createSession(t, client, workspace.ID, "other")
	if got := expectStream(t, out, "session.created:1"); got.SessionID.Value != other.ID || got.WorkspaceID.Value != workspace.ID {
		t.Errorf("other session's event = %+v, want it scoped to %s", got, other.ID)
	}
	if _, err := client.RenameSession(ctx, session.ID, "second live"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	expectStream(t, out, "session.renamed:4")

	// A client stops reading, more events happen, and a new feed starts live:
	// it is not sent what it missed.
	_, stopFirst := pump(t, feed)
	waitAttached(t, transport)
	stopFirst()
	if _, err := client.RenameSession(ctx, session.ID, "missed while away"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	after, _ := pump(t, feed)
	waitAttached(t, transport)
	if _, err := client.RenameSession(ctx, session.ID, "after reconnect"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	expectStream(t, after, "session.renamed:6")

	// The durable log, not the feed, is where the missed event lives.
	var seqs []int64
	for _, e := range readLog(t, ctx, client, session.ID, 0) {
		if meta, ok := e.Durable.Get(); ok {
			seqs = append(seqs, meta.Seq)
		}
	}
	if want := []int64{1, 2, 3, 4, 5, 6}; !reflect.DeepEqual(seqs, want) {
		t.Errorf("durable sequences = %v, want %v", seqs, want)
	}
}

func TestWatchSessionSyncsAndAttachesAcrossADroppedStream(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	client, transport := wired(t)
	workspace := createWorkspace(t, client)
	session := createSession(t, client, workspace.ID, "")

	var reads []*protocol.SessionSync
	watch := func(ctx context.Context) iter.Seq2[protocol.EventEnvelope, error] {
		return client.WatchSession(ctx, session.ID, sdk.WatchOptions{
			ReconnectBase: 5 * time.Millisecond,
			OnSync: func(_ context.Context, sync *protocol.SessionSync) error {
				reads = append(reads, sync)
				return nil
			},
		})
	}
	out, stop := pump(t, watch)

	expectStream(t, out, "log.synced:1")
	for i, title := range []string{"live one", "live two"} {
		if _, err := client.RenameSession(ctx, session.ID, title); err != nil {
			t.Fatalf("RenameSession: %v", err)
		}
		expectStream(t, out, fmt.Sprintf("session.renamed:%d", i+2))
	}

	// The stream drops, and the reconnect's sync read is held while two more
	// events are committed with the client known to be away.
	hold := transport.holdNextSync()
	transport.dropStreams()
	for _, title := range []string{"missed one", "missed two"} {
		if _, err := client.RenameSession(ctx, session.ID, title); err != nil {
			t.Fatalf("RenameSession: %v", err)
		}
	}
	close(hold)

	// The watch comes back through a fresh sync read and attaches at its
	// watermark, so the next live event is the one after it.
	expectStream(t, out, "log.synced:5")
	if _, err := client.RenameSession(ctx, session.ID, "live three"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	expectStream(t, out, "session.renamed:6")

	// Nothing was delivered twice or out of order, and the caller was never
	// told about the drop: the watch resynced on its own.
	delivered := stop()
	want := []string{"log.synced:1", "session.renamed:2", "session.renamed:3", "log.synced:5", "session.renamed:6"}
	if got := described(envelopes(delivered)); !reflect.DeepEqual(got, want) {
		t.Errorf("delivered = %v, want %v", got, want)
	}
	for _, o := range delivered {
		if o.err != nil {
			t.Errorf("watch yielded %v", o.err)
		}
	}
	if len(reads) != 2 {
		t.Fatalf("OnSync called %d times, want 2", len(reads))
	}
	if first, second := reads[0], reads[1]; first.Watermark != 1 || first.Session.Title != "" ||
		second.Watermark != 5 || second.Session.Title != "missed two" {
		t.Errorf("sync reads = (%q @%d, %q @%d), want empty @1 then %q @5",
			first.Session.Title, first.Watermark, second.Session.Title, second.Watermark, "missed two")
	}
}

// wireTransport serves the API over in-memory connections and lets a test do
// to its event streams what a network does: it reports when a stream is
// attached, drops live streams, and holds the next sync read.
type wireTransport struct {
	server   *http.Server
	listener *chanListener
	inner    *http.Transport

	attached chan struct{} // one token per event stream that got its headers

	mu      sync.Mutex
	streams []net.Conn
	hold    chan struct{} // when set, the next sync read waits for it
}

func newWireTransport(handler http.Handler) *wireTransport {
	t := &wireTransport{
		listener: &chanListener{conns: make(chan net.Conn), done: make(chan struct{})},
		attached: make(chan struct{}, 16),
	}
	t.server = &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() { _ = t.server.Serve(t.listener) }()
	t.inner = &http.Transport{
		// One connection per request, so every stream has a connection of
		// its own for the test to sever.
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			client, serverEnd := net.Pipe()
			select {
			case t.listener.conns <- serverEnd:
				return client, nil
			case <-ctx.Done():
				_ = client.Close()
				_ = serverEnd.Close()
				return nil, ctx.Err()
			}
		},
	}
	return t
}

func (t *wireTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.HasSuffix(req.URL.Path, "/sync") {
		t.mu.Lock()
		hold := t.hold
		t.hold = nil
		t.mu.Unlock()
		if hold != nil {
			select {
			case <-hold:
			case <-req.Context().Done():
				return nil, req.Context().Err()
			}
		}
	}

	// The transport dials inside RoundTrip, so the stream's connection is
	// learned from the trace rather than from the dialer.
	var conn net.Conn
	trace := &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) { conn = info.Conn },
	}
	resp, err := t.inner.RoundTrip(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		// The server subscribes a stream before it answers, so headers
		// arriving mean the stream sees everything committed from now on.
		select {
		case t.attached <- struct{}{}:
		default:
		}
		t.mu.Lock()
		t.streams = append(t.streams, conn)
		t.mu.Unlock()
	}
	return resp, nil
}

// dropStreams severs every live event stream's connection, as a network drop
// does: the client's reads fail at once, and the server is left writing to a
// closed peer.
func (t *wireTransport) dropStreams() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, conn := range t.streams {
		_ = conn.Close()
	}
	t.streams = nil
}

// holdNextSync makes the next sync read wait until the returned channel is
// closed. Other requests, the test's own writes included, are not held.
func (t *wireTransport) holdNextSync() chan struct{} {
	hold := make(chan struct{})
	t.mu.Lock()
	defer t.mu.Unlock()
	t.hold = hold
	return hold
}

func (t *wireTransport) Close() error {
	_ = t.server.Close()
	t.inner.CloseIdleConnections()
	return nil
}

// chanListener hands the server the connections the transport dials.
type chanListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *chanListener) Addr() net.Addr { return pipeAddr{} }

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "in-memory" }

// waitAttached blocks until the next event stream has been attached, meaning
// the server has subscribed it and it receives everything committed from now
// on, and nothing from before.
func waitAttached(t *testing.T, transport *wireTransport) {
	t.Helper()
	select {
	case <-transport.attached:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for an event stream to attach")
	}
}

// wired starts a standalone daemon and returns an SDK client whose requests
// pass through a transport the test controls.
func wired(t *testing.T) (*sdk.Client, *wireTransport) {
	t.Helper()
	d, err := daemon.Start(context.Background(), daemon.Options{StateDir: t.TempDir(), ConfigHome: t.TempDir(), Logger: quietLogger()})
	if err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	t.Cleanup(func() { _ = d.Shutdown(context.Background()) })
	transport := newWireTransport(d.Handler())
	t.Cleanup(func() { _ = transport.Close() })
	client, err := sdk.NewClient(sdk.Config{Transport: transport, Token: sdk.StaticToken(d.LocalToken())})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if err := client.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	return client, transport
}
