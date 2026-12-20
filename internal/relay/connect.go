package relay

import (
	"context"
	"net/http"

	"github.com/coder/websocket"
	"github.com/xtaci/smux"

	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// serveConnect handles GET /v1/connect: one raw WebSocket per client TCP
// connection, carried on one smux stream. Every failure before the stream
// opens is a normal HTTP response, so the 101 is held back until the stream
// is open.
func (s *Service) serveConnect(w http.ResponseWriter, r *http.Request) {
	start := s.now()
	if s.refusePlainGet(w, r) {
		return
	}
	ip := clientIP(r, s.ipNets)
	if !s.limiter.Allow(ip) {
		s.writeError(w, r, http.StatusTooManyRequests, relayproto.CodeRateLimited,
			"too many connect attempts; retry later")
		s.metrics.observeConnect("rate_limited", 0)
		return
	}

	reservation, refused := s.reserve(r)
	if refused.status != 0 {
		s.writeError(w, r, refused.status, refused.code, refused.message)
		s.metrics.observeConnect(refused.result, 0)
		if refused.authFailure != "" {
			s.metrics.observeAuthFailure(refused.authFailure)
		}
		return
	}
	res := reservation

	stream, err := res.tunnel.openStream(s.limits.HandshakeTimeout)
	if err != nil {
		s.release(res)
		s.writeError(w, r, http.StatusServiceUnavailable, relayproto.CodeTunnelDown,
			"the server's data tunnel refused a stream")
		s.metrics.observeConnect("tunnel_open_failed", 0)
		return
	}

	ws, err := acceptRelayWebSocket(w, r)
	if err != nil {
		// The upgrade failed: the stream has no client and is dropped.
		_ = stream.Close()
		s.release(res)
		s.logger.Debug("relay: connect accept failed", "error", err)
		s.metrics.observeConnect("accept_failed", 0)
		return
	}
	// One binary WebSocket message is one byte chunk; the client messages
	// cap bounds it.
	ws.SetReadLimit(int64(s.limits.MaxClientMessageBytes))

	// The stream is open: register it so a grant revoke can close it, clear
	// the pending counter, and account the connect.
	s.admit(res, stream)

	duration := s.now().Sub(start).Seconds()
	s.metrics.observeConnect("ok", duration)
	s.metrics.observeStreamOpen()
	s.logger.Info("relay: stream opened", "relay_id", res.relayID,
		"grant", prefixID(res.grantID), "remote_ip", logIP(ip, s.debug()))

	client := websocket.NetConn(context.Background(), ws, websocket.MessageBinary)
	runPipe(client, stream, s, res)
}

// reservation holds everything a connect reserved and must release.
type reservation struct {
	service *Service
	relayID string
	tunnel  *tunnelConn
	state   *serverState
	grant   *grant
	grantID string
	pending bool
}

type refusal struct {
	status      int
	code        string
	message     string
	result      string
	authFailure string
}

// reserve validates the connect's credentials and reserves its slots. Every
// refusal carries the documented code; auth refusals are counted by reason.
func (s *Service) reserve(r *http.Request) (*reservation, refusal) {
	relayID := r.Header.Get(relayproto.HeaderRelayID)
	ticket, ok := bearerToken(r)
	if !ok || relayID == "" {
		return nil, refusal{
			status: http.StatusUnauthorized, code: relayproto.CodeTicketInvalid,
			message: "the relay credentials are missing", result: "unauthorized",
			authFailure: "invalid",
		}
	}
	ticketHash := relayproto.TicketHash(ticket)

	s.mu.Lock()
	defer s.mu.Unlock()

	state := s.registered[relayID]
	if state == nil {
		// An enrolled but never-registered server is offline, not unknown;
		// the 404 is for a relay ID that is not enrolled at all.
		if _, configured := s.enrolled[relayID]; !configured {
			return nil, refusal{
				status: http.StatusNotFound, code: relayproto.CodeUnknownServer,
				message: "the relay id is not enrolled on this relay", result: "unknown_server",
			}
		}
		return nil, refusal{
			status: http.StatusServiceUnavailable, code: relayproto.CodeServerOffline,
			message: "the server is not registered", result: "server_offline",
		}
	}
	if state.control == nil || !state.helloDone {
		return nil, refusal{
			status: http.StatusServiceUnavailable, code: relayproto.CodeServerOffline,
			message: "the server is not registered", result: "server_offline",
		}
	}
	g := state.grants[grantForHash(s, ticketHash, relayID)]
	if g == nil {
		return nil, refusal{
			status: http.StatusUnauthorized, code: relayproto.CodeTicketInvalid,
			message: "the relay ticket is not recognized", result: "unauthorized",
			authFailure: "invalid",
		}
	}
	if g.revoked {
		// A consumed pair ticket is 401: the client must pair again. A
		// revoked device grant is 403: the device was deleted.
		if g.purpose == relayproto.PurposePair {
			return nil, refusal{
				status: http.StatusUnauthorized, code: relayproto.CodeTicketUsed,
				message: "the pair ticket was already claimed", result: "unauthorized",
				authFailure: "used",
			}
		}
		return nil, refusal{
			status: http.StatusForbidden, code: relayproto.CodeGrantRevoked,
			message: "the grant was revoked", result: "forbidden",
			authFailure: "revoked",
		}
	}
	if g.expiresAt != 0 {
		// The expiry is server-issued; a small skew is allowed before the
		// relay declares it past.
		if now := s.now().UnixMilli(); now > g.expiresAt+clockSkewMS {
			return nil, refusal{
				status: http.StatusUnauthorized, code: relayproto.CodeTicketExpired,
				message: "the relay ticket expired", result: "unauthorized",
				authFailure: "expired",
			}
		}
	}
	tunnel := state.tunnel
	if tunnel == nil {
		return nil, refusal{
			status: http.StatusServiceUnavailable, code: relayproto.CodeTunnelDown,
			message: "the server's data tunnel is down", result: "tunnel_down",
		}
	}
	// The grant's own limit binds tighter of the two: what the server
	// declared and what the operator configured for every grant.
	grantLimit := g.maxStreams
	if grantLimit > s.limits.MaxStreamsPerGrant {
		grantLimit = s.limits.MaxStreamsPerGrant
	}
	if s.global.streams >= s.limits.MaxStreams ||
		state.streams >= s.limits.MaxStreamsPerServer ||
		g.streams >= grantLimit {
		return nil, refusal{
			status: http.StatusServiceUnavailable, code: relayproto.CodeCapacity,
			message: "the relay is at its stream capacity", result: "capacity",
		}
	}
	if s.global.pending >= s.limits.MaxPendingConnects {
		return nil, refusal{
			status: http.StatusServiceUnavailable, code: relayproto.CodeCapacity,
			message: "the relay is at its pending connect capacity", result: "capacity",
		}
	}

	// Reserve the stream and pending slots; the pending slot clears when the
	// stream is admitted.
	s.global.streams++
	s.global.pending++
	state.streams++
	g.streams++
	return &reservation{
		service: s, relayID: relayID, tunnel: tunnel, state: state,
		grant: g, grantID: g.id, pending: true,
	}, refusal{}
}

// clockSkewMS is the skew the relay allows past a grant's expiry.
const clockSkewMS = 60_000

// admit registers the stream for revocation and only then clears the
// pending slot: a cleared pending counter must imply the stream is
// registered, so no observer ever counts a stream a revoke cannot close.
// The pending slot clears here or in release, exactly once, under the lock.
func (s *Service) admit(res *reservation, stream *smux.Stream) {
	res.tunnel.register(stream, res.grantID)
	s.mu.Lock()
	if res.pending {
		res.pending = false
		s.global.pending--
	}
	s.mu.Unlock()
}

// release drops a reservation after a failed stream open or accept. A stream
// that was admitted releases only its stream slot: admit already cleared the
// pending slot.
func (s *Service) release(res *reservation) {
	s.mu.Lock()
	s.global.streams--
	if res.pending {
		s.global.pending--
		res.pending = false
	}
	res.state.streams--
	if g := res.state.grants[res.grantID]; g != nil {
		g.streams--
	}
	s.mu.Unlock()
}

// grantForHash finds the grant ID whose ticket hash matches. Two grants of
// one server sharing a hash is a server bug; the newest registration wins.
func grantForHash(s *Service, hash [32]byte, relayID string) string {
	if ref := s.byHash[hash]; ref != nil && ref.relayID == relayID {
		return ref.grantID
	}
	return ""
}
