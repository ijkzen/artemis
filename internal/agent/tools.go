package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/ijkzen/artemis/internal/memory"
	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/telemetry"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// toolDefinitionsIn returns the tools advertised for one workspace: the static
// set plus that workspace's ready MCP tools. It is what a provider request
// carries, so a turn never sees a tool of a failed or pending server.
func (r *Runtime) toolDefinitionsIn(workspaceID string) []provider.ToolDefinition {
	if r.opts.Tools == nil {
		return nil
	}
	return r.opts.Tools.DefinitionsFor(workspaceID)
}

// toolProfile is the agent profile's tool filter: a deny wins over an allow,
// and a nil allow list means every tool.
type toolProfile struct {
	allow []string
	deny  []string
}

// allows reports whether name may be advertised and executed.
func (p toolProfile) allows(name string) bool {
	for _, denied := range p.deny {
		if denied == "*" || denied == name {
			return false
		}
	}
	if p.allow == nil {
		return true
	}
	for _, allowed := range p.allow {
		if allowed == name {
			return true
		}
	}
	return false
}

// filterToolDefinitions applies the profile allow/deny filter and automation
// visibility rules shared by request tools and settings tool summaries.
func filterToolDefinitions(definitions []provider.ToolDefinition, profile toolProfile, automationTurn bool, automationID string) []provider.ToolDefinition {
	out := make([]provider.ToolDefinition, 0, len(definitions))
	for _, definition := range definitions {
		if automationTurn && tool.IsAutomationMutationTool(definition.Name) {
			continue
		}
		if strings.TrimSpace(automationID) == "" && definition.Name == tool.CronPauseSelfName {
			continue
		}
		if profile.allows(definition.Name) {
			out = append(out, definition)
		}
	}
	return out
}

// AdvertisedToolNames returns the exact tool names a normal (non-automation)
// turn of the given allow/deny profile advertises from this workspace's tool
// inventory, using the same filter toolDefinitionsFor applies.
func (r *Runtime) AdvertisedToolNames(workspaceID string, allow, deny []string) []string {
	definitions := filterToolDefinitions(r.toolDefinitionsIn(workspaceID), toolProfile{allow: allow, deny: deny}, false, "")
	names := make([]string, 0, len(definitions))
	for _, definition := range definitions {
		names = append(names, definition.Name)
	}
	return names
}

// StaticBuiltinToolNames filters the static built-in tool names with the same
// non-automation rules, for callers with no runtime attached.
func StaticBuiltinToolNames(allow, deny []string) []string {
	names := make([]string, 0, len(tool.Builtins()))
	for _, built := range tool.Builtins() {
		names = append(names, built.Name())
	}
	sort.Strings(names)
	definitions := make([]provider.ToolDefinition, 0, len(names))
	for _, name := range names {
		definitions = append(definitions, provider.ToolDefinition{Name: name})
	}
	filtered := filterToolDefinitions(definitions, toolProfile{allow: allow, deny: deny}, false, "")
	out := make([]string, 0, len(filtered))
	for _, definition := range filtered {
		out = append(out, definition.Name)
	}
	return out
}

// toolDefinitionsFor filters the advertised tools for one agent profile and
// appends the callable subagent profiles to the subagent description. An
// automation turn also hides the mutation tools: a scheduled run may read its
// own task and pause itself, but must not create, change, or delete one.
func (r *Runtime) toolDefinitionsFor(ctx context.Context, profile toolProfile, workspaceID, sessionID, agentID string,
	agentRules []permission.Rule, automationTurn bool, automationID string) []provider.ToolDefinition {
	definitions := filterToolDefinitions(r.toolDefinitionsIn(workspaceID), profile, automationTurn, automationID)
	for i := range definitions {
		if definitions[i].Name == "task" {
			definitions[i].Description = r.subagentToolDescription(ctx, definitions[i].Description, workspaceID, sessionID, agentID, agentRules)
		}
	}
	return definitions
}

// automationIDFromSource extracts the owning automation ID from a scheduled
// run's inbox source: the run ID starts with "<automationID>:".
func automationIDFromSource(sourceType, sourceID string) string {
	if sourceType != state.InboxSourceAutomation {
		return ""
	}
	id, ok := protocol.AutomationIDFromRunID(strings.TrimSpace(sourceID))
	if !ok {
		return ""
	}
	return id
}

// toolRunSlot carries one tool goroutine's outcome back to the stream reader.
// Each goroutine writes only its own slot before calling Done on the group.
const failureTypeOutcomeUnknown = "outcome_unknown"

// terminalToolFact is one computed (not yet persisted) terminal tool outcome
// produced by executeToolCall. Persistence happens ONLY through slot's
// commitTerminal under slot.mu so a grace-expired outcome_unknown close and the
// goroutine's own result can never both write durable events.
type terminalToolFact struct {
	success     bool
	name        string
	failureType string
	message     string
	content     []protocol.ToolContentPart
	metadata    json.RawMessage
	durationMs  int64
	userStopped bool
}

// toolRunSlot carries one started tool call's terminal state shared between
// its goroutine and the execution thread's grace-bounded drain. Exactly one of
// {real durable terminal committed, outcome_unknown close} wins under mu.
type toolRunSlot struct {
	mu       sync.Mutex
	done     chan struct{}
	doneOnce sync.Once

	finished         bool   // under mu: terminal commit phase finished by goroutine
	closedUnknown    bool   // under mu: closed by grace timer (late results must be dropped)
	durableWritten   bool   // under mu: real terminal event successfully appended to log
	failureType      string // under mu: durable failure type ("" for tool.success)
	abandonedCounted bool   // under mu: counted in Runtime.abandonedTools, not yet decremented
	err              error
	outcome          toolCallOutcome
	span             *telemetry.Span

	stagePrepareNs atomic.Int64 // updated by stage observer on tool goroutine
	stagePermNs    atomic.Int64
	stageRunNs     atomic.Int64

	callID  string
	input   string
	name    string
	started time.Time
}

func newToolRunSlot(call provider.ToolCall, callID string) *toolRunSlot {
	return &toolRunSlot{
		done:    make(chan struct{}),
		callID:  callID,
		input:   call.Input,
		name:    call.Name,
		started: time.Now(),
		outcome: toolCallOutcome{
			name: call.Name, input: call.Input, ran: true,
		},
	}
}

func (s *toolRunSlot) closeDone() {
	s.doneOnce.Do(func() { close(s.done) })
}

func (s *toolRunSlot) setSpan(span *telemetry.Span) {
	s.mu.Lock()
	s.span = span
	s.mu.Unlock()
}

func (s *toolRunSlot) getOutcome() toolCallOutcome {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.outcome
}

func (s *toolRunSlot) getErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// commitTerminal writes the goroutine's durable tool terminal fact and records
// slot outcome/err ONLY if the slot was not already closed as outcome_unknown
// by the grace timer. Returns true iff this real commit won. Holding s.mu across
// the single SQLite append serializes it atomically with closeSlotOutcomeUnknown
// (which takes microseconds to write one terminal fact), guaranteeing at most
// one durable terminal fact and preventing ToolExchanges replay from ever seeing
// a late tool.success overwrite an outcome_unknown tool.failed.
func (s *toolRunSlot) commitTerminal(ctx context.Context, r *Runtime, sessionID string, out toolCallOutcome, term terminalToolFact, callErr error) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closedUnknown || s.finished {
		// Already closed as outcome_unknown (or already committed): discard late
		// result completely — never touch durable store or slot fields.
		return false
	}
	s.finished = true
	var err error
	if term.success {
		content := term.content
		if content == nil {
			content = []protocol.ToolContentPart{}
		}
		err = r.recordToolSuccess(ctx, sessionID, s.callID, term.name,
			&tool.Result{Content: content, Metadata: term.metadata}, term.durationMs)
	} else {
		metadata := term.metadata
		if term.userStopped && term.failureType == "aborted" {
			metadata = markUserStoppedMetadata(metadata)
		}
		err = r.failTool(ctx, sessionID, s.callID, term.name, term.failureType, term.message,
			term.content, metadata, term.durationMs)
	}
	s.outcome = out
	if err != nil {
		s.err = &turnFailure{code: "internal_error", message: "cannot record the tool result"}
		return false
	}
	if term.success {
		s.failureType = ""
	} else {
		s.failureType = term.failureType
	}
	s.durableWritten = true
	s.err = callErr
	return true
}

// commitPanic writes the single internal_error tool.failed for a panicking tool
// goroutine unless the grace timer already closed it as outcome_unknown.
func (s *toolRunSlot) commitPanic(ctx context.Context, r *Runtime, sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finished || s.closedUnknown {
		return
	}
	s.finished = true
	const msg = "The tool call failed because of an internal error."
	s.outcome = toolCallOutcome{name: s.name, input: s.input, ran: true, succeeded: false}
	err := r.failTool(ctx, sessionID, s.callID, s.name, "internal_error", msg, nil, nil,
		time.Since(s.started).Milliseconds())
	if err != nil {
		s.err = &turnFailure{code: "internal_error", message: "cannot record the tool result"}
	} else {
		s.err = &turnFailure{code: "panic", message: "internal error"}
	}
}

// toolCallOutcome summarizes one finished tool call for per-turn guardrails
// without reading tool implementation internals. resultText is model-visible.
type toolCallOutcome struct {
	name       string
	input      string
	ran        bool
	succeeded  bool
	resultText string
}

// stepTools runs one attempt's tool calls concurrently as the provider stream
// emits them. Only the execution goroutine calls start, len, wait, and stop, and
// never calls start after it has stopped. Per-source order is preserved by
// persisting each call's tool.called before launching its goroutine. After P1-2
// a call's durable terminal fact is committed atomically either by its own
// goroutine OR, when cancellation grace expires first, by the grace drain as
// tool.failed(outcome_unknown); straggler goroutines never write a second fact.
type stepTools struct {
	runtime        *Runtime
	execution      *activeExecution
	sessionID      string
	workspaceID    string
	skills         tool.SkillStore
	profile        toolProfile
	agentRules     []permission.Rule
	memoryRoots    []string
	model          string
	automationID   string
	automationTurn bool

	disableAll bool // maxSteps final step: never execute model tool calls locally

	ctx     context.Context
	cancel  context.CancelFunc
	stopped bool // execution-goroutine only: stop() grace already applied once

	// Tool scheduling (P2-2, ADR-0037). planner and safetyMemo are only touched
	// by the execution actor goroutine in start(); schedMu guards group.pending
	// between start() and worker releaseGroup(). Lazy-created on first start()
	// when toolMaxConcurrency > 0 so tool-less turns allocate nothing extra.
	toolMaxConcurrency int
	schedCapOnly       bool
	schedMu            sync.Mutex
	planner            *toolGroupPlanner
	safetyMemo         map[string]bool

	// env is built lazily on the first call and shared read-only: Execute
	// copies it per call. slots holds one heap slot per started call.
	env   *tool.Env
	slots []*toolRunSlot
	wg    sync.WaitGroup
}

func newStepTools(ctx context.Context, r *Runtime, sessionID, workspaceID string, execution *activeExecution) *stepTools {
	child, cancel := context.WithCancel(ctx)
	return &stepTools{
		runtime:            r,
		execution:          execution,
		sessionID:          sessionID,
		workspaceID:        workspaceID,
		skills:             execution.skills,
		profile:            execution.profile,
		agentRules:         execution.agentRules,
		memoryRoots:        execution.memoryRoots,
		model:              execution.model,
		automationID:       execution.automationID,
		automationTurn:     execution.automationTurn,
		disableAll:         execution.maxStepsFinal,
		toolMaxConcurrency: r.opts.ToolMaxConcurrency,
		schedCapOnly:       r.opts.toolSchedCapOnly,
		ctx:                child,
		cancel:             cancel,
	}
}

// len reports how many tool calls this attempt has started.
func (t *stepTools) len() int {
	return len(t.slots)
}

// outcomes returns started calls' outcomes in provider emission order. Only
// call after wait() has settled every slot.
func (t *stepTools) outcomes() []toolCallOutcome {
	out := make([]toolCallOutcome, 0, len(t.slots))
	for _, slot := range t.slots {
		out = append(out, slot.getOutcome())
	}
	return out
}

// start persists each call's tool.called in provider order and then launches
// its execution goroutine, so execution never begins before the durable fact.
func (t *stepTools) start(messageID string, calls []provider.ToolCall) error {
	if len(calls) == 0 {
		return nil
	}
	if t.ctx.Err() != nil {
		return t.ctx.Err()
	}
	if t.env == nil && t.runtime.opts.Tools != nil {
		env, err := t.runtime.toolEnv(t.ctx, t.sessionID, t.workspaceID, t.skills, t.agentRules, t.memoryRoots)
		if err != nil {
			if t.ctx.Err() != nil {
				return t.ctx.Err()
			}
			t.runtime.log.Error("agent: prepare tool environment", "session", t.sessionID, "error", err)
			return &turnFailure{code: "internal_error", message: "cannot prepare the session tools"}
		}
		env.MessageID = messageID
		env.Model = t.model
		env.AutomationID = t.automationID
		env.AutomationTurn = t.automationTurn
		t.env = env
	}

	for _, call := range calls {
		if t.ctx.Err() != nil {
			return t.ctx.Err()
		}
		callID := protocol.NewID(protocol.PrefixToolCall)
		input := json.RawMessage(call.Input)
		if !json.Valid(input) {
			// The called event payload must stay valid JSON; the malformed
			// input itself is rejected by the tool as invalid_tool_input.
			input = json.RawMessage("null")
		}
		// appendEvents detaches cancellation from the write, so a cancel
		// racing this call cannot strand a started goroutine without its
		// durable tool.called.
		if _, err := t.runtime.appendEvents(t.ctx, t.sessionID, eventInput(protocol.EventToolCalled, &protocol.ToolCalledData{
			ToolCallID:     callID,
			Tool:           call.Name,
			Input:          input,
			MessageID:      messageID,
			ProviderCallID: call.ID,
			ProviderMeta:   providerMetaData(call.Meta),
		})); err != nil {
			t.runtime.log.Error("agent: record tool call", "session", t.sessionID, "error", err)
			return &turnFailure{code: "internal_error", message: "cannot record the tool calls"}
		}

		slot := newToolRunSlot(call, callID)
		t.slots = append(t.slots, slot)

		// Streaming-safe group planning (P2-2): group membership is decided
		// deterministically in provider order and its pending count incremented
		// BEFORE spawning the goroutine so the worker can never release early.
		// toolMaxConcurrency < 0 leaves group nil (exact legacy immediate run).
		var group *toolGroup
		if t.toolMaxConcurrency > 0 {
			if t.planner == nil {
				t.planner = newToolGroupPlanner(t.toolMaxConcurrency, t.schedCapOnly)
				t.safetyMemo = make(map[string]bool)
			}
			parallel, ok := t.safetyMemo[call.Name]
			if !ok {
				parallel = t.runtime.toolCallParallelSafe(call.Name, t.workspaceID)
				t.safetyMemo[call.Name] = parallel
			}
			group = t.planner.assign(parallel, &t.schedMu)
		}

		env := t.env
		t.wg.Add(1)
		go func(call provider.ToolCall, slot *toolRunSlot, group *toolGroup) {
			// Registered FIRST so LIFO runs it AFTER slot terminal commit and
			// panic recovery: next group starts only after prior group's durable
			// facts are settled (and never hangs when a tool panics).
			if group != nil {
				defer t.releaseGroup(group)
			}
			// Tool goroutines run outside execute's recover. Contain a panic
			// here so the process survives, the call still gets at most one
			// terminal fact, and the turn fails instead of leaving it open.
			defer func() {
				if recovered := recover(); recovered != nil {
					t.runtime.log.Error("agent: tool panic", "session", t.sessionID, "call", slot.callID,
						"panic", recovered, "stack", string(debug.Stack()))
					slot.commitPanic(t.ctx, t.runtime, t.sessionID)
				}
				// Release live straggler count once if this goroutine was closed
				// as outcome_unknown before exiting. Only decremented after its
				// commitTerminal already refused to write late results.
				slot.mu.Lock()
				abandoned := slot.abandonedCounted
				slot.abandonedCounted = false
				slot.mu.Unlock()
				if abandoned {
					t.runtime.abandonedTools.Add(-1)
				}
				slot.closeDone()
				t.wg.Done()
			}()
			if group != nil {
				// Wait for predecessor group completion before starting tool work
				// (Prepare/permission/Run). On ctx cancellation unblock immediately:
				// executeToolCall's pre-cancelled ctx branch settles standard aborted.
				select {
				case <-group.prevDone:
				case <-t.ctx.Done():
				}
			}
			out, term, callErr := t.runtime.executeToolCall(t.ctx, env, t.profile, t.sessionID, call, slot.callID, slot)
			if errors.Is(callErr, tool.ErrControlInterrupt) {
				// Mark before committing this terminal so both the rejected
				// call and siblings cancelled by t.cancel() carry userStopped.
				if t.execution != nil {
					t.execution.userStop.Store(true)
				}
			}
			if term.failureType == "aborted" && t.userStopActive() {
				term.userStopped = true
			}
			if slot.commitTerminal(t.ctx, t.runtime, t.sessionID, out, term, callErr) &&
				errors.Is(callErr, tool.ErrControlInterrupt) {
				// A bare permission reject or bare question dismissal interrupts
				// the step: cancel sibling tools and the stream reader on t.ctx.
				t.cancel()
			}
		}(call, slot, group)
	}
	return nil
}

// wait joins every started tool without cancelling them, for a provider stream
// that finished normally. If t.ctx is cancelled while waiting (user Stop or a
// sibling control-decline), remaining unsettled tools get the bounded grace and
// are then closed as outcome_unknown instead of holding the actor forever.
// Terminal facts are durable (real or outcome_unknown) when it returns.
func (t *stepTools) wait() error {
	t.drain(false)
	for _, slot := range t.slots {
		if err := slot.getErr(); err != nil {
			return err
		}
	}
	return nil
}

// controlInterrupt reports whether any started call ended on a user control
// decline. It never blocks on tool goroutines: unsettled slots have err == nil
// and stragglers closed as outcome_unknown deliberately set err == nil.
func (t *stepTools) controlInterrupt() bool {
	for _, slot := range t.slots {
		if errors.Is(slot.getErr(), tool.ErrControlInterrupt) {
			return true
		}
	}
	return false
}

// stop interrupts unfinished tools and waits at most ToolCancelGrace for their
// own goroutines to commit durable terminal facts; after grace, still-running
// calls are closed durably as tool.failed(outcome_unknown) and left tracked in
// Runtime.abandonedTools until their goroutines actually exit. stop is
// idempotent: repeat calls return immediately and never re-block on stragglers.
func (t *stepTools) stop() {
	if t.stopped {
		return
	}
	t.stopped = true
	start := time.Time{}
	if t.runtime.opts.Telemetry != nil {
		start = time.Now()
	}
	trace := traceFromContext(t.ctx)
	if trace != nil {
		trace.pushPhase(phaseTool)
	}
	t.drain(true)
	if trace != nil {
		trace.popPhase(phaseTool)
	}
	if t.runtime.opts.Telemetry != nil {
		outcome := "succeeded"
		if t.hasOutcomeUnknown() {
			outcome = failureTypeOutcomeUnknown
		}
		t.runtime.opts.Telemetry.ObserveToolCleanup(outcome, time.Since(start))
	}
}

func (t *stepTools) hasOutcomeUnknown() bool {
	for _, slot := range t.slots {
		slot.mu.Lock()
		unknown := slot.closedUnknown
		slot.mu.Unlock()
		if unknown {
			return true
		}
	}
	return false
}

// drain waits on per-slot done channels (never unbounded WaitGroup.Wait).
// When cancelFirst is true it cancels t.ctx first. Cancellation starts a single
// grace timer of ToolCancelGrace; if the timer fires before every slot's done
// channel closes, remaining unfinished slots are closed as outcome_unknown.
func (t *stepTools) drain(cancelFirst bool) {
	if cancelFirst {
		t.cancel()
	}
	grace := t.runtime.opts.ToolCancelGrace
	if grace <= 0 {
		grace = DefaultToolCancelGrace
	}
	var timer *time.Timer
	var timerC <-chan time.Time
	ctxCh := t.ctx.Done()
	defer func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		}
	}()
	startTimer := func() {
		if timerC != nil {
			return
		}
		timer = time.NewTimer(grace)
		timerC = timer.C
		ctxCh = nil // ctx already observed cancelled: disable case so select never spins on it
	}
	if ctxCh != nil {
		select {
		case <-ctxCh:
			startTimer()
		default:
		}
	}
	waitOne := func(done <-chan struct{}) bool {
		for {
			select {
			case <-done:
				return true
			case <-ctxCh:
				startTimer()
			case <-timerC:
				return false
			}
		}
	}
	for _, slot := range t.slots {
		if !waitOne(slot.done) {
			t.closeRemainingOutcomeUnknown()
			return
		}
	}
}

func (t *stepTools) closeRemainingOutcomeUnknown() {
	for _, slot := range t.slots {
		t.closeSlotOutcomeUnknown(slot)
	}
}

// closeSlotOutcomeUnknown atomically claims one unsettled slot on the grace
// timer path and persists its tool.failed(outcome_unknown) before returning, so
// when stop()/wait() return the execution can immediately close its own
// terminal with every called tool already paired in the durable log.
func (t *stepTools) closeSlotOutcomeUnknown(s *toolRunSlot) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finished || s.closedUnknown {
		return false
	}
	select {
	case <-s.done:
		// Goroutine already exited its accounting; never write a second terminal.
		s.finished = true
		return false
	default:
	}

	durationMs := time.Since(s.started).Milliseconds()
	graceMs := t.runtime.opts.ToolCancelGrace.Milliseconds()
	message := fmt.Sprintf(
		"The tool did not finish within %d ms after cancellation and was stopped tracking for this turn. Its outcome and external side effects are unknown and it may still be running in the background; it is NOT known to be aborted. Inspect current state before retrying and do not repeat side-effecting actions blindly.",
		graceMs,
	)
	// t.ctx is cancelled here by definition, but failTool -> appendEvents wraps
	// persistContext (WithoutCancel + bounded timeout) and keeps span/trace values
	// so the terminal event and event.append span stay in this execution's trace.
	var meta json.RawMessage
	if t.userStopActive() {
		meta = markUserStoppedMetadata(nil)
	}
	err := t.runtime.failTool(t.ctx, t.sessionID, s.callID, s.name, failureTypeOutcomeUnknown, message, nil, meta, durationMs)
	if err != nil {
		t.runtime.log.Error("agent: persist outcome_unknown tool terminal failed", "session", t.sessionID, "call", s.callID, "error", err)
	}

	s.closedUnknown = true
	s.finished = true
	s.outcome = toolCallOutcome{name: s.name, input: s.input, ran: true, succeeded: false, resultText: message}
	s.err = nil // model-facing failed tool result; never ErrControlInterrupt / localFailure
	s.abandonedCounted = true
	t.runtime.abandonedTools.Add(1)
	if s.span != nil {
		s.span.End("failed",
			telemetry.Int("artemis.prepare_ms", s.stagePrepareNs.Load()/int64(time.Millisecond)),
			telemetry.Int("artemis.permission_ms", s.stagePermNs.Load()/int64(time.Millisecond)),
			telemetry.Int("artemis.run_ms", durationMs),
			telemetry.Str("artemis.error_type", failureTypeOutcomeUnknown),
		)
	}
	traceFromContext(t.ctx).addUnknownTool()
	s.closeDone()
	return true
}

// executeToolCall runs one authorized call and returns its computed outcome and
// terminalToolFact WITHOUT writing durable events itself; the owning slot's
// commitTerminal persists the fact atomically so a grace-expired outcome_unknown
// close can never be followed or overwritten by a late real result. Ordinary
// tool failures — including feedback rejections, dismissals with a message, and
// rule/policy denials — are model-facing tool results. A bare user permission
// reject or bare question dismissal returns failure.Control (ErrControlInterrupt)
// as callErr so the owning slot commits its aborted fact and then cancels siblings.
func (r *Runtime) executeToolCall(ctx context.Context, env *tool.Env, profile toolProfile, sessionID string,
	call provider.ToolCall, callID string, slot *toolRunSlot) (out toolCallOutcome, term terminalToolFact, retErr error) {
	rec := r.opts.Telemetry
	out = toolCallOutcome{name: call.Name, input: call.Input, ran: true}
	term = terminalToolFact{name: call.Name, failureType: "internal_error"}

	execCtx := ctx
	var span *telemetry.Span
	failType := ""
	if rec != nil {
		spanAttrs := []telemetry.Attr{
			telemetry.Str("artemis.tool_name", call.Name),
			telemetry.Str("artemis.tool_call_id", callID),
			telemetry.Str("gen_ai.operation.name", "execute_tool"),
		}
		if env != nil && env.MessageID != "" {
			spanAttrs = append(spanAttrs, telemetry.Str("artemis.message_id", env.MessageID))
		}
		execCtx, span = rec.StartSpan(ctx, spanToolCall, spanAttrs...)
		slot.setSpan(span)
		execCtx = tool.WithStageObserver(execCtx, func(stage string, d time.Duration) {
			switch stage {
			case tool.StagePrepare:
				slot.stagePrepareNs.Add(d.Nanoseconds())
			case tool.StagePermission:
				slot.stagePermNs.Add(d.Nanoseconds())
			case tool.StageRun:
				slot.stageRunNs.Add(d.Nanoseconds())
			}
		})
		defer func() {
			panicVal := recover()
			// If grace already ended this span, span.End is a once-only no-op and
			// these local fields never overwrite the outcome_unknown close.
			outcome := "succeeded"
			errType := ""
			if panicVal != nil {
				outcome, errType = "failed", "internal_error"
			} else if !out.succeeded {
				outcome = "failed"
				errType = failType
				if errType == "" {
					errType = "internal_error"
				}
			}
			endAttrs := []telemetry.Attr{
				telemetry.Int("artemis.prepare_ms", slot.stagePrepareNs.Load()/int64(time.Millisecond)),
				telemetry.Int("artemis.permission_ms", slot.stagePermNs.Load()/int64(time.Millisecond)),
				telemetry.Int("artemis.run_ms", slot.stageRunNs.Load()/int64(time.Millisecond)),
			}
			if outcome == "failed" {
				endAttrs = append(endAttrs, telemetry.Str("artemis.error_type", errType))
			}
			span.End(outcome, endAttrs...)
			rec.ObserveToolPermission(call.Name, time.Duration(slot.stagePermNs.Load()))
			if panicVal != nil {
				panic(panicVal)
			}
		}()
	}

	if ctx.Err() != nil {
		failType = "aborted"
		msg := "The tool call was cancelled."
		term = terminalToolFact{name: call.Name, failureType: "aborted", message: msg}
		out.succeeded = false
		out.resultText = msg
		return out, term, nil
	}

	started := time.Now()
	var (
		result  *tool.Result
		failure *tool.Failure
	)
	switch {
	case r.opts.Tools == nil:
		failure = &tool.Failure{
			Type:    "unknown_tool",
			Message: "Tools are not available in this build.",
			Content: []protocol.ToolContentPart{{Type: "text", Text: "Tools are not available in this build."}},
		}
	case !profile.allows(call.Name):
		// A profile that does not advertise a tool must not run it either,
		// even if the model emits a call for it.
		failure = &tool.Failure{
			Type:    "unknown_tool",
			Message: "Unknown tool: " + call.Name,
			Content: []protocol.ToolContentPart{{Type: "text", Text: "Unknown tool: " + call.Name}},
		}
	default:
		result, failure = r.opts.Tools.Execute(execCtx, env, tool.Call{
			ID:         callID,
			ProviderID: call.ID,
			Name:       call.Name,
			Input:      json.RawMessage(call.Input),
		})
	}
	duration := time.Since(started).Milliseconds()

	if failure != nil {
		failType = failure.Type
		// Failure type and Control classification come from tool.Runtime's
		// deterministic mapping, never from whether ctx.Err() happened to win
		// the race before this goroutine observed the failure.
		term = terminalToolFact{
			name: call.Name, failureType: failure.Type, message: failure.Message,
			content: failure.Content, metadata: failure.Metadata, durationMs: duration,
		}
		out.succeeded = false
		out.resultText = contentText(failure.Content, failure.Message)
		return out, term, failure.Control
	}
	if result == nil {
		result = &tool.Result{}
	}
	term = terminalToolFact{
		success: true, name: call.Name, content: result.Content, metadata: result.Metadata, durationMs: duration,
	}
	out.succeeded = true
	out.resultText = contentText(result.Content, "")
	return out, term, nil
}

// toolEnv builds the per-session environment shared by one attempt's tool calls.
func (r *Runtime) toolEnv(ctx context.Context, sessionID, workspaceID string, skills tool.SkillStore,
	agentRules []permission.Rule, memoryRoots []string) (*tool.Env, error) {
	session, err := r.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	workspace, err := r.store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	if session.ParentID != "" {
		memoryRoots = nil
	}
	memoryRoots = memory.CanonicalRoots(memoryRoots)
	additionalRoots, err := r.store.SessionAdditionalDirectories(ctx, workspace, session)
	if err != nil {
		return nil, err
	}
	jail, err := pathjail.New(pathjail.Options{
		SessionDir:           session.Directory,
		WorkspaceRoot:        workspace.Root,
		ExcludeWorkspaceRoot: session.WorktreeRoot != "" || workspace.Root == "",
		ReadOnlyRoots: []string{
			filepath.Join(r.store.Dir, "tool-output"),
			filepath.Join(r.store.Dir, "attachments"),
		},
		WritableRoots:   memoryRoots,
		AdditionalRoots: additionalRoots,
	})
	if err != nil {
		return nil, err
	}
	return &tool.Env{
		SessionID:         sessionID,
		WorkspaceID:       workspaceID,
		AgentID:           session.AgentID,
		AgentRules:        agentRules,
		Subagents:         r,
		Skills:            skills,
		Jail:              jail,
		InstructionLoader: r,
		ToolOutputDir:     filepath.Join(r.store.Dir, "tool-output"),
		Progress:          r.toolProgressPublisher(sessionID, workspaceID),
		MemoryRoots:       memoryRoots,
		MemoryStore:       r.getMemoryStore(),
	}, nil
}

// maxProgressDeltaBytes bounds one transient progress delta so a single
// verbose report cannot crowd a subscriber's event queue.
const maxProgressDeltaBytes = 32 << 10

// toolProgressPublisher builds the session-level transient publisher that
// tool.Runtime's per-call progress gate feeds. PublishTransient never writes
// the durable event log and never blocks the tool goroutine.
func (r *Runtime) toolProgressPublisher(sessionID, workspaceID string) func(tool.ProgressUpdate) {
	return func(update tool.ProgressUpdate) {
		delta := update.Delta
		if len(delta) > maxProgressDeltaBytes {
			cut := maxProgressDeltaBytes
			for cut > 0 && !utf8.RuneStart(delta[cut]) {
				cut--
			}
			delta = delta[:cut]
		}
		data := protocol.ToolProgressData{
			ToolCallID: update.ToolCallID,
			Tool:       update.Tool,
			MessageID:  update.MessageID,
			Phase:      update.Phase,
			Delta:      delta,
		}
		if len(update.Metadata) > 0 {
			rawMeta, err := json.Marshal(update.Metadata)
			if err != nil {
				r.log.Debug("agent: drop tool progress with unencodable metadata", "session", sessionID, "call", update.ToolCallID, "error", err)
				return
			}
			data.Metadata = rawMeta
		}
		raw, err := json.Marshal(data)
		if err != nil {
			r.log.Debug("agent: encode tool progress", "session", sessionID, "call", update.ToolCallID, "error", err)
			return
		}
		r.store.PublishTransient(state.NewTransientEvent(protocol.EventToolProgress, sessionID, workspaceID,
			protocol.EventVersion1, raw))
	}
}

// recordToolSuccess appends the successful terminal fact of one call.
func (r *Runtime) recordToolSuccess(ctx context.Context, sessionID, callID, name string, result *tool.Result, durationMs int64) error {
	content := result.Content
	if content == nil {
		content = []protocol.ToolContentPart{}
	}
	_, err := r.appendEvents(ctx, sessionID, eventInput(protocol.EventToolSuccess, &protocol.ToolSuccessData{
		ToolCallID: callID,
		Tool:       name,
		Content:    content,
		Metadata:   result.Metadata,
		DurationMs: durationMs,
	}))
	return err
}

// failTool appends the failed terminal fact of one call. A terminal write
// failure is logged and returned to the caller.
func (r *Runtime) failTool(ctx context.Context, sessionID, callID, name, failureType, message string, content []protocol.ToolContentPart, metadata json.RawMessage, durationMs int64) error {
	if content == nil {
		content = []protocol.ToolContentPart{{Type: "text", Text: message}}
	}
	_, err := r.appendEvents(ctx, sessionID, eventInput(protocol.EventToolFailed, &protocol.ToolFailedData{
		ToolCallID: callID,
		Tool:       name,
		Error:      protocol.ToolErrorData{Type: failureType, Message: message, Metadata: metadata},
		Content:    content,
		DurationMs: durationMs,
	}))
	if err != nil {
		r.log.Error("agent: record tool failure", "session", sessionID, "call", callID, "error", err)
	}
	return err
}

// contentText joins the text parts of a tool result, falling back to message.
func contentText(parts []protocol.ToolContentPart, fallback string) string {
	var text strings.Builder
	for _, part := range parts {
		if part.Type == "text" {
			text.WriteString(part.Text)
		}
	}
	if text.Len() == 0 {
		return fallback
	}
	return text.String()
}

// buildProviderMessages lowers the durable conversation for the model. Tool
// calls and results are rebuilt from the log and attached to the assistant
// message that emitted them, so a later turn sees the same exchange the
// model produced. Empty assistant messages (an interrupt before any text)
// carry nothing to replay unless they emitted tool calls. Attachments are
// resolved from the blob store at request build, after normalization.
func (r *Runtime) buildProviderMessages(ctx context.Context, messages []state.Message, exchanges []state.ToolExchange) []provider.Message {
	byMessage := map[string][]state.ToolExchange{}
	for _, exchange := range exchanges {
		byMessage[exchange.MessageID] = append(byMessage[exchange.MessageID], exchange)
	}

	request := make([]provider.Message, 0, len(messages))
	for _, message := range messages {
		if message.Status != protocol.MessageStatusComplete {
			continue
		}
		switch message.Role {
		case protocol.MessageRoleUser:
			entry := provider.Message{Role: provider.RoleUser, Text: message.Text}
			for _, attachment := range message.Attachments {
				entry.Parts = append(entry.Parts, r.attachmentPart(ctx, attachment))
			}
			request = append(request, entry)
		case protocol.MessageRoleAssistant:
			exchanges := byMessage[message.ID]
			if message.Text == "" && len(exchanges) == 0 && len(message.Reasoning) == 0 {
				continue
			}
			entry := provider.Message{Role: provider.RoleAssistant, Text: message.Text}
			entry.Reasoning = reasoningParts(message.Reasoning)
			for _, exchange := range exchanges {
				entry.ToolCalls = append(entry.ToolCalls, provider.ToolCall{
					ID:    exchangeCallID(exchange),
					Name:  exchange.Tool,
					Input: string(exchange.Input),
					Meta:  providerMeta(exchange.Meta),
				})
			}
			request = append(request, entry)
			for _, exchange := range exchanges {
				text := contentText(exchange.Content, "")
				if text == "" && exchange.Error != nil {
					text = exchange.Error.Message
				}
				if text == "" {
					text = "The tool call did not finish."
				}
				parts := r.toolContentParts(ctx, exchange.Content)
				if userStoppedToolResult(exchange.Error) {
					// ZCode withUserStoppedToolResultContent: model-only override;
					// Error.Message and card Content keep the tool's cancel reason.
					text = userStoppedToolResultText
					parts = nil
				}
				request = append(request, provider.Message{
					Role:       provider.RoleTool,
					ToolCallID: exchangeCallID(exchange),
					Text:       text,
					Parts:      parts,
				})
			}
		}
	}
	return request
}

// reasoningParts lowers durable reasoning to the provider contract.
func reasoningParts(data []protocol.MessageReasoningData) []provider.ReasoningPart {
	if len(data) == 0 {
		return nil
	}
	out := make([]provider.ReasoningPart, 0, len(data))
	for _, item := range data {
		out = append(out, provider.ReasoningPart{Text: item.Text, Meta: providerMeta(item.Meta)})
	}
	return out
}

// providerMeta lowers opaque durable metadata to the provider contract.
func providerMeta(data *protocol.ProviderMetaData) *provider.ProviderMeta {
	if data == nil {
		return nil
	}
	return &provider.ProviderMeta{
		ProviderID:       data.ProviderID,
		ModelID:          data.ModelID,
		Protocol:         provider.Protocol(data.Protocol),
		Signature:        data.Signature,
		RedactedData:     data.RedactedData,
		ItemID:           data.ItemID,
		EncryptedContent: data.EncryptedContent,
	}
}

// providerMetaData raises provider metadata to the durable event shape.
func providerMetaData(meta *provider.ProviderMeta) *protocol.ProviderMetaData {
	if meta == nil {
		return nil
	}
	return &protocol.ProviderMetaData{
		ProviderID:       meta.ProviderID,
		ModelID:          meta.ModelID,
		Protocol:         string(meta.Protocol),
		Signature:        meta.Signature,
		RedactedData:     meta.RedactedData,
		ItemID:           meta.ItemID,
		EncryptedContent: meta.EncryptedContent,
	}
}

// exchangeCallID returns the ID a provider request uses for one call.
func exchangeCallID(exchange state.ToolExchange) string {
	if exchange.ProviderCallID != "" {
		return exchange.ProviderCallID
	}
	return exchange.ToolCallID
}
