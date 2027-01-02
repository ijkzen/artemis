package agent

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// PromptPredictionDecision mirrors the wire decision enum without coupling
// the runtime coordinator to ogen response types.
type PromptPredictionDecision string

const (
	PromptPredictionShow                   PromptPredictionDecision = "show"
	PromptPredictionSuppressBelowThreshold PromptPredictionDecision = "suppress_below_threshold"
	PromptPredictionSuppressNoContext      PromptPredictionDecision = "suppress_no_context"
	PromptPredictionUnavailable            PromptPredictionDecision = "unavailable"
	PromptPredictionCancelled              PromptPredictionDecision = "cancelled"
)

const (
	// PromptPredictionTimeout caps one prediction model call end to end. A
	// late suggestion has no value, so it is much shorter than generic
	// auxiliary generation.
	PromptPredictionTimeout = 20 * time.Second

	promptPredictionContextTurns      = 6
	promptPredictionAssistantMaxRunes = 800
	promptPredictionContextMaxRunes   = 6000
	promptPredictionMinTurns          = 2
	promptPredictionRecentUserDedupe  = 2
	promptPredictionMaxTextUTF16Units = 40
	promptPredictionMaxCandidates     = 3
	promptPredictionConfidenceCutoff  = 0.8
	promptPredictionOutputTokenLimit  = 1024
	promptPredictionCacheSize         = 16
	promptPredictionMaxStreamBytes    = 64 * 1024
	promptPredictionStoreMessageLimit = 160
)

// PromptPredictionMarker identifies prediction requests in test doubles so
// maintenance traffic never consumes scripted user turns.
const PromptPredictionMarker = "You are an input predictor."

// PromptPredictionCandidate is one ranked next-prompt suggestion.
type PromptPredictionCandidate struct {
	Text       string
	Confidence float64
}

// PromptPredictionOutcome is the terminal result of a prediction query.
type PromptPredictionOutcome struct {
	Decision      PromptPredictionDecision
	Candidates    []PromptPredictionCandidate
	TopConfidence float64
}

type promptPredictionTurn struct {
	userText      string
	assistantText string
}

type promptPredictionCandidateRaw struct {
	text       string
	confidence float64
}

const promptPredictionOutputFormatRule = `- Output ONLY one JSON object, no markdown code fence and no other text:
{"candidates":[{"text":"...","confidence":0.0},{"text":"...","confidence":0.0},{"text":"...","confidence":0.0}]}`

// promptPredictionSystemPrompt is deliberately constant so automatic prefix
// caching can reuse it and test doubles can recognize maintenance requests.
const promptPredictionSystemPrompt = PromptPredictionMarker + ` Given the recent multi-turn conversation, predict the next complete message this user would naturally type into their coding agent.

This is a prediction task, not a conversation. NEVER answer, execute, or continue the conversation itself; only predict.

Predict what THEY would type, not what you think they should do. The test: would they think "I was just about to type that"?
- Examples: bug fixed after "fix the bug and run tests" -> "run the tests"; code written -> "try it out"; agent left a step to the user -> "done" or "try again"; task clearly complete -> "commit this" or the natural next step the user already implied.
- Be specific: name things, never list numbers or letters ("fix the login timeout", not "fix 2" or "do A").

Rules:
- Produce exactly 3 candidates ranked from most to least likely.
- Each candidate is what the user themselves would say (an instruction, confirmation, or follow-up in their voice), a single line, at most 40 characters, in the language of the user's recent messages, never an assistant reply.
- Each candidate carries confidence (0..1 decimal): your calibrated probability that the user would actually type it. Space the three confidences apart; calibration beats optimism, give low scores when unsure.
- NEVER suggest: praise or small talk ("looks good", "thanks"); questions ("what about...?"); AI first-person voice ("Let me...", "I'll...", "Here's..."); new ideas the user did not ask about; multiple sentences.
- If the next step is not obvious from what the user said, return low confidences or an empty "candidates" array.
- Return an empty "candidates" array if a suggestion could be unsafe or inappropriate — credentials, security exploitation, harm, or private data — even when the user is doing legitimate security work.
` + promptPredictionOutputFormatRule

var (
	promptPredictionThinkRe = regexp.MustCompile(`(?is)<think>[\s\S]*?</think>`)
	promptPredictionFenceRe = regexp.MustCompile("(?is)^```[ \\t]*(?:json)?[ \\t]*\\r?\\n([\\s\\S]*?)\\r?\\n?```$")
	promptPredictionCommaRe = regexp.MustCompile(`,\s*([}\]])`)
)

func simplePromptPredictionOutcome(d PromptPredictionDecision) PromptPredictionOutcome {
	return PromptPredictionOutcome{Decision: d, Candidates: []PromptPredictionCandidate{}}
}

func clonePromptPredictionOutcome(in PromptPredictionOutcome) PromptPredictionOutcome {
	cands := make([]PromptPredictionCandidate, len(in.Candidates))
	copy(cands, in.Candidates)
	out := in
	out.Candidates = cands
	return out
}

// buildPromptPredictionTurns pairs each real user message (non-empty,
// complete, no synthetic/restart/location notice) with the last non-empty
// complete assistant text before the next real user message. Synthetic
// notice rows never start or cut a turn.
func buildPromptPredictionTurns(msgs []state.PromptPredictionMessage) []promptPredictionTurn {
	turns := make([]promptPredictionTurn, 0, promptPredictionContextTurns)
	var current promptPredictionTurn
	open := false
	flush := func() {
		if open {
			turns = append(turns, current)
		}
	}
	for _, m := range msgs {
		if m.Role == protocol.MessageRoleUser && m.Notice == "" {
			if strings.TrimSpace(m.Text) == "" {
				continue
			}
			flush()
			current = promptPredictionTurn{userText: m.Text}
			open = true
			continue
		}
		if m.Role == protocol.MessageRoleAssistant && open && strings.TrimSpace(m.Text) != "" {
			current.assistantText = m.Text
		}
	}
	flush()
	return turns
}

// buildPromptPredictionContext formats the last N turns and tail-trims to
// the total character budget, keeping the newest context.
func buildPromptPredictionContext(turns []promptPredictionTurn) string {
	if len(turns) > promptPredictionContextTurns {
		turns = turns[len(turns)-promptPredictionContextTurns:]
	}
	blocks := make([]string, 0, len(turns))
	for _, turn := range turns {
		assistant := turn.assistantText
		runes := []rune(assistant)
		if len(runes) > promptPredictionAssistantMaxRunes {
			assistant = string(runes[:promptPredictionAssistantMaxRunes]) + "…"
		}
		if strings.TrimSpace(assistant) == "" {
			assistant = "(no reply)"
		}
		blocks = append(blocks, "User: "+turn.userText+"\nAssistant: "+assistant)
	}
	text := strings.Join(blocks, "\n\n")
	runes := []rune(text)
	if len(runes) > promptPredictionContextMaxRunes {
		text = string(runes[len(runes)-promptPredictionContextMaxRunes:])
	}
	return text
}

// parsePromptPredictionResponse tolerates think tags, markdown fences,
// trailing commas, and surrounding prose around the JSON object.
func parsePromptPredictionResponse(raw string) []promptPredictionCandidateRaw {
	withoutThinking := strings.TrimSpace(promptPredictionThinkRe.ReplaceAllString(raw, ""))
	parsed := tryParsePromptPredictionCandidates(withoutThinking)
	if parsed == nil {
		parsed = tryParsePromptPredictionCandidates(stripPromptPredictionJSONArtifacts(withoutThinking))
	}
	if parsed == nil {
		return nil
	}
	out := make([]promptPredictionCandidateRaw, 0, len(parsed))
	for _, c := range parsed {
		if strings.TrimSpace(c.text) != "" && !math.IsNaN(c.confidence) && !math.IsInf(c.confidence, 0) {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func tryParsePromptPredictionCandidates(text string) []promptPredictionCandidateRaw {
	var parsed any
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		return nil
	}
	obj, ok := parsed.(map[string]any)
	if !ok {
		return nil
	}
	list, ok := obj["candidates"].([]any)
	if !ok {
		return nil
	}
	out := make([]promptPredictionCandidateRaw, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		text, ok1 := m["text"].(string)
		conf, ok2 := m["confidence"].(float64)
		if ok1 && ok2 {
			out = append(out, promptPredictionCandidateRaw{text: text, confidence: conf})
		}
	}
	return out
}

func stripPromptPredictionJSONArtifacts(text string) string {
	candidate := text
	if m := promptPredictionFenceRe.FindStringSubmatch(text); m != nil {
		candidate = m[1]
	}
	candidate = strings.TrimSpace(promptPredictionCommaRe.ReplaceAllString(candidate, "$1"))
	first := strings.IndexByte(candidate, '{')
	last := strings.LastIndexByte(candidate, '}')
	if first >= 0 && last > first {
		return candidate[first : last+1]
	}
	return candidate
}

// promptPredictionSuggestionText collapses a candidate into one trimmed
// single line of at most 40 UTF-16 code units without splitting code points.
func promptPredictionSuggestionText(raw string) string {
	text := strings.Join(strings.Fields(raw), " ")
	var b strings.Builder
	used := 0
	for _, r := range text {
		w := utf16.RuneLen(r)
		if w < 1 {
			w = 1
		}
		if used+w > promptPredictionMaxTextUTF16Units {
			break
		}
		b.WriteRune(r)
		used += w
	}
	return strings.TrimSpace(b.String())
}

func normalizePromptPredictionForDedupe(text string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(text) {
		if !unicode.IsSpace(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// decidePromptPrediction applies turn minimum, suffix normalization, dedupe
// against the last two real user prompts, candidate dedupe, and the 0.8 cutoff.
func decidePromptPrediction(raw []promptPredictionCandidateRaw, recentUserInputs []string, turnCount int) PromptPredictionOutcome {
	if turnCount < promptPredictionMinTurns {
		return simplePromptPredictionOutcome(PromptPredictionSuppressNoContext)
	}
	recent := make(map[string]bool, promptPredictionRecentUserDedupe)
	start := len(recentUserInputs) - promptPredictionRecentUserDedupe
	if start < 0 {
		start = 0
	}
	for _, u := range recentUserInputs[start:] {
		recent[normalizePromptPredictionForDedupe(u)] = true
	}
	byKey := make(map[string]PromptPredictionCandidate, len(raw))
	for _, c := range raw {
		conf := math.Min(1, math.Max(0, c.confidence))
		text := promptPredictionSuggestionText(c.text)
		if strings.TrimSpace(text) == "" {
			continue
		}
		key := normalizePromptPredictionForDedupe(text)
		if recent[key] {
			continue
		}
		existing, ok := byKey[key]
		if !ok || existing.Confidence < conf {
			byKey[key] = PromptPredictionCandidate{Text: text, Confidence: conf}
		}
	}
	list := make([]PromptPredictionCandidate, 0, len(byKey))
	for _, c := range byKey {
		list = append(list, c)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Confidence != list[j].Confidence {
			return list[i].Confidence > list[j].Confidence
		}
		return list[i].Text < list[j].Text
	})
	if len(list) > promptPredictionMaxCandidates {
		list = list[:promptPredictionMaxCandidates]
	}
	out := PromptPredictionOutcome{
		Decision:      PromptPredictionSuppressBelowThreshold,
		Candidates:    list,
		TopConfidence: 0,
	}
	if len(list) > 0 {
		out.TopConfidence = list[0].Confidence
		if out.TopConfidence >= promptPredictionConfidenceCutoff {
			out.Decision = PromptPredictionShow
		}
	}
	return out
}

type promptPredictionFlight struct {
	id     uint64
	cancel context.CancelFunc
}

type promptPredictionManager struct {
	mu      sync.Mutex
	nextID  uint64
	flights map[string]*promptPredictionFlight
	cache   map[string]PromptPredictionOutcome
	order   []string
}

func (r *Runtime) getPromptPredictionManager() *promptPredictionManager {
	r.promptPredictionOnce.Do(func() {
		r.promptPredictionMgr = &promptPredictionManager{
			flights: make(map[string]*promptPredictionFlight),
			cache:   make(map[string]PromptPredictionOutcome),
		}
	})
	return r.promptPredictionMgr
}

func (m *promptPredictionManager) cancelSession(sessionID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if f := m.flights[sessionID]; f != nil {
		f.cancel()
	}
}

func (m *promptPredictionManager) lookup(key string) (PromptPredictionOutcome, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out, ok := m.cache[key]
	if !ok {
		return PromptPredictionOutcome{}, false
	}
	// Touch LRU recency.
	for i, k := range m.order {
		if k == key {
			m.order = append(m.order[:i], m.order[i+1:]...)
			break
		}
	}
	m.order = append(m.order, key)
	return clonePromptPredictionOutcome(out), true
}

func promptPredictionCacheKey(sessionID string, revision int64) string {
	return strconv.FormatInt(revision, 10) + "\x00" + sessionID
}

func (m *promptPredictionManager) rememberFlight(sessionID, key string, flight *promptPredictionFlight, out PromptPredictionOutcome) {
	if out.Decision == PromptPredictionUnavailable || out.Decision == PromptPredictionCancelled {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.flights[sessionID] != flight {
		return
	}
	m.cache[key] = clonePromptPredictionOutcome(out)
	filtered := m.order[:0]
	for _, k := range m.order {
		if k != key {
			filtered = append(filtered, k)
		}
	}
	m.order = append(filtered, key)
	for len(m.order) > promptPredictionCacheSize {
		oldest := m.order[0]
		m.order = m.order[1:]
		delete(m.cache, oldest)
	}
}

// PredictPrompt returns the next-prompt prediction for an idle root session at
// the given durable watermark revision. It is read-only: no durable event,
// message, inbox item, or SSE event is emitted. Non-contextual/model failures
// return non-show decisions with nil error; state.ErrNotFound surfaces from
// store reads for the daemon to map to 404.
func (r *Runtime) PredictPrompt(ctx context.Context, sessionID string, revision int64) (PromptPredictionOutcome, error) {
	m := r.getPromptPredictionManager()
	if r.opts.PromptPredictionEnabled != nil && !r.opts.PromptPredictionEnabled() {
		// A disabled setting must never serve cached text either: short-circuit
		// before cache lookup and cancel any in-flight call.
		m.cancelSession(sessionID)
		return simplePromptPredictionOutcome(PromptPredictionUnavailable), nil
	}
	session, err := r.store.GetSession(ctx, sessionID)
	if err != nil {
		return PromptPredictionOutcome{}, err
	}
	if session.ParentID != "" || session.Depth != 0 {
		return simplePromptPredictionOutcome(PromptPredictionSuppressNoContext), nil
	}
	// Gate on the durable session status, which flips busy/idle in the same
	// transaction as execution start/terminal events. r.Active lags terminal
	// persistence by the actor's teardown tail, which would wrongly report
	// unavailable when a client predicts right as the turn finishes.
	if session.Status == state.StatusBusy {
		return simplePromptPredictionOutcome(PromptPredictionUnavailable), nil
	}
	key := promptPredictionCacheKey(sessionID, revision)
	if cached, ok := m.lookup(key); ok {
		return cached, nil
	}

	// New query supersedes any older in-flight query of this session.
	callCtx, cancel := context.WithCancel(ctx)
	flight := &promptPredictionFlight{cancel: cancel}
	m.mu.Lock()
	flight.id = m.nextID + 1
	m.nextID = flight.id
	if prev := m.flights[sessionID]; prev != nil {
		prev.cancel()
	}
	m.flights[sessionID] = flight
	m.mu.Unlock()
	defer func() {
		cancel()
		m.mu.Lock()
		if m.flights[sessionID] == flight {
			delete(m.flights, sessionID)
		}
		m.mu.Unlock()
	}()
	stopRuntime := context.AfterFunc(r.ctx, cancel)
	defer stopRuntime()
	timeoutCtx, timeoutCancel := context.WithTimeout(callCtx, PromptPredictionTimeout)
	defer timeoutCancel()

	// A stale revision never burns a model call, and a context change during
	// the call discards the result before caching.
	if wm, werr := r.store.Watermark(timeoutCtx, sessionID); werr == nil && wm != revision {
		return simplePromptPredictionOutcome(PromptPredictionCancelled), nil
	}
	msgs, err := r.store.ListPromptPredictionMessages(timeoutCtx, sessionID, promptPredictionStoreMessageLimit)
	if err != nil {
		return r.promptPredictionFailure(ctx, callCtx, sessionID, "read context", err)
	}
	turns := buildPromptPredictionTurns(msgs)
	if len(turns) < promptPredictionMinTurns {
		return simplePromptPredictionOutcome(PromptPredictionSuppressNoContext), nil
	}

	model := session.Model
	if model == "" && r.opts.ModelForSession != nil {
		model = r.opts.ModelForSession(ctx, sessionID)
	}
	if model == "" {
		model = r.opts.Model
	}
	if model == "" {
		return simplePromptPredictionOutcome(PromptPredictionUnavailable), nil
	}
	modelRef, maxOut, opts := r.promptPredictionModelParams(ctx, session.WorkspaceID, model)
	agentID := session.AgentID
	if agentID == "" {
		agentID = protocol.DefaultAgentID
	}
	request := provider.Request{
		Model:           modelRef,
		WorkspaceID:     session.WorkspaceID,
		System:          promptPredictionSystemPrompt,
		Messages:        []provider.Message{{Role: provider.RoleUser, Text: buildPromptPredictionContext(turns)}},
		MaxOutputTokens: maxOut,
		Options:         opts,
	}
	r.applyModelRequestHook(sessionID, agentID, hook.RequestKindPromptPrediction, &request)
	stream, err := r.providerStream(timeoutCtx, sessionID, agentID, hook.RequestKindPromptPrediction, request)
	if err != nil {
		return r.promptPredictionFailure(ctx, callCtx, sessionID, "open model stream", err)
	}
	defer func() { _ = stream.Close() }()

	var sb strings.Builder
readLoop:
	for callCtx.Err() == nil && timeoutCtx.Err() == nil {
		event, nextErr := stream.Next(timeoutCtx)
		if nextErr != nil {
			if callCtx.Err() != nil || timeoutCtx.Err() != nil {
				break
			}
			if nextErr == io.EOF {
				break
			}
			return r.promptPredictionFailure(ctx, callCtx, sessionID, "read model stream", nextErr)
		}
		switch typed := event.(type) {
		case *provider.TextDelta:
			sb.WriteString(typed.Text)
			if sb.Len() > promptPredictionMaxStreamBytes {
				return simplePromptPredictionOutcome(PromptPredictionUnavailable), nil
			}
		case *provider.ToolCalls:
			// Never execute tools for a prediction; a tool-calling reply is
			// not a valid suggestion payload.
			return simplePromptPredictionOutcome(PromptPredictionSuppressBelowThreshold), nil
		case *provider.Finish:
			break readLoop
		}
	}
	if ctx.Err() != nil {
		return PromptPredictionOutcome{}, ctx.Err()
	}
	if callCtx.Err() != nil {
		return simplePromptPredictionOutcome(PromptPredictionCancelled), nil
	}
	if timeoutCtx.Err() != nil {
		return simplePromptPredictionOutcome(PromptPredictionUnavailable), nil
	}
	raw := parsePromptPredictionResponse(sb.String())
	var out PromptPredictionOutcome
	if raw == nil {
		out = simplePromptPredictionOutcome(PromptPredictionSuppressBelowThreshold)
	} else {
		userInputs := make([]string, 0, len(turns))
		for _, t := range turns {
			userInputs = append(userInputs, t.userText)
		}
		out = decidePromptPrediction(raw, userInputs, len(turns))
	}
	if wm, werr := r.store.Watermark(ctx, sessionID); werr == nil && wm != revision {
		return simplePromptPredictionOutcome(PromptPredictionCancelled), nil
	}
	m.rememberFlight(sessionID, key, flight, out)
	return out, nil
}

func (r *Runtime) promptPredictionFailure(ctx, callCtx context.Context, sessionID, stage string, cause error) (PromptPredictionOutcome, error) {
	if ctx.Err() != nil {
		return PromptPredictionOutcome{}, ctx.Err()
	}
	if callCtx.Err() != nil {
		return simplePromptPredictionOutcome(PromptPredictionCancelled), nil
	}
	r.log.Warn("agent: prompt prediction failed", "stage", stage, "session", sessionID, "error", cause)
	return simplePromptPredictionOutcome(PromptPredictionUnavailable), nil
}

// promptPredictionModelParams mirrors memoryExtractionModelParams: prefer the
// model's lowest declared reasoning variant through MemoryModelOptions, else
// base model with low reasoning effort, capped to our small output budget.
func (r *Runtime) promptPredictionModelParams(ctx context.Context, workspaceID, model string) (string, int64, provider.RequestOptions) {
	capOut := int64(promptPredictionOutputTokenLimit)
	if r.opts.MemoryModelOptions != nil {
		ref, limit := r.opts.MemoryModelOptions(ctx, workspaceID, model)
		if ref != "" {
			if limit > 0 && limit < capOut {
				capOut = limit
			}
			return ref, capOut, provider.RequestOptions{}
		}
	}
	base := model
	if i := strings.IndexByte(base, '#'); i >= 0 {
		base = base[:i]
	}
	return base, capOut, provider.RequestOptions{ReasoningEffort: "low"}
}
