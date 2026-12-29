package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/telemetry"
	"github.com/ijkzen/artemis/protocol"
)

const maxSummaryBytes = 256 << 10

const summaryTemplate = `You MUST use this format for your response (you may omit sections that aren't applicable). Do not include the <template> tags in your response.
<template>
## Objective
- [one or two brief sentences describing what the user is trying to accomplish]

## Requirements
- [constraints, preferences, requirements, and scope boundaries stated by the user, or "(none)"]

## Decisions
- [decisions already made and why, or "(none)"]

## Work State
Break the objective into smaller goals and report which are completed, which are being worked on, and which are blocked.
### Completed
- [goals that have been completed; otherwise "(none)"]

### Active
- [goals currently being worked on; otherwise "(none)"]

### Blocked
- [anything blocking progress, and why; otherwise "(none)"]

## Next Move
1. [ordered list of next actions, or "(none)"]

## Relevant Files
List the files and directories, other than the current working directory, that another agent would need to open to continue this work. Include at most 15, most important first. Do not list every file that was read or changed. Include paths outside the current working directory when relevant. If none, write "(none)".
- ` + "`[file or directory path]`" + `: [brief reason it matters]

## Important Context
- [facts the next agent cannot continue without and cannot easily find on its own; or "(none)"]
</template>`

const summaryRules = `Rules:
- Keep each section concise. Use terse, single-line bullets, not prose paragraphs or nested lists.
- Prefer short references over detailed restatement. It is fine to leave out information the next agent can recover from the code or the files listed above.
- Preserve exact file paths, symbols, commands, error strings, URLs, and identifiers.
- Carry forward only user questions or requests that remain unanswered or require further action. Do not repeat ones that newer history has answered or resolved. Preserve exact wording when carrying one forward.
- Preserve consequential workflow state, including whether changes are uncommitted, committed, pushed, under review, or merged.
- Do not mention the summary process or that context was compacted.`

const compactionNudge = "The previous response did not fill in the required summary template. Do not call tools. Return the summary as text using the exact section headings from the template."

const legacySummaryHeading = "## Additional Context"

var compactionHeadings = []string{
	"Objective", "Requirements", "Decisions", "Work State", "Next Move",
	"Relevant Files", "Important Context",
}

// summaryTemplateHeadings mirrors SUMMARY_TEMPLATE.split("\n").filter(line =>
// line.startsWith("##")) in V2, which includes ### Work State subheadings.
var summaryTemplateHeadings = func() []string {
	var headings []string
	for _, line := range strings.Split(summaryTemplate, "\n") {
		if strings.HasPrefix(line, "##") {
			headings = append(headings, line)
		}
	}
	return headings
}()

// buildSummaryPrompt is SessionCompaction.buildPrompt(update, legacy).
func buildSummaryPrompt(update bool, legacy bool) string {
	shared := []string{
		"Summarize only what the user and the assistant said and did. Leave out instructions and setup the assistant was given rather than told by the user: repository conventions, instruction files such as AGENTS.md, and environment details like the session ID. The next agent receives current versions of all of these separately.",
		summaryTemplate,
		summaryRules,
		"Do not continue the task or call tools.",
		"Return only the structured summary in the requested format. Do not include a preamble, explanation, or other commentary.",
	}
	if !update {
		return strings.Join(append([]string{
			"You MUST summarize the conversation above into a structured summary that will be given to another agent to resume the work.",
		}, shared...), "\n\n")
	}
	lines := []string{
		"Update the existing checkpoint in the conversation above into one consolidated summary.",
	}
	if legacy {
		lines = append(lines,
			"The existing checkpoint was written with an earlier format that recorded far more detail than this one asks for. Rewrite it at the level of detail described below rather than carrying its detail forward. Keep its requirements, decisions, and open questions; they came from earlier conversation with the user.")
	}
	lines = append(lines,
		"Newer history always takes precedence over the existing checkpoint. Preserve previous information unless newer history clearly contradicts, supersedes, resolves, or makes it stale. If something is no longer relevant to continuing the work, you may remove it.",
		"Incorporate newer requirements, decisions, progress, and context. Reconcile Work State and Next Move: move completed work out of Active, remove resolved blockers and answered questions, and preserve unresolved or pending work.",
		"Return only the updated Markdown sections. Do not reproduce the `<conversation-checkpoint>`, `<summary>`, or `<recent-context>` wrapper tags from the previous checkpoint.",
	)
	return strings.Join(append(lines, shared...), "\n\n")
}

func summaryFilled(text string) bool {
	allowed := make(map[string]bool, len(summaryTemplateHeadings))
	for _, heading := range summaryTemplateHeadings {
		allowed[heading] = true
	}
	for _, line := range strings.Split(text, "\n") {
		if allowed[strings.TrimSpace(line)] {
			return true
		}
	}
	return false
}

func missingCompactionHeadings(summary string) []string {
	found := make(map[string]bool, len(summaryTemplateHeadings))
	for _, line := range strings.Split(summary, "\n") {
		found[strings.TrimSpace(line)] = true
	}
	var missing []string
	for _, heading := range compactionHeadings {
		marker := "## " + heading
		if !found[marker] {
			missing = append(missing, heading)
		}
	}
	return missing
}

type compactionSpend struct {
	usage   *protocol.UsageData
	cost    float64
	hasCost bool
}

func (s *compactionSpend) add(usage *protocol.UsageData) {
	if usage == nil {
		return
	}
	if s.usage == nil {
		s.usage = &protocol.UsageData{Source: "provider"}
	}
	s.usage.InputTokens += usage.InputTokens
	s.usage.OutputTokens += usage.OutputTokens
	s.usage.ReasoningTokens += usage.ReasoningTokens
	s.usage.CacheReadTokens += usage.CacheReadTokens
	s.usage.CacheWriteTokens += usage.CacheWriteTokens
	s.usage.TotalTokens += usage.TotalTokens
	s.usage.NonCachedInputTokens += usage.NonCachedInputTokens
	if usage.CostUSD != nil {
		if parsed, err := strconv.ParseFloat(*usage.CostUSD, 64); err == nil {
			s.cost += parsed
			s.hasCost = true
		}
	}
}

func (s *compactionSpend) result() *protocol.UsageData {
	if s.usage == nil {
		return nil
	}
	out := *s.usage
	if s.hasCost {
		cost := strconv.FormatFloat(s.cost, 'f', -1, 64)
		out.CostUSD = &cost
	}
	return &out
}

type summaryTemplateFailure struct {
	message string
}

func (e *summaryTemplateFailure) Error() string { return e.message }
func (e *summaryTemplateFailure) Unwrap() error { return ErrSummaryIncomplete }

type compactionUnusableError struct {
	code    string
	message string
}

func (e *compactionUnusableError) Error() string { return e.message }

func compactionFailureDetails(cause error) (code, message string) {
	var templateFailure *summaryTemplateFailure
	if errors.As(cause, &templateFailure) {
		return "compaction.failed", templateFailure.message
	}
	var unusable *compactionUnusableError
	if errors.As(cause, &unusable) {
		return unusable.code, unusable.message
	}
	var providerErr *provider.Error
	if errors.As(cause, &providerErr) {
		msg := sanitizeFailure(providerErr.Message)
		if msg == "" {
			msg = providerErr.Code
		}
		return providerErr.Code, msg
	}
	return "compaction.failed", sanitizeFailure(cause.Error())
}

type preparedSummary struct {
	request    provider.Request
	hookResult *hook.SessionCompactionResult
}

// prepareSummary runs session.compaction and model.request hooks on the history
// request without the summary prompt. send appends the prompt afterwards.
func (r *Runtime) prepareSummary(ctx context.Context, target compactionTarget, messages []provider.Message, budget int64, _ *compactionSpend) (preparedSummary, error) {
	model := target.model
	if model == "" {
		model = r.opts.Model
	}
	agentID := target.agent
	if agentID == "" {
		agentID = protocol.DefaultAgentID
	}
	request := provider.Request{
		Model:           model,
		WorkspaceID:     target.workspaceID,
		System:          target.system,
		Messages:        messages,
		MaxOutputTokens: fittedOutputLimit(target.window, target.outputLimit, budget, 0, true),
	}
	prepared := preparedSummary{request: request}
	if r.opts.Hooks != nil {
		ref := modelRef(model)
		if r.opts.Hooks.Has(hook.DomainSession, hook.HookCompaction, ref.ProviderID) {
			event := &hook.SessionCompaction{
				SessionContext: hook.SessionContext{
					SessionRequest: newSessionRequestEvent(target.sessionID, model, request),
					Agent:          agentID,
					Tools:          map[string]*hook.SessionToolDefinition{},
				},
			}
			r.opts.Hooks.TriggerSessionCompaction(event)
			prepared.hookResult = event.Result
			applySessionContext(&event.SessionContext, &request, map[*hook.SessionToolDefinition]provider.ToolDefinition{})
		}
	}
	prepared.request = request
	r.applyModelRequestHook(target.sessionID, agentID, hook.RequestKindCompaction, &prepared.request)
	return prepared, nil
}

var shrinkSteps = []float64{0.7, 0.5, 0.35}

// deliverSummary implements SessionCompaction.deliver for text summaries.
func (r *Runtime) deliverSummary(ctx context.Context, base provider.Request, target compactionTarget, prompt string, targetTokens int64, snapshot *conversationSnapshot, split *compactionSplit, spend *compactionSpend) (string, error) {
	callCause := "initial"
	send := func(request provider.Request) (replyText string, sendErr error) {
		callCtx := ctx
		if r.opts.Telemetry != nil {
			var span *telemetry.Span
			callCtx, span = r.opts.Telemetry.StartSpan(ctx, spanModelCall,
				telemetry.Str("artemis.model_role", "compaction"),
				telemetry.Str("gen_ai.operation.name", "chat"),
				telemetry.Str("gen_ai.request.model", request.Model),
			)
			mcs := &modelCallStats{role: "compaction", span: span}
			callCtx = withModelCallStats(callCtx, mcs)
			defer func() {
				if p := recover(); p != nil {
					r.opts.Telemetry.ObserveModelCallAttempts("compaction", mcs.attempts)
					span.End("failed", modelCallAttrs(mcs, "failed", "compaction.failed")...)
					panic(p)
				}
				outcome := outcomeFromError(callCtx, sendErr)
				code := streamErrorCode(sendErr)
				if sendErr != nil && outcome == "failed" && code == "internal_error" {
					code, _ = compactionFailureDetails(sendErr)
				}
				r.opts.Telemetry.ObserveModelCallAttempts("compaction", mcs.attempts)
				span.End(outcome, modelCallAttrs(mcs, outcome, code)...)
			}()
		}
		prompted := request
		prompted.Messages = append(append([]provider.Message(nil), request.Messages...),
			provider.Message{Role: provider.RoleUser, Text: prompt})
		reply, err := r.streamSummary(withAttemptCause(callCtx, callCause), prompted, target, spend)
		if err != nil {
			return "", err
		}
		if summaryFilled(reply) {
			return reply, nil
		}
		nudged := prompted
		nudged.Messages = append(append([]provider.Message(nil), prompted.Messages...),
			provider.Message{Role: provider.RoleUser, Text: compactionNudge})
		retried, err := r.streamSummary(withAttemptCause(callCtx, "nudge"), nudged, target, spend)
		if err != nil {
			return "", err
		}
		if summaryFilled(retried) {
			return retried, nil
		}
		if strings.TrimSpace(retried) != "" {
			return "", &summaryTemplateFailure{message: "Compaction summary did not match the required template"}
		}
		return "", &summaryTemplateFailure{message: "Compaction produced no summary"}
	}

	leadEnd := 0
	if snapshot.latest != nil && len(split.olderItems) > 0 {
		leadEnd = 1
	}
	previousRecent := ""
	if snapshot.latest != nil {
		previousRecent = r.effectiveRecent(snapshot, snapshot.latest)
	}

	rejections := 0
	rejectedSize := int64(0)
	hasRejected := false
	asText := false
	attempts := 0
	model := base.Model

	for {
		fits := !asText && estimateProviderRequestTokens(base) <= targetTokens
		candidate := base
		candidateIsBase := false
		if fits {
			candidateIsBase = true
		} else if flattened, ok := r.flattenAndDropOldest(base, leadEnd, snapshot.latest, previousRecent, targetTokens); ok {
			candidate = flattened
		} else if rejections > 0 {
			return "", &compactionUnusableError{
				code:    "compaction.failed",
				message: "The compaction request cannot be reduced further without losing the latest exchange or checkpoint",
			}
		} else if asText {
			flattened, ok := r.flattenAndDropOldest(base, leadEnd, snapshot.latest, previousRecent, math.MaxInt64/4)
			if !ok {
				return "", &compactionUnusableError{
					code:    "compaction.failed",
					message: "The compaction request cannot be reduced further without losing the latest exchange or checkpoint",
				}
			}
			candidate = flattened
		} else {
			candidateIsBase = true
		}

		result, err := send(candidate)
		if err == nil {
			return result, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		var templateErr *summaryTemplateFailure
		var unusable *compactionUnusableError
		if errors.As(err, &templateErr) || errors.As(err, &unusable) {
			return "", err
		}

		var providerErr *provider.Error
		isProviderError := errors.As(err, &providerErr)
		tooLarge := isProviderError && providerErr.Code == provider.CodePayload
		if tooLarge && candidateIsBase {
			asText = true
			callCause = "text_fallback"
			continue
		}
		if tooLarge || (isProviderError && providerErr.Code == provider.CodeContextOverflow) {
			if rejections >= len(shrinkSteps) {
				return "", err
			}
			if !hasRejected {
				rejectedSize = estimateProviderRequestTokens(candidate)
				hasRejected = true
			}
			targetTokens = int64(math.Floor(float64(rejectedSize) * shrinkSteps[rejections]))
			rejections++
			callCause = "shrink"
			continue
		}

		kind, code, message := r.classify(ctx, err)
		canRetry := attempts < r.opts.MaxRetries
		proposedRetry := canRetry && kind == retry
		delay := r.retryDelayWithAdmissionCooldown(modelRef(model).ProviderID, attempts+1, err)
		decisionRetry := proposedRetry
		hookApplies := canRetry && kind != failureInterrupted && kind != failureInactivity &&
			isProviderError && code != provider.CodeContextOverflow
		if hookApplies && r.opts.Hooks != nil {
			ref := modelRef(model)
			if r.opts.Hooks.Has(hook.DomainSession, hook.HookRetry, ref.ProviderID) {
				proposed := hook.SessionRetryDecision{Retry: proposedRetry}
				if proposedRetry {
					ms := float64(delay.Milliseconds())
					proposed.Delay = &ms
				}
				event := &hook.SessionRetry{
					SessionID: target.sessionID,
					Agent:     target.agent,
					Model:     ref,
					Error:     hookSessionError(err, code, message),
					Attempt:   attempts + 2,
					Decision:  proposed,
				}
				r.opts.Hooks.TriggerSessionRetry(event)
				decisionRetry = event.Decision.Retry
				if decisionRetry && event.Decision.Delay != nil {
					value := *event.Decision.Delay
					if !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0 && value <= 9_223_372_036_854 {
						delay = time.Duration(math.Ceil(value)) * time.Millisecond
					}
				}
			}
		}
		if !decisionRetry {
			return "", err
		}
		attempts++
		callCause = "retry"
		if !r.sleepRetryTraced(ctx, delay, "compaction", nil) {
			return "", ctx.Err()
		}
	}
}

// flattenAndDropOldest turns history after the previous checkpoint into one
// text message, dropping whole exchanges oldest-first until it fits target.
func (r *Runtime) flattenAndDropOldest(base provider.Request, leadEnd int, previous *state.Compaction, previousRecent string, target int64) (provider.Request, bool) {
	if leadEnd > len(base.Messages) {
		leadEnd = len(base.Messages)
	}
	var lead []provider.Message
	if previous != nil {
		lead = []provider.Message{compactionCheckpointMessage(previous.Summary, "")}
	} else {
		lead = append([]provider.Message(nil), base.Messages[:leadEnd]...)
	}

	var exchanges []string
	if previous != nil && previousRecent != "" {
		exchanges = append(exchanges, previousRecent)
	}
	for _, message := range base.Messages[leadEnd:] {
		text := flattenProviderMessage(message)
		if text == "" {
			continue
		}
		if message.Role == provider.RoleUser || len(exchanges) == 0 {
			exchanges = append(exchanges, text)
		} else {
			exchanges[len(exchanges)-1] += "\n" + text
		}
	}

	note := func(omitted int) string {
		if omitted == 0 {
			return ""
		}
		if omitted == 1 {
			return "[1 older exchange omitted]\n\n"
		}
		return fmt.Sprintf("[%d older exchanges omitted]\n\n", omitted)
	}
	room := target - estimateTextTokens(base.System) - estimateToolTokens(base.Tools) -
		estimateMessagesTokens(lead) - estimateTextTokens(note(len(exchanges)))
	start := oldestToDropTexts(exchanges, func(text string) int64 { return estimateTextTokens(text) + 1 }, room)
	if start >= len(exchanges) {
		return provider.Request{}, false
	}
	kept := exchanges[start:]
	out := base
	out.Messages = append(append([]provider.Message(nil), lead...), provider.Message{
		Role: provider.RoleUser, Text: note(len(exchanges)-len(kept)) + strings.Join(kept, "\n\n"),
	})
	return out, true
}

// summaryToolResultMaxRunes bounds one tool result in the summarizer's flattened
// history: generous enough to keep real compiler/test error text (not a 1.25KB
// sliver), while flattenAndDropOldest still bounds total input by keep budget.
const summaryToolResultMaxRunes = 16_000

func flattenProviderMessage(message provider.Message) string {
	if message.Role == provider.RoleTool {
		if strings.TrimSpace(message.Text) == "" && len(message.Parts) == 0 {
			return ""
		}
		lines := []string{"[Tool result]: " + truncateToolOutputRunes(message.Text, summaryToolResultMaxRunes)}
		for _, part := range message.Parts {
			if part.Kind == provider.ContentText || part.Kind == provider.ContentDirectory {
				continue
			}
			lines = append(lines, "["+part.MIME+" omitted]")
		}
		return strings.Join(lines, "\n")
	}
	label := "Assistant"
	if message.Role == provider.RoleUser {
		label = "User"
	}
	var lines []string
	if message.Text != "" {
		lines = append(lines, "["+label+"]: "+message.Text)
	}
	for _, part := range message.Parts {
		switch part.Kind {
		case provider.ContentText, provider.ContentDirectory:
			if part.Text != "" {
				lines = append(lines, "["+label+"]: "+part.Text)
			}
		default:
			mime := part.MIME
			if mime == "" {
				mime = string(part.Kind)
			}
			lines = append(lines, "["+mime+" omitted]")
		}
	}
	for _, call := range message.ToolCalls {
		lines = append(lines, fmt.Sprintf("[Assistant tool call]: %s(%s)", call.Name, call.Input))
	}
	return strings.Join(lines, "\n")
}

func (r *Runtime) streamSummary(ctx context.Context, request provider.Request, target compactionTarget, spend *compactionSpend) (_ string, retErr error) {
	rec := r.opts.Telemetry
	var at *attemptTelemetry
	if rec != nil {
		mcs := modelCallStatsFromContext(ctx)
		index := int64(1)
		if mcs != nil {
			mcs.attempts++
			index = mcs.attempts
		}
		_, attemptSpan := rec.StartSpan(ctx, spanModelAttempt,
			telemetry.Str("artemis.model_role", "compaction"),
			telemetry.Str("artemis.cause", attemptCauseFromContext(ctx, "summary")),
			telemetry.Str("gen_ai.request.model", request.Model),
			telemetry.Str("gen_ai.operation.name", "chat"),
			telemetry.Int("artemis.attempt_index", index),
		)
		at = newAttemptTelemetry(attemptSpan.StartTime())
		attemptCtx := contextWithAttemptTelemetry(ctx, at)
		defer func() {
			if p := recover(); p != nil {
				finishAttemptSpan(rec, attemptSpan, "compaction", "failed", "internal_error", at)
				panic(p)
			}
			outcome := outcomeFromError(attemptCtx, retErr)
			finishAttemptSpan(rec, attemptSpan, "compaction", outcome, streamErrorCode(retErr), at)
		}()
	}

	model := request.Model
	if model == "" {
		model = r.opts.Model
	}
	var rawUsage *provider.Usage
	defer func() {
		if rawUsage != nil {
			spend.add(r.normalizeUsage(context.WithoutCancel(ctx), target.workspaceID, model, rawUsage))
		}
	}()

	agentID := target.agent
	if agentID == "" {
		agentID = protocol.DefaultAgentID
	}
	stream, err := r.providerStream(ctx, target.sessionID, agentID, hook.RequestKindCompaction, request)
	if err != nil {
		return "", err
	}
	defer func() { _ = stream.Close() }()

	var text strings.Builder
	for {
		readCtx, cancel := context.WithTimeout(ctx, r.opts.InactivityTimeout)
		event, nextErr := stream.Next(readCtx)
		timedOut := errors.Is(readCtx.Err(), context.DeadlineExceeded)
		cancel()
		if nextErr != nil {
			switch {
			case ctx.Err() != nil:
				return "", ctx.Err()
			case timedOut:
				return "", errInactivity
			case errors.Is(nextErr, io.EOF):
				return "", &provider.Error{
					Code: provider.CodeIncompleteStream, Message: "compaction stream ended without finishing", Retryable: true,
				}
			default:
				return "", nextErr
			}
		}
		if at != nil {
			at.observe(event, time.Now())
		}
		switch typed := event.(type) {
		case *provider.TextDelta:
			text.WriteString(typed.Text)
			if text.Len() > maxSummaryBytes {
				return "", &compactionUnusableError{code: "compaction.failed", message: "Compaction summary exceeded the maximum size"}
			}
		case *provider.Usage:
			copied := *typed
			rawUsage = &copied
		case *provider.Finish:
			switch typed.Reason {
			case "length":
				return "", &compactionUnusableError{code: "compaction.failed", message: "Compaction summary reached the output token limit"}
			case "content_filter", "content-filter":
				return "", &compactionUnusableError{code: "provider.content-filter", message: "Compaction summary was blocked by the provider"}
			case "error":
				return "", &provider.Error{Code: provider.CodeServerError, Message: "Compaction generation failed", Retryable: true}
			case "stop", "tool_calls", "tool-calls", "end_turn", "stop_sequence", "pause_turn":
				return strings.TrimSpace(text.String()), nil
			default:
				return "", &provider.Error{
					Code: provider.CodeIncompleteStream, Message: "The provider response ended with an unknown finish reason.", Retryable: true,
				}
			}
		}
	}
}
