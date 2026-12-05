// Package agent is the session runtime: admission scheduling, the agent loop,
// and crash recovery over the durable event log.
//
// At most one execution runs per session. Each active session gets an
// on-demand goroutine that exits when its execution closes; scheduling is
// event-driven, with no polling and no long-lived goroutine per known session.
package agent

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// Provisional runtime limits from the protocol and server-runtime decisions.
// Configuration may lower them later (#49).
const (
	DefaultGlobalLimit       = 8
	DefaultWorkspaceLimit    = 2
	DefaultInboxLimit        = state.DefaultInboxLimit
	DefaultInactivityTimeout = 5 * time.Minute
	DefaultMaxRetries        = 4
	DefaultModel             = "default"
)

// Options configures a runtime.
type Options struct {
	// Provider opens model streams. Nil uses provider.Unavailable, so a
	// prompt fails with a typed provider_unavailable execution instead of
	// inventing a response until provider configuration lands (#51).
	Provider provider.Provider
	// Logger receives lifecycle messages. Nil means slog.Default.
	Logger *slog.Logger
	// Model is the resolved model reference pinned for a run.
	Model string
	// GlobalLimit bounds open executions across every workspace. Zero uses
	// DefaultGlobalLimit.
	GlobalLimit int
	// WorkspaceLimit bounds open executions per workspace. Zero uses
	// DefaultWorkspaceLimit.
	WorkspaceLimit int
	// InboxLimit bounds pending and delivering items per session. Zero uses
	// DefaultInboxLimit; a negative value disables the cap.
	InboxLimit int
	// InactivityTimeout interrupts an execution that receives no provider
	// bytes for this long. Zero uses DefaultInactivityTimeout.
	InactivityTimeout time.Duration
	// MaxRetries bounds how many times one step retries a failed provider
	// request. Zero uses DefaultMaxRetries.
	MaxRetries int
	// RetryDelay returns the delay before retry attempt (1-based). Nil uses
	// 1/2/4/8 seconds with jitter.
	RetryDelay func(attempt int) time.Duration
	// Tools executes model-emitted tool calls. Nil fails every call as
	// unknown_tool, which is the pre-tool build's behavior.
	Tools *tool.Runtime
	// CancelPending ends a session's pending asks (permission and question)
	// when its execution is interrupted or the server shuts down.
	CancelPending []PendingCanceller
}

// PendingCanceller ends a session's pending asks without a reply. A
// permission gate and a question broker both implement it.
type PendingCanceller interface {
	CancelSession(sessionID, reason string) int
}

func (o Options) withDefaults() Options {
	if o.Provider == nil {
		o.Provider = provider.Unavailable{}
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Model == "" {
		o.Model = DefaultModel
	}
	if o.GlobalLimit == 0 {
		o.GlobalLimit = DefaultGlobalLimit
	}
	if o.WorkspaceLimit == 0 {
		o.WorkspaceLimit = DefaultWorkspaceLimit
	}
	if o.InboxLimit == 0 {
		o.InboxLimit = DefaultInboxLimit
	}
	if o.InactivityTimeout == 0 {
		o.InactivityTimeout = DefaultInactivityTimeout
	}
	if o.MaxRetries == 0 {
		o.MaxRetries = DefaultMaxRetries
	}
	if o.RetryDelay == nil {
		o.RetryDelay = defaultRetryDelay
	}
	return o
}

// Runtime schedules executions and runs the agent loop for one server.
type Runtime struct {
	store *state.Store
	opts  Options
	log   *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc

	cmds   chan any
	mu     sync.Mutex
	active map[string]*activeExecution
	// deleting reserves a session that the API is deleting, so a queued wake
	// cannot start an execution for it mid-delete.
	deleting map[string]bool
	// streaming holds the in-progress assistant text for a session. It is
	// memory-only: a reconnecting client uses it to replace its buffer, and a
	// restart loses it.
	streaming map[string]streamState
	started   bool
	closed    bool

	wg      sync.WaitGroup
	stopped chan struct{}
}

// streamState is the live assistant message of one session.
type streamState struct {
	messageID string
	text      string
}

// activeExecution is the cancel handle of one open execution.
type activeExecution struct {
	workspaceID string
	cancel      context.CancelFunc
	reason      atomic.Value // stores protocol.InterruptReason as a string
	// step is the execution's step counter. Only the execution goroutine
	// touches it.
	step int64
	// itemID is the inbox item whose turn is in progress. The panic path uses
	// it to return the item to the inbox.
	itemID string
}

func (e *activeExecution) setReason(reason protocol.InterruptReason) {
	e.reason.Store(string(reason))
}

func (e *activeExecution) interruptReason() protocol.InterruptReason {
	if value, ok := e.reason.Load().(string); ok {
		return protocol.InterruptReason(value)
	}
	return protocol.InterruptReasonUser
}

// New returns a runtime. Call Start before serving requests.
func New(store *state.Store, opts Options) *Runtime {
	opts = opts.withDefaults()
	return &Runtime{
		store:     store,
		opts:      opts,
		log:       opts.Logger,
		cmds:      make(chan any, 1024),
		active:    map[string]*activeExecution{},
		deleting:  map[string]bool{},
		streaming: map[string]streamState{},
		stopped:   make(chan struct{}),
	}
}

// Start launches the scheduler. It does not perform crash recovery; Recover
// does that before the server serves requests.
func (r *Runtime) Start(ctx context.Context) {
	r.mu.Lock()
	r.ctx, r.cancel = context.WithCancel(ctx)
	r.started = true
	r.mu.Unlock()
	go r.loop()
}

// Wake tells the scheduler that sessionID has new inbox work. It is called
// after a prompt is durably admitted. A wake resumes a session paused by an
// interrupt.
func (r *Runtime) Wake(ctx context.Context, sessionID, workspaceID string) {
	r.mu.Lock()
	started, closed, deleting, root := r.started, r.closed, r.deleting[sessionID], r.ctx
	r.mu.Unlock()
	if !started || closed || deleting {
		return
	}
	select {
	case r.cmds <- wakeCmd{sessionID: sessionID, workspaceID: workspaceID}:
	case <-ctx.Done():
	case <-root.Done():
	}
}

// cancelPending ends the session's pending asks through every configured
// canceller.
func (r *Runtime) cancelPending(sessionID, reason string) {
	for _, canceller := range r.opts.CancelPending {
		if canceller != nil {
			canceller.CancelSession(sessionID, reason)
		}
	}
}

// Interrupt asks the session's running execution to stop. It reports whether
// an execution was open; an idle session is left untouched.
func (r *Runtime) Interrupt(sessionID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	execution := r.active[sessionID]
	if execution == nil {
		return false
	}
	// The default reason is user; shutdown may already have claimed the
	// execution, and a user stop must not relabel it.
	r.cancelPending(sessionID, permission.CancelInterrupted)
	execution.cancel()
	return true
}

// InterruptWorkspace interrupts every running execution in one workspace and
// returns how many it asked to stop.
func (r *Runtime) InterruptWorkspace(workspaceID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	count := 0
	for sessionID, execution := range r.active {
		if execution.workspaceID != workspaceID {
			continue
		}
		r.cancelPending(sessionID, permission.CancelInterrupted)
		execution.cancel()
		count++
	}
	return count
}

// BeginDelete reserves a session for deletion. It reports false when an
// execution is still open, which the caller reports as busy. EndDelete
// releases the reservation whatever the deletion's outcome.
func (r *Runtime) BeginDelete(sessionID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active[sessionID] != nil {
		return false
	}
	r.deleting[sessionID] = true
	return true
}

// EndDelete releases a reservation taken by BeginDelete.
func (r *Runtime) EndDelete(sessionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.deleting, sessionID)
}

// Active reports whether the session has an open execution.
func (r *Runtime) Active(sessionID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active[sessionID] != nil
}

// Accepting reports whether new admissions may start work. It turns false
// when shutdown begins.
func (r *Runtime) Accepting() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.started && !r.closed
}

// InboxLimit is the configured cap on open inbox items per session. A
// non-positive value disables the cap.
func (r *Runtime) InboxLimit() int {
	return r.opts.InboxLimit
}

// Streaming returns the assistant message being streamed in the session and
// the text accumulated so far. The value is memory-only and may be replaced
// at any time.
func (r *Runtime) Streaming(sessionID string) (messageID, text string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stream, ok := r.streaming[sessionID]
	return stream.messageID, stream.text, ok
}

// Shutdown stops admission, interrupts every open execution as shutdown, and
// waits for them to flush their terminal events. It is idempotent.
func (r *Runtime) Shutdown(ctx context.Context) error {
	r.mu.Lock()
	first := !r.closed
	r.closed = true
	for sessionID, execution := range r.active {
		r.cancelPending(sessionID, permission.CancelShutdown)
		execution.setReason(protocol.InterruptReasonShutdown)
		execution.cancel()
	}
	r.mu.Unlock()

	if r.cancel != nil {
		r.cancel()
	}
	if first {
		go func() {
			r.wg.Wait()
			r.mu.Lock()
			r.streaming = map[string]streamState{}
			r.mu.Unlock()
			close(r.stopped)
		}()
	}
	select {
	case <-r.stopped:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Runtime) setStreaming(sessionID, messageID, text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if text == "" {
		r.streaming[sessionID] = streamState{messageID: messageID}
		return
	}
	r.streaming[sessionID] = streamState{messageID: messageID, text: text}
}

func (r *Runtime) appendStreamingText(sessionID, messageID, delta string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	stream := r.streaming[sessionID]
	if stream.messageID != messageID {
		stream = streamState{messageID: messageID}
	}
	stream.text += delta
	r.streaming[sessionID] = stream
	return stream.text
}

func (r *Runtime) clearStreaming(sessionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.streaming, sessionID)
}

type wakeCmd struct {
	sessionID   string
	workspaceID string
}

type doneCmd struct {
	sessionID   string
	workspaceID string
	// pause keeps the session from auto-starting pending items after an
	// interruption; a later wake resumes it.
	pause bool
}

// loop owns all scheduling state. State lives in this goroutine, so no lock
// guards the queues.
func (r *Runtime) loop() {
	queues := map[string][]string{} // workspace -> FIFO of session IDs
	queued := map[string]bool{}
	paused := map[string]bool{}
	wokeWhileActive := map[string]bool{}
	// lastServed orders workspaces for round-robin: the workspace served
	// longest ago runs next, and a workspace that never ran goes first.
	lastServed := map[string]int64{}
	var served int64
	activeGlobal := 0
	activeWorkspace := map[string]int{}

	hasPending := func(sessionID string) bool {
		ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
		defer cancel()
		_, err := r.store.NextPendingItem(ctx, sessionID)
		if err == nil {
			return true
		}
		if !errors.Is(err, state.ErrNotFound) {
			r.log.Warn("agent: read pending inbox", "session", sessionID, "error", err)
		}
		return false
	}

	enqueue := func(workspaceID, sessionID string) {
		if queued[sessionID] {
			return
		}
		if _, seen := lastServed[workspaceID]; !seen {
			lastServed[workspaceID] = -1
		}
		queues[workspaceID] = append(queues[workspaceID], sessionID)
		queued[sessionID] = true
	}

	// pick returns the next session to run: FIFO inside its workspace, and the
	// workspace served longest ago across workspaces.
	pick := func() (workspaceID, sessionID string, ok bool) {
		best := ""
		var bestServed int64
		for workspaceID, queue := range queues {
			if len(queue) == 0 {
				delete(queues, workspaceID)
				continue
			}
			if activeWorkspace[workspaceID] >= r.opts.WorkspaceLimit {
				continue
			}
			if best == "" || lastServed[workspaceID] < bestServed {
				best, bestServed = workspaceID, lastServed[workspaceID]
			}
		}
		if best == "" {
			return "", "", false
		}
		sessionID = queues[best][0]
		queues[best] = queues[best][1:]
		queued[sessionID] = false
		lastServed[best] = served
		served++
		return best, sessionID, true
	}

	startReady := func() {
		for activeGlobal < r.opts.GlobalLimit {
			workspaceID, sessionID, ok := pick()
			if !ok {
				return
			}
			if r.Active(sessionID) || !hasPending(sessionID) {
				continue
			}
			activeGlobal++
			activeWorkspace[workspaceID]++
			if !r.startActor(sessionID, workspaceID) {
				activeGlobal--
				activeWorkspace[workspaceID]--
			}
		}
	}

	for {
		select {
		case <-r.ctx.Done():
			return
		case command := <-r.cmds:
			switch cmd := command.(type) {
			case wakeCmd:
				delete(paused, cmd.sessionID)
				if r.Active(cmd.sessionID) {
					// The running actor picks steers up itself; remember the
					// wake so an interrupt does not strand the new item.
					wokeWhileActive[cmd.sessionID] = true
					continue
				}
				enqueue(cmd.workspaceID, cmd.sessionID)
			case doneCmd:
				activeGlobal--
				if activeWorkspace[cmd.workspaceID] > 0 {
					activeWorkspace[cmd.workspaceID]--
				}
				woke := wokeWhileActive[cmd.sessionID]
				delete(wokeWhileActive, cmd.sessionID)
				if cmd.pause && !woke {
					paused[cmd.sessionID] = true
				} else if !r.Active(cmd.sessionID) && hasPending(cmd.sessionID) {
					enqueue(cmd.workspaceID, cmd.sessionID)
				}
			}
			startReady()
		}
	}
}

// startActor launches one execution goroutine. It reports false when the
// session is already running or the runtime is shutting down.
func (r *Runtime) startActor(sessionID, workspaceID string) bool {
	// A session that is already running must not get a second actor. The
	// scheduler checks first; this guards the handoff. The wait-group count is
	// taken under the same lock Shutdown uses, so Shutdown's Wait can never
	// begin before it.
	r.mu.Lock()
	if _, exists := r.active[sessionID]; exists || r.closed || r.deleting[sessionID] {
		r.mu.Unlock()
		return false
	}
	execCtx, cancel := context.WithCancel(r.ctx)
	execution := &activeExecution{workspaceID: workspaceID, cancel: cancel}
	execution.setReason(protocol.InterruptReasonUser)
	r.active[sessionID] = execution
	r.wg.Add(1)
	r.mu.Unlock()

	go func() {
		defer r.wg.Done()
		pause := r.execute(execCtx, sessionID, workspaceID, execution)
		cancel()
		r.mu.Lock()
		delete(r.active, sessionID)
		r.mu.Unlock()
		select {
		case r.cmds <- doneCmd{sessionID: sessionID, workspaceID: workspaceID, pause: pause}:
		case <-r.ctx.Done():
		}
	}()
	return true
}

func defaultRetryDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	delay := time.Second << min(attempt-1, 3) // 1s, 2s, 4s, 8s
	// Equal jitter: half certain, half spread.
	return delay/2 + time.Duration(jitter()*float64(delay/2))
}
