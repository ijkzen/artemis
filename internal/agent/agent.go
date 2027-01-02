// Package agent is the session runtime: admission scheduling, the agent loop,
// and crash recovery over the durable event log.
//
// At most one execution runs per session, and OpenCode V2 semantics put no
// global or per-workspace execution quota above that. Each active session gets
// an on-demand goroutine that exits when its execution closes; scheduling is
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
	"github.com/ijkzen/artemis/internal/memory"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/snapshot"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/telemetry"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// Provisional runtime limits from the protocol and server-runtime decisions.
// Configuration may lower them later (#49).
const (
	DefaultInboxLimit        = state.DefaultInboxLimit
	DefaultInactivityTimeout = 5 * time.Minute
	// DefaultToolCancelGrace is the bounded cleanup grace after cancellation
	// before an unsettled tool call is closed as outcome_unknown. 250ms matches
	// ZCode's STREAMING_TOOL_CANCEL_DRAIN_TIMEOUT_MS and leaves >10x headroom
	// over measured cooperative (~0.5ms) and real shell termination (~24ms)
	// baselines from Phase 1 RuntimeCancellation (Codex's 100ms relies on Go-less
	// JoinHandle future drop and is intentionally not claimed here).
	DefaultToolCancelGrace = 250 * time.Millisecond
	// DefaultToolMaxConcurrency bounds concurrently executing tool calls inside
	// one parallel scheduling group (ZCode scheduler.ts:48 DEFAULT_MAX_CONCURRENCY
	// = 10, verified wired in turn-tools.ts). Non-parallel tools act as singleton
	// serial barriers between groups (P2-2, ADR-0037).
	DefaultToolMaxConcurrency = 10
	DefaultMaxRetries         = 10
	DefaultModel              = "default"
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

// StopHookCommand is one deterministic external command run before a turn
// finishes when Stop Hooks are configured. Non-zero exit feeds its bounded
// output tail back to the model.
type StopHookCommand struct {
	Command   []string
	TimeoutMs int64
}

// HarnessOptions configures optional agent-loop harness mechanisms (P1).
// Pointer booleans that default true are disabled only when explicitly set
// to false; aggressive mechanisms default off and opt in explicitly.
type HarnessOptions struct {
	// RepeatGuard (default true) warns on consecutive identical tool calls
	// (threshold 3) and same call + same result repeats in 10 batches (>=2).
	RepeatGuard *bool
	// AnomalyWarningBudget caps injected anomaly reminders per turn (<=0 uses 3).
	AnomalyWarningBudget int
	// StreamLoopGuard (default false) aborts and resends degenerate repetitive
	// streams or >=5 duplicate tool calls in one response (up to 2 resends).
	StreamLoopGuard bool
	// MaxSteps (default 0 = unlimited) caps steps per turn; the final step
	// keeps tools in the schema list, sets tool_choice="none", and ends with
	// an explicit step_limit outcome.
	MaxSteps int
	// VerifyEditGuard (default true) reminds a model once before finishing
	// after editing files when no shell command ran since the last edit.
	VerifyEditGuard *bool
	// MaxVerifyNudges bounds verify reminders per execution (<=0 uses 1).
	MaxVerifyNudges int
	// StopHooks are deterministic external commands (default none). Wired from
	// global config only; never enabled by default in benchmark/headless runs.
	StopHooks []StopHookCommand
	// MaxStopHookContinuations bounds stop-hook continuations per turn (<=0 uses 3).
	MaxStopHookContinuations int
}

// Options configures a runtime.
type Options struct {
	// Provider opens model streams. Nil uses provider.Unavailable, so a
	// prompt fails with a typed provider_unavailable execution instead of
	// inventing a response until provider configuration lands (#51).
	Provider provider.Provider
	// SuppressMemoryExtraction is a Go-only server option (never config/DB/UI)
	// set by headless `artemisd run`: root sessions still read memory rules
	// and indexes, but successful turns never schedule background extraction.
	SuppressMemoryExtraction bool
	// MemoryModelOptions maps a turn model reference to the lowest-reasoning
	// model reference and capped extraction maxOutputTokens (min 5000, model
	// limit). Wired by daemon through the model catalog; nil uses fallback.
	MemoryModelOptions func(ctx context.Context, workspaceID, modelRef string) (string, int64)
	// PromptPredictionEnabled reports whether next-prompt prediction is
	// currently enabled. Nil treats it as enabled. Wired by daemon from
	// global config `promptPrediction` on every request so a toggle off
	// takes effect immediately before any model call.
	PromptPredictionEnabled func() bool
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
	// InboxLimit bounds pending and delivering items per session. Zero uses
	// DefaultInboxLimit; a negative value disables the cap.
	InboxLimit int
	// InactivityTimeout bounds how long a provider stream may stay silent
	// before the read is treated as a retryable stall. Zero uses
	// DefaultInactivityTimeout.
	InactivityTimeout time.Duration
	// ToolCancelGrace bounds how long a cancelled/interrupted attempt waits for
	// started tool goroutines to commit their durable terminal fact after
	// cancellation before closing still-unfinished calls as tool.failed with
	// error type "outcome_unknown". The synthetic close never claims the tool's
	// side effects stopped: late real results are discarded (never overwrite
	// the durable outcome_unknown fact), and straggler goroutines stay tracked
	// in Runtime.RunningAbandonedTools() until they exit. Zero or negative uses
	// DefaultToolCancelGrace (250ms).
	ToolCancelGrace time.Duration
	// DeltaBatchWindow coalesces streamed text/reasoning deltas for live fan-out
	// (in-memory SessionSync streaming buffer and transient message.delta /
	// message.reasoning broker events). Durable message text accumulation and
	// terminal events are unaffected. Zero uses DefaultDeltaBatchWindow. A
	// negative value DISABLES coalescing (immediate per-delta publish, zero new
	// goroutines or timer). Go Options only — never a config file key.
	DeltaBatchWindow time.Duration
	// DeltaBatchMaxBytes triggers an immediate flush when pending delta bytes
	// reach this size (ZCode 4096). Zero or negative uses default 4096.
	DeltaBatchMaxBytes int
	// DeltaBatchMaxEvents triggers an immediate flush once this many raw
	// provider deltas arrive since the last flush (ZCode 128). Zero or negative
	// uses default 128.
	DeltaBatchMaxEvents int
	// ToolMaxConcurrency caps parallel tool execution groups at this size while
	// non-parallel tools (per tool.SafetyInfo metadata) act as singleton serial
	// barriers between groups (P2-2, ADR-0037). Zero uses
	// DefaultToolMaxConcurrency (10); a negative value DISABLES tool scheduling
	// (exact legacy immediate goroutine-per-call fan-out, zero group channels).
	// Go Options only — not an internal/config key. Parallel grouping never
	// changes durable tool.called order or provider-order result return.
	ToolMaxConcurrency int
	// toolSchedCapOnly is an unexported benchmark ablation knob: apply group
	// chunking/cap without serial barriers (all calls classified parallel).
	toolSchedCapOnly bool
	// MaxRetries bounds how many times one step retries a failed or stalled
	// provider request. Zero uses DefaultMaxRetries (10); a negative value
	// disables retries.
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
	// Harness configures optional P1 loop guardrails and delivery gates.
	// Zero value enables the gentle default-on guards and leaves aggressive
	// guards / external stop commands disabled.
	Harness HarnessOptions
	// ContextWindow is an optional fallback context window in tokens. Zero
	// leaves an unknown model window unknown (never auto-compacted).
	ContextWindow int64
	// CompactionKeepTokens bounds the kept window after a compaction. Zero
	// uses DefaultCompactionKeepTokens unless CompactionKeepTokensSet or a
	// workspace policy explicitly sets 0.
	CompactionKeepTokens int64
	// CompactionKeepTokensSet lets a caller configure keep.tokens: 0.
	CompactionKeepTokensSet bool
	// CompactionReserveTokens is the legacy reserve option. When CompactionBuffer
	// is nil, a positive value is used as an explicit buffer.
	CompactionReserveTokens int64
	// CompactionAuto overrides compaction.auto for direct runtime callers.
	// Nil defaults to true. False disables threshold auto-compaction;
	// overflow self-rescue and manual compaction still run (P1-5).
	CompactionAuto *bool
	// CompactionBuffer overrides compaction.buffer for direct callers. Nil
	// uses the upstream max(10%, 16000 when window >= 32000) reserve.
	CompactionBuffer *int64
	// CompactionPolicyForWorkspace resolves live compaction settings for a
	// workspace (config compaction.auto/buffer/keep.tokens). Non-nil fields
	// override the direct Options fields.
	CompactionPolicyForWorkspace func(ctx context.Context, workspaceID string) CompactionPolicy
	// OutputLimitForSession resolves the model output limit for manual
	// compaction requests. Nil uses execution or default output limits.
	OutputLimitForSession func(ctx context.Context, sessionID string) int64
	// Snapshots captures file snapshots at step boundaries for change display
	// and future snapshot tooling.
	// Nil disables snapshot capture with a diagnostic; a session in a non-Git directory is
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
	// CompactionSystemPrompt resolves the compaction agent profile's own system
	// prompt for a workspace (without environment, instruction, MCP, or skill
	// sections). Nil falls back to the built-in compaction profile prompt.
	CompactionSystemPrompt func(ctx context.Context, workspaceID string) (string, error)
	// SubagentProfiles loads the session's resolved agent profiles (including
	// namespaced additional-root profiles when sessionID is set) for subagent
	// selection and tool descriptions. Nil loads built-ins only.
	SubagentProfiles func(ctx context.Context, workspaceID, sessionID string) (map[string]definition.Agent, error)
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
	// Hooks receives session context, compaction, generate, title,
	// model.request, HTTP, and retry hook events. Nil runs no hooks.
	Hooks *hook.Registry
	// MaxResumeAttempts bounds automatic restart resumes for one uncompleted
	// execution claim (root claim or background subagent child claim) before
	// it is closed as failed with code
	// resume_exhausted. A claim is counted before each resume runs and the
	// counter resets only when a terminal event releases the claim (a
	// shutdown interrupt keeps it). Zero uses DefaultMaxResumeAttempts (10);
	// negative disables the bound.
	MaxResumeAttempts int
	// Telemetry, when non-nil, records opt-in execution spans and
	// low-cardinality metrics (Phase 1 / P1-5). Nil disables telemetry with only
	// a nil check on hot paths: no clock reads, span allocations, or behavior
	// changes. It never alters scheduling, retry, or compaction defaults.
	Telemetry *telemetry.Recorder
}

// CompactionPolicy is the resolved compaction.auto, buffer, and keep.tokens
// policy. Nil pointer fields are unset and fall back to built-in defaults.
type CompactionPolicy struct {
	Auto       *bool
	Buffer     *int64
	KeepTokens *int64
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
	// Model carries the turn's full pair selection `provider/model#variant`;
	// the model's variant settings supply the reasoning/thinking options in
	// the provider registry, so there is no separate effort override here.
	// AgentRules is the profile's agent-layer permission rules. They ride the
	// tool calls' permission requests, so the plan profile's `shell * ask`
	// gates a plan session at the gate, not only in the tool advertisement.
	AgentRules []permission.Rule
	// MemoryRoots lists [user, host, project] roots for main memory on root
	// sessions; nil or empty disables memory for this session/execution.
	MemoryRoots []string
	MemoryNonce string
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
// holds nothing. Held is called on the scheduler loop goroutine when applying
// eligibility results, so implementations must stay an in-memory, non-blocking
// lookup with no store I/O.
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
	if o.InboxLimit == 0 {
		o.InboxLimit = DefaultInboxLimit
	}
	if o.InactivityTimeout == 0 {
		o.InactivityTimeout = DefaultInactivityTimeout
	}
	if o.ToolCancelGrace <= 0 {
		o.ToolCancelGrace = DefaultToolCancelGrace
	}
	if o.DeltaBatchWindow == 0 {
		o.DeltaBatchWindow = DefaultDeltaBatchWindow
	}
	if o.DeltaBatchMaxBytes <= 0 {
		o.DeltaBatchMaxBytes = DefaultDeltaBatchMaxBytes
	}
	if o.DeltaBatchMaxEvents <= 0 {
		o.DeltaBatchMaxEvents = DefaultDeltaBatchMaxEvents
	}
	if o.ToolMaxConcurrency == 0 {
		o.ToolMaxConcurrency = DefaultToolMaxConcurrency
	}
	if o.MaxRetries == 0 {
		o.MaxRetries = DefaultMaxRetries
	} else if o.MaxRetries < 0 {
		o.MaxRetries = 0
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
	if o.CompactionKeepTokens < 0 {
		o.CompactionKeepTokens = DefaultCompactionKeepTokens
		o.CompactionKeepTokensSet = false
	}
	if o.CompactionBuffer == nil && o.CompactionReserveTokens > 0 {
		reserve := o.CompactionReserveTokens
		o.CompactionBuffer = &reserve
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
	// loopDone closes only after loop exits and schedCheckWG (all spawned
	// eligibility probe goroutines) has drained to zero. Shutdown waits on it
	// when the runtime was started so Shutdown returning guarantees no
	// scheduler or probe goroutine can touch the store afterwards (P2-1).
	loopDone     chan struct{}
	schedCheckWG sync.WaitGroup
	// abandonedTools counts tool goroutines closed as outcome_unknown after
	// ToolCancelGrace whose underlying Run goroutine has not exited yet. Atomic
	// and Runtime-scoped so stragglers stay visible even after their execution
	// and stepTools values are gone. Normal tools never touch it.
	abandonedTools atomic.Int64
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
	// compactLocks holds refcounted per-session compaction lock entries.
	// Summaries in different sessions run concurrently; one session never runs
	// two summaries at once. compactLockMu guards map access and entry.refs;
	// entry.mu provides mutual exclusion. Entries are removed ONLY when refs
	// hits 0 (neither held nor awaited), so no two locks for one session can
	// coexist and idle sessions leave zero map entries (P2-5, ADR-0034).
	compactLockMu sync.Mutex
	compactLocks  map[string]*compactLockEntry
	// compactWaiters are in-memory completion notifications for durable manual
	// compaction controls, keyed by control/compaction ID.
	compactWaiters map[string][]chan struct{}
	// compactInflight holds the one in-process CompactSession call per
	// session while it runs so overlapping callers share one outcome
	// regardless of when their SQL control writes land. Guarded by mu; an
	// entry is removed as soon as its call settles.
	compactInflight map[string]*compactInflightCall
	// titling prevents duplicate background title requests while a session
	// remains untitled.
	titling map[string]bool
	// memoryStore holds shared per-root index locks and caches across all
	// sessions and background extraction runs in this Runtime.
	memoryStore *memory.Store
	// memoryFallbackNonces caches random per-session <untrusted-...> nonces when
	// a caller omitted TurnContext.MemoryNonce.
	memoryFallbackNonces sync.Map
	// memoryExtraction holds per-session extraction scheduler states.
	memoryExtractionOnce sync.Once
	memoryExtraction     *memoryExtractionManager
	// promptPrediction holds per-session in-flight prediction cancellations
	// and the small terminal-result LRU cache. Memory-only (never persisted).
	promptPredictionOnce sync.Once
	promptPredictionMgr  *promptPredictionManager
	// instructionMu guards instructionInFlight, the per-session set of AGENTS.md
	// paths currently being loaded. The map is memory-only and claims are
	// released once the load settles; durable message metadata is the lasting
	// ledger for paths still in active model history.
	instructionMu       sync.Mutex
	instructionInFlight map[string]map[string]bool
	// snapshotDisabled remembers sessions whose directory is not a Git work
	// tree (value = workspaceID string so workspace delete can clean entries
	// without store reads), so the diagnostic is logged once instead of at
	// every step. Cleaned on session/workspace delete (P2-5).
	snapshotDisabled sync.Map
	// streaming holds the in-progress assistant text for a session. It is
	// memory-only: a reconnecting client uses it to replace its buffer, and a
	// restart loses it.
	streaming map[string]streamState
	started   bool
	closed    bool
	// paused blocks new actor admissions for an idle server update without
	// cancelling active executions; cleared on shutdown or UnpauseAdmission.
	paused bool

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
	// execID holds this actor's durable execution ID once AppendClaimedBatch
	// commits in execute. Atomic because targeted Stop reads it on caller
	// goroutines while execute writes it once on the execution goroutine.
	// Nil before durable start: an expected ID cannot match it (a client can
	// only know an execution ID that is already durable).
	execID atomic.Pointer[string]
	// startedAt is set under r.mu when startActorMode inserts this actor into
	// r.active and never changes afterwards. Targeted Stop uses it as a cutoff
	// so post-match SQL walks never cancel descendants admitted for a later
	// execution that could only register after r.mu was released.
	startedAt time.Time
	// step is the execution's step counter. Only the execution goroutine
	// touches it.
	step int64
	// stepOpen marks that the current step's step.started is durable and its
	// step.ended has not been written yet. Only the execution goroutine touches it.
	stepOpen bool
	// maxStepsFinal marks the final allowed step of a MaxSteps-bounded turn.
	// Only the execution goroutine reads/writes it.
	maxStepsFinal bool
	// editedUnverified tracks whether a successful edit/write/patch has not
	// yet been followed by any shell command in this execution.
	editedUnverified bool
	// verifyNudges counts post-edit verification reminders in this execution.
	verifyNudges int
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
	// memoryRoots and memoryNonce carry pinned per-session memory context
	// resolved with the system prompt. Nil memoryRoots disables memory.
	memoryRoots []string
	memoryNonce string
	// recovering marks an actor started by ResumeSuspended for a claim that
	// survived a restart. It injects the durable restart prompt once and, when
	// the crashed turn's item was already consumed, runs one continuation turn
	// without an inbox item. Only the execution goroutine touches it.
	recovering bool
	// bypassItemID names one pending queue item allowed to deliver despite a
	// paused queue (ZCode keepQueueAndSend). Set at actor creation, cleared on
	// the execution goroutine once picked.
	bypassItemID string
	// interruptedToolBatch records that cancellation reached a turn's tool
	// batch (running calls or permission asks), selecting ZCode's tool-use
	// interrupt marker text. Only the execution goroutine touches it.
	interruptedToolBatch bool
	// userStop marks an explicit user stop (Interrupt/InterruptExpected or
	// control decline) before cancel, so cancelled tools' model-side results
	// carry userStopped metadata. Atomic: tool goroutines read it at close.
	userStop atomic.Bool
}

func (e *activeExecution) setExecutionID(id string) {
	e.execID.Store(&id)
}

func (e *activeExecution) executionID() string {
	if p := e.execID.Load(); p != nil {
		return *p
	}
	return ""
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
		store:               store,
		opts:                opts,
		log:                 opts.Logger,
		cmds:                make(chan any, 1024),
		loopDone:            make(chan struct{}),
		active:              map[string]*activeExecution{},
		deleting:            map[string]bool{},
		waiters:             map[string][]chan struct{}{},
		bgSubagentWatchers:  map[string]bool{},
		fgSubagents:         map[string]map[*foregroundSubagent]struct{}{},
		instructionInFlight: map[string]map[string]bool{},
		compactWaiters:      map[string][]chan struct{}{},
		compactInflight:     map[string]*compactInflightCall{},
		titling:             map[string]bool{},
		memoryStore:         memory.NewStore(),
		streaming:           map[string]streamState{},
		stopped:             make(chan struct{}),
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

// WakeItem tells the scheduler to start one specific pending inbox item even
// while the session's queue is durably paused (ZCode keepQueueAndSend). Only
// that item bypasses the pause; remaining queue items stay pending and paused.
func (r *Runtime) WakeItem(ctx context.Context, sessionID, workspaceID, itemID string) {
	if itemID == "" {
		r.Wake(ctx, sessionID, workspaceID)
		return
	}
	r.mu.Lock()
	started, closed, deleting, root := r.started, r.closed, r.deleting[sessionID], r.ctx
	r.mu.Unlock()
	if !started || closed || deleting {
		return
	}
	select {
	case r.cmds <- wakeCmd{sessionID: sessionID, workspaceID: workspaceID, bypassItemID: itemID}:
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
// execution is interrupted as superseded, keeping its own started message in
// the transcript (never re-queued), and the caller's wake starts the promoted
// one once the old actor exits.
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

// pauseOnError holds the session's queue when a turn failed with other work
// still queued, so the queue does not fire the next item into the same failure.
// Callers pass no excludeID unless the failing item leaves 'pending' in the
// same terminal batch; a paused queue with no other pending queue items stays
// alone so the next prompt never wedges on a pause nobody knows they owe.
func (r *Runtime) pauseOnError(ctx context.Context, sessionID string) (state.EventInput, bool) {
	return r.pauseOnErrorExcluding(ctx, sessionID, "")
}

func (r *Runtime) pauseOnErrorExcluding(ctx context.Context, sessionID, excludeItemID string) (state.EventInput, bool) {
	if !r.queueHoldsPendingQueueWork(ctx, sessionID, excludeItemID) {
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

// queueHoldsPendingQueueWork reports whether non-consumed queue-delivery items
// other than excludeItemID remain in the session's inbox (pending now or being
// reset back to pending by the caller's batch, like panic recovery). Excluded
// IDs cover the item this batch consumes or resets. Unlike checking only
// ListPendingItems before commit, this never misses an item mid-reset.
func (r *Runtime) queueHoldsPendingQueueWork(ctx context.Context, sessionID, excludeItemID string) bool {
	items, err := r.store.ListInbox(ctx, sessionID)
	if err != nil {
		return false
	}
	for _, item := range items {
		if item.ID != excludeItemID && item.Delivery == protocol.InboxDeliveryQueue {
			return true
		}
	}
	return false
}

// RunningAbandonedTools returns the current number of tool goroutines whose
// tool.called was closed durably as outcome_unknown after ToolCancelGrace
// expired and whose goroutines have not exited yet. A non-zero value means
// uncooperative Go code may still be running and its external side effects are
// not guaranteed to have stopped; the count drops to 0 only as each straggler
// goroutine actually exits. Default runtime without any stragglers reports 0.
func (r *Runtime) RunningAbandonedTools() int64 {
	if r == nil {
		return 0
	}
	return r.abandonedTools.Load()
}

// Interrupt asks the session's running execution to stop and cascades to every
// running descendant, so a parent interrupt stops its subagent tree. It
// reports whether the requested session itself had an open execution; an idle
// session is left untouched except for its running children. A user interrupt
// closes with execution.interrupted(user) and releases the durable claim, so
// neither this process nor a later restart auto-resumes the stopped turn.
// See InterruptTree for the explicit cancel-dispatch, ack and terminal contracts.
func (r *Runtime) Interrupt(sessionID string) bool {
	_, open := r.InterruptTree(sessionID)
	return open
}

// InterruptTree performs Interrupt and also returns the descendant session IDs
// resolved for the stop (so HTTP handlers can cancel descendant background jobs
// without issuing a second DescendantSessionIDs query). Three explicit
// contracts (P2-1, ADR-0038):
//   - Cancel dispatch (memory): the target's own cancel signal is dispatched
//     under r.mu BEFORE any SQLite query, so descendant-tree store latency never
//     delays stopping the target execution, and a child spawned after the tree
//     walk starts is still covered by the parent's cancelled context in
//     StartSubagent.
//   - Ack (this call's return): returns only after dispatching cancel to every
//     active execution in the resolved tree (re-checked under r.mu) and
//     durably releasing idle sessions' execution claims through per-session
//     ReleaseExecutionClaim, so a restart never auto-resumes work the user
//     stopped. Slow store I/O can still delay ack by design; cancel dispatch of
//     the target does not wait on it.
//   - Terminal completion: actors flush interrupted terminal events on their
//     own goroutines and are observed through durable execution.interrupted
//     events in each session's log, not by the ack return itself.
func (r *Runtime) InterruptTree(sessionID string) ([]string, bool) {
	r.mu.Lock()
	open := r.active[sessionID] != nil
	if target := r.active[sessionID]; target != nil {
		r.cancelPending(sessionID, permission.CancelInterrupted)
		target.userStop.Store(true)
		target.cancel()
	}
	r.mu.Unlock()

	// Read the descendant tree once (target already cancelled above).
	ctx, cancel := context.WithTimeout(context.Background(), stopDescendantTimeout)
	descendants, err := r.store.DescendantSessionIDs(ctx, sessionID)
	cancel()
	if err != nil {
		r.log.Warn("agent: read subagent tree for interrupt", "session", sessionID, "error", err)
	}

	all := make([]string, 0, len(descendants)+1)
	all = append(all, sessionID)
	all = append(all, descendants...)

	r.mu.Lock()
	var idle []string
	for _, id := range all {
		execution := r.active[id]
		if execution == nil {
			idle = append(idle, id)
			continue
		}
		// The default reason is user; shutdown may already have claimed the
		// execution, and a user stop must not relabel it.
		r.cancelPending(id, permission.CancelInterrupted)
		execution.userStop.Store(true)
		execution.cancel()
	}
	r.mu.Unlock()

	// A user stop on an idle session must also clear any unreleased claim (for
	// example a claim left claimed while its queue was paused), or a restart
	// would resume work the user explicitly stopped.
	r.releaseIdleClaims(idle)
	return descendants, open
}

// InterruptExpected performs a generation-targeted user stop on sessionID for
// the open execution whose durable execution ID equals expectedExecutionID
// (P2-3, ADR-0039). It returns (applied, descendants):
//   - If sessionID has no open execution, or its current open execution's ID
//     differs from expectedExecutionID (including an actor whose durable batch
//     has not committed yet), it is a pure in-memory NO-OP: returns
//     (false, nil), executes zero SQL, cancels no execution or pending ask,
//     releases no idle claim, and changes no inbox or job state.
//   - If matched under r.mu, it dispatches the target's cancel in the SAME r.mu
//     critical section (before any SQL), then resolves descendants once and
//     cancels active descendants admitted at or before the stop cutoff and
//     releases idle descendant claims via per-session ReleaseExecutionClaim.
//     Returns (true, descendants) where descendants are descendant session IDs
//     eligible for caller-side jobs cancellation (excluding sessionID itself).
//
// Target attribution across the tree SQL window: the Step-3 descendant loop
// never includes sessionID itself (and defensively skips it), so once matched
// execution A is cancelled in Step 1, a successor execution B that starts on
// sessionID while DescendantSessionIDs runs can never be cancelled by this call.
// Descendant active executions are only cancelled when startedAt <= cutoff
// (captured under r.mu before A's slot can pass to B), excluding actors admitted
// for B after the stop decision; StartSubagent's own ctx checks discard or stop
// children racing a cancelled parent context.
func (r *Runtime) InterruptExpected(sessionID, expectedExecutionID string) (bool, []string) {
	r.mu.Lock()
	target := r.active[sessionID]
	if target == nil || target.executionID() != expectedExecutionID {
		r.mu.Unlock()
		return false, nil
	}
	cutoff := time.Now()
	r.cancelPending(sessionID, permission.CancelInterrupted)
	target.userStop.Store(true)
	target.cancel()
	r.mu.Unlock()

	// Read the descendant tree once (target root already cancelled in Step 1).
	ctx, cancel := context.WithTimeout(context.Background(), stopDescendantTimeout)
	descendants, err := r.store.DescendantSessionIDs(ctx, sessionID)
	cancel()
	if err != nil {
		r.log.Warn("agent: read subagent tree for targeted interrupt", "session", sessionID, "error", err)
	}

	var treeIDs []string
	var idle []string
	r.mu.Lock()
	for _, id := range descendants {
		if id == sessionID {
			continue
		}
		execution := r.active[id]
		if execution == nil {
			idle = append(idle, id)
			treeIDs = append(treeIDs, id)
			continue
		}
		if execution.startedAt.After(cutoff) {
			continue
		}
		r.cancelPending(id, permission.CancelInterrupted)
		execution.userStop.Store(true)
		execution.cancel()
		treeIDs = append(treeIDs, id)
	}
	r.mu.Unlock()

	r.releaseIdleClaims(idle)
	return true, treeIDs
}

func (r *Runtime) releaseIdleClaims(idle []string) {
	if len(idle) == 0 {
		return
	}
	releaseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, id := range idle {
		if err := r.store.ReleaseExecutionClaim(releaseCtx, id); err != nil {
			r.log.Warn("agent: release idle execution claim on interrupt", "session", id, "error", err)
		}
	}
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

// PauseIfIdle atomically blocks new actor admissions and reports true only
// when no session execution or in-process manual compaction is running. An
// idle server updater holds this pause until Shutdown replaces the process.
func (r *Runtime) PauseIfIdle() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || len(r.active) != 0 || len(r.compactInflight) != 0 {
		return false
	}
	r.paused = true
	return true
}

// UnpauseAdmission reopens actor admissions after a paused upgrade attempt
// that did not replace the process.
func (r *Runtime) UnpauseAdmission() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paused = false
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
	started := r.started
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
			if started {
				// loop closes loopDone only after its own exit and after every
				// in-flight eligibility probe goroutine has finished store I/O.
				<-r.loopDone
			}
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

func (r *Runtime) clearStreamingMessage(sessionID, messageID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if stream, ok := r.streaming[sessionID]; ok && stream.messageID == messageID {
		delete(r.streaming, sessionID)
	}
}

// startActor launches one execution goroutine directly, outside the scheduler
// queue (used by foreground subagents). It reports false when the session is
// already running or the runtime is shutting down.
func (r *Runtime) startActor(sessionID, workspaceID string) bool {
	return r.startActorMode(sessionID, workspaceID, false)
}

// startActorMode is startActor with an explicit recovery flag. The runtime
// mutex makes r.active the single owner of a session's actor: even concurrent
// wakes and recovery sweeps can never start two actors for one session.
func (r *Runtime) startActorMode(sessionID, workspaceID string, recovering bool, bypassItemID ...string) bool {
	// A session that is already running must not get a second actor. The
	// scheduler checks first; this guards the handoff. The wait-group count is
	// taken under the same lock Shutdown uses, so Shutdown's Wait can never
	// begin before it.
	r.mu.Lock()
	if _, exists := r.active[sessionID]; exists || r.closed || r.paused || r.deleting[sessionID] {
		r.mu.Unlock()
		return false
	}
	execCtx, cancel := context.WithCancel(r.ctx)
	execution := &activeExecution{workspaceID: workspaceID, cancel: cancel, recovering: recovering, startedAt: time.Now()}
	if len(bypassItemID) > 0 {
		execution.bypassItemID = bypassItemID[0]
	}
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
		case r.cmds <- doneCmd{sessionID: sessionID, workspaceID: workspaceID, pause: pause}:
		case <-r.ctx.Done():
		}
	}()
	return true
}

// defaultRetryDelay follows OpenCode retry.ts: 2s base, x2 backoff, 10s spacing
// cap, jittered 0.8x-1.2x. Retry-After (when longer) is applied in retryDelay.
func defaultRetryDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	delay := 2 * time.Second << min(attempt-1, 3) // 2s, 4s, 8s, 16s
	if delay > 10*time.Second {
		delay = 10 * time.Second
	}
	return delay*8/10 + time.Duration(jitter()*float64(delay*2/5))
}
