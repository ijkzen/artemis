package serverrelay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// fakeHeartbeatRelay is a minimal /v1/server + /v1/tunnel relay peer that
// pings on a fixed interval and answers/consumes frames like the real relay
// (coder/websocket only runs control-frame handlers while inside Read).
type fakeHeartbeatRelay struct {
	t            *testing.T
	srv          *httptest.Server
	sendPings    atomic.Bool
	pongCount    atomic.Int64
	controlDials atomic.Int64
	mu           sync.Mutex
	conns        []*websocket.Conn
}

func newFakeHeartbeatRelay(t *testing.T, hb time.Duration) *fakeHeartbeatRelay {
	t.Helper()
	f := &fakeHeartbeatRelay{t: t}
	f.sendPings.Store(true)

	track := func(c *websocket.Conn) {
		f.mu.Lock()
		f.conns = append(f.conns, c)
		f.mu.Unlock()
	}

	helloOK, err := relayproto.Encode(&relayproto.HelloOK{
		HeartbeatMS: int(hb.Milliseconds()),
		Smux:        relayproto.DefaultSmuxSettings(),
	})
	if err != nil {
		t.Fatalf("encode hello_ok: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc(relayproto.PathServer, func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			Subprotocols: []string{relayproto.Subprotocol},
			OnPongReceived: func(_ context.Context, _ []byte) {
				f.pongCount.Add(1)
			},
		})
		if err != nil {
			return
		}
		track(conn)
		f.controlDials.Add(1)
		connCtx, cancel := context.WithCancel(context.Background())
		go func() {
			defer cancel()
			defer func() { _ = conn.CloseNow() }()

			// First frame is hello.
			_, _, err := conn.Read(connCtx)
			if err != nil {
				return
			}
			wctx, wc := context.WithTimeout(connCtx, 2*time.Second)
			err = conn.Write(wctx, websocket.MessageText, helloOK)
			wc()
			if err != nil {
				return
			}

			// Ping ticker (skipped once sendPings turns false).
			go func() {
				tk := time.NewTicker(hb)
				defer tk.Stop()
				for {
					select {
					case <-connCtx.Done():
						return
					case <-tk.C:
						if !f.sendPings.Load() {
							continue
						}
						pctx, pc := context.WithTimeout(connCtx, 2*time.Second)
						err := conn.Ping(pctx)
						pc()
						if err != nil {
							return
						}
					}
				}
			}()

			// Continuous reader so incoming pings/pongs are processed.
			for {
				if _, _, err := conn.Read(connCtx); err != nil {
					return
				}
			}
		}()
	})
	mux.HandleFunc(relayproto.PathTunnel, func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			Subprotocols: []string{relayproto.Subprotocol},
		})
		if err != nil {
			return
		}
		track(conn)
		connCtx, cancel := context.WithCancel(context.Background())
		go func() {
			defer cancel()
			defer func() { _ = conn.CloseNow() }()
			for {
				if _, _, err := conn.Read(connCtx); err != nil {
					return
				}
			}
		}()
	})

	f.srv = httptest.NewServer(mux)
	t.Cleanup(func() {
		f.mu.Lock()
		for _, c := range f.conns {
			_ = c.CloseNow()
		}
		f.mu.Unlock()
		f.srv.Close()
	})
	return f
}

func startHeartbeatTestLeg(t *testing.T, f *fakeHeartbeatRelay, hb time.Duration) *Leg {
	t.Helper()
	leg, err := Start(context.Background(), Options{
		URL:              f.srv.URL,
		RelayID:          "rly_ABCDEFGHIJKLMNOPQRSTUV",
		Token:            "server-token-for-liveness-test",
		ServerID:         "liveness-server",
		Name:             "liveness",
		Listen:           "127.0.0.1:1",
		Grants:           func(context.Context) ([]relayproto.Grant, error) { return nil, nil },
		BackoffBase:      20 * time.Millisecond,
		BackoffMax:       40 * time.Millisecond,
		HandshakeBound:   2 * time.Second,
		controlHeartbeat: hb,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = leg.Close() })
	return leg
}

func waitLegState(t *testing.T, leg *Leg, want State, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if leg.State() == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("leg state = %s, want %s after %s", leg.State(), want, timeout)
}

// With relay pings flowing every heartbeat and zero JSON text messages, the
// leg's control leg must stay live past many four-heartbeat windows without
// reconnecting, and pongs must actually be reaching the relay.
func TestLegStaysLiveWithPingsAndNoTextMessages(t *testing.T) {
	const hb = 40 * time.Millisecond
	f := newFakeHeartbeatRelay(t, hb)
	leg := startHeartbeatTestLeg(t, f, hb)

	waitLegState(t, leg, StateLive, 3*time.Second)
	// 600ms = 15 heartbeats, nearly 4x the 160ms idle bound.
	time.Sleep(600 * time.Millisecond)

	if got := leg.State(); got != StateLive {
		t.Fatalf("leg state after 600ms idle with pings = %s, want live", got)
	}
	if got := f.controlDials.Load(); got != 1 {
		t.Fatalf("control dials = %d after 600ms idle with pings, want 1 (no reconnect)", got)
	}
	if got := f.pongCount.Load(); got < 5 {
		t.Fatalf("relay received only %d pongs, want healthy heartbeat traffic", got)
	}
}

// When the relay stops sending any frames at all (no pings, no text), the
// leg's own watchdog must close the silent control within four heartbeats
// and reconnect cleanly.
func TestLegReconnectsWhenRelayStopsAllFrames(t *testing.T) {
	const hb = 40 * time.Millisecond
	f := newFakeHeartbeatRelay(t, hb)
	leg := startHeartbeatTestLeg(t, f, hb)

	waitLegState(t, leg, StateLive, 3*time.Second)
	f.sendPings.Store(false)

	waitLegState(t, leg, StateLive, 3*time.Second)
	deadline := time.Now().Add(3 * time.Second)
	for f.controlDials.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := f.controlDials.Load(); got < 2 {
		t.Fatalf("leg did not redial control after relay went silent: controlDials=%d", got)
	}
	waitLegState(t, leg, StateLive, 3*time.Second)
}
