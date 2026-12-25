package relay

import (
	"context"
	"testing"
	"time"

	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// Control liveness must treat pong replies as live traffic even though
// coder/websocket consumes ping/pong frames internally and never returns
// them from Conn.Read. A healthy idle server whose client only exchanges
// ping/pong frames must not be disconnected after four heartbeats.
func TestRelayControlStaysLiveOnPongsWithoutTextMessages(t *testing.T) {
	s, srv := newTestService(t, nil)
	const hb = 30 * time.Millisecond
	s.controlHeartbeat = hb // idle bound = 4*hb = 120ms

	wc, _, err := dialWebSocket(t, srv.URL, relayproto.PathServer, controlHeaders(testToken), true)
	if err != nil {
		t.Fatalf("dial control: %v", err)
	}
	t.Cleanup(func() { _ = wc.conn.CloseNow() })

	sendText(t, wc, helloMessage(nil))
	expectHelloOK(t, readText(t, wc, 2*time.Second))

	// Read continuously from here on so coder/websocket answers every relay
	// ping with a pong, and send zero client text messages for 500ms (> 4x the
	// 120ms idle bound).
	readErr := make(chan error, 1)
	pumpCtx, stopPump := context.WithCancel(context.Background())
	defer stopPump()
	go func() {
		for {
			_, _, err := wc.conn.Read(pumpCtx)
			if err != nil {
				readErr <- err
				return
			}
		}
	}()

	time.Sleep(500 * time.Millisecond)

	select {
	case err := <-readErr:
		t.Fatalf("control closed despite healthy ping/pong keepalive: %v", err)
	default:
	}
	servers, _, _, _ := s.liveGauges()
	if servers != 1 {
		t.Fatalf("relay connected_servers gauge = %d after 500ms idle with pongs, want 1", servers)
	}
}

// A client that stops reading (so coder/websocket stops answering pings on
// the wire) must still be closed by the liveness watchdog / failed ping
// within a bounded window and unregistered from connected_servers.
func TestRelayControlClosesPeerThatStopsReadingPings(t *testing.T) {
	s, srv := newTestService(t, nil)
	const hb = 30 * time.Millisecond
	s.controlHeartbeat = hb

	wc, _, err := dialWebSocket(t, srv.URL, relayproto.PathServer, controlHeaders(testToken), true)
	if err != nil {
		t.Fatalf("dial control: %v", err)
	}
	t.Cleanup(func() { _ = wc.conn.CloseNow() })

	sendText(t, wc, helloMessage(nil))
	expectHelloOK(t, readText(t, wc, 2*time.Second))
	// Deliberately do NOT call Read from now on: ping/pong handling only runs
	// inside coder/websocket's Read.

	deadline := time.Now().Add(3 * time.Second)
	for {
		servers, _, _, _ := s.liveGauges()
		if servers == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("unresponsive control peer was not unregistered within 3s")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// The socket itself is closed by the relay.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, _, err := wc.conn.Read(ctx); err == nil {
		t.Fatal("expected control socket to be closed by relay")
	} else if err == context.DeadlineExceeded {
		t.Fatal("control socket still open 2s after peer was unregistered")
	}
}
