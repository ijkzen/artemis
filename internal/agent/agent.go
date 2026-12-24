// Package agent is the session runtime: admission scheduling, the agent loop,
// and crash recovery over the durable event log.
//
// At most one execution runs per session. Each active session gets an
// on-demand goroutine that exits when its execution closes; scheduling is
// event-driven, with no polling and no long-lived goroutine per known session.
package agent

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ijkzen/artemis/internal/definition"
	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/snapshot"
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
	// DefaultMaxSubagentDepth is how many child levels are allowed: a root
	// session (depth 0) may start a child, and that child may not start
	// another.
	DefaultMaxSubagentDepth int64 = 1
	// DefaultMaxSubagentFanOut bounds active child sessions per parent.
	DefaultMaxSubagentFanOut = 4
	// stopDescendantTimeout bounds how long a delete waits for a stopped
	// descendant execution to flush its terminal events.
	stopDescendantTimeout = 5 * time.Second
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
	// ModelForSession resolves the model for work that has no turn context,
	// such as a manual compaction. Nil falls back to Model.
	ModelForSession func(ctx context.Context, sessionID string) string
	// ContextWindowForSession resolves the model's context window for work
	// without a turn context. Nil falls back to ContextWindow.
	ContextWindowForSession func(ctx context.Context, sessionID string) int64
	// NormalizeUsage converts the provider's raw report for the pinned model
	// into durable usage. Nil keeps the raw counts, and leaves a missing
	// report nil. The server wires the catalog here so missing usage is marked
	// unavailable and known usage carries an advisory cost.
	NormalizeUsage func(ctx context.Context, workspaceID, model string, usage *provider.Usage) *protocol.UsageData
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
	// Locks holds the inbox items' edit locks. A locked item waits in the
	// queue; nil holds nothing, which is the pre-lock build's behavior.
	Locks InboxLocks
	// ForegroundJobs converts a session's blocking foreground shell processes
	// to durable background jobs when Session background runs. Nil leaves
	// foreground shell handoff disabled (subagent handoff still works).
	ForegroundJobs ForegroundJobBackgrounder
	// CloseSessionTransport closes any persistent model transport associated
	// with a session when its directory moves. Artemis's HTTP provider streams
	// are per request and close at stream end, so nil is a valid no-op.
	CloseSessionTransport func(sessionID string)
	// MaxSubagentDepth bounds child-session nesting. Zero uses
	// DefaultMaxSubagentDepth.
	MaxSubagentDepth int64
	// MaxSubagentFanOut bounds active child sessions per parent. Zero uses
	// DefaultMaxSubagentFanOut.
	MaxSubagentFanOut int
	// ContextWindow is the fallback context window in tokens. A turn's
	// catalog selection overrides it. Zero uses DefaultContextWindow.
	ContextWindow int64
	// CompactionKeepTokens bounds the kept window after a compaction. Zero
	// uses DefaultCompactionKeepTokens.
	CompactionKeepTokens int64
	// CompactionReserveTokens is the output headroom below the context window.
	// Zero uses DefaultCompactionReserveTokens.
	CompactionReserveTokens int64
	// Snapshots captures file snapshots at step boundaries and serves revert.
	// Nil disables both with a diagnostic; a session in a non-Git directory is
	// likewise left without snapshots rather than failed.
	Snapshots *snapshot.Manager
	// ConfigRevision returns the config revision to record on an execution or
	// delivery boundary. Nil pins an empty revision, which is the pre-config
	// build's behavior. The runtime asks when an execution opens and at every
	// turn delivery; step context itself is resolved through SystemPrompt at
	// every step, so a config edit applies to the next step.
	ConfigRevision func(ctx context.Context, workspaceID string) string
	// SystemPrompt resolves the agent profile and system prefix a step runs
	// under. The runtime asks at every step boundary (including before the
	// turn's first step), so configuration, session agent/model, instruction,
	// skill, tool, and permission edits apply to the next step. Retries within
	// one step reuse that step's resolved context. Nil sends no prefix, which
	// is the pre-definition build's behavior.
	SystemPrompt func(ctx context.Context, turn TurnRequest) (*TurnContext, error)
	// SubagentProfiles loads the workspace's resolved agent profiles for
	// subagent selection and tool descriptions. Nil loads built-ins only.
	SubagentProfiles func(ctx context.Context, workspaceID string) (map[string]definition.Agent, error)
	// SubagentValidateModel validates a provider/model#variant reference and
	// returns its normalized selection before a child session is mutated.
	// Nil validates reference syntax without catalog availability checks.
	SubagentValidateModel func(ctx context.Context, workspaceID, model string) (string, error)
	// SubagentDenied reports whether action subagent is denied for a candidate
	// agent under the calling profile's rules. Nil evaluates the default rules
	// plus agentRules. It filters the advertised subagent descriptions only.
	SubagentDenied func(workspaceID, agentID string, agentRules []permission.Rule) bool
	// TitleContext resolves the title agent for an untitled root session after
	// its first successful execution. Nil disables automatic session naming.
	TitleContext func(ctx context.Context, sessionID, workspaceID string) (*TurnContext, error)
	// Hooks receives session context, compaction, title, and retry hook
	// events. Nil runs no hooks.
	Hooks *hook.Registry
	// MaxResumeAttempts bounds automatic restart resumes for one uncompleted
	// execution claim (root claim or background subagent child claim) before
	// it is closed as failed with code
	// resume_exhausted. A claim is counted before each resume runs and the
	// counter resets only when a terminal event releases the claim (a
	// shutdown interrupt keeps it). Zero uses DefaultMaxResumeAttempts (10);
	// negative disables the bound.
	MaxResumeAttempts int
}

// TurnRequest names the inbox item a turn is delivering. The resolver is
// called with the same TurnRequest at every step of the turn, so a command's
// agent and model override applies to every step of that turn only.
type TurnRequest struct {
	SessionID   string
	WorkspaceID string
	// ItemID is the inbox item, which is also the user message it admitted.
	ItemID string
	// SourceType and SourceID name where the item came from. A prompt the
	// server expanded from a command template carries "command" and the
	// command's ID; an ordinary user prompt leaves both empty.
	SourceType string
	SourceID   string
}

// TurnContext is the context resolved for one step. The system prefix stays
// fixed across retries of that step and is re-resolved at the next step
// boundary; skill bodies and command expansions arrive later, at the
// conversation tail.
type TurnContext struct {
	// System is the rendered system prefix.
	System string
	// Model overrides the runtime's default model when non-empty. It is the
	// exact provider/model#variant selection pinned for the step.
	Model string
	// ContextWindow and OutputLimit are the selected model's limits. Zero
	// falls back to the runtime defaults.
	ContextWindow int64
	OutputLimit   int64
	// AgentID names the selected profile. It is informational; the session
	// already carries the durable agent ID.
	AgentID string
	// Skills is the permitted catalog and activation path pinned for the
	// step. Nil makes the skill tool fail closed.
	Skills tool.SkillStore
	// Tools is the profile's tool allowlist. Nil advertises every tool; an
	// empty non-nil slice advertises none.
	Tools []string
	// DenyTools removes named tools; "*" removes every tool.
	DenyTools []string
	// ThoughtLevel is the profile's default reasoning effort. Empty follows
	// the provider's own default.
	ThoughtLevel string
	// AgentRules is the profile's agent-layer permission rules. They ride the
	// tool calls' permission requests, so the plan profile's `shell * ask`
	// gates a plan session at the gate, not only in the tool advertisement.
	AgentRules []permission.Rule
}

// configRevision returns the revision to pin, or an empty string when no
// resolver is configured.
func (r *Runtime) configRevision(ctx context.Context, workspaceID string) string {
	if r.opts.ConfigRevision == nil {
		return ""
	}
	return r.opts.ConfigRevision(ctx, workspaceID)
}

// PendingCanceller ends a session's pending asks without a reply. A
// permission gate and a question broker both implement it.
type PendingCanceller interface {
	CancelSession(sessionID, reason string) int
}

// InboxLocks names the item edit locks a queue must respect: a held item
// waits in the queue until its editor releases it, so a running edit never
// races the delivery it is rewriting. The daemon wires its lock broker; nil
// holds nothing.
type InboxLocks interface {
	Held(sessionID, itemID string) string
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
	if o.MaxSubagentDepth <= 0 {
		o.MaxSubagentDepth = DefaultMaxSubagentDepth
	}
	if o.MaxSubagentFanOut <= 0 {
		o.MaxSubagentFanOut = DefaultMaxSubagentFanOut
	}
	if o.ContextWindow <= 0 {
		o.ContextWindow = DefaultContextWindow
	}
	if o.CompactionKeepTokens <= 0 {
		o.CompactionKeepTokens = DefaultCompactionKeepTokens
	}
	if o.CompactionReserveTokens <= 0 {
		o.CompactionReserveTokens = DefaultCompactionReserveTokens
	}
	if o.MaxResumeAttempts == 0 {
		o.MaxResumeAttempts = DefaultMaxResumeAttempts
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
	// waiters are the in-process completions a foreground subagent call, a
	// background subagent watcher, and a tree delete wait on. They are
	// memory-only: a restart has no waiter left.
	waiters map[string][]chan struct{}
	// subagentMu makes one spawn's depth/fan-out check and its child creation
	// atomic, so concurrent spawns from one parent cannot exceed the bounds.
	subagentMu sync.Mutex
	// bgSubagentMu serializes live background subagent marker updates with
	// completion delivery, and guards bgSubagentWatchers.
	bgSubagentMu       sync.Mutex
	bgSubagentWatchers map[string]bool
	// fgSubagentMu guards foreground subagent blockers registered for handoff
	// to background by BackgroundSession, keyed by parent session ID.
	fgSubagentMu sync.Mutex
	fgSubagents  map[string]map[*foregroundSubagent]struct{}
	// compactMu serializes summary generation. Generation is blocking and
	// expensive; one at a time keeps a manual and an automatic request from
	// summarizing the same conversation twice.
	compactMu sync.Mutex
	// compacting reserves a session whose summary is being generated, so a
	// revert cannot stage a boundary the summary is about to invalidate.
	compacting map[string]bool
	// titling prevents duplicate background title requests while a session
	// remains untitled.
	titling map[string]bool
	// reverting reserves a session while its files or projections are being
	// reverted, so no execution starts against a half-restored worktree.
	reverting map[string]bool
	// snapshotDisabled remembers sessions whose directory is not a Git work
	// tree, so the diagnostic is logged once instead of at every step.
	snapshotDisabled sync.Map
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
	reasoning string
}

// activeExecution is the cancel handle of one open execution.
type activeExecution struct {
	workspaceID string
	cancel      context.CancelFunc
	reason      atomic.Value // stores protocol.InterruptReason as a string
	// step is the execution's step counter. Only the execution goroutine
	// touches it.
	step int64
	// stepOpen marks that the current step's step.started is durable and its
	// step.ended has not been written yet. Only the execution goroutine touches it.
	stepOpen bool
	// stepStart is the snapshot captured before the current step's model
	// request, or nil when the session directory has no snapshots.
	stepStart *snapshot.Artifact
	// itemID is the inbox item whose turn is in progress. The panic path uses
	// it to return the item to the inbox.
	itemID string
	// succeeded reports a normally closed execution so its actor can schedule
	// background naming only after releasing the active session.
	succeeded bool
	// system, model, skills, and the agent permission rules are resolved at
	// each step boundary. Every retry attempt of one step reuses them, and an
	// edit applies from the next step.
	system        string
	agentID       string
	model         string
	thoughtLevel  string
	contextWindow int64
	outputLimit   int64
	skills        tool.SkillStore
	profile       toolProfile
	agentRules    []permission.Rule
	// automationID is the scheduled automation whose run this turn executes.
	// Empty for ordinary turns; it authorizes CronPauseSelf for the task itself.
	automationID string
	// automationTurn marks steps whose turn item came from a scheduled run,
	// including a malformed source without a usable automation ID, so
	// mutation tools stay hidden and rejected.
	automationTurn bool
	// recovering marks an actor started by ResumeSuspended for a claim that
	// survived a restart. It injects the durable restart prompt once and, when
	// the crashed turn's item was already consumed, runs one continuation turn
	// without an inbox item. Only the execution goroutine touches it.
	recovering bool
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
		store:              store,
		opts:               opts,
		log:                opts.Logger,
		cmds:               make(chan any, 1024),
		active:             map[string]*activeExecution{},
		deleting:           map[string]bool{},
		waiters:            map[string][]chan struct{}{},
		bgSubagentWatchers: map[string]bool{},
		fgSubagents:        map[string]map[*foregroundSubagent]struct{}{},
		compacting:         map[string]bool{},
		titling:            map[string]bool{},
		reverting:          map[string]bool{},
		streaming:          map[string]streamState{},
		stopped:            make(chan struct{}),
	}
}

// Start launches the scheduler. It does not perform restart recovery itself;
// the server calls Recover before Start and ResumeSuspended right after Start,
// before serving external requests.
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

// locked reports whether an item's edit lock is held. Nil locks hold nothing.
func (r *Runtime) locked(sessionID, itemID string) bool {
	return r.opts.Locks != nil && r.opts.Locks.Held(sessionID, itemID) != ""
}

// PromoteInbox makes the session deliver its promoted item next: a running
// execution is interrupted as superseded, which returns its own item to the
// queue, and the caller's wake starts the promoted one as soon as a slot is
// open.
func (r *Runtime) PromoteInbox(sessionID string) {
	r.mu.Lock()
	execution := r.active[sessionID]
	r.mu.Unlock()
	if execution == nil {
		return
	}
	r.cancelPending(sessionID, permission.CancelInterrupted)
	execution.setReason(protocol.InterruptReasonSuperseded)
	execution.cancel()
}

// pauseOnError holds the session's queue when a turn failed with work still
// queued, so the queue does not fire the next item into the same failure. An
// empty queue stays alone: the pause exists to protect queued work, and a
// paused empty queue would wedge the next prompt until a resume nobody knows
// they owe.
func (r *Runtime) pauseOnError(ctx context.Context, sessionID string) (state.EventInput, bool) {
	items, err := r.store.ListInbox(ctx, sessionID)
	if err != nil || len(items) == 0 {
		return state.EventInput{}, false
	}
	raw, err := json.Marshal(protocol.InboxPausedData{Reason: protocol.InboxPauseError})
	if err != nil {
		return state.EventInput{}, false
	}
	return state.EventInput{
		Type:    protocol.EventInboxPaused,
		Version: protocol.EventVersion1,
		Data:    raw,
	}, true
}

// Interrupt asks the session's running execution to stop and cascades to every
// running descendant, so a parent interrupt stops its subagent tree. It
// reports whether the requested session itself had an open execution; an idle
// session is left untouched except for its running children. A user interrupt
// closes with execution.interrupted(user) and releases the durable claim, so
// neither this process nor a later restart auto-resumes the stopped turn.
func (r *Runtime) Interrupt(sessionID string) bool {
	// Read the tree before taking the runtime lock: the query can wait on the
	// store, and a child spawned after this read is covered by the parent's
	// canceled context in StartSubagent.
	ctx, cancel := context.WithTimeout(context.Background(), stopDescendantTimeout)
	descendants, err := r.store.DescendantSessionIDs(ctx, sessionID)
	cancel()
	if err != nil {
		r.log.Warn("agent: read subagent tree for interrupt", "session", sessionID, "error", err)
	}

	r.mu.Lock()
	open := r.active[sessionID] != nil
	var idle []string
	for _, id := range append(descendants, sessionID) {
		execution := r.active[id]
		if execution == nil {
			idle = append(idle, id)
			continue
		}
		// The default reason is user; shutdown may already have claimed the
		// execution, and a user stop must not relabel it.
		r.cancelPending(id, permission.CancelInterrupted)
		execution.cancel()
	}
	r.mu.Unlock()

	// A user stop on an idle session must also clear any unreleased claim (for
	// example a claim left claimed while its queue was paused), or a restart
	// would resume work the user explicitly stopped.
	if len(idle) > 0 {
		releaseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, id := range idle {
			if err := r.store.ReleaseExecutionClaim(releaseCtx, id); err != nil {
				r.log.Warn("agent: release idle execution claim on interrupt", "session", id, "error", err)
			}
		}
	}
	return open
}

// BeginDeleteTree reserves sessionID and its descendants for deletion and
// stops descendant executions that are still running. It returns the reserved
// IDs, or false when the requested session is running or a descendant did not
// stop in time. EndDeleteTree releases the reservation whatever the deletion's
// outcome.
func (r *Runtime) BeginDeleteTree(ctx context.Context, sessionID string) ([]string, bool) {
	descendants, err := r.store.DescendantSessionIDs(ctx, sessionID)
	if err != nil {
		r.log.Warn("agent: read subagent tree for delete", "session", sessionID, "error", err)
		return nil, false
	}
	ids := append([]string{sessionID}, descendants...)

	r.mu.Lock()
	if r.active[sessionID] != nil {
		r.mu.Unlock()
		return nil, false
	}
	for _, id := range ids {
		r.deleting[id] = true
	}
	var waits []chan struct{}
	for _, id := range descendants {
		execution := r.active[id]
		if execution == nil {
			continue
		}
		// Register before cancelling, so a descendant that finishes in the
		// gap still closes a channel this call is waiting on.
		waits = append(waits, r.addWaiterLocked(id))
		r.cancelPending(id, permission.CancelInterrupted)
		execution.cancel()
	}
	r.mu.Unlock()

	deadline := time.Now().Add(stopDescendantTimeout)
	for _, wait := range waits {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			r.releaseDeleting(ids)
			return nil, false
		}
		timer := time.NewTimer(remaining)
		select {
		case <-wait:
			timer.Stop()
		case <-timer.C:
			r.releaseDeleting(ids)
			return nil, false
		case <-ctx.Done():
			timer.Stop()
			r.releaseDeleting(ids)
			return nil, false
		}
	}
	return ids, true
}

// EndDeleteTree releases a reservation taken by BeginDeleteTree.
func (r *Runtime) EndDeleteTree(ids []string) {
	r.releaseDeleting(ids)
}

func (r *Runtime) releaseDeleting(ids []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, id := range ids {
		delete(r.deleting, id)
	}
}

// registerWaiter returns a channel closed when the session's next execution
// ends. The caller must unregister it if it stops waiting.
func (r *Runtime) registerWaiter(sessionID string) chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.addWaiterLocked(sessionID)
}

func (r *Runtime) addWaiterLocked(sessionID string) chan struct{} {
	wait := make(chan struct{})
	r.waiters[sessionID] = append(r.waiters[sessionID], wait)
	return wait
}

// unregisterWaiter drops a waiter that is no longer interested. A waiter whose
// channel is already closed was signalled and is simply absent.
func (r *Runtime) unregisterWaiter(sessionID string, wait chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.waiters[sessionID]
	for i, candidate := range list {
		if candidate == wait {
			list = append(list[:i], list[i+1:]...)
			break
		}
	}
	if len(list) == 0 {
		delete(r.waiters, sessionID)
		return
	}
	r.waiters[sessionID] = list
}

// signalWaitersLocked detaches and returns the session's waiters. The caller
// closes them after releasing the lock.
func (r *Runtime) signalWaitersLocked(sessionID string) []chan struct{} {
	waiters := r.waiters[sessionID]
	delete(r.waiters, sessionID)
	return waiters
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

// ActiveWorkspaceCount reports the running executions in one workspace.
func (r *Runtime) ActiveWorkspaceCount(workspaceID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	count := 0
	for _, execution := range r.active {
		if execution.workspaceID == workspaceID {
			count++
		}
	}
	return count
}

// Active reports whether the session has an open execution.
func (r *Runtime) Active(sessionID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active[sessionID] != nil
}

// beginRevert reserves the session while its files or projections change. No
// execution starts and no compaction begins until endRevert releases it, so a
// revert can never race a step against a half-restored worktree.
func (r *Runtime) beginRevert(sessionID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.active[sessionID] != nil || r.deleting[sessionID] ||
		r.compacting[sessionID] || r.reverting[sessionID] {
		return false
	}
	r.reverting[sessionID] = true
	return true
}

// endRevert releases a reservation. A prompt admitted while the revert ran may
// have been dequeued by the scheduler, so a fresh wake lets the runtime
// re-check it.
func (r *Runtime) endRevert(sessionID string) {
	r.mu.Lock()
	delete(r.reverting, sessionID)
	started, closed, root := r.started, r.closed, r.ctx
	r.mu.Unlock()
	if !started || closed {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(root, stopDescendantTimeout)
		defer cancel()
		session, err := r.store.GetSession(ctx, sessionID)
		if err != nil {
			return
		}
		r.Wake(context.Background(), sessionID, session.WorkspaceID)
	}()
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

// StreamingReasoning is the reasoning a session's live stream has shown so
// far, for the client that renders the thought while it arrives.
func (r *Runtime) StreamingReasoning(sessionID string) (messageID, reasoning string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stream, ok := r.streaming[sessionID]
	if !ok || stream.reasoning == "" {
		return "", "", false
	}
	return stream.messageID, stream.reasoning, true
}

// appendStreamingReasoning adds one reasoning delta to the live stream.
func (r *Runtime) appendStreamingReasoning(sessionID, messageID, delta string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stream := r.streaming[sessionID]
	if stream.messageID != messageID {
		stream = streamState{messageID: messageID}
	}
	stream.reasoning += delta
	r.streaming[sessionID] = stream
}

// Shutdown stops admission, interrupts every open execution as shutdown, and
// waits for them to flush their terminal events. It is idempotent. A shutdown
// interrupt preserves the execution's durable claim so the next server start
// resumes the work; a user stop releases the claim instead.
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

// resumeCmd asks the scheduler to start a recovery actor for a claimed
// session, even when no pending inbox item remains to deliver.
type resumeCmd struct {
	sessionID   string
	workspaceID string
}

type doneCmd struct {
	sessionID   string
	workspaceID string
	// accounted reports that the actor took a scheduler slot, so its
	// completion returns one.
	accounted bool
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
	// recovering marks queued sessions admitted by ResumeSuspended, which may
	// start with an empty pending inbox and run a continuation turn directly.
	recovering := map[string]bool{}
	wokeWhileActive := map[string]bool{}
	// lastServed orders workspaces for round-robin: the workspace served
	// longest ago runs next, and a workspace that never ran goes first.
	lastServed := map[string]int64{}
	var served int64
	activeGlobal := 0
	activeWorkspace := map[string]int{}

	// firstRunnable returns the session's first pending item no edit lock
	// holds, or nil when every pending item is held: a locked item waits in
	// the queue until its editor releases it, so a running edit never races
	// the delivery it is rewriting.
	firstRunnable := func(sessionID string) bool {
		ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
		defer cancel()
		items, err := r.store.ListPendingItems(ctx, sessionID)
		if err != nil {
			r.log.Warn("agent: read pending inbox", "session", sessionID, "error", err)
			return false
		}
		for i := range items {
			if r.opts.Locks == nil || r.opts.Locks.Held(sessionID, items[i].ID) == "" {
				return true
			}
		}
		return false
	}

	// hasRunnable reports whether the scheduler may start the session: it has
	// pending work, the queue is not paused, and no edit lock holds every
	// item back.
	hasRunnable := func(sessionID string) bool {
		ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
		defer cancel()
		if r.store.HasSessionMoveControl(ctx, sessionID) {
			return true
		}
		if r.store.InboxPaused(ctx, sessionID) {
			return false
		}
		return firstRunnable(sessionID)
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

	canRecover := func(sessionID string) bool {
		ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
		defer cancel()
		return !r.store.InboxPaused(ctx, sessionID)
	}

	startReady := func() {
		for activeGlobal < r.opts.GlobalLimit {
			workspaceID, sessionID, ok := pick()
			if !ok {
				return
			}
			isRecovery := recovering[sessionID]
			delete(recovering, sessionID)
			if r.Active(sessionID) {
				continue
			}
			if isRecovery {
				if !canRecover(sessionID) {
					continue
				}
			} else if !hasRunnable(sessionID) {
				continue
			}
			activeGlobal++
			activeWorkspace[workspaceID]++
			if !r.startActorMode(sessionID, workspaceID, true, isRecovery) {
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
			case resumeCmd:
				delete(paused, cmd.sessionID)
				if r.Active(cmd.sessionID) {
					continue
				}
				recovering[cmd.sessionID] = true
				enqueue(cmd.workspaceID, cmd.sessionID)
			case doneCmd:
				if cmd.accounted {
					activeGlobal--
					if activeWorkspace[cmd.workspaceID] > 0 {
						activeWorkspace[cmd.workspaceID]--
					}
				}
				woke := wokeWhileActive[cmd.sessionID]
				delete(wokeWhileActive, cmd.sessionID)
				if cmd.pause && !woke {
					paused[cmd.sessionID] = true
				} else if !r.Active(cmd.sessionID) && hasRunnable(cmd.sessionID) {
					enqueue(cmd.workspaceID, cmd.sessionID)
				}
			}
			startReady()
		}
	}
}

// startActor launches one execution goroutine. accounted reports whether the
// actor took a scheduler slot. It reports false when the session is already
// running or the runtime is shutting down.
func (r *Runtime) startActor(sessionID, workspaceID string, accounted bool) bool {
	return r.startActorMode(sessionID, workspaceID, accounted, false)
}

// startActorMode is startActor with an explicit recovery flag. The runtime
// mutex makes r.active the single owner of a session's actor: even concurrent
// wakes and recovery sweeps can never start two actors for one session.
func (r *Runtime) startActorMode(sessionID, workspaceID string, accounted, recovering bool) bool {
	// A session that is already running must not get a second actor. The
	// scheduler checks first; this guards the handoff. The wait-group count is
	// taken under the same lock Shutdown uses, so Shutdown's Wait can never
	// begin before it.
	r.mu.Lock()
	if _, exists := r.active[sessionID]; exists || r.closed || r.deleting[sessionID] || r.reverting[sessionID] {
		r.mu.Unlock()
		return false
	}
	execCtx, cancel := context.WithCancel(r.ctx)
	execution := &activeExecution{workspaceID: workspaceID, cancel: cancel, recovering: recovering}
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
		waiters := r.signalWaitersLocked(sessionID)
		r.mu.Unlock()
		// A foreground subagent call waits for terminal facts, so signal only
		// after the execution's events are flushed above.
		for _, wait := range waiters {
			close(wait)
		}
		if execution.succeeded {
			r.scheduleTitle(sessionID, workspaceID)
		}
		select {
		case r.cmds <- doneCmd{sessionID: sessionID, workspaceID: workspaceID, accounted: accounted, pause: pause}:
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
