package clientcore

import (
	"context"
	"log/slog"
	"sync"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// ServerCore is one attached server inside the core: its connection, its
// projections, its summary list, and its overlay state. All store mutations
// — every delivery from the connection and every command result — run on one
// owner goroutine, so the store never sees two writers; readers take the
// store lock.
type ServerCore struct {
	core *Core
	id   string
	conn *clientkit.Connection
	// device is the paired device this client is on the server, set at
	// attach. The zero value pairs no device and reports nothing.
	device DeviceIdentity
	// connLost remembers that the connection lost a working state and has
	// not reached live or been explicitly stopped/suspended since. A
	// reconnect attempt traverses connecting, authenticating, and syncing
	// before live; the flag keeps the restoration visible across that
	// sequence. Guarded by mu; updated only on the owner goroutine.
	connLost bool

	// owner serializes deliveries and command executions. done ends it;
	// stopped confirms its exit.
	owner   chan func()
	done    chan struct{}
	stopped chan struct{}

	// mu guards the store. Mutations happen only on the owner goroutine;
	// reads come from any goroutine.
	mu       sync.Mutex
	focus    []protocol.ID
	sessions map[protocol.ID]*sessionState
	// syncErrors holds the terminal reason a focused session failed to
	// produce its first projection. Populated under mu on the owner
	// goroutine; cleared by SetFocus or a successful sync.
	syncErrors map[protocol.ID]error
	summaries  summaryList
	// activity keeps each session's activity batch across focus changes and
	// sync reads, so a dismissed or ended batch survives switching away and
	// back. Entries drop with their session or workspace.
	activity     map[protocol.ID]SessionActivity
	workspaces   []protocol.Workspace
	replyLocks   map[string]struct{}
	interrupting map[protocol.ID]struct{}
	promptFlight map[protocol.ID]struct{}
	// selfResolved names the asks one of this client's own replies
	// resolved, by "session:ask" key. The reply event the server
	// broadcasts for that reply reaches this client too; the projection's
	// resolution record is for asks handled elsewhere, so the event for an
	// ask this client settled records nothing.
	selfResolved map[string]struct{}
	// asks holds every session's own pending permissions and questions
	// (plus their reply overlay) independent of focus: subagent sessions are
	// rarely focused, yet their asks must reach the root session's dock.
	// Session() merges a root session's family asks on read.
	asks     map[protocol.ID]*sessionAsks
	askDedup sessionState // transient/delivered event-ID dedupe for ask events
	// parents caches known immutable ParentID links so grandchild asks still
	// find their root after an intermediate child summary is deleted.
	parents map[protocol.ID]protocol.ID

	// cfgRevision is the newest config revision the feed reported. Settings
	// pages compare their fetched data's revision against it to refetch
	// when a change they did not make lands.
	cfgRevision string
	// mcpStamp advances on every MCP status, tool-change, and resource-change
	// feed event. An open MCP page compares the stamp it fetched at.
	mcpStamp int64
	// Monotonic settings invalidation stamps (ADR-0026). Each advances on its
	// domain's transient feed events and on a restored global feed or server
	// restart, because transient events are not replayed after a gap. Open
	// settings pages compare their fetch-time stamp and refetch once.
	configStamp      int64
	devicesStamp     int64
	credentialsStamp int64
	automationsStamp int64
	// kanbanStamp advances on kanban.changed and on feed reconnect/restart.
	kanbanStamp uint64
	// workspaceStamp advances on coarse workspace/session/execution/job
	// lifecycle changes that move the workspace overview counters, never on
	// per-token streaming deltas.
	workspaceStamp int64
	// worktreesStamp and worktreeCreations track live worktree session
	// creation progress records from worktree.creation.updated events.
	worktreesStamp    int64
	worktreeCreations map[string]protocol.WorktreeCreation
	// restartedAt is the server.restarted event's time, zero until one
	// arrives. The shells key a one-shot notice and their volatile-flag
	// cleanup off its change.
	restartedAt int64
}

// sessionState pairs a projection with the apply cursors its dedupe needs.
type sessionState struct {
	projection SessionProjection
	appliedSeq int64
	turnBook   *protocol.TurnTimingBook
	// transientSeen remembers the newest transient event IDs applied to the
	// session. A focused session receives its transient events from both the
	// global feed and its own log stream, so the same delta can arrive
	// twice; the ID dedupes it exactly as appliedSeq dedupes durable events
	// by sequence. transientOrder bounds the memory.
	transientSeen  map[protocol.ID]struct{}
	transientOrder []protocol.ID
}

// recentTransientLimit is how many transient event IDs one session remembers
// for dedupe. The two streams deliver a duplicate within milliseconds, so a
// bounded window only has to cover a burst of deltas; older IDs fall out and
// a very late duplicate is lost, as a transient event may be.
const recentTransientLimit = 1024

// firstTransient reports whether id is new to the session, remembering it
// within the bounded recent window. An event without an ID is never treated
// as a duplicate.
func (st *sessionState) firstTransient(id protocol.ID) bool {
	if id == "" {
		return true
	}
	if st.transientSeen == nil {
		st.transientSeen = map[protocol.ID]struct{}{}
	}
	if _, seen := st.transientSeen[id]; seen {
		return false
	}
	st.transientSeen[id] = struct{}{}
	st.transientOrder = append(st.transientOrder, id)
	if len(st.transientOrder) > recentTransientLimit {
		oldest := st.transientOrder[0]
		st.transientOrder = st.transientOrder[1:]
		delete(st.transientSeen, oldest)
	}
	return true
}

// newServerCore builds an unattached server handle.
func newServerCore(core *Core, id string) *ServerCore {
	return &ServerCore{
		core:    core,
		id:      id,
		owner:   make(chan func()),
		done:    make(chan struct{}),
		stopped: make(chan struct{}),

		sessions:     map[protocol.ID]*sessionState{},
		syncErrors:   map[protocol.ID]error{},
		activity:     map[protocol.ID]SessionActivity{},
		replyLocks:   map[string]struct{}{},
		interrupting: map[protocol.ID]struct{}{},
		promptFlight: map[protocol.ID]struct{}{},
		selfResolved: map[string]struct{}{},
		asks:         map[protocol.ID]*sessionAsks{},
		parents:      map[protocol.ID]protocol.ID{},
	}
}

// start stores the built connection and starts the owner goroutine. The
// hooks were wired into the connection's config before it was built.
func (s *ServerCore) start(conn *clientkit.Connection) {
	s.mu.Lock()
	s.conn = conn
	s.mu.Unlock()
	go s.run()
}

// run is the owner goroutine. It executes deliveries and command closures in
// arrival order and exits when the server detaches, draining anything still
// queued.
func (s *ServerCore) run() {
	defer close(s.stopped)
	for {
		select {
		case fn := <-s.owner:
			fn()
		case <-s.done:
			for {
				select {
				case fn := <-s.owner:
					fn()
				default:
					return
				}
			}
		}
	}
}

// enqueue runs fn on the owner goroutine and reports whether it was
// accepted. A server being detached drops the closure instead of blocking
// its caller forever; the caller reports the drop through its own result.
func (s *ServerCore) enqueue(fn func()) bool {
	select {
	case s.owner <- fn:
		return true
	case <-s.done:
		return false
	}
}

// stop closes the connection and ends the owner goroutine.
func (s *ServerCore) stop() {
	s.mu.Lock()
	conn := s.conn
	s.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
	close(s.done)
	<-s.stopped
}

// ID is the server key the core was attached with.
func (s *ServerCore) ID() string { return s.id }

// Connection is the underlying connection, for the app's lifecycle calls:
// Connect, Suspend, Resume, Foreground, NetworkOnline, and Close.
func (s *ServerCore) Connection() *clientkit.Connection {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conn
}

// State is the connection's current state.
func (s *ServerCore) State() clientkit.State {
	s.mu.Lock()
	conn := s.conn
	s.mu.Unlock()
	if conn == nil {
		return clientkit.StateDisconnected
	}
	return conn.State()
}

// Err is the error behind the current failure state, if any.
func (s *ServerCore) Err() error {
	s.mu.Lock()
	conn := s.conn
	s.mu.Unlock()
	if conn == nil {
		return nil
	}
	return conn.Err()
}

// SetFocus names the sessions to keep fully synchronized. It enforces the
// documented focused-session bound and drops the projections of sessions
// that leave the focus, keeping their summaries.
func (s *ServerCore) SetFocus(ids []protocol.ID) error {
	if len(ids) > s.core.limits.FocusPerServer {
		return ErrFocusBound
	}
	focus := append([]protocol.ID(nil), ids...)
	s.mu.Lock()
	s.focus = focus
	// Unfocused projections drop at once; their summaries stay.
	for id := range s.sessions {
		if !containsID(focus, id) {
			delete(s.sessions, id)
		}
	}
	// A focus assertion is also how the shell retries a failed open: forget
	// the prior initial-sync failure so the placeholder shows again while
	// the connection re-syncs.
	for id := range s.syncErrors {
		delete(s.syncErrors, id)
	}
	conn := s.conn
	s.mu.Unlock()
	if conn != nil {
		conn.SetFocus(focus)
	}
	s.core.changed()
	return nil
}

// Focus copies the focused session IDs.
func (s *ServerCore) Focus() []protocol.ID {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]protocol.ID(nil), s.focus...)
}

// MarkSessionRead clears one session's unread marker on the server. The
// expected marker is this client's newest known value, so a clear racing a
// newer unread signal stays a no-op instead of erasing what it never saw.
// The call is best effort and leaves the caller's goroutine.
func (s *ServerCore) MarkSessionRead(id protocol.ID) {
	expected := int64(0)
	s.mu.Lock()
	for _, summary := range s.summaries.items {
		if summary.ID == id {
			if at, ok := summary.UnreadAt.Get(); ok {
				expected = at
			}
			break
		}
	}
	conn := s.conn
	s.mu.Unlock()
	if conn == nil {
		return
	}
	go func() {
		_, _ = conn.MarkSessionRead(context.Background(), id, expected)
	}()
}

// ConfigRevision is the newest config revision the feed reported, empty
// until a config.updated event arrives. A settings page fetched against an
// older revision refetches.
func (s *ServerCore) ConfigRevision() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfgRevision
}

// MCPStamp advances on every MCP status, tool-change, and resource-change
// feed event. An open MCP page compares the stamp it fetched at.
func (s *ServerCore) MCPStamp() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mcpStamp
}

// ConfigStamp advances on every config.updated event and on feed
// reconnect/server restart. Unlike ConfigRevision it needs no non-empty hash
// baseline and never misses an invalidation that happened during a gap.
func (s *ServerCore) ConfigStamp() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.configStamp
}

// DevicesStamp advances on devices.changed and on feed reconnect/restart.
func (s *ServerCore) DevicesStamp() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.devicesStamp
}

// CredentialsStamp advances on credentials.changed and on feed
// reconnect/restart. Providers pages combine it with ConfigStamp via
// ProvidersStamp.
func (s *ServerCore) CredentialsStamp() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.credentialsStamp
}

// AutomationsStamp advances on automations.changed and on feed
// reconnect/restart.
func (s *ServerCore) AutomationsStamp() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.automationsStamp
}

// WorkspaceStamp advances on coarse workspace, session, execution, and job
// lifecycle events and on feed reconnect/restart.
func (s *ServerCore) WorkspaceStamp() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.workspaceStamp
}

// RestartedAt is the server.restarted event's time, zero until one arrives.
// The shells key a one-shot notice and their volatile-flag cleanup off its
// change.
func (s *ServerCore) RestartedAt() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.restartedAt
}

// isFocused reports whether the session is in the focus set. Callers hold
// the store lock.
func (s *ServerCore) isFocused(id protocol.ID) bool {
	return containsID(s.focus, id)
}

// Workspaces copies the workspace list from the last sync.
func (s *ServerCore) Workspaces() []protocol.Workspace {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]protocol.Workspace(nil), s.workspaces...)
}

// Summaries copies the bounded session summary list, newest first.
func (s *ServerCore) Summaries() []protocol.Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.summaries.copy()
}

// Session copies one session's projection. A root session's pending asks
// include its descendant subagent sessions' asks so the root's dock answers
// for the whole tree; each request keeps its own SessionID for replies.
func (s *ServerCore) Session(id protocol.ID) (SessionProjection, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, ok := s.sessions[id]
	if !ok {
		return SessionProjection{}, false
	}
	out := copyProjection(&state.projection)
	asks := s.mergedAsksForViewLocked(id)
	out.Questions = asks.Questions
	out.Permissions = asks.Permissions
	out.AlwaysUnavailable = asks.AlwaysUnavailable
	out.ReplyingRequests = asks.ReplyingRequests
	out.Resolved = asks.Resolved
	return out, true
}

// SessionSyncError returns the terminal reason the focused session's initial
// sync stopped before a projection arrived, or nil while it is syncing or
// after a sync succeeded. It never reports failures of an already loaded
// projection, which carry Stale on the projection instead.
func (s *ServerCore) SessionSyncError(id protocol.ID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.syncErrors[id]
}

// markStale records a watch the connection stopped following. A session that
// already has a projection gets the Stale flag on it; one whose initial sync
// never landed keeps the failure in syncErrors so callers can tell a failed
// open apart from an in-flight one.
func (s *ServerCore) markStale(id protocol.ID, reason error) {
	s.mu.Lock()
	state, ok := s.sessions[id]
	if ok {
		if state.projection.Stale {
			s.mu.Unlock()
			return
		}
		state.projection.Stale = true
		s.mu.Unlock()
		s.core.changed()
		return
	}
	if reason == nil {
		s.mu.Unlock()
		return
	}
	s.syncErrors[id] = reason
	s.mu.Unlock()
	slog.Warn("clientcore: focused session stopped before initial sync", "server", s.id, "session", string(id), "err", reason)
	s.core.changed()
}

func containsID(ids []protocol.ID, id protocol.ID) bool {
	for _, candidate := range ids {
		if candidate == id {
			return true
		}
	}
	return false
}
