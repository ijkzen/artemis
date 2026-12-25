package relay

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// controlConn is one live server control connection: the JSON path where the
// server registers, syncs its authoritative grants, and keeps the relay
// informed.
type controlConn struct {
	service *Service
	relayID string
	conn    *websocket.Conn

	closeOnce sync.Once
	writeMu   sync.Mutex    // orders control messages and pings
	done      chan struct{} // closed once close runs; stops ping and watchdog loops
	activity  chan struct{} // cap 1: text reads and pongs signal peer liveness
	heartbeat time.Duration
}

// serveControl handles GET /v1/server.
func (s *Service) serveControl(w http.ResponseWriter, r *http.Request) {
	if s.refusePlainGet(w, r) {
		return
	}
	state, ok := s.authenticateServer(w, r)
	if !ok {
		return
	}

	activity := make(chan struct{}, 1)
	conn, err := acceptControlWebSocket(w, r, activity)
	if err != nil {
		s.logger.Debug("relay: control accept failed", "error", err)
		return
	}
	// Control messages are capped at the configured limit (64 KiB by
	// default): coder's own default is 32 KiB, which would refuse a full
	// authoritative hello before it could be read.
	conn.SetReadLimit(int64(s.limits.MaxControlBytes))
	heartbeat := s.controlHeartbeat
	if heartbeat <= 0 {
		heartbeat = relayproto.ControlHeartbeatMS * time.Millisecond
	}
	created := &controlConn{
		service: s, relayID: state.relayID, conn: conn,
		done: make(chan struct{}), activity: activity, heartbeat: heartbeat,
	}
	created.replaceOn(state)

	s.logger.Info("relay: server control registered",
		"relay_id", created.relayID,
		"remote_ip", logIP(clientIP(r, s.ipNets), s.debug()))

	// The handler returns after the upgrade; the read loop owns the
	// connection from here and outlives the request's context.
	go created.pingLoop()
	go created.watchLiveness()
	go created.readLoop(context.Background())
}

// replaceOn swaps this connection in as the newest one and closes the old
// control with 1012 server_replaced.
func (c *controlConn) replaceOn(state *serverState) {
	c.service.mu.Lock()
	old := state.control
	state.control = c
	state.helloDone = false
	c.service.mu.Unlock()
	if old != nil {
		// The close handshake waits for the peer's echo; it must not delay
		// the new connection's service.
		go old.close(1012, "server_replaced")
		c.service.logger.Info("relay: duplicate control replaced", "relay_id", c.relayID)
	}
}

// readLoop reads JSON control messages until the connection dies.
func (c *controlConn) readLoop(ctx context.Context) {
	defer func() {
		// Mark offline before any graceful socket close so internal state
		// teardown never queues behind a peer's close-frame handshake.
		c.service.controlClosed(c)
		c.close(1000, "")
	}()
	// Liveness is enforced by watchLiveness over text reads and OnPongReceived
	// signals: coder/websocket consumes ping/pong frames internally and never
	// returns them from Read, so a per-Read timer cannot see pongs. Reads stay
	// continuous so incoming pongs are processed at once; closing the socket
	// (c.close) unblocks Read.
	for {
		kind, data, err := c.conn.Read(ctx)
		if err != nil {
			return
		}
		c.touch()
		if kind == websocket.MessageBinary {
			// The control path is JSON text only.
			c.close(1003, "binary_on_control")
			return
		}
		message, err := relayproto.Decode(data)
		if err != nil {
			c.close(1008, "bad_control_message")
			c.service.logger.Warn("relay: undecodable control message",
				"relay_id", c.relayID, "error", err)
			return
		}
		switch {
		case message.Unknown != "":
			c.service.logger.Debug("relay: unknown control type",
				"relay_id", c.relayID, "type", message.Unknown)
		case message.Hello != nil:
			if !c.handleHello(ctx, message.Hello) {
				return
			}
		case message.GrantAdd != nil:
			c.handleGrantAdd(ctx, message.GrantAdd)
		case message.GrantRevoke != nil:
			c.handleGrantRevoke(ctx, message.GrantRevoke)
		case message.GrantAck != nil || message.HelloOK != nil || message.GoAway != nil:
			// Only the relay sends these; a server sending them is confused.
			c.close(1008, "relay_message_from_server")
			return
		}
	}
}

// touch records peer liveness evidence (a text read or a pong) for the
// watchdog. It never blocks.
func (c *controlConn) touch() {
	select {
	case c.activity <- struct{}{}:
	default:
	}
}

// watchLiveness closes the control after four heartbeats without a text
// message or pong. It only closes the socket; readLoop's defer performs the
// single controlClosed bookkeeping.
func (c *controlConn) watchLiveness() {
	heartbeat := c.heartbeat
	if heartbeat <= 0 {
		heartbeat = relayproto.ControlHeartbeatMS * time.Millisecond
	}
	bound := 4 * heartbeat
	timer := time.NewTimer(bound)
	defer timer.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-c.activity:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(bound)
		case <-timer.C:
			c.service.logger.Warn("relay: control idle past four heartbeats; closing",
				"relay_id", c.relayID)
			c.closeNow()
			return
		}
	}
}

// pingLoop sends a WebSocket ping every heartbeat. coder/websocket delivers
// the peer's pong to readLoop (which is always inside Read) and to the
// OnPongReceived hook; a ping that gets no pong closes the connection.
func (c *controlConn) pingLoop() {
	interval := c.heartbeat
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-ticker.C:
		}
		ctx, cancel := context.WithTimeout(context.Background(), interval*3)
		err := c.conn.Ping(ctx)
		cancel()
		if err != nil {
			c.service.logger.Debug("relay: control ping failed", "relay_id", c.relayID, "error", err)
			c.closeNow()
			return
		}
	}
}

// handleHello registers the server identity and replaces its grants with the
// authoritative list, then answers hello_ok.
func (c *controlConn) handleHello(ctx context.Context, hello *relayproto.Hello) bool {
	if hello.RelayID != c.relayID || hello.ServerID == "" {
		c.close(1008, "hello_mismatch")
		return false
	}
	grants := make([]*grant, 0, len(hello.Grants))
	for i := range hello.Grants {
		g := hello.Grants[i]
		if !relayproto.ValidGrantID(g.ID) || !g.Purpose.Valid() || g.MaxStreams <= 0 {
			c.close(1008, "bad_grant")
			return false
		}
		grants = append(grants, &grant{
			id: g.ID, hash: g.Hash, purpose: g.Purpose,
			expiresAt: g.ExpiresAtMS, maxStreams: g.MaxStreams,
		})
	}
	if len(grants) > c.service.limits.MaxGrantsPerServer {
		c.close(1008, "too_many_grants")
		c.service.logger.Warn("relay: hello carries too many grants",
			"relay_id", c.relayID, "count", len(grants))
		return false
	}
	if !c.service.replaceGrants(c.relayID, grants) {
		c.close(1008, "too_many_grants")
		return false
	}

	c.service.mu.Lock()
	state := c.service.registered[c.relayID]
	if state != nil {
		state.serverID = hello.ServerID
		state.name = hello.Name
		state.version = hello.Version
		state.helloDone = true
	}
	c.service.mu.Unlock()
	if state == nil {
		c.close(1011, "internal")
		return false
	}

	ok, _ := relayproto.Encode(&relayproto.HelloOK{
		HeartbeatMS: relayproto.ControlHeartbeatMS,
		Smux:        c.service.smuxSettings(),
	})
	if !c.sendText(ctx, ok) {
		return false
	}
	c.service.logger.Info("relay: server hello",
		"relay_id", c.relayID, "server", hello.ServerID,
		"version", hello.Version, "grants", len(grants))
	return true
}

// handleGrantAdd registers grants and acks each accepted one.
func (c *controlConn) handleGrantAdd(ctx context.Context, add *relayproto.GrantAdd) {
	for i := range add.Grants {
		g := add.Grants[i]
		if !relayproto.ValidGrantID(g.ID) || !g.Purpose.Valid() || g.MaxStreams <= 0 {
			c.service.logger.Warn("relay: refusing malformed grant",
				"relay_id", c.relayID, "grant", prefixID(g.ID))
			continue
		}
		if !c.service.addGrant(c.relayID, &grant{
			id: g.ID, hash: g.Hash, purpose: g.Purpose,
			expiresAt: g.ExpiresAtMS, maxStreams: g.MaxStreams,
		}) {
			c.service.logger.Warn("relay: grant limit reached, refusing grant",
				"relay_id", c.relayID, "grant", prefixID(g.ID))
			continue
		}
		ack, _ := relayproto.Encode(&relayproto.GrantAck{GrantID: g.ID})
		if !c.sendText(ctx, ack) {
			return
		}
		c.service.logger.Info("relay: grant added", "relay_id", c.relayID,
			"grant", prefixID(g.ID), "purpose", string(g.Purpose))
	}
}

// handleGrantRevoke stops new connects for one grant and, asked, closes its
// streams, then acks.
func (c *controlConn) handleGrantRevoke(ctx context.Context, revoke *relayproto.GrantRevoke) {
	closed := c.service.revokeGrant(c.relayID, revoke.GrantID, revoke.CloseStreams)
	ack, _ := relayproto.Encode(&relayproto.GrantAck{GrantID: revoke.GrantID})
	if c.sendText(ctx, ack) {
		c.service.logger.Info("relay: grant revoked", "relay_id", c.relayID,
			"grant", prefixID(revoke.GrantID), "closed_streams", closed)
	}
}

// sendText writes one control message, ordered across goroutines.
func (c *controlConn) sendText(ctx context.Context, body []byte) bool {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return c.conn.Write(writeCtx, websocket.MessageText, body) == nil
}

// sendGoAway writes a goaway frame best-effort during shutdown.
func (c *controlConn) sendGoAway(body []byte) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = c.sendText(ctx, body)
}

// close performs the close handshake best-effort. The first close wins and
// closes done immediately so background ping/watchdog loops stop at once.
func (c *controlConn) close(code int, reason string) {
	c.closeOnce.Do(func() {
		close(c.done)
		_ = c.conn.Close(websocket.StatusCode(code), reason)
	})
}

// closeNow tears down the socket without waiting for a close-frame echo. It
// is for unresponsive peers (liveness timeout or failed ping): websocket.Close
// would hold the read lock and leave Read blocked for up to five seconds
// before closing TCP.
func (c *controlConn) closeNow() {
	c.closeOnce.Do(func() {
		close(c.done)
		_ = c.conn.CloseNow()
	})
}

// controlClosed marks the server offline after its control connection dies.
func (s *Service) controlClosed(c *controlConn) {
	s.mu.Lock()
	state := s.registered[c.relayID]
	if state != nil && state.control == c {
		state.control = nil
		state.helloDone = false
	}
	s.mu.Unlock()
	s.logger.Info("relay: server control closed", "relay_id", c.relayID)
}

// refusePlainGet applies the shared pre-checks to every /v1 request: method,
// readiness, the major version header, browser origins, and the
// subprotocol. It reports whether the request was refused.
func (s *Service) refusePlainGet(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		s.writeError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return true
	}
	if !s.Ready() {
		s.writeError(w, r, http.StatusServiceUnavailable, relayproto.CodeNotReady, "the relay is starting up")
		return true
	}
	if r.Header.Get(relayproto.HeaderVersion) != "1" {
		s.writeError(w, r, http.StatusUpgradeRequired, relayproto.CodeVersionUnsupported,
			"the X-Artemis-Relay-Version major must be 1")
		s.metrics.observeConnect("version_unsupported", 0)
		return true
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		// Native clients never send an Origin; a browser may not upgrade.
		s.writeError(w, r, http.StatusForbidden, relayproto.CodeOriginRefused, "browser origins are not accepted")
		s.metrics.observeConnect("origin_refused", 0)
		return true
	}
	if !offersSubprotocol(r) {
		s.writeError(w, r, http.StatusBadRequest, "subprotocol_required",
			"the request must offer the "+relayproto.Subprotocol+" subprotocol")
		s.metrics.observeConnect("subprotocol_refused", 0)
		return true
	}
	return false
}

// offersSubprotocol reports whether the request offers the relay's
// subprotocol.
func offersSubprotocol(r *http.Request) bool {
	for _, raw := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, token := range strings.Split(raw, ",") {
			if strings.EqualFold(strings.TrimSpace(token), relayproto.Subprotocol) {
				return true
			}
		}
	}
	return false
}

// acceptRelayWebSocket completes the upgrade with the relay's subprotocol.
// Compression stays disabled: the carried bytes are TLS ciphertext.
// acceptControlWebSocket upgrades /v1/server and reports every pong into
// activity. Pongs are consumed inside coder/websocket's handleControl and
// never returned by Conn.Read, so they must be counted through this hook.
func acceptControlWebSocket(w http.ResponseWriter, r *http.Request, activity chan<- struct{}) (*websocket.Conn, error) {
	return websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols: []string{relayproto.Subprotocol},
		OnPongReceived: func(_ context.Context, _ []byte) {
			select {
			case activity <- struct{}{}:
			default:
			}
		},
	})
}

func acceptRelayWebSocket(w http.ResponseWriter, r *http.Request) (*websocket.Conn, error) {
	return websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols: []string{relayproto.Subprotocol},
	})
}

// authenticateServer validates a server leg's credentials: the relay ID
// header and the bearer token's hash, compared in constant time against the
// enrolled hash and against the hash of the server's own first registration.
// Only servers enrolled in the config authenticate here.
func (s *Service) authenticateServer(w http.ResponseWriter, r *http.Request) (*serverState, bool) {
	relayID := r.Header.Get(relayproto.HeaderRelayID)
	token, ok := bearerToken(r)
	if !ok || relayID == "" {
		s.writeError(w, r, http.StatusUnauthorized, relayproto.CodeTicketInvalid,
			"the server credentials are missing")
		return nil, false
	}
	tokenHash := relayproto.TicketHash(token)

	s.mu.Lock()
	if state := s.registered[relayID]; state != nil {
		// The registered server re-authenticates against the hash it
		// presented first, in constant time (RLY-1).
		if !constantTimeEqualsHash(tokenHash, state.tokenHash) {
			s.mu.Unlock()
			s.writeError(w, r, http.StatusUnauthorized, relayproto.CodeTicketInvalid,
				"the server token does not match")
			return nil, false
		}
		s.mu.Unlock()
		return state, true
	}
	enrolled, isEnrolled := s.enrolled[relayID]
	if !isEnrolled {
		// An unknown relay ID is refused with the missing-credentials code,
		// never with an enumeration-helping distinction.
		s.mu.Unlock()
		s.writeError(w, r, http.StatusUnauthorized, relayproto.CodeTicketInvalid,
			"the server credentials are missing")
		return nil, false
	}
	// Config-enrolled: compare the presented hash in constant time.
	if !constantTimeEqualsHash(tokenHash, enrolled.tokenHash) {
		s.mu.Unlock()
		s.writeError(w, r, http.StatusUnauthorized, relayproto.CodeTicketInvalid,
			"the server token does not match")
		s.logger.Warn("relay: server token mismatch",
			"relay_id", relayID, "remote_ip", logIP(clientIP(r, s.ipNets), s.debug()))
		return nil, false
	}
	state, ok := s.registered[relayID]
	if !ok {
		state = &serverState{
			relayID: relayID, name: enrolled.name, tokenHash: enrolled.tokenHash,
			grants: make(map[string]*grant),
		}
		s.registered[relayID] = state
	}
	s.mu.Unlock()
	return state, true
}

// replaceGrants swaps the server's grant set for the authoritative list and
// refreshes the global hash index. A grant ID that survives the swap carries
// its open-stream count over to the new object, so the per-grant limit keeps
// holding while the replacement lands mid-flight.
func (s *Service) replaceGrants(relayID string, grants []*grant) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.registered[relayID]
	if state == nil {
		return false
	}
	if len(grants) > s.limits.MaxGrantsPerServer {
		return false
	}
	next := make(map[string]*grant, len(grants))
	for _, g := range grants {
		next[g.id] = g
	}
	for id, old := range state.grants {
		if g, kept := next[id]; kept {
			g.streams = old.streams
		}
	}
	state.grants = next
	s.reindexGrantsLocked(state)
	return true
}

// addGrant registers one grant; the limit is checked before the swap. A
// replacement carries the old object's open-stream count, for the same
// reason as replaceGrants.
func (s *Service) addGrant(relayID string, g *grant) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.registered[relayID]
	if state == nil {
		return false
	}
	// Replacing an existing grant does not consume a new slot.
	if old, replacing := state.grants[g.id]; replacing {
		g.streams = old.streams
	} else if len(state.grants) >= s.limits.MaxGrantsPerServer {
		return false
	}
	state.grants[g.id] = g
	s.reindexGrantsLocked(state)
	return true
}

// revokeGrant marks a grant revoked and closes its streams when asked. The
// grant stays so later connects report the revoke code, not an unknown
// ticket.
func (s *Service) revokeGrant(relayID, grantID string, closeStreams bool) int {
	s.mu.Lock()
	state := s.registered[relayID]
	if state == nil {
		s.mu.Unlock()
		return 0
	}
	g := state.grants[grantID]
	if g == nil {
		// An unknown revoke is still acked: the server's state is
		// authoritative and the grant may already be gone here.
		s.mu.Unlock()
		return 0
	}
	g.revoked = true
	tunnel := state.tunnel
	s.mu.Unlock()

	if closeStreams && tunnel != nil {
		return tunnel.closeGrantStreams(grantID)
	}
	return 0
}

// reindexGrantsLocked rebuilds the global ticket-hash index for one server.
// It must be called with s.mu held.
func (s *Service) reindexGrantsLocked(state *serverState) {
	for hash, ref := range s.byHash {
		if ref.relayID == state.relayID {
			delete(s.byHash, hash)
		}
	}
	for _, g := range state.grants {
		s.byHash[g.hash] = &grantRef{relayID: state.relayID, grantID: g.id}
	}
}

// bearerToken extracts the bearer credential from the Authorization header.
func bearerToken(r *http.Request) (string, bool) {
	raw := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if !startsWith(raw, prefix) {
		return "", false
	}
	token := raw[len(prefix):]
	if token == "" {
		return "", false
	}
	return token, true
}

func startsWith(raw, prefix string) bool {
	return len(raw) >= len(prefix) && raw[:len(prefix)] == prefix
}

// constantTimeEqualsHash compares two token hashes in constant time.
func constantTimeEqualsHash(a, b [32]byte) bool {
	var diff byte
	for i := range a {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}

// prefixID renders an identifier's prefix for the log: identifiers are not
// secrets, but the relay keeps even them short outside debug.
func prefixID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// debug reports whether debug logging is on, which decides IP truncation.
func (s *Service) debug() bool {
	return s.cfg.Log.Level == "debug"
}

// smuxSettings returns the settings hello_ok dictates.
func (s *Service) smuxSettings() relayproto.SmuxSettings {
	return relayproto.SmuxSettings{
		Version:             relayproto.SmuxVersion,
		MaxFrameSize:        s.limits.SmuxMaxFrameSize,
		MaxStreamBuffer:     s.limits.SmuxMaxStreamBuffer,
		MaxReceiveBuffer:    s.limits.SmuxMaxReceiveBuffer,
		KeepAliveIntervalMS: relayproto.SmuxKeepAliveIntervalMS,
		KeepAliveTimeoutMS:  relayproto.SmuxKeepAliveTimeoutMS,
	}
}
