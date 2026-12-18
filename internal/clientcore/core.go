package clientcore

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// Errors the core reports to its callers.
var (
	// ErrServerAttached reports attaching a server that is already attached.
	ErrServerAttached = errors.New("clientcore: the server is already attached")
	// ErrServerBound reports attaching a server past the documented live-server
	// bound.
	ErrServerBound = errors.New("clientcore: the live-server bound is reached")
	// ErrFocusBound reports focusing more sessions than the documented
	// focused-session bound allows.
	ErrFocusBound = errors.New("clientcore: the focused-session bound is reached")
	// ErrUnknownServer reports an operation on a server that is not attached.
	ErrUnknownServer = errors.New("clientcore: the server is not attached")
	// ErrPTYDisabled reports PTY replay storage on the mobile profile, which
	// keeps no PTY rings.
	ErrPTYDisabled = errors.New("clientcore: PTY replay is disabled")
	// ErrPromptInFlight reports a prompt send whose idempotent inbox ID is
	// already being posted. A retry must reuse the same ID, not a second one.
	ErrPromptInFlight = errors.New("clientcore: a prompt with that inbox ID is already in flight")
	// ErrReplyInFlight reports a double submit of one permission or question
	// reply. The first reply is still the only one in flight.
	ErrReplyInFlight = errors.New("clientcore: a reply for that ask is already in flight")
	// ErrAskNotPending reports replying to an ask the projection no longer
	// carries.
	ErrAskNotPending = errors.New("clientcore: the ask is not pending")
	// ErrInvalidDecision reports a permission reply without one of the three
	// documented decisions. There is no auto-approve path: a decision is
	// mandatory.
	ErrInvalidDecision = errors.New("clientcore: the decision must be once, always, or reject")
	// ErrInterruptInFlight reports an interrupt that is already being posted
	// for the session. The first one is still the only one in flight.
	ErrInterruptInFlight = errors.New("clientcore: an interrupt is already in flight")
)

// DeviceIdentity names the paired device this client is on one server and
// the facts it reports about itself: the ID the server enrolled at the
// pairing and the metadata the device list shows. The zero value pairs no
// device — the managed local server and a manually added entry — and
// reports nothing.
type DeviceIdentity struct {
	ID   string
	Info func() clientkit.DeviceInfo
}

// CoreConfig configures the core.
type CoreConfig struct {
	// Limits are the documented bounds. Zero fields fall back to the
	// documented desktop defaults.
	Limits Limits
	// Now is the clock intent timestamps use. Nil uses the system clock.
	Now func() time.Time
}

// Core is the one memory-only client core per app, shared by the desktop and
// the mobile shell. It owns one attached server connection at a time per
// registry entry, projects each focused session from sync reads and events,
// carries the three optimistic overlays, and collects the attention intents
// every UI consumes.
//
// The server is the only source of truth. The core persists nothing here:
// the registry, the token store, and the navigation save state live in their
// own files, and no conversation, draft, or scroll position ever reaches
// this package's durable state.
type Core struct {
	limits Limits
	now    func() time.Time

	// mu guards the core-level state below. Server-store mutations take
	// ServerCore.mu first and may take mu second for attention; nothing takes
	// mu and then a ServerCore's mu.
	mu         sync.Mutex
	servers    map[string]*ServerCore
	order      []string // attach order, mirroring servers
	foreground bool
	attention  attentionLog
	cache      cacheStore
	ptys       ptyStore

	revision atomic.Uint64
	subs     map[chan struct{}]struct{}
}

// NewCore returns an empty core.
func NewCore(cfg CoreConfig) *Core {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Core{
		limits:  cfg.Limits.fill(),
		now:     now,
		servers: map[string]*ServerCore{},
		subs:    map[chan struct{}]struct{}{},
	}
}

// Attach wires one server connection into the core. The core replaces the
// Attach attaches one server with no device identity: the managed local
// server and a manually added entry report nothing about themselves. The
// caller drives the connection's lifecycle: Connect, Suspend, Resume, and
// Close are the app's calls.
//
// The live-server bound applies: attaching past it fails with ErrServerBound.
func (c *Core) Attach(serverID string, cfg clientkit.ConnectionConfig) (*ServerCore, error) {
	return c.attach(serverID, cfg, DeviceIdentity{})
}

// AttachDevice attaches one server and pairs it with the device identity
// its registry entry carries. The identity rides the attach, not a later
// setter: the connection can go live the moment Connect is called, and the
// live transition is what reports the device's facts.
func (c *Core) AttachDevice(serverID string, cfg clientkit.ConnectionConfig, device DeviceIdentity) (*ServerCore, error) {
	return c.attach(serverID, cfg, device)
}

// attach is the shared attach path. It wires the hooks with its own
// delivery wiring, builds the connection, and returns the handle that
// exposes the projections, the overlays, and the connection itself.
//
// The live-server bound applies: attaching past it fails with ErrServerBound.
func (c *Core) attach(serverID string, cfg clientkit.ConnectionConfig, device DeviceIdentity) (*ServerCore, error) {
	if serverID == "" {
		return nil, fmt.Errorf("clientcore: the server ID is required")
	}
	c.mu.Lock()
	if _, ok := c.servers[serverID]; ok {
		c.mu.Unlock()
		return nil, ErrServerAttached
	}
	if len(c.servers) >= c.limits.LiveServers {
		c.mu.Unlock()
		return nil, ErrServerBound
	}
	server := newServerCore(c, serverID)
	server.device = device
	c.servers[serverID] = server
	c.mu.Unlock()

	cfg.Hooks = clientkit.SyncHooks{
		OnState:        server.hookState,
		OnWorkspaces:   server.hookWorkspaces,
		OnSummaries:    server.hookSummaries,
		OnSync:         server.hookSync,
		OnPermissions:  server.hookPermissions,
		OnEvent:        server.hookEvent,
		OnSessionEvent: server.hookSessionEvent,
		OnStale:        server.hookStale,
	}
	conn, err := clientkit.NewConnection(cfg)
	if err != nil {
		c.mu.Lock()
		delete(c.servers, serverID)
		c.removeOrderLocked(serverID)
		c.mu.Unlock()
		return nil, fmt.Errorf("clientcore: attach %s: %w", serverID, err)
	}
	server.start(conn)
	c.mu.Lock()
	c.order = append(c.order, serverID)
	c.mu.Unlock()
	c.changed()
	return server, nil
}

// Detach stops and forgets one attached server: its connection closes, its
// projections drop, and its attention intents go with it.
func (c *Core) Detach(serverID string) {
	c.mu.Lock()
	server, ok := c.servers[serverID]
	if ok {
		delete(c.servers, serverID)
		c.removeOrderLocked(serverID)
	}
	c.mu.Unlock()
	if !ok {
		return
	}
	server.stop()
	c.mu.Lock()
	c.attention.clearServer(serverID)
	c.ptys.dropServer(serverID)
	c.mu.Unlock()
	c.changed()
}

// Servers lists the attached server IDs in attach order.
func (c *Core) Servers() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.order...)
}

// removeOrderLocked drops one server from the attach-order list. It runs
// with mu held.
func (c *Core) removeOrderLocked(serverID string) {
	kept := c.order[:0]
	for _, id := range c.order {
		if id != serverID {
			kept = append(kept, id)
		}
	}
	c.order = kept
}

// Server returns one attached handle.
func (c *Core) Server(serverID string) (*ServerCore, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	server, ok := c.servers[serverID]
	if !ok {
		return nil, ErrUnknownServer
	}
	return server, nil
}

// SetForeground records whether the app is foreground. Attention intents for
// focused sessions never fire while it is; the check happens at the moment
// each intent would fire.
func (c *Core) SetForeground(foreground bool) {
	c.mu.Lock()
	c.foreground = foreground
	c.mu.Unlock()
	c.changed()
}

// Foreground reports the last foreground flag the shell set.
func (c *Core) Foreground() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.foreground
}

// Attention copies the live intents, oldest first.
func (c *Core) Attention() []AttentionIntent {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]AttentionIntent(nil), c.attention.intents...)
}

// MarkAttentionSeen drops every intent for one server and session, the way
// the user opening that session does.
func (c *Core) MarkAttentionSeen(serverID string, session protocol.ID) {
	c.mu.Lock()
	before := len(c.attention.intents)
	c.attention.clear(serverID, session)
	changed := len(c.attention.intents) != before
	if changed {
		c.changedLocked()
	}
	c.mu.Unlock()
}

// Revision is the store's revision counter. It advances with every mutation
// any subscriber can observe.
func (c *Core) Revision() uint64 { return c.revision.Load() }

// Subscribe returns a change signal channel and its cancel function. The
// signal is coalesced: bursts of mutations produce at most one pending
// signal, so a UI repaint loop that drains it repaints once per burst.
func (c *Core) Subscribe() (<-chan struct{}, func()) {
	sub := make(chan struct{}, 1)
	c.mu.Lock()
	c.subs[sub] = struct{}{}
	c.mu.Unlock()
	return sub, func() {
		c.mu.Lock()
		delete(c.subs, sub)
		c.mu.Unlock()
	}
}

// Close detaches every server.
func (c *Core) Close() error {
	c.mu.Lock()
	servers := make([]*ServerCore, 0, len(c.servers))
	for id, server := range c.servers {
		servers = append(servers, server)
		delete(c.servers, id)
	}
	c.order = nil
	c.mu.Unlock()
	for _, server := range servers {
		server.stop()
	}
	c.mu.Lock()
	c.attention.intents = nil
	c.ptys = ptyStore{}
	c.cache = cacheStore{}
	c.mu.Unlock()
	c.changed()
	return nil
}

// changedLocked bumps the revision and notifies the subscribers. It must run
// with mu held.
func (c *Core) changedLocked() {
	c.revision.Add(1)
	for sub := range c.subs {
		select {
		case sub <- struct{}{}:
		default:
		}
	}
}

// changed bumps the revision and notifies the subscribers.
func (c *Core) changed() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.changedLocked()
}

// timeNowUnixMilli is the injectable clock, in Unix milliseconds.
func (c *Core) timeNowUnixMilli() int64 {
	return c.now().UnixMilli()
}
