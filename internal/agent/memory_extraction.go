package agent

import (
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode"

	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/memory"
	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/shellscan"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// memoryExtractionMaxModelTurns is the user-confirmed ZCode parity cap for the
// background extraction loop ONLY (never applied to user turns or main loops).
const memoryExtractionMaxModelTurns = 5

type memoryExtractionSnapshot struct {
	workspaceID   string
	workspaceRoot string
	sessionDir    string
	boundarySeq   int64
	model         string
	system        string
	agentID       string
	outputLimit   int64
	tools         []provider.ToolDefinition
	memoryRoots   []string
	posixGrammar  bool
	itemIDs       []string
}

type sessionMemoryExtractionState struct {
	workspaceID      string
	running          bool
	pending          *memoryExtractionSnapshot
	cursorSeq        int64
	unprocessedItems []string
	cancel           context.CancelFunc
}

type memoryExtractionManager struct {
	r      *Runtime
	mu     sync.Mutex
	states map[string]*sessionMemoryExtractionState
}

func newMemoryExtractionManager(r *Runtime) *memoryExtractionManager {
	return &memoryExtractionManager{r: r, states: make(map[string]*sessionMemoryExtractionState)}
}

func (r *Runtime) getMemoryExtractionManager() *memoryExtractionManager {
	r.memoryExtractionOnce.Do(func() {
		r.memoryExtraction = newMemoryExtractionManager(r)
	})
	return r.memoryExtraction
}

func (m *memoryExtractionManager) cursorOf(sessionID string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if st := m.states[sessionID]; st != nil {
		return st.cursorSeq
	}
	return 0
}

func (m *memoryExtractionManager) cancelSessions(sessionIDs []string) {
	if len(sessionIDs) == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range sessionIDs {
		st := m.states[id]
		if st == nil {
			continue
		}
		st.pending = nil
		if st.cancel != nil {
			st.cancel()
		}
		delete(m.states, id)
	}
}

func (m *memoryExtractionManager) cancelWorkspace(workspaceID string) {
	if workspaceID == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, st := range m.states {
		if st.workspaceID == workspaceID {
			st.pending = nil
			if st.cancel != nil {
				st.cancel()
			}
			delete(m.states, id)
		}
	}
}

// scheduleMemoryExtraction is called synchronously on the session actor
// goroutine after each successful turn item (before the next item starts), so
// per-turn schedules are strictly ordered. Snapshot boundary and model/context
// fields freeze synchronously; extraction runs fire-and-forget on r.ctx and r.wg.
func (r *Runtime) scheduleMemoryExtraction(sessionID, workspaceID string, execution *activeExecution, turn TurnRequest) {
	if execution == nil || r.opts.SuppressMemoryExtraction {
		return // Headless gate BEFORE root resolution or snapshot I/O.
	}
	if turn.SourceType == state.InboxSourceAutomation || execution.automationTurn || execution.automationID != "" {
		return // Scheduled automation runs never auto-extract.
	}
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return
	}
	ctx := r.ctx
	if ctx == nil || ctx.Err() != nil {
		return
	}

	if len(execution.memoryRoots) == 0 {
		return // Session context did not pin memory roots (non-memory test harness).
	}
	session, err := r.store.GetSession(ctx, sessionID)
	if err != nil || session.ParentID != "" || session.Depth != 0 {
		return // Only main-equivalent root sessions.
	}
	workspace, err := r.store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return
	}

	roots := memory.CanonicalScopeRoots(memory.RootsFor(r.store.Dir, workspaceID))
	for _, root := range roots.List() {
		_ = memory.EnsureRoot(root)
	}
	seqs, err := r.store.MessageCreationSeqs(ctx, sessionID)
	if err != nil || len(seqs) == 0 {
		return
	}
	var boundarySeq int64
	for _, seq := range seqs {
		if seq > boundarySeq {
			boundarySeq = seq
		}
	}
	if boundarySeq == 0 {
		return
	}

	agentID := executionAgentID(execution)
	snap := memoryExtractionSnapshot{
		workspaceID:   workspaceID,
		workspaceRoot: workspace.Root,
		sessionDir:    session.Directory,
		boundarySeq:   boundarySeq,
		model:         execution.model,
		system:        execution.system,
		agentID:       agentID,
		outputLimit:   execution.outputLimit,
		memoryRoots:   roots.List(),
		posixGrammar:  posixShellGrammar(),
	}
	snap.tools = r.toolDefinitionsFor(ctx, execution.profile, workspaceID, "", agentID, execution.agentRules, false, "")

	m := r.getMemoryExtractionManager()
	m.mu.Lock()
	st := m.states[sessionID]
	if st == nil {
		st = &sessionMemoryExtractionState{workspaceID: workspaceID}
		m.states[sessionID] = st
	}
	st.workspaceID = workspaceID
	trackItem := func() {
		if turn.ItemID != "" && !containsString(st.unprocessedItems, turn.ItemID) {
			st.unprocessedItems = append(st.unprocessedItems, turn.ItemID)
		}
	}
	if st.running {
		// Never replace a newer pending snapshot with an older boundary, and
		// drop snapshots that are already covered by cursorSeq.
		if snap.boundarySeq > st.cursorSeq && (st.pending == nil || snap.boundarySeq >= st.pending.boundarySeq) {
			st.pending = &snap
			trackItem()
		}
		m.mu.Unlock()
		return
	}
	if snap.boundarySeq <= st.cursorSeq {
		m.mu.Unlock()
		return
	}
	trackItem()
	st.running = true
	st.pending = &snap
	runCtx, cancel := context.WithCancel(ctx)
	st.cancel = cancel

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		st.running = false
		st.pending = nil
		st.cancel = nil
		m.mu.Unlock()
		cancel()
		return
	}
	r.wg.Add(1)
	r.mu.Unlock()
	m.mu.Unlock()

	go func() {
		defer r.wg.Done()
		defer cancel()
		m.runLoop(runCtx, sessionID, st)
	}()
}

func (m *memoryExtractionManager) runLoop(runCtx context.Context, sessionID string, st *sessionMemoryExtractionState) {
	for {
		m.mu.Lock()
		if runCtx.Err() != nil {
			// Publish exit atomically under m.mu so a concurrent schedule never
			// sees running=true on a worker that is about to clear pending.
			if m.states[sessionID] == st {
				st.running = false
				st.cancel = nil
				st.pending = nil
			}
			m.mu.Unlock()
			return
		}
		snap := st.pending
		st.pending = nil
		if snap == nil || snap.boundarySeq <= st.cursorSeq {
			if m.states[sessionID] == st {
				st.running = false
				st.cancel = nil
			}
			m.mu.Unlock()
			return // Idle, or stale snapshot already covered by cursor.
		}
		localSnap := *snap
		localSnap.itemIDs = append([]string(nil), st.unprocessedItems...)
		m.mu.Unlock()
		outcome := m.r.executeMemoryExtraction(runCtx, sessionID, &localSnap)
		m.mu.Lock()
		if outcome == "skipped" || outcome == "success" {
			if snap.boundarySeq > st.cursorSeq {
				st.cursorSeq = snap.boundarySeq
			}
			st.unprocessedItems = removeStrings(st.unprocessedItems, localSnap.itemIDs)
		}
		m.mu.Unlock()
	}
}

type sessionMemoryExtractionEligibility struct {
	skip         bool
	reason       string
	messageCount int
}

func evaluateMemoryEligibility(messages []state.Message, exchanges []state.ToolExchange, seqs map[string]int64, notices map[string]string, sessionDir string, roots []string, cursorSeq, boundarySeq int64, itemIDs []string) sessionMemoryExtractionEligibility {
	seqOf := func(id string) int64 { return seqs[id] }

	// Direct memory write in (cursor, boundary].
	for _, ex := range exchanges {
		seq := seqOf(ex.MessageID)
		if seq <= cursorSeq || seq > boundarySeq || (ex.Tool != "write" && ex.Tool != "edit") {
			continue
		}
		if ex.Status == "error" && ex.Error != nil && memory.IsGateRejectCode(ex.Error.Type) {
			continue
		}
		p := decodeMemoryToolPath(ex.Input)
		if p == "" {
			continue
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(sessionDir, p)
		}
		if memory.ContainingRoot(roots, p) != "" {
			return sessionMemoryExtractionEligibility{skip: true, reason: "direct-memory-write"}
		}
	}

	itemSet := make(map[string]bool, len(itemIDs))
	for _, id := range itemIDs {
		itemSet[id] = true
	}
	hasProse := false
	msgCount := 0
	for _, msg := range messages {
		seq := seqOf(msg.ID)
		if msg.Status != protocol.MessageStatusComplete {
			continue
		}
		// Message seq window for ~N context count; user prose specifically checks
		// the completed turns' own prompt message IDs because user message.created
		// rows are written at admission time (queued prompts can precede cursorSeq).
		inSeqWindow := seq > cursorSeq && seq <= boundarySeq
		notice := notices[msg.ID]
		if inSeqWindow && notice == "" {
			msgCount++
		}
		if msg.Role != protocol.MessageRoleUser || notice != "" {
			continue
		}
		inProseScope := inSeqWindow
		if len(itemSet) > 0 {
			inProseScope = itemSet[msg.ID]
		}
		if inProseScope && countMemoryWords(msg.Text) >= 3 {
			hasProse = true
		}
	}
	if !hasProse {
		return sessionMemoryExtractionEligibility{skip: true, reason: "no-user-prose", messageCount: msgCount}
	}
	return sessionMemoryExtractionEligibility{skip: false, messageCount: msgCount}
}

func decodeMemoryToolPath(raw json.RawMessage) string {
	var in struct {
		Path string `json:"path"`
	}
	_ = json.Unmarshal(raw, &in)
	return in.Path
}

var memoryURLMaskRe = regexp.MustCompile(`(?:[a-zA-Z][a-zA-Z0-9+.-]*://|mailto:|www\.|(?:[a-zA-Z0-9-]+\.)+[a-zA-Z]{2,}(?::\d+)?/)[^\s<>"'` + "`" + `]+`)

func countMemoryWords(text string) int {
	masked := memoryURLMaskRe.ReplaceAllString(text, " link ")
	words := 0
	inWord := false
	for _, r := range masked {
		if isCJKRune(r) {
			words++
			inWord = false
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if !inWord {
				words++
				inWord = true
			}
			continue
		}
		inWord = false
	}
	return words
}

func isCJKRune(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0x3400 && r <= 0x4DBF) ||
		(r >= 0xF900 && r <= 0xFAFF) || (r >= 0x3040 && r <= 0x30FF) ||
		(r >= 0xAC00 && r <= 0xD7A3)
}

func posixShellGrammar() bool {
	spec, err := tool.ResolveShell("")
	if err != nil {
		return false
	}
	return spec.Language == shellscan.LanguagePOSIX
}

func (r *Runtime) executeMemoryExtraction(ctx context.Context, sessionID string, snap *memoryExtractionSnapshot) string {
	if ctx.Err() != nil {
		return "aborted"
	}
	cursor := r.getMemoryExtractionManager().cursorOf(sessionID)
	messages, err := r.store.ListMessages(ctx, sessionID)
	if err != nil {
		if ctx.Err() != nil {
			return "aborted"
		}
		r.log.Warn("agent: memory extraction list messages failed", "session", sessionID, "error", err)
		return "error"
	}
	exchanges, err := r.store.ToolExchanges(ctx, sessionID)
	if err != nil {
		if ctx.Err() != nil {
			return "aborted"
		}
		r.log.Warn("agent: memory extraction tool exchanges failed", "session", sessionID, "error", err)
		return "error"
	}
	seqs, err := r.store.MessageCreationSeqs(ctx, sessionID)
	if err != nil {
		if ctx.Err() != nil {
			return "aborted"
		}
		return "error"
	}
	notices, err := r.store.MessageNotices(ctx, sessionID)
	if err != nil {
		if ctx.Err() != nil {
			return "aborted"
		}
		return "error"
	}

	elig := evaluateMemoryEligibility(messages, exchanges, seqs, notices, snap.sessionDir, snap.memoryRoots, cursor, snap.boundarySeq, snap.itemIDs)
	if elig.skip {
		return "skipped"
	}

	// Frozen context up to boundarySeq using main history conversion.
	fm := make([]state.Message, 0, len(messages))
	for _, m := range messages {
		seq := seqs[m.ID]
		if seq > 0 && seq <= snap.boundarySeq {
			fm = append(fm, m)
		}
	}
	fe := make([]state.ToolExchange, 0, len(exchanges))
	for _, ex := range exchanges {
		seq := seqs[ex.MessageID]
		if seq > 0 && seq <= snap.boundarySeq {
			fe = append(fe, ex)
		}
	}
	promptMessages := r.buildProviderMessages(ctx, fm, fe)
	sr := memory.ScopeRootsFromList(snap.memoryRoots)
	manifest := memory.ScanCombinedManifest(sr)
	prompt := memory.ExtractionPrompt(elig.messageCount, manifest, sr)
	local := append(append([]provider.Message(nil), promptMessages...), provider.Message{Role: provider.RoleUser, Text: prompt})

	authorizer := memoryPolicyAuthorizer{roots: snap.memoryRoots, workdir: snap.sessionDir, posixGrammar: snap.posixGrammar}
	var bgTools *tool.Runtime
	if r.opts.Tools != nil {
		bgTools = r.opts.Tools.WithGate(authorizer)
	} else {
		bgTools = tool.NewRuntime(tool.Options{Gate: authorizer})
	}
	jail, err := pathjail.New(pathjail.Options{
		SessionDir:    snap.sessionDir,
		WorkspaceRoot: snap.workspaceRoot,
		WritableRoots: snap.memoryRoots,
	})
	if err != nil {
		r.log.Warn("agent: memory extraction jail failed", "session", sessionID, "error", err)
		return "error"
	}
	bgEnv := &tool.Env{
		SessionID:         sessionID,
		WorkspaceID:       snap.workspaceID,
		AgentID:           snap.agentID,
		Jail:              jail,
		MemoryRoots:       snap.memoryRoots,
		MemoryStore:       r.getMemoryStore(),
		InstructionLoader: nil,
		Hooks:             nil,
		Progress:          nil,
	}
	advertised := make(map[string]bool, len(snap.tools))
	for _, td := range snap.tools {
		advertised[td.Name] = true
	}

	modelRef, maxOut, reqOpts := r.memoryExtractionModelParams(ctx, snap)
	for turn := 0; turn < memoryExtractionMaxModelTurns; turn++ {
		if ctx.Err() != nil {
			return "aborted"
		}
		req := provider.Request{
			Model:           modelRef,
			WorkspaceID:     snap.workspaceID,
			System:          snap.system,
			Messages:        local,
			Tools:           snap.tools,
			MaxOutputTokens: maxOut,
			Options:         reqOpts,
		}
		assistant, ok, status := r.readMemoryModelStream(ctx, sessionID, snap.agentID, req)
		if !ok {
			return status
		}
		local = append(local, assistant)
		if len(assistant.ToolCalls) == 0 {
			return "success"
		}
		// Never execute late tool calls after cancellation.
		if ctx.Err() != nil {
			return "aborted"
		}
		toolResults := r.executeMemoryToolCalls(ctx, bgTools, bgEnv, assistant.ToolCalls, snap, advertised)
		local = append(local, toolResults...)
	}
	return "success"
}

func (r *Runtime) memoryExtractionModelParams(ctx context.Context, snap *memoryExtractionSnapshot) (string, int64, provider.RequestOptions) {
	capOut := snap.outputLimit
	if capOut <= 0 || capOut > 5000 {
		capOut = 5000
	}
	if r.opts.MemoryModelOptions != nil {
		modelRef, mo := r.opts.MemoryModelOptions(ctx, snap.workspaceID, snap.model)
		if modelRef != "" {
			if mo > 0 && mo < capOut {
				capOut = mo
			}
			if capOut > 5000 || capOut <= 0 {
				capOut = 5000
			}
			return modelRef, capOut, provider.RequestOptions{}
		}
	}
	base := snap.model
	if idx := strings.IndexByte(base, '#'); idx >= 0 {
		base = base[:idx]
	}
	return base, capOut, provider.RequestOptions{ReasoningEffort: "low"}
}

func (r *Runtime) readMemoryModelStream(ctx context.Context, sessionID, agentID string, req provider.Request) (provider.Message, bool, string) {
	stream, err := r.providerStream(ctx, sessionID, agentID, hook.RequestKindMemoryExtraction, req)
	if err != nil {
		if ctx.Err() != nil {
			return provider.Message{}, false, "aborted"
		}
		return provider.Message{}, false, "error"
	}
	defer func() { _ = stream.Close() }()

	inactivity := r.opts.InactivityTimeout
	if inactivity <= 0 {
		inactivity = DefaultInactivityTimeout
	}
	var text strings.Builder
	var reasoning []provider.ReasoningPart
	var calls []provider.ToolCall
	for {
		if ctx.Err() != nil {
			return provider.Message{}, false, "aborted"
		}
		readCtx, cancel := context.WithTimeout(ctx, inactivity)
		ev, nextErr := stream.Next(readCtx)
		cancel()
		if nextErr != nil {
			if ctx.Err() != nil {
				return provider.Message{}, false, "aborted"
			}
			// A stream must terminate with Finish, not bare EOF.
			return provider.Message{}, false, "error"
		}
		switch e := ev.(type) {
		case *provider.TextDelta:
			text.WriteString(e.Text)
		case *provider.ReasoningDelta:
			appendReasoning(&reasoning, e)
		case *provider.ToolCalls:
			calls = append(calls, e.Calls...)
		case *provider.Finish:
			return provider.Message{
				Role:      provider.RoleAssistant,
				Text:      text.String(),
				Reasoning: reasoning,
				ToolCalls: calls,
			}, true, ""
		}
	}
}

func (r *Runtime) executeMemoryToolCalls(ctx context.Context, bgTools *tool.Runtime, bgEnv *tool.Env, calls []provider.ToolCall, snap *memoryExtractionSnapshot, advertised map[string]bool) []provider.Message {
	results := make([]provider.Message, 0, len(calls))
	for _, call := range calls {
		if ctx.Err() != nil {
			results = append(results, provider.Message{
				Role: provider.RoleTool, ToolCallID: call.ID, Text: "The tool call was cancelled.",
			})
			continue
		}
		allowed, reason := memory.EvaluateToolPolicy(call.Name, json.RawMessage(call.Input), snap.memoryRoots, snap.posixGrammar, snap.sessionDir, advertised)
		if !allowed {
			results = append(results, provider.Message{Role: provider.RoleTool, ToolCallID: call.ID, Text: reason})
			continue
		}
		res, fail := bgTools.Execute(ctx, bgEnv, tool.Call{
			ID: protocol.NewID(protocol.PrefixToolCall), ProviderID: call.ID,
			Name: call.Name, Input: json.RawMessage(call.Input),
		})
		textOut := ""
		switch {
		case fail != nil:
			textOut = contentText(fail.Content, fail.Message)
			if textOut == "" {
				textOut = fail.Message
			}
		case res != nil:
			textOut = contentText(res.Content, "")
		default:
			textOut = "The tool call returned no result."
		}
		results = append(results, provider.Message{Role: provider.RoleTool, ToolCallID: call.ID, Text: textOut})
	}
	return results
}

// memoryPolicyAuthorizer is the non-interactive defense-in-depth gate on the
// background extraction tool runtime. It never prompts and returns
// HookDeniedError so Artemis produces a model-facing permission_denied failure
// with Control == nil (never an interrupt of the extraction loop).
type memoryPolicyAuthorizer struct {
	roots        []string
	workdir      string
	posixGrammar bool
}

func (a memoryPolicyAuthorizer) Authorize(ctx context.Context, req permission.Request) error {
	if err := ctx.Err(); err != nil {
		return permission.ErrCancelled
	}
	switch req.Tool {
	case "read", "glob", "grep":
		for _, c := range req.Checks {
			if c.Action == permission.ActionExternalDirectory || c.ReasonHint == permission.ReasonSensitiveFile {
				return &permission.HookDeniedError{Message: "background memory extraction cannot read external or sensitive credential paths"}
			}
		}
		return nil
	case "write", "edit":
		if len(req.Checks) == 0 {
			return &permission.HookDeniedError{Message: a.otherReason()}
		}
		for _, c := range req.Checks {
			if c.Action != permission.ActionEdit || !strings.HasSuffix(c.Resource, ".md") || memory.ContainingRoot(a.roots, c.Resource) == "" {
				return &permission.HookDeniedError{Message: a.otherReason()}
			}
		}
		return nil
	case "bash":
		shellCount := 0
		for _, c := range req.Checks {
			if c.Action == permission.ActionExternalDirectory || c.Action != permission.ActionShell {
				return &permission.HookDeniedError{Message: a.bashReason()}
			}
			shellCount++
			if !memory.IsAllowedMemoryBash(c.Resource, a.posixGrammar, a.workdir, a.roots) {
				return &permission.HookDeniedError{Message: a.bashReason()}
			}
		}
		if shellCount == 0 {
			return &permission.HookDeniedError{Message: a.bashReason()}
		}
		return nil
	default:
		return &permission.HookDeniedError{Message: a.otherReason()}
	}
}

func (a memoryPolicyAuthorizer) bashReason() string  { return memory.BashDenyReasonForRoots(a.roots) }
func (a memoryPolicyAuthorizer) otherReason() string { return memory.ToolDenyReasonForRoots(a.roots) }

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func removeStrings(list []string, remove []string) []string {
	if len(list) == 0 || len(remove) == 0 {
		return list
	}
	rm := make(map[string]bool, len(remove))
	for _, s := range remove {
		rm[s] = true
	}
	out := list[:0]
	for _, s := range list {
		if !rm[s] {
			out = append(out, s)
		}
	}
	return out
}
