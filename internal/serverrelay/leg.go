package serverrelay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/xtaci/smux"

	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// maxGrants is the documented grant cap per server. A hello carrying more is
// closed by the relay, so the leg refuses — loudly, never by truncation — to
// present a longer list.
const maxGrants = relayproto.MaxGrantsPerServer

// DefaultHandshakeBound bounds one dial or the hello handshake: ten seconds,
// the relay's own stream-open timeout.
const DefaultHandshakeBound = 10 * time.Second

// noProgressGrace is how long one direction may keep the pipe open after the
// other direction has already finished: a half-finished request keeps its
// response only this long, the relay's own no-progress close in miniature.
// It never bounds a live pipe where neither direction has finished.
const noProgressGrace = 30 * time.Second

// defaultControlHeartbeat matches the relay's documented control ping
// interval; four heartbeats bound the control's liveness silence window.
const defaultControlHeartbeat = relayproto.ControlHeartbeatMS * time.Millisecond

// Options configure one relay leg.
type Options struct {
	// URL is the relay's public base URL: ws:// or wss://.
	URL string
	// RelayID is the relay ID this server registers with.
	RelayID string
	// Token is the relay token, presented as the bearer on both legs.
	Token string
	// Name is the display name the hello carries. Empty is allowed.
	Name string
	// ServerID is this server's stable identity string. The relay only
	// requires it to be present.
	ServerID string
	// Version is this build's version string for the hello.
	Version string
	// Listen is the address of the server's own TLS listener; every accepted
	// tunnel stream pipes to it, so the inner connection stays end-to-end TLS
	// to the pinned certificate.
	Listen string
	// Grants returns the authoritative device grant list. It runs before
	// every hello, so a reconnect re-syncs from the store.
	Grants func(ctx context.Context) ([]relayproto.Grant, error)
	// Logger receives lifecycle events. Nil means slog.Default.
	Logger *slog.Logger
	// BackoffBase is the first reconnect delay. Zero uses one second.
	BackoffBase time.Duration
	// BackoffMax is the reconnect delay's cap. Zero uses thirty seconds.
	BackoffMax time.Duration
	// HandshakeBound bounds one dial or the hello handshake. Zero uses ten
	// seconds.
	HandshakeBound time.Duration
	// OnState reports every leg state change, for the daemon's log.
	OnState func(from, to State)
	// controlHeartbeat overrides the relay heartbeat interval in tests.
	// Zero uses relayproto.ControlHeartbeatMS.
	controlHeartbeat time.Duration
}

// State is the documented state of the server's relay leg.
type State string

const (
	StateConnecting State = "connecting"
	StateLive       State = "live"
	StateParked     State = "parked"
	StateClosed     State = "closed"
)

// Leg is the server's relay connection: one control WebSocket, one smux v2
// data tunnel, and the reconnect schedule that keeps them up. It is created
// by Start and stopped by Close.
type Leg struct {
	opts      Options
	logger    *slog.Logger
	sched     *schedule
	handshake time.Duration
	heartbeat time.Duration

	mu      sync.Mutex
	state   State
	closed  bool
	cancel  context.CancelFunc
	control *websocket.Conn

	grantMu   sync.Mutex
	published map[string]relayproto.Grant

	// ackMu guards pendingAcks, the channels of PublishConfirmed callers
	// waiting for the relay's GrantAck. Entries are removed on ack, timeout,
	// or closeLeg; buffered size 1 sends never block under ackMu.
	ackMu       sync.Mutex
	pendingAcks map[string]chan bool
	ackTimeout  time.Duration
}

// Start validates the options and starts the leg's supervisor. A failure to
// connect is not a start failure: the supervisor keeps retrying on the
// schedule, so a relay that is briefly down does not stop the server.
func Start(ctx context.Context, opts Options) (*Leg, error) {
	if opts.URL == "" {
		return nil, errors.New("serverrelay: URL is required")
	}
	if !relayproto.ValidRelayID(opts.RelayID) {
		return nil, errors.New("serverrelay: RelayID must be an rly_ ID")
	}
	if opts.Token == "" {
		return nil, errors.New("serverrelay: Token is required")
	}
	if opts.ServerID == "" {
		return nil, errors.New("serverrelay: ServerID is required")
	}
	if opts.Listen == "" {
		return nil, errors.New("serverrelay: Listen is required: the leg pipes tunnel streams to the server's own listener")
	}
	if opts.Grants == nil {
		return nil, errors.New("serverrelay: Grants is required")
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	handshake := opts.HandshakeBound
	if handshake <= 0 {
		handshake = DefaultHandshakeBound
	}
	heartbeat := opts.controlHeartbeat
	if heartbeat <= 0 {
		heartbeat = defaultControlHeartbeat
	}
	runCtx, cancel := context.WithCancel(context.Background())
	leg := &Leg{
		opts:        opts,
		logger:      logger,
		sched:       newSchedule(opts.BackoffBase, opts.BackoffMax),
		handshake:   handshake,
		heartbeat:   heartbeat,
		cancel:      cancel,
		state:       StateConnecting,
		published:   make(map[string]relayproto.Grant),
		pendingAcks: make(map[string]chan bool),
		ackTimeout:  defaultGrantAckTimeout,
	}
	go leg.run(runCtx)
	return leg, nil
}

// State is the leg's current state.
func (l *Leg) State() State {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.state
}

// Close stops the leg and closes its connections. It is idempotent.
func (l *Leg) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	cancel := l.cancel
	l.mu.Unlock()
	cancel()
	return nil
}

// Publish registers one grant live and keeps it in every hello until it is
// revoked. It covers the window between a pairing claim and the next
// reconnect. A malformed grant is refused; the relay would close the whole
// connection over one.
func (l *Leg) Publish(grant relayproto.Grant) bool {
	if !relayproto.ValidGrantID(grant.ID) || !grant.Purpose.Valid() || grant.MaxStreams <= 0 {
		l.logger.Warn("serverrelay: refusing malformed grant",
			"grant", grant.ID, "purpose", string(grant.Purpose))
		return false
	}
	l.grantMu.Lock()
	if len(l.published) >= maxGrants {
		l.grantMu.Unlock()
		l.logger.Warn("serverrelay: grant cap reached, refusing grant", "grant", grant.ID)
		return false
	}
	l.published[grant.ID] = grant
	l.grantMu.Unlock()
	l.withControl(func(conn *websocket.Conn) {
		add, err := relayproto.Encode(&relayproto.GrantAdd{Grants: []relayproto.Grant{grant}})
		if err == nil {
			writeControl(conn, add)
		}
	})
	return true
}

// defaultGrantAckTimeout bounds how long PublishConfirmed waits for the
// relay's GrantAck after writing GrantAdd. The relay sends GrantAck only after
// addGrant and reindexing have committed under its lock, so a received ack
// proves the ticket is accepted at the relay before the caller returns.
const defaultGrantAckTimeout = 5 * time.Second

// PublishConfirmed registers a grant and waits until the relay acknowledges
// it with GrantAck. Unlike Publish (which queues the grant for the next hello
// and returns true even with no live control connection), a true return means
// the relay has applied this grant and can accept tickets for it right now.
// Write failures, connection loss, leg close, and ack timeout return false and
// roll back the local hello-list entry so no phantom grant survives.
func (l *Leg) PublishConfirmed(ctx context.Context, grant relayproto.Grant) bool {
	if !relayproto.ValidGrantID(grant.ID) || !grant.Purpose.Valid() || grant.MaxStreams <= 0 {
		l.logger.Warn("serverrelay: refusing malformed confirmed grant",
			"grant", grant.ID, "purpose", string(grant.Purpose))
		return false
	}
	ackTimeout := l.ackTimeout
	if ackTimeout <= 0 {
		ackTimeout = defaultGrantAckTimeout
	}
	waitCtx, cancel := context.WithTimeout(ctx, ackTimeout)
	defer cancel()

	ch := make(chan bool, 1)
	l.ackMu.Lock()
	if l.pendingAcks == nil {
		l.pendingAcks = make(map[string]chan bool)
	}
	l.pendingAcks[grant.ID] = ch
	l.ackMu.Unlock()

	l.grantMu.Lock()
	if _, replacing := l.published[grant.ID]; !replacing && len(l.published) >= maxGrants {
		l.grantMu.Unlock()
		l.removePendingAck(grant.ID, ch)
		l.logger.Warn("serverrelay: grant cap reached, refusing confirmed grant", "grant", grant.ID)
		return false
	}
	l.published[grant.ID] = grant
	l.grantMu.Unlock()

	rollback := func() {
		l.removePendingAck(grant.ID, ch)
		l.grantMu.Lock()
		delete(l.published, grant.ID)
		l.grantMu.Unlock()
	}

	wrote := false
	l.withControl(func(conn *websocket.Conn) {
		add, err := relayproto.Encode(&relayproto.GrantAdd{Grants: []relayproto.Grant{grant}})
		if err == nil {
			wrote = writeControl(conn, add)
		}
	})
	if !wrote {
		rollback()
		return false
	}

	select {
	case ok := <-ch:
		if !ok {
			rollback()
			return false
		}
		return true
	case <-waitCtx.Done():
		rollback()
		return false
	}
}

func (l *Leg) removePendingAck(id string, ch chan bool) {
	l.ackMu.Lock()
	if l.pendingAcks[id] == ch {
		delete(l.pendingAcks, id)
	}
	l.ackMu.Unlock()
}

// failPendingAcks releases every PublishConfirmed waiter with false, for
// control disconnect or leg shutdown. It is idempotent.
func (l *Leg) failPendingAcks() {
	l.ackMu.Lock()
	for id, ch := range l.pendingAcks {
		delete(l.pendingAcks, id)
		ch <- false
	}
	l.ackMu.Unlock()
}

// Revoke stops one grant: it is dropped from every future hello and, while
// connected, revoked at the relay now. It reports whether the grant was one
// this process published; a grant from an earlier process disappears at the
// next hello instead.
func (l *Leg) Revoke(grantID string, closeStreams bool) bool {
	l.grantMu.Lock()
	_, known := l.published[grantID]
	delete(l.published, grantID)
	l.grantMu.Unlock()
	if !known {
		return false
	}
	l.withControl(func(conn *websocket.Conn) {
		revoke, err := relayproto.Encode(&relayproto.GrantRevoke{
			GrantID: grantID, CloseStreams: closeStreams,
		})
		if err == nil {
			writeControl(conn, revoke)
		}
	})
	return true
}

// withControl runs fn with the live control connection, if any.
func (l *Leg) withControl(fn func(conn *websocket.Conn)) {
	l.mu.Lock()
	conn := l.control
	l.mu.Unlock()
	if conn != nil {
		fn(conn)
	}
}

// writeControl sends one control message with a bounded write and reports
// whether the write succeeded.
func writeControl(conn *websocket.Conn, body []byte) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return conn.Write(ctx, websocket.MessageText, body) == nil
}

// setState records a state change and reports it.
func (l *Leg) setState(to State) {
	l.mu.Lock()
	from := l.state
	if from == to {
		l.mu.Unlock()
		return
	}
	l.state = to
	l.mu.Unlock()
	if hook := l.opts.OnState; hook != nil {
		hook(from, to)
	}
}

// run is the supervisor: connect, serve, and reconnect on the schedule until
// Close or a park. A connection that lived a minute resets the schedule, so
// one blip after a long stable period does not inherit the long delays.
func (l *Leg) run(ctx context.Context) {
	defer l.setState(StateClosed)
	const resetAfter = time.Minute
	for {
		if ctx.Err() != nil {
			return
		}
		started := time.Now()
		err := l.connectOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			// A clean end (close or park) is handled above; a nil error here
			// means the attempt ended with the context, so stop.
			return
		}
		if time.Since(started) >= resetAfter {
			l.sched.reset()
		}
		l.logger.Warn("serverrelay: leg down, reconnecting", "error", err,
			"relay_id", l.opts.RelayID)
		if !sleepSchedule(ctx, l.sched) {
			return
		}
	}
}

// sleepSchedule waits out the schedule's next delay, cut short by the
// context's end.
func sleepSchedule(ctx context.Context, sched *schedule) bool {
	delay := sched.next()
	if delay <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// expiredGrantSkew is the skew past a grant's expiry the relay still
// honors; the leg prunes a published pair grant at the same point, so its
// hello never carries a grant the relay would refuse as expired.
const expiredGrantSkew = time.Minute

// helloList merges the authoritative source with the grants this process
// published, source first. Pair grants past their expiry — dead codes whose
// grants would otherwise hold a slot forever — leave the published set here.
// A merged list past the documented cap is refused with an error, never
// truncated: a silently dropped grant is a device credential the relay
// refuses with nothing on the operator's side pointing at the cause.
func (l *Leg) helloList(now time.Time, source []relayproto.Grant) ([]relayproto.Grant, error) {
	l.grantMu.Lock()
	defer l.grantMu.Unlock()
	for id, grant := range l.published {
		if grant.ExpiresAtMS != 0 && now.UnixMilli() > grant.ExpiresAtMS+expiredGrantSkew.Milliseconds() {
			delete(l.published, id)
		}
	}
	merged := make([]relayproto.Grant, 0, len(source)+len(l.published))
	seen := make(map[string]struct{}, len(source)+len(l.published))
	for _, grant := range source {
		if _, dup := seen[grant.ID]; dup {
			continue
		}
		seen[grant.ID] = struct{}{}
		merged = append(merged, grant)
	}
	for _, grant := range l.published {
		if _, dup := seen[grant.ID]; dup {
			continue
		}
		seen[grant.ID] = struct{}{}
		merged = append(merged, grant)
	}
	if len(merged) > maxGrants {
		l.logger.Error("serverrelay: the grant list exceeds the relay's per-server cap; refusing to register",
			"count", len(merged), "cap", maxGrants,
			"source", len(source), "published", len(l.published))
		return nil, fmt.Errorf("serverrelay: %d grants exceed the relay's per-server cap of %d (%d from the store, %d published); shrink the device count or the outstanding pairing codes",
			len(merged), maxGrants, len(source), len(l.published))
	}
	return merged, nil
}

// connectOnce performs one full registration: control, authoritative hello,
// hello_ok, tunnel, and the serve loops. It returns when either leg dies, the
// context ends, or the leg is parked by a newer registration.
func (l *Leg) connectOnce(ctx context.Context) error {
	l.setState(StateConnecting)
	source, err := l.opts.Grants(ctx)
	if err != nil {
		return fmt.Errorf("serverrelay: read grants: %w", err)
	}

	activity := &controlActivity{ch: make(chan struct{}, 1)}
	control, _, err := l.dialControl(ctx, activity)
	if err != nil {
		return fmt.Errorf("serverrelay: dial control: %w", err)
	}
	l.mu.Lock()
	l.control = control
	l.mu.Unlock()

	grants, err := l.helloList(time.Now(), source)
	if err != nil {
		l.closeLeg()
		return err
	}
	if err := l.hello(ctx, control, grants); err != nil {
		l.closeLeg()
		return err
	}

	ok, err := l.awaitHelloOK(ctx, control)
	if err != nil {
		l.closeLeg()
		return err
	}

	tunnel, _, err := l.dial(ctx, relayproto.PathTunnel)
	if err != nil {
		l.closeLeg()
		return fmt.Errorf("serverrelay: dial tunnel: %w", err)
	}
	nc := websocket.NetConn(context.Background(), tunnel, websocket.MessageBinary)
	session, err := smux.Server(nc, smuxConfig(ok.Smux))
	if err != nil {
		_ = tunnel.Close(websocket.StatusCode(1013), "smux_failed")
		l.closeLeg()
		return fmt.Errorf("serverrelay: smux session: %w", err)
	}

	l.setState(StateLive)
	l.logger.Info("serverrelay: leg live",
		"relay_id", l.opts.RelayID, "grants", len(grants))

	done := make(chan error, 2)
	go l.controlRead(control, activity, done)
	go l.acceptLoop(session, done)

	var endErr error
	select {
	case endErr = <-done:
	case <-ctx.Done():
		endErr = ctx.Err()
	}
	l.closeLeg()
	_ = session.Close()
	l.logger.Info("serverrelay: leg stopped", "error", endErr)
	if ctx.Err() != nil {
		return nil
	}
	if errors.Is(endErr, errParked) {
		// A newer registration took over; retrying would fight it forever.
		l.setState(StateParked)
		l.logger.Warn("serverrelay: a newer registration owns this relay id; parking",
			"relay_id", l.opts.RelayID)
		return nil
	}
	return endErr
}

// errParked reports a control connection the relay closed because a newer
// registration replaced it.
var errParked = errors.New("serverrelay: replaced by a newer registration")

// hello sends the authoritative registration message.
func (l *Leg) hello(ctx context.Context, control *websocket.Conn, grants []relayproto.Grant) error {
	body, err := relayproto.Encode(&relayproto.Hello{
		RelayID:      l.opts.RelayID,
		ServerID:     l.opts.ServerID,
		Name:         l.opts.Name,
		Version:      l.opts.Version,
		RelayVersion: relayproto.RelayVersion,
		Grants:       grants,
	})
	if err != nil {
		return fmt.Errorf("serverrelay: encode hello: %w", err)
	}
	writeCtx, cancel := context.WithTimeout(ctx, l.handshake)
	defer cancel()
	if err := control.Write(writeCtx, websocket.MessageText, body); err != nil {
		return fmt.Errorf("serverrelay: send hello: %w", err)
	}
	return nil
}

// awaitHelloOK reads the relay's answer to the hello within the handshake
// bound.
func (l *Leg) awaitHelloOK(ctx context.Context, control *websocket.Conn) (*relayproto.HelloOK, error) {
	readCtx, cancel := context.WithTimeout(ctx, l.handshake)
	defer cancel()
	kind, data, err := control.Read(readCtx)
	if err != nil {
		return nil, fmt.Errorf("serverrelay: read hello_ok: %w", err)
	}
	if kind != websocket.MessageText {
		return nil, errors.New("serverrelay: hello_ok is not a text frame")
	}
	message, err := relayproto.Decode(data)
	if err != nil {
		return nil, fmt.Errorf("serverrelay: decode hello_ok: %w", err)
	}
	if message.HelloOK == nil {
		return nil, fmt.Errorf("serverrelay: expected hello_ok, got %q", message.Unknown)
	}
	return message.HelloOK, nil
}

// controlActivity carries liveness evidence from the WebSocket callbacks
// (invoked synchronously inside control.Read) to the watchdog.
type controlActivity struct {
	ch chan struct{}
}

func (a *controlActivity) touch() {
	select {
	case a.ch <- struct{}{}:
	default:
	}
}

// watchControlLiveness closes the control socket after four heartbeats with
// neither relay pings nor text messages. It never writes to done itself;
// controlRead unblocks from Read and reports the single error for this path,
// so no goroutine can block sending to done after connectOnce returns.
func (l *Leg) watchControlLiveness(control *websocket.Conn, activity *controlActivity, stop <-chan struct{}, idleClosed *atomic.Bool) {
	heartbeat := l.heartbeat
	if heartbeat <= 0 {
		heartbeat = defaultControlHeartbeat
	}
	bound := 4 * heartbeat
	timer := time.NewTimer(bound)
	defer timer.Stop()
	for {
		select {
		case <-stop:
			return
		case <-activity.ch:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(bound)
		case <-timer.C:
			idleClosed.Store(true)
			// CloseNow closes TCP at once; Close would wait up to 5s for a
			// close echo from the very peer that already went silent.
			_ = control.CloseNow()
			return
		}
	}
}

// controlRead reads JSON control messages until the connection dies. Ping and
// pong frames are consumed inside coder/websocket and never returned by
// Read, so liveness counts text messages plus OnPingReceived/OnPongReceived
// signals rather than expecting Read to return on heartbeat frames.
func (l *Leg) controlRead(control *websocket.Conn, activity *controlActivity, done chan<- error) {
	stop := make(chan struct{})
	defer close(stop)
	var idleClosed atomic.Bool
	go l.watchControlLiveness(control, activity, stop, &idleClosed)

	for {
		kind, data, err := control.Read(context.Background())
		if err != nil {
			if idleClosed.Load() {
				done <- errors.New("serverrelay: control idle past four heartbeats")
			} else {
				done <- err
			}
			return
		}
		activity.touch()
		if kind != websocket.MessageText {
			_ = control.Close(websocket.StatusCode(1003), "binary_on_control")
			done <- errors.New("serverrelay: binary frame on the control path")
			return
		}
		message, err := relayproto.Decode(data)
		if err != nil {
			done <- fmt.Errorf("serverrelay: decode control message: %w", err)
			return
		}
		switch {
		case message.Unknown != "":
			l.logger.Debug("serverrelay: unknown control message", "type", message.Unknown)
		case message.GrantAck != nil:
			l.ackMu.Lock()
			if ch, ok := l.pendingAcks[message.GrantAck.GrantID]; ok {
				delete(l.pendingAcks, message.GrantAck.GrantID)
				ch <- true
			}
			l.ackMu.Unlock()
			l.logger.Debug("serverrelay: grant acked", "grant", message.GrantAck.GrantID)
		case message.GoAway != nil:
			l.logger.Info("serverrelay: relay asked the leg to reconnect", "retry_after_ms", message.GoAway.RetryAfterMS)
			done <- errParkedAfterGoAway
			return
		case message.HelloOK != nil || message.GrantAdd != nil || message.GrantRevoke != nil:
			done <- errors.New("serverrelay: relay-only message from the relay's server path")
			return
		}
	}
}

// errParkedAfterGoAway marks a relay goaway, which reconnects through the
// normal schedule.
var errParkedAfterGoAway = errors.New("serverrelay: goaway")

// acceptLoop accepts every stream the relay opens and pipes it to the
// server's own listener. The relay opens streams; an unsolicited error ends
// the attempt.
func (l *Leg) acceptLoop(session *smux.Session, done chan<- error) {
	for {
		stream, err := session.AcceptStream()
		if err != nil {
			done <- fmt.Errorf("serverrelay: tunnel accept: %w", err)
			return
		}
		go l.serveStream(stream)
	}
}

// serveStream pipes one accepted stream to the server's own listener.
func (l *Leg) serveStream(stream *smux.Stream) {
	local, err := net.DialTimeout("tcp", l.opts.Listen, l.handshake)
	if err != nil {
		l.logger.Debug("serverrelay: stream dial refused", "error", err)
		_ = stream.Close()
		return
	}
	pipeStream(stream, local)
}

// pipeStream carries bytes between an accepted stream and the local
// connection until both directions finish, one side errors, or the stream is
// torn down. A clean end half-closes the destination so the peer sees an end
// of stream; both halves closing together tears the pipe down.
func pipeStream(stream *smux.Stream, local net.Conn) {
	pipeStreamWithGrace(stream, local, noProgressGrace)
}

func pipeStreamWithGrace(stream *smux.Stream, local net.Conn, grace time.Duration) {
	var once sync.Once
	end := func() {
		once.Do(func() {
			_ = stream.Close()
			_ = local.Close()
		})
	}
	done := make(chan struct{}, 2)
	go func() {
		_, err := io.Copy(local, stream)
		if err != nil {
			end()
		} else if half, ok := local.(interface{ CloseWrite() error }); ok {
			_ = half.CloseWrite()
		}
		done <- struct{}{}
	}()
	go func() {
		_, err := io.Copy(stream, local)
		if err != nil {
			end()
		} else {
			_ = stream.CloseWrite()
		}
		done <- struct{}{}
	}()
	die := stream.GetDieCh()
	go func() {
		// While both directions are still open — including an idle SSE feed
		// between heartbeats — the pipe stays up regardless of how long it
		// has lived. Only an external teardown closes it early.
		select {
		case <-done:
		case <-die:
			end()
			return
		}
		// One direction ended: the other keeps the no-progress grace.
		select {
		case <-done:
		case <-die:
		case <-time.After(grace):
		}
		end()
	}()
}

// closeLeg drops the leg's connections: the control reference first, then the
// sockets themselves.
func (l *Leg) closeLeg() {
	l.mu.Lock()
	control := l.control
	l.control = nil
	l.mu.Unlock()
	// Release confirmed-publish waiters before the close handshake, which can
	// block for seconds waiting on an unresponsive peer's close echo.
	l.failPendingAcks()
	if control != nil {
		_ = control.Close(websocket.StatusCode(1000), "")
	}
}

// dialControl opens the control WebSocket with liveness hooks for pongs and
// the relay's pings. OnPingReceived returns true so coder/websocket still
// sends the automatic pong reply. Tunnels dial with l.dial and rely on smux
// keepalives instead.
func (l *Leg) dialControl(ctx context.Context, activity *controlActivity) (*websocket.Conn, *http.Response, error) {
	dialCtx, cancel := context.WithTimeout(ctx, l.handshake)
	defer cancel()
	header := http.Header{}
	header.Set("Authorization", "Bearer "+l.opts.Token)
	header.Set(relayproto.HeaderRelayID, l.opts.RelayID)
	header.Set(relayproto.HeaderVersion, "1")
	return websocket.Dial(dialCtx, trimURL(l.opts.URL)+relayproto.PathServer, &websocket.DialOptions{
		HTTPHeader:      header,
		Subprotocols:    []string{relayproto.Subprotocol},
		CompressionMode: websocket.CompressionDisabled,
		OnPongReceived:  func(_ context.Context, _ []byte) { activity.touch() },
		OnPingReceived: func(_ context.Context, _ []byte) bool {
			activity.touch()
			return true
		},
	})
}

// dial opens one relay WebSocket with the leg's credentials.
func (l *Leg) dial(ctx context.Context, path string) (*websocket.Conn, *http.Response, error) {
	dialCtx, cancel := context.WithTimeout(ctx, l.handshake)
	defer cancel()
	header := http.Header{}
	header.Set("Authorization", "Bearer "+l.opts.Token)
	header.Set(relayproto.HeaderRelayID, l.opts.RelayID)
	header.Set(relayproto.HeaderVersion, "1")
	return websocket.Dial(dialCtx, trimURL(l.opts.URL)+path, &websocket.DialOptions{
		HTTPHeader:      header,
		Subprotocols:    []string{relayproto.Subprotocol},
		CompressionMode: websocket.CompressionDisabled,
	})
}

func trimURL(raw string) string {
	if len(raw) > 0 && raw[len(raw)-1] == '/' {
		return raw[:len(raw)-1]
	}
	return raw
}

// smuxConfig builds the binding smux v2 configuration from the settings
// hello_ok dictates.
func smuxConfig(settings relayproto.SmuxSettings) *smux.Config {
	return &smux.Config{
		Version:           settings.Version,
		KeepAliveInterval: time.Duration(settings.KeepAliveIntervalMS) * time.Millisecond,
		KeepAliveTimeout:  time.Duration(settings.KeepAliveTimeoutMS) * time.Millisecond,
		MaxFrameSize:      settings.MaxFrameSize,
		MaxReceiveBuffer:  settings.MaxReceiveBuffer,
		MaxStreamBuffer:   settings.MaxStreamBuffer,
	}
}
