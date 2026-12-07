package relay

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/xtaci/smux"
)

// tunnelConn is one live data tunnel: the server's second WebSocket wrapped
// in a net.Conn and a smux v2 session. The relay is the smux client: it
// opens one stream per client TCP connection; the server accepts.
type tunnelConn struct {
	service *Service
	relayID string
	sess    *smux.Session
	conn    *websocket.Conn

	closeOnce sync.Once

	mu      sync.Mutex
	streams map[*smux.Stream]*streamEntry
}

// streamEntry is one active stream on a tunnel, held so a grant revoke can
// close exactly that grant's streams.
type streamEntry struct {
	grantID string
}

// serveTunnel handles GET /v1/tunnel.
func (s *Service) serveTunnel(w http.ResponseWriter, r *http.Request) {
	if s.refusePlainGet(w, r) {
		return
	}
	state, ok := s.authenticateServer(w, r)
	if !ok {
		return
	}

	ws, err := acceptRelayWebSocket(w, r)
	if err != nil {
		s.logger.Debug("relay: tunnel accept failed", "error", err)
		return
	}
	// The tunnel carries smux frames; the read limit bounds one frame batch
	// with headroom over the largest configured frame.
	ws.SetReadLimit(int64(s.limits.SmuxMaxFrameSize)*4 + 4096)

	// The tunnel's lifetime is its own: it ends when the session closes.
	nc := websocket.NetConn(context.Background(), ws, websocket.MessageBinary)
	session, err := smux.Client(nc, s.smuxConfig())
	if err != nil {
		s.logger.Warn("relay: smux session failed", "relay_id", state.relayID, "error", err)
		return
	}
	created := &tunnelConn{
		service: s,
		relayID: state.relayID,
		sess:    session,
		conn:    ws,
		streams: make(map[*smux.Stream]*streamEntry),
	}

	s.mu.Lock()
	old := state.tunnel
	state.tunnel = created
	s.mu.Unlock()
	if old != nil {
		// The close handshake waits for the peer's echo; it must not delay
		// the new tunnel's service.
		go old.close(1012, "server_replaced")
		s.logger.Info("relay: duplicate tunnel replaced", "relay_id", state.relayID)
	}
	s.logger.Info("relay: data tunnel up", "relay_id", state.relayID)

	go created.acceptLoop()
}

// acceptLoop accepts any stream the server opens. The relay opens streams;
// an unsolicited server stream is accepted and closed rather than stalling
// the session.
func (t *tunnelConn) acceptLoop() {
	for {
		stream, err := t.sess.AcceptStream()
		if err != nil {
			t.died(err)
			return
		}
		_ = stream.Close()
	}
}

// openStream opens one smux stream within the handshake timeout.
func (t *tunnelConn) openStream(timeout time.Duration) (*smux.Stream, error) {
	type result struct {
		stream *smux.Stream
		err    error
	}
	done := make(chan result, 1)
	go func() {
		stream, err := t.sess.OpenStream()
		done <- result{stream, err}
	}()
	select {
	case r := <-done:
		return r.stream, r.err
	case <-time.After(timeout):
		return nil, errOpenTimeout
	}
}

// errOpenTimeout reports an open that outlived the handshake timeout.
var errOpenTimeout = errStatic("relay: stream open timed out")

type errStatic string

func (e errStatic) Error() string { return string(e) }

// register adds an opened stream under its grant.
func (t *tunnelConn) register(stream *smux.Stream, grantID string) {
	t.mu.Lock()
	t.streams[stream] = &streamEntry{grantID: grantID}
	t.mu.Unlock()
}

// unregister forgets a finished stream and reports its grant.
func (t *tunnelConn) unregister(stream *smux.Stream) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	entry := t.streams[stream]
	if entry == nil {
		return ""
	}
	delete(t.streams, stream)
	return entry.grantID
}

// closeGrantStreams resets every stream of one grant and reports how many.
func (t *tunnelConn) closeGrantStreams(grantID string) int {
	t.mu.Lock()
	var targets []*smux.Stream
	for stream, entry := range t.streams {
		if entry.grantID == grantID {
			targets = append(targets, stream)
		}
	}
	t.mu.Unlock()
	for _, stream := range targets {
		_ = stream.Close()
	}
	return len(targets)
}

// close tells the peer why the tunnel went away (RLY-4 sends 1012
// server_replaced on duplicate registration) and then shuts the smux session
// down; every stream dies with it. The first close wins.
func (t *tunnelConn) close(code int, reason string) {
	t.closeOnce.Do(func() {
		// The close handshake is bounded by the library — a five-second
		// frame write, then a five-second echo wait — and a live peer's
		// reader echoes at once. However it ends, the socket is torn and
		// the session close reclaims the streams.
		_ = t.conn.Close(websocket.StatusCode(code), reason)
		_ = t.sess.Close()
	})
}

// died records a dead tunnel: the server is still registered but clients now
// answer 503 relay_tunnel_down until it reconnects.
func (t *tunnelConn) died(err error) {
	t.close(1011, "tunnel_down")
	s := t.service
	s.mu.Lock()
	state := s.registered[t.relayID]
	if state != nil && state.tunnel == t {
		state.tunnel = nil
	}
	s.mu.Unlock()
	s.logger.Warn("relay: data tunnel down", "relay_id", t.relayID, "error", err)
}

// smuxConfig builds the binding smux v2 configuration: the same values the
// hello_ok dictates, so the server and the relay agree without negotiation.
func (s *Service) smuxConfig() *smux.Config {
	settings := s.smuxSettings()
	return &smux.Config{
		Version:           settings.Version,
		KeepAliveInterval: time.Duration(settings.KeepAliveIntervalMS) * time.Millisecond,
		KeepAliveTimeout:  time.Duration(settings.KeepAliveTimeoutMS) * time.Millisecond,
		MaxFrameSize:      settings.MaxFrameSize,
		MaxReceiveBuffer:  settings.MaxReceiveBuffer,
		MaxStreamBuffer:   settings.MaxStreamBuffer,
	}
}
