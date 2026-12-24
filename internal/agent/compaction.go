package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ijkzen/artemis/internal/media"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// CompactionAgentID names the hidden no-tool profile that generates a
// compaction summary. It is recorded on the event so a client can tell a
// runtime-authored summary from model output.
const CompactionAgentID = "compaction"

// Compaction defaults from the server-runtime decisions. Model catalog limits
// replace the provisional context window in #52.
const (
	// DefaultCompactionKeepTokens is how many tokens the kept window may span
	// after a compaction.
	DefaultCompactionKeepTokens int64 = 15_000
	// DefaultCompactionReserveTokens is the headroom kept free for the model's
	// output. The automatic ceiling is the context window minus this reserve.
	DefaultCompactionReserveTokens int64 = 16_000
	// DefaultContextWindow is the provisional model context window until the
	// catalog reports a per-model limit.
	DefaultContextWindow int64 = 128_000
)

// Compaction errors, matched with errors.Is.
var (
	// ErrNothingToCompact reports that no earlier exchange can be replaced: the
	// remaining conversation already starts at the newest user turn.
	ErrNothingToCompact = errors.New("agent: nothing to compact")
	// ErrSummaryIncomplete reports a generated summary that still misses a
	// required heading after one retry. Compaction fails closed.
	ErrSummaryIncomplete = errors.New("agent: compaction summary is missing required headings")
	// ErrSessionBusy reports a manual compaction while the session has an open
	// execution. Compacting under a live step could choose a boundary that
	// drops the step in flight, so the caller interrupts first.
	ErrSessionBusy = errors.New("agent: session has an active execution")
	// errConversationRebuild reports a storage failure while reconstructing a
	// model request. It is not a compaction failure.
	errConversationRebuild = errors.New("agent: cannot rebuild the conversation")
)

// CompactSession compacts an idle session on explicit request. A running
// session is refused so a concurrent boundary cannot drop the step in flight;
// the caller interrupts it first.
func (r *Runtime) CompactSession(ctx context.Context, sessionID string) (*state.Compaction, error) {
	r.mu.Lock()
	if r.active[sessionID] != nil || r.compacting[sessionID] {
		r.mu.Unlock()
		return nil, ErrSessionBusy
	}
	r.compacting[sessionID] = true
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.compacting, sessionID)
		r.mu.Unlock()
	}()
	session, err := r.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	target := compactionTarget{
		workspaceID: session.WorkspaceID,
		window:      r.opts.ContextWindow,
		sessionID:   sessionID,
		agent:       session.AgentID,
	}
	if r.opts.ModelForSession != nil {
		target.model = r.opts.ModelForSession(ctx, sessionID)
	}
	if r.opts.ContextWindowForSession != nil {
		if window := r.opts.ContextWindowForSession(ctx, sessionID); window > 0 {
			target.window = window
		}
	}
	return r.compact(ctx, sessionID, target, protocol.CompactionTriggerManual)
}

// compactionTarget names the model and workspace a summary request uses. A
// turn supplies its pinned model; a manual compaction resolves the session's
// model through Options.ModelForSession.
type compactionTarget struct {
	workspaceID string
	model       string
	// window is the selected model's context window. Zero uses the runtime
	// default.
	window int64
	// sessionID and agent identify the session and profile a compaction hook
	// event carries.
	sessionID string
	agent     string
}

// compact summarizes the conversation before a user boundary and records the
// durable compaction. One summary runs at a time across sessions: generation
// is blocking and a second concurrent request would waste a provider call.
// Every compaction is a text summary from the hidden compaction agent; Provider
// native compaction (a /compact call, a compaction_trigger checkpoint, or opaque
// native context replay) is not supported (V2 alignment #20), and a native
// compaction declaration in provider or model configuration never reaches here
// as a routing switch.
func (r *Runtime) compact(ctx context.Context, sessionID string, target compactionTarget, trigger protocol.CompactionTrigger) (*state.Compaction, error) {
	r.compactMu.Lock()
	defer r.compactMu.Unlock()
	if target.sessionID == "" {
		target.sessionID = sessionID
	}
	if target.agent == "" {
		target.agent = protocol.DefaultAgentID
	}

	snapshot, err := r.loadConversation(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	start := 0
	if snapshot.latest != nil {
		if index := messageIndex(snapshot.messages, snapshot.latest.FirstKeptMessageID); index >= 0 {
			start = index
		} else {
			r.log.Warn("agent: compaction boundary is missing; summarizing the full conversation",
				"session", sessionID, "message", snapshot.latest.FirstKeptMessageID)
		}
	}

	boundary := selectCompactionBoundary(snapshot.messages, snapshot.exchanges, start, r.opts.CompactionKeepTokens)
	if boundary <= start {
		return nil, fmt.Errorf("%w: the conversation has no earlier turn to replace", ErrNothingToCompact)
	}
	firstKept := snapshot.messages[boundary]
	through := snapshot.messages[boundary-1]

	carry := ""
	if snapshot.latest != nil {
		carry = snapshot.latest.Summary
	}
	r.publishCompacting(sessionID, target.workspaceID, true, trigger)
	defer r.publishCompacting(sessionID, target.workspaceID, false, trigger)
	summary, err := r.summarize(ctx, carry, compactionTranscript(snapshot.messages[start:boundary], snapshot.exchanges), target)
	if err != nil {
		return nil, err
	}

	previousBoundary := ""
	if snapshot.latest != nil {
		previousBoundary = snapshot.latest.FirstKeptMessageID
	}
	before := r.estimateRequestTokens(r.requestFor(ctx, snapshot, carry, previousBoundary), target.workspaceID)
	after := r.estimateRequestTokens(r.requestFor(ctx, snapshot, summary, firstKept.ID), target.workspaceID)

	record, err := r.store.AppendCompaction(ctx, sessionID, state.CompactionInput{
		Agent:                      CompactionAgentID,
		Trigger:                    trigger,
		Summary:                    summary,
		FirstKeptMessageID:         firstKept.ID,
		SummarizedThroughMessageID: through.ID,
		BeforeTokens:               before,
		AfterTokens:                after,
	})
	if err != nil {
		return nil, err
	}
	r.log.Info("agent: compacted conversation",
		"session", sessionID,
		"trigger", trigger,
		"before_tokens", before,
		"after_tokens", after,
		"first_kept", firstKept.ID,
	)
	return record, nil
}

// publishCompacting emits the transient live status clients render as the
// "compressing context" timeline marker. The durable session.compacted or
// execution event remains the persisted record.
func (r *Runtime) publishCompacting(sessionID, workspaceID string, active bool, trigger protocol.CompactionTrigger) {
	if r.store == nil {
		return
	}
	data, err := json.Marshal(protocol.SessionCompactingData{Active: active, Trigger: trigger})
	if err != nil {
		r.log.Warn("agent: encode compaction status", "session", sessionID, "error", err)
		return
	}
	r.store.PublishTransient(state.NewTransientEvent(
		protocol.EventSessionCompacting, sessionID, workspaceID, protocol.EventVersion1, data))
}

// compactAndRebuild records one compaction and returns the request rebuilt
// from the durable projection, so a compaction that lands mid-turn applies to
// every later step and turn.
func (r *Runtime) compactAndRebuild(ctx context.Context, sessionID, workspaceID, model string, window int64, agent string, trigger protocol.CompactionTrigger) ([]provider.Message, error) {
	if _, err := r.compact(ctx, sessionID, compactionTarget{
		workspaceID: workspaceID, model: model, window: window, sessionID: sessionID, agent: agent,
	}, trigger); err != nil {
		return nil, err
	}
	request, _, err := r.providerRequest(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errConversationRebuild, err)
	}
	return request, nil
}

// requestFor lowers the conversation for a provider request. summary replaces
// every message before firstKeptID; an empty firstKeptID keeps everything.
func (r *Runtime) requestFor(ctx context.Context, snapshot *conversationSnapshot, summary, firstKeptID string) []provider.Message {
	messages := snapshot.messages
	if firstKeptID != "" {
		if index := messageIndex(messages, firstKeptID); index >= 0 {
			messages = messages[index:]
		}
	}
	request := r.buildProviderMessages(ctx, messages, snapshot.exchanges)
	if summary != "" {
		request = append([]provider.Message{compactionSummaryMessage(summary)}, request...)
	}
	return request
}

// providerRequest loads the session's durable conversation and returns the
// model request it lowers to, applying the newest compaction.
func (r *Runtime) providerRequest(ctx context.Context, sessionID string) ([]provider.Message, *state.Compaction, error) {
	snapshot, err := r.loadConversation(ctx, sessionID)
	if err != nil {
		return nil, nil, err
	}
	summary, firstKeptID := "", ""
	latest := snapshot.latest
	if latest != nil {
		if messageIndex(snapshot.messages, latest.FirstKeptMessageID) < 0 {
			// The boundary names a message the projection does not have. Keep
			// the full conversation rather than losing context silently.
			r.log.Warn("agent: compaction boundary is missing; sending the full conversation",
				"session", sessionID, "message", latest.FirstKeptMessageID)
			latest = nil
		} else {
			summary, firstKeptID = latest.Summary, latest.FirstKeptMessageID
		}
	}
	return r.requestFor(ctx, snapshot, summary, firstKeptID), latest, nil
}

// conversationSnapshot is the durable conversation plus its newest compaction.
type conversationSnapshot struct {
	messages  []state.Message
	exchanges []state.ToolExchange
	latest    *state.Compaction
}

func (r *Runtime) loadConversation(ctx context.Context, sessionID string) (*conversationSnapshot, error) {
	messages, err := r.store.ListMessages(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	exchanges, err := r.store.ToolExchanges(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	latest, err := r.store.LatestCompaction(ctx, sessionID)
	if errors.Is(err, state.ErrNotFound) {
		latest = nil
	} else if err != nil {
		return nil, err
	}
	return &conversationSnapshot{messages: messages, exchanges: exchanges, latest: latest}, nil
}

// estimateRequestTokens estimates one provider request, including the tools
// advertised for the workspace. A workspace's MCP tools count, so a large MCP
// catalog triggers compaction at the same real size the provider sees.
func (r *Runtime) estimateRequestTokens(messages []provider.Message, workspaceID string) int64 {
	return estimateMessagesTokens(messages) + estimateToolTokens(r.toolDefinitionsIn(workspaceID))
}

// contextCeiling is the estimated request size that triggers automatic
// compaction: the context window minus the output reserve.
func (r *Runtime) contextCeiling(window int64) int64 {
	if window <= 0 {
		window = r.opts.ContextWindow
	}
	reserve := r.opts.CompactionReserveTokens
	if reserve >= window {
		return window / 2
	}
	return window - reserve
}

// selectCompactionBoundary returns the oldest user message whose suffix fits
// the keep budget, so the newest possible conversation is kept. It never
// returns a non-user message, and an assistant step with its tool results is
// always on one side of the boundary. It returns -1 when there is no complete
// user message at or after start.
func selectCompactionBoundary(messages []state.Message, exchanges []state.ToolExchange, start int, keepTokens int64) int {
	if start < 0 || start >= len(messages) {
		return -1
	}
	byMessage := exchangesByMessage(exchanges)
	lastUser := -1
	for i := start; i < len(messages); i++ {
		if isUserBoundary(messages[i]) {
			lastUser = i
		}
	}
	if lastUser < 0 {
		return -1
	}
	if keepTokens <= 0 {
		return lastUser
	}

	total := int64(0)
	chosen := lastUser
	for i := len(messages) - 1; i >= start; i-- {
		total += messageTokens(messages[i], byMessage[messages[i].ID])
		if !isUserBoundary(messages[i]) {
			continue
		}
		if total <= keepTokens {
			chosen = i
			continue
		}
		if i < lastUser {
			// Every older boundary includes more tokens, so none can fit.
			break
		}
		// The newest turn alone is over budget; keep it anyway rather than
		// drop the prompt the model is answering.
	}
	// Everything fits the keep budget: keeping the whole remainder would
	// leave nothing older to summarize, so manual /compact would report
	// nothing to compact. Keep only the newest exchange, as OpenCode's
	// splitConversation does, leaving the earlier conversation to replace.
	if chosen == start && lastUser > start {
		return lastUser
	}
	return chosen
}

// isUserBoundary reports whether a message can start a kept window.
func isUserBoundary(message state.Message) bool {
	return message.Role == protocol.MessageRoleUser && message.Status == protocol.MessageStatusComplete
}

func exchangesByMessage(exchanges []state.ToolExchange) map[string][]state.ToolExchange {
	byMessage := make(map[string][]state.ToolExchange, len(exchanges))
	for _, exchange := range exchanges {
		byMessage[exchange.MessageID] = append(byMessage[exchange.MessageID], exchange)
	}
	return byMessage
}

// messageTokens estimates one durable message and the tool exchanges attached
// to it. It mirrors what buildProviderMessages lowers, without loading blobs:
// an incomplete message or an empty assistant step contributes nothing because
// the request builder drops it too.
func messageTokens(message state.Message, exchanges []state.ToolExchange) int64 {
	if message.Status != protocol.MessageStatusComplete {
		return 0
	}
	if message.Role == protocol.MessageRoleAssistant && message.Text == "" && len(exchanges) == 0 {
		return 0
	}
	tokens := estimateTextTokens(message.Text)
	for _, attachment := range message.Attachments {
		if attachment.Kind == media.KindText {
			tokens += int64((attachment.Size + bytesPerToken - 1) / bytesPerToken)
			continue
		}
		tokens += (attachment.Size + 1023) / 1024
	}
	for _, exchange := range exchanges {
		tokens += estimateTextTokens(string(exchange.Input))
		result := contentText(exchange.Content, "")
		if result == "" && exchange.Error != nil {
			result = exchange.Error.Message
		}
		tokens += estimateTextTokens(result)
	}
	return tokens
}

func messageIndex(messages []state.Message, id string) int {
	if id == "" {
		return -1
	}
	for i := range messages {
		if messages[i].ID == id {
			return i
		}
	}
	return -1
}
