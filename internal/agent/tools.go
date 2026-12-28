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
	"time"
	"unicode/utf8"

	"github.com/ijkzen/artemis/internal/definition"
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
func (r *Runtime) toolDefinitionsFor(ctx context.Context, profile toolProfile, workspaceID, agentID string,
	agentRules []permission.Rule, automationTurn bool, automationID string) []provider.ToolDefinition {
	definitions := filterToolDefinitions(r.toolDefinitionsIn(workspaceID), profile, automationTurn, automationID)
	for i := range definitions {
		if definitions[i].Name == "subagent" {
			definitions[i].Description = r.subagentToolDescription(ctx, definitions[i].Description, workspaceID, agentID, agentRules)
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
type toolRunSlot struct {
	err     error
	outcome toolCallOutcome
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
// emits them. Only the stream reader goroutine calls start, len, and wait, and
// never after it has stopped calling start. Per-source order is preserved by
// persisting each call's tool.called before launching its goroutine; terminal
// facts are written once per call by that call's own goroutine.
type stepTools struct {
	runtime        *Runtime
	sessionID      string
	workspaceID    string
	skills         tool.SkillStore
	profile        toolProfile
	agentRules     []permission.Rule
	model          string
	automationID   string
	automationTurn bool

	disableAll bool // maxSteps final step: never execute model tool calls locally

	ctx    context.Context
	cancel context.CancelFunc

	// env is built lazily on the first call and shared read-only: Execute
	// copies it per call. slots holds one heap slot per started call.
	env   *tool.Env
	slots []*toolRunSlot
	wg    sync.WaitGroup
}

func newStepTools(ctx context.Context, r *Runtime, sessionID, workspaceID string, execution *activeExecution) *stepTools {
	child, cancel := context.WithCancel(ctx)
	return &stepTools{
		runtime:        r,
		sessionID:      sessionID,
		workspaceID:    workspaceID,
		skills:         execution.skills,
		profile:        execution.profile,
		agentRules:     execution.agentRules,
		model:          execution.model,
		automationID:   execution.automationID,
		automationTurn: execution.automationTurn,
		disableAll:     execution.maxStepsFinal,
		ctx:            child,
		cancel:         cancel,
	}
}

// len reports how many tool calls this attempt has started.
func (t *stepTools) len() int {
	return len(t.slots)
}

// outcomes returns started calls' outcomes in provider emission order. Only
// call after wait() has joined every started goroutine.
func (t *stepTools) outcomes() []toolCallOutcome {
	out := make([]toolCallOutcome, 0, len(t.slots))
	for _, slot := range t.slots {
		out = append(out, slot.outcome)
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
		env, err := t.runtime.toolEnv(t.ctx, t.sessionID, t.workspaceID, t.skills, t.agentRules)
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

		slot := &toolRunSlot{}
		t.slots = append(t.slots, slot)
		env := t.env
		t.wg.Add(1)
		go func(call provider.ToolCall, callID string, slot *toolRunSlot) {
			// Tool goroutines run outside execute's recover. Contain a panic
			// here so the process survives, the call still gets a terminal
			// fact, and the turn fails instead of leaving the call open.
			defer func() {
				if recovered := recover(); recovered != nil {
					t.runtime.log.Error("agent: tool panic", "session", t.sessionID, "call", callID,
						"panic", recovered, "stack", string(debug.Stack()))
					const message = "The tool call failed because of an internal error."
					_ = t.runtime.failTool(t.ctx, t.sessionID, callID, call.Name, "internal_error", message, nil, nil, 0)
					slot.outcome.succeeded = false
					slot.err = &turnFailure{code: "panic", message: "internal error"}
				}
				t.wg.Done()
			}()
			out, callErr := t.runtime.executeToolCall(t.ctx, env, t.profile, t.sessionID, call, callID)
			slot.outcome = out
			slot.err = callErr
			if errors.Is(slot.err, tool.ErrControlInterrupt) {
				// A bare permission reject or bare question dismissal interrupts
				// the step: cancel sibling tools and the stream reader on t.ctx.
				t.cancel()
			}
		}(call, callID, slot)
	}
	return nil
}

// wait joins every started tool without cancelling them, for a provider stream
// that finished normally. Terminal facts are durable when it returns.
func (t *stepTools) wait() error {
	t.wg.Wait()
	for _, slot := range t.slots {
		if slot.err != nil {
			return slot.err
		}
	}
	return nil
}

// controlInterrupt reports whether any started call ended on a user control
// decline. Only the stream reader calls it after start has finished; WaitGroup
// synchronizes the slot writes.
func (t *stepTools) controlInterrupt() bool {
	t.wg.Wait()
	for _, slot := range t.slots {
		if errors.Is(slot.err, tool.ErrControlInterrupt) {
			return true
		}
	}
	return false
}

// stop interrupts unfinished tools and joins every started goroutine. Each
// goroutine writes its own terminal fact with a detached context before
// exiting, so no caller needs a second sweeper that could duplicate a terminal
// event. stop is idempotent and must run after start is no longer called.
func (t *stepTools) stop() {
	if t.runtime.opts.Telemetry == nil {
		t.cancel()
		t.wg.Wait()
		return
	}
	start := time.Now()
	trace := traceFromContext(t.ctx)
	if trace != nil {
		trace.pushPhase(phaseTool)
	}
	t.cancel()
	t.wg.Wait()
	if trace != nil {
		trace.popPhase(phaseTool)
	}
	t.runtime.opts.Telemetry.ObserveToolCleanup("succeeded", time.Since(start))
}

// executeToolCall runs one authorized call and writes its single terminal
// fact. Ordinary tool failures — including feedback rejections, dismissals
// with a message, and rule/policy denials — are model-facing tool results.
// A bare user permission reject or bare question dismissal writes its own
// aborted terminal fact and then returns tool.ErrControlInterrupt so the
// owning stepTools cancels and interrupts the step.
func (r *Runtime) executeToolCall(ctx context.Context, env *tool.Env, profile toolProfile, sessionID string,
	call provider.ToolCall, callID string) (out toolCallOutcome, retErr error) {
	rec := r.opts.Telemetry
	out = toolCallOutcome{name: call.Name, input: call.Input, ran: true}

	execCtx := ctx
	var span *telemetry.Span
	var stageDur struct {
		prepare    time.Duration
		permission time.Duration
		run        time.Duration
	}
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
		execCtx = tool.WithStageObserver(execCtx, func(stage string, d time.Duration) {
			switch stage {
			case tool.StagePrepare:
				stageDur.prepare += d
			case tool.StagePermission:
				stageDur.permission += d
			case tool.StageRun:
				stageDur.run += d
			}
		})
		defer func() {
			panicVal := recover()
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
				telemetry.Int("artemis.prepare_ms", stageDur.prepare.Milliseconds()),
				telemetry.Int("artemis.permission_ms", stageDur.permission.Milliseconds()),
				telemetry.Int("artemis.run_ms", stageDur.run.Milliseconds()),
			}
			if outcome == "failed" {
				endAttrs = append(endAttrs, telemetry.Str("artemis.error_type", errType))
			}
			span.End(outcome, endAttrs...)
			rec.ObserveToolPermission(call.Name, stageDur.permission)
			if panicVal != nil {
				// Preserve the existing tool goroutine panic containment and
				// exactly-once failed ledger; only telemetry was recorded here.
				panic(panicVal)
			}
		}()
	}

	if ctx.Err() != nil {
		failType = "aborted"
		if err := r.failTool(ctx, sessionID, callID, call.Name, "aborted", "The tool call was cancelled.", nil, nil, 0); err != nil {
			failType = "internal_error"
			return out, &turnFailure{code: "internal_error", message: "cannot record the tool result"}
		}
		out.succeeded = false
		out.resultText = "The tool call was cancelled."
		return out, nil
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
		// OpenCode V2 plan.ts execute.after rewrite: a Plan rule block on a
		// file edit tool tells the model the plan directory instead of a bare
		// rule-denied string so it does not retry outside that directory.
		if env != nil && env.AgentID == "plan" &&
			(call.Name == "edit" || call.Name == "write" || call.Name == "patch") &&
			failure.Type == "permission_denied" && failure.Message == tool.RuleBlockedMessage {
			planDir := r.opts.PlanDir
			if planDir == "" {
				planDir = definition.PlanDirectory("")
			}
			msg := fmt.Sprintf("Cannot use %s to modify files outside the Plan directory: %s", call.Name, planDir)
			failure.Message = msg
			failure.Content = []protocol.ToolContentPart{{Type: "text", Text: msg}}
		}
		// Failure type and Control classification come from tool.Runtime's
		// deterministic mapping, never from whether ctx.Err() happened to win
		// the race before this goroutine observed the failure.
		if err := r.failTool(ctx, sessionID, callID, call.Name, failure.Type, failure.Message,
			failure.Content, failure.Metadata, duration); err != nil {
			failType = "internal_error"
			return out, &turnFailure{code: "internal_error", message: "cannot record the tool result"}
		}
		out.succeeded = false
		out.resultText = contentText(failure.Content, failure.Message)
		if failure.Control != nil {
			return out, failure.Control
		}
		return out, nil
	}
	if result == nil {
		result = &tool.Result{}
	}
	if err := r.recordToolSuccess(ctx, sessionID, callID, call.Name, result, duration); err != nil {
		r.log.Error("agent: record tool success", "session", sessionID, "error", err)
		failType = "internal_error"
		return out, &turnFailure{code: "internal_error", message: "cannot record the tool result"}
	}
	out.succeeded = true
	out.resultText = contentText(result.Content, "")
	return out, nil
}

// toolEnv builds the per-session environment shared by one attempt's tool calls.
func (r *Runtime) toolEnv(ctx context.Context, sessionID, workspaceID string, skills tool.SkillStore,
	agentRules []permission.Rule) (*tool.Env, error) {
	session, err := r.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	workspace, err := r.store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	jail, err := pathjail.New(pathjail.Options{
		SessionDir:    session.Directory,
		WorkspaceRoot: workspace.Root,
		ReadOnlyRoots: []string{
			filepath.Join(r.store.Dir, "tool-output"),
			filepath.Join(r.store.Dir, "attachments"),
		},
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
				request = append(request, provider.Message{
					Role:       provider.RoleTool,
					ToolCallID: exchangeCallID(exchange),
					Text:       text,
					Parts:      r.toolContentParts(ctx, exchange.Content),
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
