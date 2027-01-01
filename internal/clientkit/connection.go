package clientkit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/version"
	"github.com/ijkzen/artemis/protocol"
)

// State is the documented state of one server connection. The first six
// states describe a connection that works or is being established; the rest
// describe why it is not.
type State string

const (
	StateDisconnected     State = "disconnected"
	StateConnecting       State = "connecting"
	StateAuthenticating   State = "authenticating"
	StateSyncing          State = "syncing"
	StateLive             State = "live"
	StateDegraded         State = "degraded"
	StateUnauthorized     State = "unauthorized"
	StateIncompatible     State = "incompatible"
	StateTLSMismatch      State = "tls_mismatch"
	StateUnreachable      State = "unreachable"
	StateRelayDenied      State = "relay_denied"
	StateRelayUnreachable State = "relay_unreachable"
	StateServerOffline    State = "server_offline"
	StateSuspended        State = "suspended"
)

// Terminal reports whether the retry loop stops in this state. Authorization,
// protocol-version, certificate-pin, and relay-credential failures leave the
// connection parked until the app acts: Connect or Resume starts a new
// attempt, and nothing else does. Suspension waits for Resume.
//
// The remaining failure states — unreachable, relay unreachable, and server
// offline — are display states while the retry loop keeps running underneath.
func (s State) Terminal() bool {
	switch s {
	case StateUnauthorized, StateIncompatible, StateTLSMismatch, StateRelayDenied, StateSuspended:
		return true
	}
	return false
}

// DefaultLiveReset is how long a connection stays up before its next failure
// starts the backoff schedule over. Failures inside that window keep growing
// the schedule, so a server that refuses connections is approached with an
// increasingly patient cadence.
const DefaultLiveReset = time.Minute

// DefaultInitialSessionSyncTimeout is how long a connect attempt waits for
// all focused sessions to attach before going live without the stragglers.
const DefaultInitialSessionSyncTimeout = 20 * time.Second

// DefaultFastPathBuffer bounds the global feed's buffer during the initial
// sync: the documented global buffer size in events. Overflow drops the
// oldest events; the per-session ledger still covers every durable event, and
// transient events past the bound are lost by design.
const DefaultFastPathBuffer = 4096

// DefaultFastPathBufferBytes is the documented global buffer size in bytes.
// It bounds the buffered events' encoded size together with the count, so a
// stream of large events cannot grow the buffer past the documented 4 MiB.
const DefaultFastPathBufferBytes int64 = 4 << 20

// maxCommands bounds queued app commands so a slow attempt never blocks the
// app's calls for long.
const maxCommands = 64

// maxFeedReattachFailures bounds how many consecutive failed reattaches a
// global feed that was once up may hide behind the degraded state. A single
// drop is a blip the feed's own retry loop papers over while the durable
// ledgers keep flowing; repeated hard failures mean the server is gone, and
// the state must say so and let the whole connection reconnect instead of
// displaying "degraded" forever.
const maxFeedReattachFailures = 3

// SyncHooks receives what one connection learns, in delivery order per
// component. Every field is optional.
//
// The global feed is the fast path and the per-session durable log is the
// ledger, so an event can arrive through both OnEvent and OnSessionEvent:
// durable events apply idempotently by session and sequence, and transient
// events (which live delivery also carries on the log) idempotently by
// envelope ID. A snapshot supersedes everything delivered before it, and every
// delivery order the connection produces keeps that direction: the buffered
// fast path flushes before the workspace and summary lists are delivered, and
// each session's sync read precedes the ledger events that follow its
// watermark.
//
// Hooks run on several goroutines — the owner serializes state and list
// deliveries, the feed delivers its own events, and each session delivers its
// own — so hooks must not call back into the connection and must not block
// for long.
type SyncHooks struct {
	// OnState reports every state change, with the error that caused a
	// failure state. It runs on the owner goroutine.
	OnState func(from, to State, err error)
	// OnWorkspaces receives the workspace list read during the initial sync,
	// and again whenever the session list must be refreshed with it.
	OnWorkspaces func(ctx context.Context, list *protocol.WorkspaceList)
	// OnSummaries receives the session summary list read during the initial
	// sync, and again when a focused session turns out to be unknown.
	OnSummaries func(ctx context.Context, list *protocol.SessionList)
	// OnSync receives each focused session's sync read: the first one and
	// every one after a reconnect. Events committed while disconnected are
	// reflected in the new sync read rather than replayed.
	OnSync func(ctx context.Context, sync *protocol.SessionSync)
	// OnPermissions receives a focused session's pending permission requests,
	// fetched with its sync read because pending requests are memory-only.
	OnPermissions func(ctx context.Context, id protocol.ID, list *protocol.PermissionRequestList)
	// OnEvent receives the global feed's events: buffered during the initial
	// sync, live afterwards.
	OnEvent func(ctx context.Context, envelope protocol.EventEnvelope)
	// OnSessionEvent receives one focused session's ledger events, including
	// the log.synced control event that ends its replay.
	OnSessionEvent func(ctx context.Context, id protocol.ID, envelope protocol.EventEnvelope)
	// OnStale marks a session the connection stopped following: one that is
	// unknown to the server, or one whose durable version this build cannot
	// interpret. The session's state must be treated as stale.
	OnStale func(ctx context.Context, id protocol.ID, reason error)
}

// ConnectionConfig configures one server connection.
type ConnectionConfig struct {
	// Endpoint is the HTTPS base URL. It is ignored as a network address when
	// Transport is set, but is still used to build request URLs.
	Endpoint string
	// Tokens supplies the bearer token. Required.
	Tokens TokenSource
	// Pin is the SHA-256 digest of the server certificate. Required for a
	// direct connection; there is no insecure-TLS option.
	Pin [32]byte
	// Transport overrides the built-in pinned-TLS transport for relay and
	// in-process links. It must already present a trusted channel.
	Transport http.RoundTripper
	// Link names the connection path: managed, direct, or relay. Zero means
	// direct. It decides which unreachable state a transport failure reports.
	Link protocol.ServerLinkKind
	// UserAgent is sent with every request when non-empty.
	UserAgent string
	// ClientVersion is this build's version for the minimum-client check.
	// Empty uses the linked version.
	ClientVersion string
	// RequiredCapabilities must all be advertised in /meta. A missing one is
	// terminal.
	RequiredCapabilities []string
	// BackoffBase and BackoffMax bound the reconnect schedules of the connect
	// attempt, the global feed, and each session's log. Zero uses the
	// documented 500 milliseconds and 30 seconds.
	BackoffBase time.Duration
	BackoffMax  time.Duration
	// FastPathBuffer and FastPathBufferBytes bound the global feed's buffer
	// during the initial sync, in events and in encoded bytes. Zero uses the
	// documented desktop bounds: 4096 events and 4 MiB. The mobile client
	// passes its own, smaller bounds.
	FastPathBuffer      int
	FastPathBufferBytes int64
	// LiveReset is how long a connection stays up before its next failure
	// resets the schedule. Zero uses a minute.
	LiveReset time.Duration
	// HeartbeatTimeout fails a stream that sends nothing for this long. Zero
	// uses the documented 45 seconds.
	HeartbeatTimeout time.Duration
	// RequestTimeout bounds every non-stream request, including the /meta
	// handshake. Zero uses the documented 30 seconds.
	RequestTimeout time.Duration
	// InitialSessionSyncTimeout bounds how long a connect attempt waits for
	// focused sessions' first sync and ledger attach before going live.
	// Sessions that have not attached by then keep syncing in the background
	// under the lifetime, so one slow session cannot park the whole
	// connection in syncing or block later focus changes. Zero uses
	// DefaultInitialSessionSyncTimeout.
	InitialSessionSyncTimeout time.Duration
	// Classify, when set, maps a transport failure to a State before the
	// built-in classification runs. The relay link uses it to report
	// relay_denied for a refused ticket. Returning false falls through.
	Classify func(err error) (State, bool)
	// Hooks receives everything the connection learns.
	Hooks SyncHooks
}

// Connection owns one server connection: its pinned-TLS HTTP client, its
// documented state machine, and the connect-time sync. One connection per
// paired server; the app creates it with the registry's entry and an
// injected token source.
//
// Connect starts the machine. The attempt reads /meta first, checks the
// protocol major, the minimum client version, and the required capabilities,
// and only then issues authenticated calls. Transient failures retry on the
// backoff schedule; authorization, version, pin, and relay-denial failures
// park the connection in a terminal state until Connect or Resume is called
// again.
type Connection struct {
	cfg ConnectionConfig

	base                      string
	direct                    bool
	client                    *http.Client
	clientVersion             string
	heartbeat                 time.Duration
	requestTimeout            time.Duration
	initialSessionSyncTimeout time.Duration
	backoffBase               time.Duration
	backoffMax                time.Duration
	liveReset                 time.Duration
	schedule                  *Backoff
	fastPathCount             int
	fastPathBytes             int64

	mu            sync.Mutex
	refreshMu     sync.Mutex // serializes manual RefreshLists calls
	state         State
	stateErr      error
	meta          protocol.Meta
	caps          map[string]struct{}
	focus         []protocol.ID
	running       bool
	closed        bool
	gen           uint64
	epochCancel   context.CancelFunc
	epochCtx      context.Context
	watchers      map[protocol.ID]*sessionWatch
	feedBackoff   *Backoff
	feedUp        bool
	feedFailures  int
	feedBuffering bool
	feedBuf       *EventBuffer
	livedSince    time.Time
	hasLived      bool

	cmds     chan connCmd
	outcomes chan connOutcome
}

// sessionWatch is one focused session the connection follows.
type sessionWatch struct {
	cancel  context.CancelFunc
	backoff *Backoff
	up      bool
}

type connCmdKind uint8

const (
	cmdConnect connCmdKind = iota
	cmdSuspend
	cmdResume
	cmdCut
	cmdFocusChanged
	cmdClose
)

type connCmd struct {
	kind connCmdKind
}

type connOutcomeKind uint8

const (
	outcomeFeedAttached connOutcomeKind = iota
	outcomeFeedEnded
	outcomeSessionAttached
	outcomeSessionEnded
)

// connOutcome is one stream's report to the owner goroutine.
type connOutcome struct {
	kind connOutcomeKind
	gen  uint64
	id   protocol.ID
	err  error
}

// attemptResult is how one connect attempt ended.
type attemptResult struct {
	state      State
	err        error
	terminal   bool
	canceled   bool
	retryAfter time.Duration
}

// NewConnection validates cfg and returns a disconnected connection.
func NewConnection(cfg ConnectionConfig) (*Connection, error) {
	if cfg.Tokens == nil {
		return nil, fmt.Errorf("clientkit: ConnectionConfig.Tokens is required")
	}
	endpoint := trimEndpoint(cfg.Endpoint)

	var base http.RoundTripper
	direct := cfg.Transport == nil
	if direct {
		if endpoint == "" {
			return nil, fmt.Errorf("clientkit: ConnectionConfig.Endpoint is required without a transport")
		}
		parsed, err := url.Parse(endpoint)
		if err != nil {
			return nil, fmt.Errorf("clientkit: invalid endpoint: %w", err)
		}
		if parsed.Scheme != "https" {
			return nil, fmt.Errorf("clientkit: endpoint scheme must be https; there is no insecure-TLS option")
		}
		if parsed.Host == "" {
			return nil, fmt.Errorf("clientkit: endpoint has no host")
		}
		if parsed.User != nil {
			return nil, fmt.Errorf("clientkit: endpoint must not carry userinfo")
		}
		if parsed.RawQuery != "" || parsed.Fragment != "" {
			return nil, fmt.Errorf("clientkit: endpoint must not carry a query or fragment")
		}
		if cfg.Pin == ([32]byte{}) {
			return nil, fmt.Errorf("clientkit: ConnectionConfig.Pin is required for a direct connection")
		}
		base = PinnedHTTPClient(cfg.Pin).Transport
	} else {
		if endpoint == "" {
			endpoint = "http://artemis.in-process"
		}
		if _, err := url.Parse(endpoint); err != nil {
			return nil, fmt.Errorf("clientkit: invalid endpoint: %w", err)
		}
		base = cfg.Transport
	}

	clientVersion := cfg.ClientVersion
	if clientVersion == "" {
		clientVersion = version.Version
	}
	backoffBase, backoffMax := cfg.BackoffBase, cfg.BackoffMax
	if backoffBase <= 0 {
		backoffBase = DefaultBackoffBase
	}
	if backoffMax <= 0 {
		backoffMax = DefaultBackoffMax
	}
	liveReset := cfg.LiveReset
	if liveReset <= 0 {
		liveReset = DefaultLiveReset
	}
	heartbeat := cfg.HeartbeatTimeout
	if heartbeat <= 0 {
		heartbeat = DefaultHeartbeatTimeout
	}
	requestTimeout := cfg.RequestTimeout
	if requestTimeout <= 0 {
		requestTimeout = DefaultRequestTimeout
	}
	initialSessionSyncTimeout := cfg.InitialSessionSyncTimeout
	if initialSessionSyncTimeout <= 0 {
		initialSessionSyncTimeout = DefaultInitialSessionSyncTimeout
	}
	if cfg.Link == "" {
		cfg.Link = protocol.ServerLinkKindDirect
	}
	fastPathCount := cfg.FastPathBuffer
	if fastPathCount <= 0 {
		fastPathCount = DefaultFastPathBuffer
	}
	fastPathBytes := cfg.FastPathBufferBytes
	if fastPathBytes <= 0 {
		fastPathBytes = DefaultFastPathBufferBytes
	}
	client := &http.Client{
		Transport: &tokenTransport{
			base:      base,
			tokens:    cfg.Tokens,
			userAgent: cfg.UserAgent,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &Connection{
		cfg:                       cfg,
		base:                      endpoint,
		direct:                    direct,
		client:                    client,
		clientVersion:             clientVersion,
		heartbeat:                 heartbeat,
		requestTimeout:            requestTimeout,
		initialSessionSyncTimeout: initialSessionSyncTimeout,
		backoffBase:               backoffBase,
		backoffMax:                backoffMax,
		liveReset:                 liveReset,
		schedule:                  NewBackoff(backoffBase, backoffMax),
		fastPathCount:             fastPathCount,
		fastPathBytes:             fastPathBytes,
		state:                     StateDisconnected,
		watchers:                  map[protocol.ID]*sessionWatch{},
		cmds:                      make(chan connCmd, maxCommands),
		outcomes:                  make(chan connOutcome, maxCommands),
	}, nil
}

// Connect starts the machine. It is a no-op while the connection is being
// established, live, or degraded, and starts a new attempt from a terminal
// state or suspension. An attempt reads /meta before any authenticated call.
func (c *Connection) Connect() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrClosed
	}
	if !c.running {
		c.running = true
		go c.run()
	}
	c.mu.Unlock()
	c.cmds <- connCmd{kind: cmdConnect}
	return nil
}

// Close stops the machine and closes its streams. It is idempotent; hooks
// must not call it.
func (c *Connection) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	cancel := c.epochCancel
	running := c.running
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if running {
		c.cmds <- connCmd{kind: cmdClose}
	}
	c.client.CloseIdleConnections()
	return nil
}

// Suspend closes every stream and parks the connection until Resume. The
// platform calls it when the app is suspended.
func (c *Connection) Suspend() {
	c.mu.Lock()
	closed, running, cancel := c.closed, c.running, c.epochCancel
	c.mu.Unlock()
	if closed {
		return
	}
	if cancel != nil {
		// Unblock an in-flight attempt and its streams at once.
		cancel()
	}
	if !running {
		c.set(StateSuspended, nil)
		return
	}
	c.cmds <- connCmd{kind: cmdSuspend}
}

// Resume reconnects a suspended connection and syncs the focused sessions.
// Outside suspension it cuts the current backoff wait like foreground and
// network-online do.
func (c *Connection) Resume() {
	c.mu.Lock()
	closed, running := c.closed, c.running
	c.mu.Unlock()
	if closed || !running {
		return
	}
	c.cmds <- connCmd{kind: cmdResume}
}

// Foreground cuts the current backoff wait: the next reconnect attempt
// happens now instead of on the schedule.
func (c *Connection) Foreground() {
	c.cutWaits()
}

// NetworkOnline cuts the current backoff wait the way foreground does, after
// the platform reports the network back.
func (c *Connection) NetworkOnline() {
	c.cutWaits()
}

// SetFocus names the sessions to keep fully synchronized. They are synced and
// attached during the connect attempt; a focus change while live attaches the
// newly focused sessions and stops following the rest.
func (c *Connection) SetFocus(ids []protocol.ID) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.focus = append([]protocol.ID(nil), ids...)
	running := c.running
	c.mu.Unlock()
	if running {
		c.cmds <- connCmd{kind: cmdFocusChanged}
	}
}

// State is the machine's current state.
func (c *Connection) State() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

// Err is the error behind the current failure state, if any.
func (c *Connection) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stateErr
}

// Meta is the metadata read during the handshake. It is empty before it.
func (c *Connection) Meta() protocol.Meta {
	c.mu.Lock()
	defer c.mu.Unlock()
	meta := c.meta
	meta.Capabilities = append([]string(nil), c.meta.Capabilities...)
	return meta
}

// Has reports whether the server advertised the capability in /meta. Every
// optional endpoint is gated on it; a capability the server does not
// advertise is never called.
func (c *Connection) Has(capability string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.caps == nil {
		return false
	}
	_, ok := c.caps[capability]
	return ok
}

// Gate runs fn only when the server advertises the capability, so an endpoint
// behind an absent capability is never called. Otherwise it reports
// ErrCapabilityAbsent without invoking fn.
func (c *Connection) Gate(ctx context.Context, capability string, fn func(ctx context.Context) error) error {
	if !c.Has(capability) {
		return ErrCapabilityAbsent
	}
	if fn == nil {
		return nil
	}
	return fn(ctx)
}

// cutWaits wakes every backoff wait the connection owns, and is what
// foreground, resume, and network-online share.
func (c *Connection) cutWaits() {
	c.mu.Lock()
	running, feed := c.running, c.feedBackoff
	watchers := make([]*Backoff, 0, len(c.watchers))
	for _, watch := range c.watchers {
		if watch != nil && watch.backoff != nil {
			watchers = append(watchers, watch.backoff)
		}
	}
	c.mu.Unlock()
	if !running {
		return
	}
	for _, backoff := range watchers {
		backoff.Cut()
	}
	if feed != nil {
		feed.Cut()
	}
	select {
	case c.cmds <- connCmd{kind: cmdCut}:
	default:
		// A cut is best-effort; a full command queue means the owner is
		// about to drain it.
	}
}

// set records a state change. The owner goroutine is the only writer while it
// runs; before it runs, the app's own calls are the only writers.
func (c *Connection) set(state State, err error) {
	c.mu.Lock()
	changed := c.state != state
	from := c.state
	c.state = state
	c.stateErr = err
	c.mu.Unlock()
	if changed {
		if hook := c.cfg.Hooks.OnState; hook != nil {
			hook(from, state, err)
		}
	}
}

// storeMeta records the handshake result and the capability set every gate
// reads.
func (c *Connection) storeMeta(meta *protocol.Meta) {
	caps := make(map[string]struct{}, len(meta.Capabilities))
	for _, capability := range meta.Capabilities {
		caps[capability] = struct{}{}
	}
	c.mu.Lock()
	c.meta = *meta
	c.caps = caps
	c.mu.Unlock()
}

// focusList copies the focused session IDs.
func (c *Connection) focusList() []protocol.ID {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]protocol.ID(nil), c.focus...)
}

// beginEpoch starts the lifetime that owns one attempt and its streams, and
// ends any lifetime still running: its streams stop at once, so two
// lifetimes never deliver at the same time. Cancelling the returned context
// ends every stream it created.
func (c *Connection) beginEpoch() (context.Context, uint64) {
	c.mu.Lock()
	cancel := c.epochCancel
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	// The previous lifetime's bookkeeping goes with it; its goroutines end
	// by their own cancelled contexts and deliver nothing further.
	c.clearStreams()

	ctx, cancelNew := context.WithCancel(context.Background())
	c.mu.Lock()
	c.gen++
	gen := c.gen
	c.epochCancel = cancelNew
	c.epochCtx = ctx
	c.mu.Unlock()
	return ctx, gen
}

func (c *Connection) cancelEpoch() {
	c.mu.Lock()
	cancel := c.epochCancel
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// epoch is the context of the running lifetime, or nil.
func (c *Connection) epoch() context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.epochCtx
}

// currentGen is the generation every stream must report under.
func (c *Connection) currentGen() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gen
}

// clearStreams cancels and forgets every stream of the running lifetime.
func (c *Connection) clearStreams() {
	c.mu.Lock()
	cancel := c.epochCancel
	for _, watch := range c.watchers {
		if watch != nil && watch.cancel != nil {
			watch.cancel()
		}
	}
	c.watchers = map[protocol.ID]*sessionWatch{}
	c.feedBackoff = nil
	c.feedUp = false
	c.feedBuffering = false
	c.feedBuf = nil
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// dropWatcher cancels and forgets one session's stream.
func (c *Connection) dropWatcher(id protocol.ID) {
	c.mu.Lock()
	watch := c.watchers[id]
	delete(c.watchers, id)
	c.mu.Unlock()
	if watch != nil && watch.cancel != nil {
		watch.cancel()
	}
}

// run is the owner goroutine. It serializes every state change, every list
// delivery, and the connect attempts, and reacts to stream outcomes and app
// commands between them.
func (c *Connection) run() {
	timer := time.NewTimer(time.Hour)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	defer timer.Stop()
	pending := false
	attemptNow := false
	for {
		if attemptNow {
			attemptNow = false
			// This attempt supersedes whatever retry was pending: a success
			// or a terminal park must not leave a stale tick behind, and a
			// tick must never outlive the failure it was scheduled for.
			if pending {
				stopTimer(timer)
				pending = false
			}
			if res := c.runAttempt(); res.retried {
				pending = true
				timer.Reset(res.delay)
			}
		}
		select {
		case cmd := <-c.cmds:
			switch cmd.kind {
			case cmdClose:
				c.cancelEpoch()
				c.clearStreams()
				c.set(StateDisconnected, nil)
				return
			case cmdSuspend:
				c.cancelEpoch()
				if pending {
					stopTimer(timer)
					pending = false
				}
				c.clearStreams()
				c.set(StateSuspended, nil)
			case cmdResume:
				if c.State() == StateSuspended {
					c.set(StateDisconnected, nil)
					attemptNow = true
				} else {
					c.cutWaits()
					if pending {
						stopTimer(timer)
						pending = false
						attemptNow = true
					}
				}
			case cmdConnect:
				switch c.State() {
				case StateConnecting, StateAuthenticating, StateSyncing, StateLive, StateDegraded:
					// Already being established or running.
				case StateSuspended:
					c.set(StateDisconnected, nil)
					attemptNow = true
				default:
					attemptNow = true
				}
			case cmdCut:
				c.cutWaits()
				if pending {
					stopTimer(timer)
					pending = false
					attemptNow = true
				}
			case cmdFocusChanged:
				c.applyFocusDiff()
			}
		case oc := <-c.outcomes:
			if oc.gen != c.currentGen() {
				continue // a stream of an ended lifetime
			}
			// A stream that failed terminally while the connection was up
			// parks the whole connection; a feed that gave up reconnecting
			// ends the attempt and retries the whole connection on the
			// schedule.
			if fail := c.absorb(oc); fail != nil {
				c.cancelEpoch()
				c.clearStreams()
				c.set(fail.state, fail.err)
				if fail.terminal {
					continue
				}
				if pending {
					stopTimer(timer)
				}
				pending = true
				timer.Reset(c.nextRetryDelay(*fail))
			}
		case <-timer.C:
			pending = false
			// A stale tick must not start an attempt while the machine is
			// being established, running, or parked.
			switch c.State() {
			case StateConnecting, StateAuthenticating, StateSyncing, StateLive, StateDegraded, StateSuspended:
			default:
				attemptNow = true
			}
		}
	}
}

// retryPlan is what runAttempt tells the owner loop to schedule.
type retryPlan struct {
	retried bool
	delay   time.Duration
}

// runAttempt performs one connect attempt. On success the machine is live and
// its streams keep running under the same lifetime until suspend, close, or a
// later failure tears them down; on a transient failure the attempt's streams
// are torn down and a retry is scheduled; on a terminal failure the machine
// parks.
func (c *Connection) runAttempt() retryPlan {
	if c.State() == StateSuspended {
		return retryPlan{}
	}
	ctx, _ := c.beginEpoch()

	res := c.attempt(ctx)
	if res.canceled {
		// Suspend or Close cancelled the lifetime; their commands set the
		// state.
		return retryPlan{}
	}
	if res.state == "" {
		c.mu.Lock()
		c.livedSince = time.Now()
		c.hasLived = true
		c.mu.Unlock()
		return retryPlan{}
	}

	// The attempt's streams belong to the failed lifetime; tear them down.
	c.cancelEpoch()
	c.clearStreams()
	c.set(res.state, res.err)
	if res.terminal {
		return retryPlan{}
	}

	// A connection that lived long enough starts over from the first delay;
	// once it fails, the "lived" window closes until the next success.
	return retryPlan{retried: true, delay: c.nextRetryDelay(res)}
}

// nextRetryDelay computes how long the owner waits before the next attempt
// after a non-terminal failure. A connection that stayed up past LiveReset
// starts the schedule over, so an occasional blip never grows the delay.
func (c *Connection) nextRetryDelay(res attemptResult) time.Duration {
	c.mu.Lock()
	reset := c.hasLived && time.Since(c.livedSince) >= c.liveReset
	c.hasLived = false
	c.mu.Unlock()
	if reset {
		c.schedule.Reset()
	}
	return c.schedule.NextAfter(res.retryAfter)
}

// attempt runs the documented connect sequence: /meta, capability and version
// checks, the first authenticated call, then the sync — buffer the global
// feed, read the workspaces and session summaries, and sync and attach every
// focused session from its watermark.
func (c *Connection) attempt(ctx context.Context) attemptResult {
	gen := c.currentGen()

	c.set(StateConnecting, nil)
	meta, err := c.fetchMeta(ctx)
	if ctx.Err() != nil {
		return attemptResult{canceled: true}
	}
	if err != nil {
		return c.failure(err)
	}
	if err := c.validateMeta(meta); err != nil {
		return c.failure(err)
	}
	c.storeMeta(meta)

	// The global feed is an authenticated call, so its first attach doubles
	// as the token check.
	c.set(StateAuthenticating, nil)
	c.startFeed(gen, ctx)
	ok, feedFailure := c.awaitFeedAttach(ctx, gen)
	if !ok {
		if ctx.Err() != nil {
			return attemptResult{canceled: true}
		}
		if feedFailure.state == "" {
			// The lifetime ended without a report.
			return attemptResult{canceled: true}
		}
		return feedFailure
	}
	c.set(StateSyncing, nil)
	workspaces, err := c.fetchWorkspaces(ctx)
	if ctx.Err() != nil {
		return attemptResult{canceled: true}
	}
	if err != nil {
		return c.failure(err)
	}

	summaries, err := c.fetchSessions(ctx)
	if ctx.Err() != nil {
		return attemptResult{canceled: true}
	}
	if err != nil {
		return c.failure(err)
	}

	// Everything the feed buffered before the lists is delivered first: a
	// snapshot supersedes the events before it, never the other way around.
	// The feed stays buffered through both reads so an event arriving while
	// the lists load still lands before them.
	c.flushFeed()
	c.deliverWorkspaces(workspaces)
	c.deliverSummaries(summaries)

	awaiting := make(map[protocol.ID]struct{}, len(c.focusList()))
	for _, id := range c.focusList() {
		c.spawnSession(gen, ctx, id)
		awaiting[id] = struct{}{}
	}
	if len(awaiting) > 0 {
		timer := time.NewTimer(c.initialSessionSyncTimeout)
		defer timer.Stop()
	waitSessions:
		for len(awaiting) > 0 {
			select {
			case oc := <-c.outcomes:
				if oc.gen != gen {
					continue
				}
				if fail := c.absorb(oc); fail != nil {
					return *fail
				}
				if oc.kind == outcomeSessionAttached || oc.kind == outcomeSessionEnded {
					delete(awaiting, oc.id)
				}
			case <-timer.C:
				// A session still failing or slow to sync keeps its own retry
				// loop under this lifetime and reports OnSync when it lands.
				// The connection goes live now so focus changes and other
				// sessions are not held behind one straggler.
				break waitSessions
			case <-ctx.Done():
				return attemptResult{canceled: true}
			}
		}
	}
	c.set(StateLive, nil)
	return attemptResult{}
}

// awaitFeedAttach waits for the feed's first attach. It reports whether the
// feed attached, and on failure the attempt result the connection must stop
// for.
func (c *Connection) awaitFeedAttach(ctx context.Context, gen uint64) (bool, attemptResult) {
	for {
		select {
		case oc := <-c.outcomes:
			if oc.gen != gen {
				continue
			}
			fail := c.absorb(oc)
			if oc.kind == outcomeFeedAttached {
				return true, attemptResult{}
			}
			if fail != nil {
				return false, *fail
			}
		case <-ctx.Done():
			return false, attemptResult{}
		}
	}
}

// failure classifies an attempt error into its attempt result.
func (c *Connection) failure(err error) attemptResult {
	state, terminal, retryAfter := classifyFailure(err, c.cfg.Link, c.cfg.Classify)
	return attemptResult{state: state, err: err, terminal: terminal, retryAfter: retryAfter}
}

// absorb processes one stream outcome. It returns an attempt result only when
// the connection must stop for a terminal failure or an unusable feed.
func (c *Connection) absorb(oc connOutcome) *attemptResult {
	switch oc.kind {
	case outcomeFeedAttached:
		c.mu.Lock()
		c.feedUp = true
		c.feedFailures = 0
		c.mu.Unlock()
		c.recompute()
	case outcomeFeedEnded:
		if errors.Is(oc.err, context.Canceled) {
			return nil
		}
		c.mu.Lock()
		wasUp := c.feedUp
		c.feedUp = false
		if wasUp {
			c.feedFailures++
		}
		failures := c.feedFailures
		c.mu.Unlock()
		state, terminal, retryAfter := classifyFailure(oc.err, c.cfg.Link, c.cfg.Classify)
		if terminal {
			return &attemptResult{state: state, err: oc.err, terminal: true}
		}
		if !wasUp {
			// The first attach of this attempt never happened, and the feed
			// goroutine has stopped; the attempt cannot go live without it.
			return &attemptResult{state: state, err: oc.err, retryAfter: retryAfter}
		}
		if failures >= maxFeedReattachFailures {
			// The fast path kept failing: the server is not merely
			// hiccuping. End the attempt so the connection reports the
			// failure and reconnects as a whole, instead of leaving the
			// machine degraded against a server that is gone.
			return &attemptResult{state: state, err: oc.err, retryAfter: retryAfter}
		}
		c.recompute() // degraded: the feed's retry loop is working on it
	case outcomeSessionAttached:
		c.mu.Lock()
		if watch := c.watchers[oc.id]; watch != nil {
			watch.up = true
		}
		c.mu.Unlock()
		c.recompute()
	case outcomeSessionEnded:
		return c.sessionEnded(oc)
	}
	return nil
}

// sessionEnded reacts to a focused session's ledger ending. A session the
// connection cannot follow safely is marked stale; a revoked token parks the
// connection.
func (c *Connection) sessionEnded(oc connOutcome) *attemptResult {
	c.dropWatcher(oc.id)
	if oc.err == nil || errors.Is(oc.err, context.Canceled) {
		// A clean end (the session's own deleted event) already reached the
		// hooks; only the watcher bookkeeping needed closing.
		return nil
	}
	var unknown *UnknownEventVersionError
	if errors.As(oc.err, &unknown) {
		c.deliverStale(oc.id, oc.err)
		return nil
	}
	if errors.Is(oc.err, ErrMalformedEvent) {
		c.deliverStale(oc.id, oc.err)
		return nil
	}
	var api *APIError
	if errors.As(oc.err, &api) {
		switch api.Status {
		case http.StatusNotFound:
			// An unknown session makes the summary list stale.
			c.deliverStale(oc.id, oc.err)
			c.refetchSummaries()
			return nil
		case http.StatusUnauthorized, http.StatusForbidden:
			return &attemptResult{state: StateUnauthorized, err: oc.err, terminal: true}
		case http.StatusUpgradeRequired:
			return &attemptResult{state: StateIncompatible, err: oc.err, terminal: true}
		}
	}
	var relayErr *RelayError
	if errors.As(oc.err, &relayErr) {
		// A revoked or spent relay ticket parks the whole connection in
		// relay_denied rather than marking one session stale and retrying.
		if state, terminal, _ := classifyFailure(oc.err, c.cfg.Link, c.cfg.Classify); terminal {
			return &attemptResult{state: state, err: oc.err, terminal: true}
		}
	}
	// Anything else means the session cannot be followed safely from here.
	c.deliverStale(oc.id, oc.err)
	return nil
}

// refetchSummaries refreshes the session list after a focused session turned
// out to be unknown. A transient failure leaves the list as it is; the next
// reconnect refetches it anyway. A terminal failure parks the connection.
func (c *Connection) refetchSummaries() {
	ctx := c.epoch()
	if ctx == nil || ctx.Err() != nil {
		return
	}
	list, err := c.fetchSessions(ctx)
	if err != nil {
		if res := c.failure(err); res.terminal {
			c.cancelEpoch()
			c.clearStreams()
			c.set(res.state, res.err)
		}
		return
	}
	c.deliverSummaries(list)
}

// recompute moves the machine between live and degraded while it is up. The
// connection is live when the global feed and every focused session's ledger
// are attached, and degraded while any of them is not.
func (c *Connection) recompute() {
	c.mu.Lock()
	if c.state != StateLive && c.state != StateDegraded {
		c.mu.Unlock()
		return
	}
	up := c.feedUp
	if up {
		for _, watch := range c.watchers {
			if watch == nil || !watch.up {
				up = false
				break
			}
		}
	}
	want := StateDegraded
	if up {
		want = StateLive
	}
	changed := c.state != want
	from := c.state
	if changed {
		c.state = want
		c.stateErr = nil
	}
	c.mu.Unlock()
	if changed {
		if hook := c.cfg.Hooks.OnState; hook != nil {
			hook(from, want, nil)
		}
	}
}

// deliverWorkspaces hands the workspace list to the hook.
func (c *Connection) deliverWorkspaces(list *protocol.WorkspaceList) {
	if hook := c.cfg.Hooks.OnWorkspaces; hook != nil && list != nil {
		if ctx := c.epoch(); ctx != nil {
			hook(ctx, list)
		}
	}
}

// deliverSummaries hands the session summary list to the hook.
func (c *Connection) deliverSummaries(list *protocol.SessionList) {
	if hook := c.cfg.Hooks.OnSummaries; hook != nil && list != nil {
		if ctx := c.epoch(); ctx != nil {
			hook(ctx, list)
		}
	}
}

// deliverStale marks a session stale on the hook.
func (c *Connection) deliverStale(id protocol.ID, reason error) {
	if hook := c.cfg.Hooks.OnStale; hook != nil {
		if ctx := c.epoch(); ctx != nil {
			hook(ctx, id, reason)
		}
	}
}

// applyFocusDiff attaches newly focused sessions and stops following the rest
// while the connection is up. Focus changes during an attempt take effect on
// the next attempt.
func (c *Connection) applyFocusDiff() {
	c.mu.Lock()
	state := c.state
	if state != StateLive && state != StateDegraded {
		c.mu.Unlock()
		return
	}
	focus := append([]protocol.ID(nil), c.focus...)
	gen := c.gen
	epoch := c.epochCtx
	watched := make(map[protocol.ID]*sessionWatch, len(c.watchers))
	for id, watch := range c.watchers {
		watched[id] = watch
	}
	c.mu.Unlock()
	if epoch == nil {
		return
	}

	kept := make(map[protocol.ID]struct{}, len(focus))
	for _, id := range focus {
		kept[id] = struct{}{}
		if _, ok := watched[id]; !ok {
			c.spawnSession(gen, epoch, id)
		}
	}
	for id := range watched {
		if _, ok := kept[id]; !ok {
			c.dropWatcher(id)
		}
	}
}

// startFeed opens the global feed in buffering mode.
func (c *Connection) startFeed(gen uint64, epochCtx context.Context) {
	backoff := NewBackoff(c.backoffBase, c.backoffMax)
	c.mu.Lock()
	c.feedBackoff = backoff
	c.feedUp = false
	c.feedFailures = 0
	c.feedBuffering = true
	c.feedBuf = NewEventBuffer(c.fastPathCount, c.fastPathBytes)
	c.mu.Unlock()
	go c.runFeed(gen, epochCtx, backoff)
}

// feedPath is the volatile global feed.
const feedPath = "/api/v1/events"

// runFeed follows the global feed for one lifetime: attach, deliver, and on
// any drop retry with its own schedule until the lifetime ends. The first
// attach failure belongs to the attempt in flight; after the first attach the
// goroutine owns its retries and the connection is degraded while they run. A
// stream that stayed attached a while was healthy, so its next retry starts
// over from the first delay.
func (c *Connection) runFeed(gen uint64, epochCtx context.Context, backoff *Backoff) {
	hook := c.cfg.Hooks.OnEvent
	classify := c.cfg.Classify
	link := c.cfg.Link
	first := true
	var attached time.Time
	for {
		if epochCtx.Err() != nil {
			return
		}
		stream, err := c.openStream(epochCtx, feedPath)
		if err != nil {
			if epochCtx.Err() != nil {
				return
			}
			c.outcomes <- connOutcome{kind: outcomeFeedEnded, gen: gen, err: err}
			if first {
				// The attempt in flight owns this failure.
				return
			}
			if !attached.IsZero() && time.Since(attached) >= backoff.Base() {
				backoff.Reset()
			}
			attached = time.Time{}
			_, terminal, retryAfter := classifyFailure(err, link, classify)
			if terminal {
				return // the owner parks the connection
			}
			if !backoff.Wait(epochCtx, backoff.NextAfter(retryAfter)) && epochCtx.Err() != nil {
				return
			}
			continue
		}
		first = false
		attached = time.Now()
		c.outcomes <- connOutcome{kind: outcomeFeedAttached, gen: gen}
		for {
			envelope, nextErr := stream.Next()
			if nextErr != nil {
				_ = stream.Close()
				if epochCtx.Err() != nil {
					return
				}
				c.outcomes <- connOutcome{kind: outcomeFeedEnded, gen: gen, err: nextErr}
				_, terminal, retryAfter := classifyFailure(nextErr, link, classify)
				if terminal {
					return
				}
				if !backoff.Wait(epochCtx, backoff.NextAfter(retryAfter)) && epochCtx.Err() != nil {
					return
				}
				break
			}
			if epochCtx.Err() != nil {
				_ = stream.Close()
				return
			}
			c.deliverFeedEvent(gen, epochCtx, envelope, hook)
		}
	}
}

// deliverFeedEvent buffers the event while the initial sync runs, or delivers
// it live. The decision and the buffer append happen under one lock, so an
// event is either in the buffer the owner flushes or delivered live — never
// lost between the two. An event from an ended lifetime does neither. The
// buffer holds at most the configured number of events and encoded bytes:
// past either bound the oldest events drop, since the per-session ledger
// still covers every durable event.
func (c *Connection) deliverFeedEvent(gen uint64, epochCtx context.Context, envelope protocol.EventEnvelope, hook func(context.Context, protocol.EventEnvelope)) {
	c.mu.Lock()
	stale := gen != c.gen
	buffering := !stale && c.feedBuffering
	if buffering {
		c.feedBuf.Add(envelope)
	}
	c.mu.Unlock()
	if !stale && !buffering && hook != nil {
		hook(epochCtx, envelope)
	}
}

// flushFeed hands the buffered fast-path events to the hook and switches the
// feed to live delivery.
func (c *Connection) flushFeed() {
	c.mu.Lock()
	c.feedBuffering = false
	buffered := c.feedBuf
	c.feedBuf = nil
	ctx := c.epochCtx
	c.mu.Unlock()
	hook := c.cfg.Hooks.OnEvent
	if hook != nil && ctx != nil && buffered != nil {
		buffered.Each(func(envelope protocol.EventEnvelope) {
			hook(ctx, envelope)
		})
	}
}

// spawnSession starts one focused session's ledger for the lifetime.
func (c *Connection) spawnSession(gen uint64, epochCtx context.Context, id protocol.ID) {
	watchCtx, cancel := context.WithCancel(epochCtx)
	backoff := NewBackoff(c.backoffBase, c.backoffMax)
	watch := &sessionWatch{cancel: cancel, backoff: backoff}
	c.mu.Lock()
	c.watchers[id] = watch
	c.mu.Unlock()
	go c.watchSession(gen, watchCtx, id, backoff)
}

// watchSession follows one focused session: sync read, attach the durable log
// from its watermark, and after any drop a fresh sync read and attach. It
// delivers events until the session is deleted, its versions become unknown,
// or the lifetime ends.
func (c *Connection) watchSession(gen uint64, watchCtx context.Context, id protocol.ID, backoff *Backoff) {
	hooks := c.cfg.Hooks
	watcher := &Watcher{
		Sync: func(ctx context.Context) (*protocol.SessionSync, error) {
			sync, err := c.fetchSessionSync(ctx, id)
			if err != nil {
				return nil, err
			}
			if ctx.Err() != nil {
				// The lifetime ended while the read was in flight; nothing
				// of it may reach the hooks.
				return nil, ctx.Err()
			}
			if hooks.OnSync != nil {
				hooks.OnSync(ctx, sync)
			}
			// Pending permission requests are part of the sync snapshot the
			// spec defines — session, inbox, pending permissions, pending
			// questions, and watermark — but the wire carries them on their
			// own endpoint, so every sync read refetches them.
			permissions, err := c.fetchPermissions(ctx, id)
			if err != nil {
				return nil, err
			}
			if hooks.OnPermissions != nil {
				hooks.OnPermissions(ctx, id, permissions)
			}
			return sync, nil
		},
		OpenStream: func(ctx context.Context, after int64) (*EventStream, error) {
			return c.openStream(ctx, sessionLogPath(id, after, true))
		},
		Backoff: backoff,
	}

	attached := false
	var endErr error
	for envelope, err := range watcher.Watch(watchCtx) {
		if err != nil {
			if watchCtx.Err() != nil {
				endErr = nil // the lifetime ended; nothing to report
				break
			}
			endErr = err
			break
		}
		if !c.isCurrent(gen) {
			// The lifetime ended; stop following so a replaced session's
			// ledger never delivers again.
			break
		}
		if !attached {
			attached = true
			c.outcomes <- connOutcome{kind: outcomeSessionAttached, gen: gen, id: id}
		}
		if hooks.OnSessionEvent != nil {
			hooks.OnSessionEvent(watchCtx, id, envelope)
		}
	}
	if watchCtx.Err() == nil {
		// Clean ends report too: a watch that ended on session.deleted must
		// still leave c.watchers (so refocusing spawns a fresh watch) and must
		// release an attempt waiting for this session's attach.
		c.outcomes <- connOutcome{kind: outcomeSessionEnded, gen: gen, id: id, err: endErr}
	}
}

// isCurrent reports whether gen is the running lifetime's generation.
func (c *Connection) isCurrent(gen uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return gen == c.gen
}

// stopTimer stops a timer and drains a pending tick.
func stopTimer(timer *time.Timer) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
}

// ErrClosed reports use of a connection after Close.
var ErrClosed = errors.New("clientkit: connection is closed")
