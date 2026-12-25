package serverrelay

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// Invariants protected here:
// - PublishConfirmed never returns true before the relay has sent GrantAck
//   (which the relay emits only after applying the grant).
// - Timeout, missing control connection, or connection close fail fast with
//   false and roll back both the local hello-list entry and pending ack waiter.

func newAckTestLeg(t *testing.T, ackTimeout time.Duration) (*Leg, *websocket.Conn, chan *websocket.Conn, *httptest.Server) {
	t.Helper()
	serverConns := make(chan *websocket.Conn, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		serverConns <- conn
	}))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	var serverSide *websocket.Conn
	select {
	case serverSide = <-serverConns:
	case <-ctx.Done():
		t.Fatal("server side websocket not accepted")
	}

	l := &Leg{
		logger:      slog.Default(),
		state:       StateLive,
		published:   make(map[string]relayproto.Grant),
		pendingAcks: make(map[string]chan bool),
		ackTimeout:  ackTimeout,
	}
	l.mu.Lock()
	l.control = client
	l.mu.Unlock()

	done := make(chan error, 1)
	go l.controlRead(client, &controlActivity{ch: make(chan struct{}, 1)}, done)
	t.Cleanup(func() {
		_ = client.CloseNow()
		_ = serverSide.CloseNow()
		l.closeLeg()
	})
	return l, serverSide, serverConns, srv
}

func ackTestGrant() relayproto.Grant {
	return relayproto.Grant{
		ID:   relayproto.PrefixGrant + "TESTACK0000000001",
		Hash: [32]byte{1, 2, 3}, Purpose: relayproto.PurposePair,
		MaxStreams: 4, ExpiresAtMS: time.Now().Add(time.Minute).UnixMilli(),
	}
}

func TestPublishConfirmedWaitsForRelayAck(t *testing.T) {
	t.Parallel()
	l, serverSide, _, _ := newAckTestLeg(t, 2*time.Second)
	grant := ackTestGrant()

	allowAck := make(chan struct{})
	sawAdd := make(chan bool, 1)
	go func() {
		_, data, err := serverSide.Read(context.Background())
		if err != nil {
			sawAdd <- false
			return
		}
		msg, err := relayproto.Decode(data)
		if err != nil || msg.GrantAdd == nil {
			sawAdd <- false
			return
		}
		sawAdd <- true
		<-allowAck
		ack, _ := relayproto.Encode(&relayproto.GrantAck{GrantID: grant.ID})
		_ = serverSide.Write(context.Background(), websocket.MessageText, ack)
	}()

	result := make(chan bool, 1)
	go func() { result <- l.PublishConfirmed(context.Background(), grant) }()

	if ok := <-sawAdd; !ok {
		t.Fatal("server did not receive a valid GrantAdd frame")
	}
	// The relay has received GrantAdd but has not sent GrantAck yet:
	// PublishConfirmed must still be blocked.
	select {
	case got := <-result:
		t.Fatalf("PublishConfirmed returned %v before GrantAck arrived", got)
	default:
	}
	close(allowAck)
	select {
	case got := <-result:
		if !got {
			t.Fatal("PublishConfirmed returned false after GrantAck")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("PublishConfirmed did not return after GrantAck")
	}
	l.grantMu.Lock()
	_, kept := l.published[grant.ID]
	l.grantMu.Unlock()
	if !kept {
		t.Error("confirmed grant missing from hello published map")
	}
	l.ackMu.Lock()
	pending := len(l.pendingAcks)
	l.ackMu.Unlock()
	if pending != 0 {
		t.Errorf("pendingAcks left %d entries after ack, want 0", pending)
	}
}

func TestPublishConfirmedFailsCleanly(t *testing.T) {
	t.Parallel()

	t.Run("no live control fails immediately without local residue", func(t *testing.T) {
		t.Parallel()
		l := &Leg{
			logger: slog.Default(), published: map[string]relayproto.Grant{},
			pendingAcks: map[string]chan bool{}, ackTimeout: time.Second,
		}
		grant := ackTestGrant()
		start := time.Now()
		if l.PublishConfirmed(context.Background(), grant) {
			t.Fatal("PublishConfirmed without live control returned true")
		}
		if time.Since(start) > 500*time.Millisecond {
			t.Errorf("no-control failure took %v, want immediate", time.Since(start))
		}
		l.grantMu.Lock()
		n := len(l.published)
		l.grantMu.Unlock()
		if n != 0 || len(l.pendingAcks) != 0 {
			t.Errorf("left residue after failed publish: published=%d", n)
		}
	})

	t.Run("ack timeout rolls back published grant", func(t *testing.T) {
		t.Parallel()
		l, serverSide, _, _ := newAckTestLeg(t, 80*time.Millisecond)
		grant := ackTestGrant()
		go func() { _, _, _ = serverSide.Read(context.Background()) }()
		start := time.Now()
		if l.PublishConfirmed(context.Background(), grant) {
			t.Fatal("PublishConfirmed without ack returned true")
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("timeout took %v, want bounded by ackTimeout", d)
		}
		l.grantMu.Lock()
		_, kept := l.published[grant.ID]
		l.grantMu.Unlock()
		if kept {
			t.Error("timed-out grant left in local published hello list")
		}
		l.ackMu.Lock()
		pending := len(l.pendingAcks)
		l.ackMu.Unlock()
		if pending != 0 {
			t.Errorf("pendingAcks left %d after timeout, want 0", pending)
		}
	})

	t.Run("closeLeg fails waiting publishers promptly", func(t *testing.T) {
		t.Parallel()
		l, serverSide, _, _ := newAckTestLeg(t, 5*time.Second)
		grant := ackTestGrant()
		sawAdd := make(chan struct{})
		go func() {
			_, _, err := serverSide.Read(context.Background())
			if err == nil {
				close(sawAdd)
				// Keep reading so coder/websocket answers the peer's close
				// handshake immediately rather than timing out after 5s.
				for {
					if _, _, err := serverSide.Read(context.Background()); err != nil {
						return
					}
				}
			}
		}()
		result := make(chan bool, 1)
		go func() { result <- l.PublishConfirmed(context.Background(), grant) }()
		select {
		case <-sawAdd:
		case <-time.After(3 * time.Second):
			t.Fatal("server never saw GrantAdd")
		}
		go l.closeLeg()
		select {
		case ok := <-result:
			if ok {
				t.Fatal("PublishConfirmed succeeded after closeLeg")
			}
		case <-time.After(1 * time.Second):
			t.Fatal("closeLeg did not release waiting PublishConfirmed promptly")
		}
	})

}

// Compile-time interface assertion: *Leg satisfies the confirmed extension.
var _ interface {
	PublishConfirmed(context.Context, relayproto.Grant) bool
} = (*Leg)(nil)
