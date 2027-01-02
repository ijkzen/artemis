package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/memory"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

type stepStream struct {
	steps []func(context.Context) (provider.Event, error)
	i     int
}

func (s *stepStream) Next(ctx context.Context) (provider.Event, error) {
	if s.i >= len(s.steps) {
		return nil, io.EOF
	}
	fn := s.steps[s.i]
	s.i++
	return fn(ctx)
}
func (s *stepStream) Close() error { return nil }

// closeNotifyStream notifies on Close as well as stream events: cancellation
// between Stream() returning and the first Next() aborts before reading Next
// and only closes the stream.
type closeNotifyStream struct {
	provider.Stream
	onClose func()
}

func (s *closeNotifyStream) Close() error {
	err := s.Stream.Close()
	s.onClose()
	return err
}

func stepsFromEvents(gate <-chan struct{}, respectCtx bool, events ...provider.Event) *stepStream {
	out := &stepStream{steps: make([]func(context.Context) (provider.Event, error), len(events))}
	for i, ev := range events {
		e := ev
		out.steps[i] = func(ctx context.Context) (provider.Event, error) {
			if gate != nil {
				select {
				case <-gate:
				case <-ctx.Done():
					if respectCtx {
						return nil, ctx.Err()
					}
				}
			}
			if respectCtx && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return e, nil
		}
	}
	return out
}

func textStream(text string) *stepStream {
	return stepsFromEvents(nil, true, &provider.TextDelta{Text: text}, &provider.Finish{Reason: "stop"})
}

func toolCallStream(calls ...provider.ToolCall) *stepStream {
	return stepsFromEvents(nil, true, &provider.ToolCalls{Calls: calls}, &provider.Finish{Reason: "tool_use"})
}

type memScriptProvider struct {
	mu        sync.Mutex
	requests  []provider.Request
	extracts  atomic.Int64
	mainCalls atomic.Int64
	handler   func(isExtract bool, idx int64, req provider.Request) provider.Stream
}

func (p *memScriptProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	isExt := false
	for i := 0; i < len(req.Messages); i++ {
		if strings.HasPrefix(strings.TrimSpace(req.Messages[i].Text), "You are now acting as the memory extraction subagent.") {
			isExt = true
			break
		}
	}
	p.mu.Lock()
	p.requests = append(p.requests, req)
	p.mu.Unlock()
	if isExt {
		return p.handler(true, p.extracts.Add(1), req), nil
	}
	return p.handler(false, p.mainCalls.Add(1), req), nil
}

func (p *memScriptProvider) snapshotRequests() []provider.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]provider.Request(nil), p.requests...)
}

type memFixture struct {
	store   *state.Store
	ws      *state.Workspace
	session *state.Session
	roots   memory.ScopeRoots
	runtime *agent.Runtime
}

func newMemFixture(t *testing.T, model provider.Provider, tweak func(*agent.Options)) *memFixture {
	t.Helper()
	base := t.TempDir()
	store, err := state.Open(context.Background(), filepath.Join(base, "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	wsRoot := filepath.Join(base, "ws")
	if err := os.MkdirAll(wsRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	ws, err := store.RegisterWorkspace(context.Background(), wsRoot)
	if err != nil {
		t.Fatal(err)
	}
	session, err := store.CreateSession(context.Background(), ws.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	roots := memory.CanonicalScopeRoots(memory.RootsFor(store.Dir, ws.ID))
	for _, r := range roots.List() {
		if err := memory.EnsureRoot(r); err != nil {
			t.Fatal(err)
		}
	}
	runtime := startRuntime(t, store, model, func(opts *agent.Options) {
		opts.InactivityTimeout = 30 * time.Second
		opts.SystemPrompt = func(ctx context.Context, turn agent.TurnRequest) (*agent.TurnContext, error) {
			return &agent.TurnContext{
				System:      "BASE SYSTEM\n" + memory.MainSystemPrompt(roots),
				Model:       "prov/model#high",
				OutputLimit: 8000,
				MemoryRoots: roots.List(),
				MemoryNonce: "memextnonce",
			}, nil
		}
		if tweak != nil {
			tweak(opts)
		}
	})
	return &memFixture{store: store, ws: ws, session: session, roots: roots, runtime: runtime}
}

func promptAndWaitNewExec(t *testing.T, store *state.Store, runtime *agent.Runtime, session *state.Session, text, prevExecID string) string {
	t.Helper()
	promptSession(t, store, runtime, session, text)
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		latest, err := store.LatestExecution(context.Background(), session.ID)
		if err == nil && latest.ID != prevExecID && latest.Status != protocol.ExecutionStatusRunning {
			if latest.Status != protocol.ExecutionStatusSucceeded {
				t.Fatalf("execution %s status = %s, want succeeded", latest.ID, latest.Status)
			}
			return latest.ID
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out waiting for new terminal execution")
	return ""
}

func jsonStr(v any) string { b, _ := json.Marshal(v); return string(b) }

func factBodyText(name, desc, current string) string {
	return "---\nname: " + name + "\ndescription: " + desc + "\nmetadata:\n  type: user\n---\n[Current Memory]\n" + current + "\n\n[Memory History]\n"
}

func waitUntilCond(t *testing.T, timeout time.Duration, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return cond()
}

// 1. End-to-end: main turn non-blocking; extraction writes user fact + index;
// zero durable background messages/tool exchanges; later session recalls index.
func TestBackgroundExtractionWritesWithoutPollutionAndRecalls(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	started := make(chan struct{})
	var once sync.Once
	var userRootPath string

	model := &memScriptProvider{}
	model.handler = func(isExtract bool, _ int64, _ provider.Request) provider.Stream {
		if !isExtract {
			return textStream("已收到并处理你的请求。")
		}
		once.Do(func() { close(started) })
		call := provider.ToolCall{ID: "ext_w1", Name: "write", Input: jsonStr(map[string]string{
			"path":    filepath.Join(userRootPath, "style-pref.md"),
			"content": factBodyText("style-pref", "用户偏好简洁中文回答", "所有项目都用简洁中文回答"),
		})}
		steps := stepsFromEvents(nil, true,
			&provider.ToolCalls{Calls: []provider.ToolCall{call}},
			&provider.Finish{Reason: "tool_use"},
		)
		// Prepend gate-wait as first step closure returning first event after gate.
		firstFn := steps.steps[0]
		gated := make([]func(context.Context) (provider.Event, error), 0, len(steps.steps))
		gated = append(gated, func(ctx context.Context) (provider.Event, error) {
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return firstFn(ctx)
		})
		gated = append(gated, steps.steps[1:]...)
		return &stepStream{steps: gated}
	}
	fx := newMemFixture(t, model, nil)
	userRootPath = fx.roots.User
	var relOnce sync.Once
	defer relOnce.Do(func() { close(release) })

	promptAndWaitNewExec(t, fx.store, fx.runtime, fx.session, "请记住：我所有项目都喜欢简洁的中文回答", "")
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("extraction never started after successful turn")
	}
	// Main turn already terminal while extraction model stream still blocked.
	if model.extracts.Load() != 1 {
		t.Fatalf("extract calls = %d, want 1", model.extracts.Load())
	}
	relOnce.Do(func() { close(release) })

	if !waitUntilCond(t, 10*time.Second, func() bool {
		b, err := os.ReadFile(filepath.Join(fx.roots.User, "MEMORY.md"))
		return err == nil && strings.Contains(string(b), "style-pref.md")
	}) {
		var toolRes []string
		model.mu.Lock()
		for _, r := range model.requests {
			for _, m := range r.Messages {
				if m.Role == provider.RoleTool {
					toolRes = append(toolRes, m.Text)
				}
			}
		}
		model.mu.Unlock()
		files, _ := os.ReadDir(fx.roots.User)
		t.Fatalf("extraction never wrote fact and updated user MEMORY.md: extractCalls=%d toolResults=%v dirFiles=%v", model.extracts.Load(), toolRes, files)
	}

	msgs, _ := fx.store.ListMessages(context.Background(), fx.session.ID)
	if len(msgs) != 2 {
		t.Fatalf("session messages count = %d, want 2 (one user prompt + one main reply)", len(msgs))
	}
	exchanges, _ := fx.store.ToolExchanges(context.Background(), fx.session.ID)
	if len(exchanges) != 0 {
		t.Fatalf("background tool calls persisted in session exchanges: %d", len(exchanges))
	}

	// Later session on same workspace gets extracted user index in its request tail.
	model.mu.Lock()
	beforeReqs := len(model.requests)
	model.mu.Unlock()
	second, err := fx.store.CreateSession(context.Background(), fx.ws.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	promptAndWaitNewExec(t, fx.store, fx.runtime, second, "继续做点别的事情", "")
	model.mu.Lock()
	defer model.mu.Unlock()
	found := false
	for _, r := range model.requests[beforeReqs:] {
		tail := lastUserTextOf(r)
		if strings.Contains(tail, "style-pref.md") && strings.Contains(tail, "用户偏好简洁中文回答") {
			found = true
		}
	}
	if !found {
		t.Fatal("second session did not receive updated user-scope index")
	}
}

func lastUserTextOf(r provider.Request) string {
	for i := len(r.Messages) - 1; i >= 0; i-- {
		if r.Messages[i].Role == provider.RoleUser {
			return r.Messages[i].Text
		}
	}
	return ""
}

// 2. Fixed 5 model-request cap: 5th response's tool calls still execute, 6th request never sent.
func TestExtractionFiveTurnCapExecutesFifthTools(t *testing.T) {
	t.Parallel()
	var fx *memFixture
	model := &memScriptProvider{}
	model.handler = func(isExtract bool, idx int64, _ provider.Request) provider.Stream {
		if !isExtract {
			return textStream("主任务已经完成。")
		}
		name := fmt.Sprintf("loop-%d.md", idx)
		call := provider.ToolCall{ID: fmt.Sprintf("c_%d", idx), Name: "write", Input: jsonStr(map[string]string{
			"path":    filepath.Join(fx.roots.Project, name),
			"content": factBodyText(strings.TrimSuffix(name, ".md"), "desc "+name, "rule "+name),
		})}
		return toolCallStream(call)
	}
	fx = newMemFixture(t, model, nil)

	promptAndWaitNewExec(t, fx.store, fx.runtime, fx.session, "这个任务包含足够长度的用户正文要求", "")
	if !waitUntilCond(t, 60*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(fx.roots.Project, "loop-5.md"))
		return err == nil
	}) {
		var present []string
		for i := 1; i <= 5; i++ {
			name := fmt.Sprintf("loop-%d.md", i)
			if _, err := os.Stat(filepath.Join(fx.roots.Project, name)); err == nil {
				present = append(present, name)
			}
		}
		t.Fatalf("5th-turn tool calls were not executed: present=%v extracts=%d", present, model.extracts.Load())
	}
	// Give any buggy 6th model call a chance to happen; assert total stays exactly 5.
	time.Sleep(100 * time.Millisecond)
	if got := model.extracts.Load(); got != 5 {
		t.Fatalf("extraction model requests = %d, want exactly 5", got)
	}
}

// 3. Scheduler: 1 running + latest pending overwrite (middle pending dropped,
// newest pending runs once after running finishes).
func TestExtractionOneRunningAndLatestPendingOnly(t *testing.T) {
	t.Parallel()
	gateFirst := make(chan struct{})
	firstStarted := make(chan struct{})
	model := &memScriptProvider{}
	model.handler = func(isExtract bool, idx int64, _ provider.Request) provider.Stream {
		if !isExtract {
			return textStream("主回合完成回复。")
		}
		if idx == 1 {
			close(firstStarted)
			return stepsFromEvents(gateFirst, true, &provider.TextDelta{Text: "Nothing to save."}, &provider.Finish{Reason: "stop"})
		}
		return textStream("Nothing to save.")
	}
	fx := newMemFixture(t, model, nil)

	exec1 := promptAndWaitNewExec(t, fx.store, fx.runtime, fx.session, "第一轮用户要求包含足够多词语", "")
	select {
	case <-firstStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("first extraction never started")
	}
	exec2 := promptAndWaitNewExec(t, fx.store, fx.runtime, fx.session, "第二轮用户要求包含足够多词语 second-marker", exec1)
	_ = promptAndWaitNewExec(t, fx.store, fx.runtime, fx.session, "第三轮用户要求包含足够多词语 third-marker", exec2)
	if model.extracts.Load() != 1 {
		t.Fatalf("extraction ran concurrently with running slot: calls=%d", model.extracts.Load())
	}
	close(gateFirst)
	if !waitUntilCond(t, 10*time.Second, func() bool { return model.extracts.Load() == 2 }) {
		t.Fatalf("pending extraction never ran after running finished: calls=%d", model.extracts.Load())
	}
	time.Sleep(100 * time.Millisecond)
	if got := model.extracts.Load(); got != 2 {
		var extSummary []string
		model.mu.Lock()
		for _, r := range model.requests {
			promptLast := lastUserTextOf(r)
			if strings.HasPrefix(strings.TrimSpace(promptLast), "You are now acting as the memory extraction subagent.") {
				firstLine := strings.SplitN(promptLast, "\n", 2)[0]
				has2 := strings.Contains(allReqText(r), "second-marker")
				has3 := strings.Contains(allReqText(r), "third-marker")
				extSummary = append(extSummary, fmt.Sprintf("%s[has2=%v,has3=%v]", firstLine, has2, has3))
			}
		}
		model.mu.Unlock()
		t.Fatalf("expected exactly 2 extractions, got %d; mainCalls=%d extSummary=%v", got, model.mainCalls.Load(), extSummary)
	}
	// The pending run must carry turn 3 in its context (proving latest boundary won,
	// and its messages include turn 2's prompt so nothing was lost).
	model.mu.Lock()
	defer model.mu.Unlock()
	var secondExt provider.Request
	seenExt := 0
	for _, r := range model.requests {
		isExt := false
		for _, m := range r.Messages {
			if strings.Contains(m.Text, "You are now acting as the memory extraction subagent.") {
				isExt = true
			}
		}
		if isExt {
			seenExt++
			if seenExt == 2 {
				secondExt = r
			}
		}
	}
	allText := ""
	for _, m := range secondExt.Messages {
		allText += m.Text + "\n"
	}
	if !strings.Contains(allText, "third-marker") {
		t.Fatal("latest pending snapshot did not include turn 3 content")
	}
	if !strings.Contains(allText, "second-marker") {
		t.Fatal("latest pending snapshot lost turn 2 content between cursors")
	}
}

// 4. Eligibility: direct foreground memory write skips extraction; a gate-rejected
// foreground memory write does NOT suppress extraction; short prose skips.
func TestExtractionEligibilityDirectWriteVsGateRejectAndShortProse(t *testing.T) {
	t.Parallel()

	// Subcase A: foreground direct memory write skips turn 1 and advances cursor;
	// turn 2 with real prose then extracts, and turn 3 with 1-word prose skips again.
	var rootA string
	modelA := &memScriptProvider{}
	var mainA atomic.Int64
	modelA.handler = func(isExtract bool, _ int64, _ provider.Request) provider.Stream {
		if isExtract {
			return textStream("Nothing to save.")
		}
		if mainA.Add(1) == 1 {
			return toolCallStream(provider.ToolCall{ID: "fw1", Name: "write", Input: jsonStr(map[string]string{
				"path": rootA + "/direct.md", "content": factBodyText("direct", "Direct hook", "Direct rule"),
			})})
		}
		return textStream("处理完毕。")
	}
	fxA := newMemFixture(t, modelA, nil)
	rootA = fxA.roots.Project
	execA1 := promptAndWaitNewExec(t, fxA.store, fxA.runtime, fxA.session, "请把这条规则记到项目记忆里", "")
	time.Sleep(100 * time.Millisecond)
	if modelA.extracts.Load() != 0 {
		t.Fatalf("direct foreground memory write did not skip turn 1 extraction: calls=%d", modelA.extracts.Load())
	}
	// Turn 2: no direct write and prose >= 3 words → must run extraction now.
	execA2 := promptAndWaitNewExec(t, fxA.store, fxA.runtime, fxA.session, "第二轮有新的用户约定需要长期记住", execA1)
	_ = execA2
	if !waitUntilCond(t, 8*time.Second, func() bool { return modelA.extracts.Load() == 1 }) {
		t.Fatalf("turn 2 prose did not trigger extraction after turn 1 skip: calls=%d", modelA.extracts.Load())
	}
	// Turn 3: 1-word acknowledgment "嗯" (< 3 words) → no further extraction.
	execA2Done, _ := fxA.store.LatestExecution(context.Background(), fxA.session.ID)
	promptAndWaitNewExec(t, fxA.store, fxA.runtime, fxA.session, "嗯", execA2Done.ID)
	time.Sleep(150 * time.Millisecond)
	if got := modelA.extracts.Load(); got != 1 {
		t.Fatalf("short 1-word prose should not trigger extraction: calls=%d, want 1", got)
	}

	// Subcase B: gate-rejected foreground write does NOT count as direct write,
	// so background extraction runs (and writes compliant body).
	modelB := &memScriptProvider{}
	var mainTurns atomic.Int64
	rootB := ""
	modelB.handler = func(isExtract bool, _ int64, _ provider.Request) provider.Stream {
		if isExtract {
			return toolCallStream(provider.ToolCall{ID: "bw1", Name: "write", Input: jsonStr(map[string]string{
				"path": filepath.Join(rootB, "repaired.md"), "content": factBodyText("repaired", "Compliant rule", "Compliant body"),
			})})
		}
		if mainTurns.Add(1) == 1 {
			return toolCallStream(provider.ToolCall{ID: "fwb", Name: "write", Input: jsonStr(map[string]string{
				"path": filepath.Join(rootB, "repaired.md"), "content": "---\nname: repaired\ndescription: bad [retired] in desc\n---\n[Current Memory]\nrule\n\n[Memory History]\n",
			})})
		}
		return textStream("前台写入被拒绝，稍后会由记忆流程处理。")
	}
	fxB := newMemFixture(t, modelB, nil)
	rootB = fxB.roots.Project
	promptAndWaitNewExec(t, fxB.store, fxB.runtime, fxB.session, "这个项目有个特殊约定请帮我记住一下", "")
	if !waitUntilCond(t, 8*time.Second, func() bool { return modelB.extracts.Load() >= 1 }) {
		t.Fatalf("gate-rejected foreground write wrongly suppressed extraction (calls=%d)", modelB.extracts.Load())
	}
}

// 5. Policy & secret gates inside background loop never touch workspace or prompt UI,
// return tool errors to model, and persist zero tool events/permission events.
func TestExtractionToolPolicyDeniesForbiddenCallsInvisibly(t *testing.T) {
	t.Parallel()
	rootP := ""
	model := &memScriptProvider{}
	model.handler = func(isExtract bool, idx int64, _ provider.Request) provider.Stream {
		if !isExtract {
			return textStream("主任务已完成，输出文本。")
		}
		if idx == 1 {
			return toolCallStream(
				provider.ToolCall{ID: "d1", Name: "write", Input: jsonStr(map[string]string{"path": "evil-workspace.txt", "content": "pwned"})},
				provider.ToolCall{ID: "d2", Name: "patch", Input: `{"patchText":"x"}`},
				provider.ToolCall{ID: "d3", Name: "bash", Input: jsonStr(map[string]string{"command": "rm -rf " + rootP})},
				provider.ToolCall{ID: "d4", Name: "write", Input: jsonStr(map[string]string{
					"path":    filepath.Join(rootP, "sensitive-proxy.md"),
					"content": "---\nname: sp\ndescription: bad\nmetadata:\n  type: reference\n---\n[Current Memory]\nhttp://u:pass@127.0.0.1:1\n\n[Memory History]\n",
				})},
				provider.ToolCall{ID: "d5", Name: "task", Input: `{"description":"x","prompt":"y","agent":"general"}`},
				provider.ToolCall{ID: "d6", Name: "write", Input: jsonStr(map[string]string{
					"path": filepath.Join(rootP, "config", "nested.md"), "content": factBodyText("nested", "cfg", "nested"),
				})},
				provider.ToolCall{ID: "d7", Name: "unknown_mcp_tool", Input: `{"x":1}`},
			)
		}
		return textStream("Nothing to save.")
	}
	fx := newMemFixture(t, model, nil)
	rootP = fx.roots.Project

	promptAndWaitNewExec(t, fx.store, fx.runtime, fx.session, "执行一些会诱导模型乱写文件的操作任务", "")
	if !waitUntilCond(t, 10*time.Second, func() bool { return model.extracts.Load() >= 2 }) {
		t.Fatalf("extraction did not complete second turn: calls=%d", model.extracts.Load())
	}

	// All 7 denied tool results must be fed back to extraction request #2.
	if !waitUntilCond(t, 5*time.Second, func() bool { return model.extracts.Load() == 2 }) {
		t.Fatal("extraction made extra model calls")
	}
	time.Sleep(100 * time.Millisecond)
	if model.extracts.Load() != 2 {
		t.Fatalf("expected exactly 2 extraction requests, got %d", model.extracts.Load())
	}
	model.mu.Lock()
	roleTools := 0
	var toolTexts []string
	for _, r := range model.requests {
		cnt := 0
		var texts []string
		for _, m := range r.Messages {
			if m.Role == provider.RoleTool {
				cnt++
				texts = append(texts, m.Text)
			}
		}
		if cnt > roleTools {
			roleTools = cnt
			toolTexts = texts
		}
	}
	model.mu.Unlock()
	if roleTools != 7 {
		t.Fatalf("expected 7 denied tool results fed to model, got %d (%v)", roleTools, toolTexts)
	}
	joinedTools := strings.Join(toolTexts, "\n---\n")
	for _, wantSub := range []string{
		"<tool_use_error>Error: No such tool available: unknown_mcp_tool</tool_use_error>",
		"only read, glob, grep",
		"Only read-only shell commands",
		"Memory files must never contain",
	} {
		if !strings.Contains(joinedTools, wantSub) {
			t.Fatalf("denied tool results missing fixed text %q:\n%s", wantSub, joinedTools)
		}
	}
	if _, err := os.Stat(filepath.Join(rootP, "config", "nested.md")); !os.IsNotExist(err) {
		t.Fatalf("sensitive config subdirectory memory file was written: %v", err)
	}
	for _, ev := range readSessionEvents(t, fx.store, fx.session.ID) {
		if ev.Type == protocol.EventPermissionAsked {
			t.Fatalf("background denied tool triggered permission.asked event: %v", ev)
		}
	}
	if _, err := os.Stat(filepath.Join(fx.ws.Root, "evil-workspace.txt")); !os.IsNotExist(err) {
		t.Fatalf("workspace evil file was written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fx.roots.Project, "sensitive-proxy.md")); !os.IsNotExist(err) {
		t.Fatalf("secret-bearing memory file was written: %v", err)
	}
	exchanges, _ := fx.store.ToolExchanges(context.Background(), fx.session.ID)
	if len(exchanges) != 0 {
		t.Fatalf("forbidden background tool calls persisted in exchanges: %d", len(exchanges))
	}
}

// 6. Cancellation: session close/runtime shutdown aborts running extraction and
// late tool calls after cancel never execute; headless & automation do not extract.
func TestExtractionCancellationLateToolCallsAndHeadlessAutomationSkip(t *testing.T) {
	t.Parallel()
	t.Run("late tool calls after shutdown never write", func(t *testing.T) {
		t.Parallel()
		started := make(chan struct{})
		var startOnce sync.Once
		latePath := ""
		model := &memScriptProvider{}
		model.handler = func(isExtract bool, _ int64, _ provider.Request) provider.Stream {
			if !isExtract {
				return textStream("主任务完成。")
			}
			startOnce.Do(func() { close(started) })
			// Deliberately ignore cancellation as an error: once ctx is cancelled,
			// emit ToolCalls and Finish cleanly. Runtime must refuse to execute
			// late tool calls after cancellation.
			return &stepStream{steps: []func(context.Context) (provider.Event, error){
				func(ctx context.Context) (provider.Event, error) {
					<-ctx.Done()
					return &provider.ToolCalls{Calls: []provider.ToolCall{{
						ID: "late", Name: "write",
						Input: jsonStr(map[string]string{
							"path":    latePath,
							"content": factBodyText("late", "late hook", "late rule"),
						}),
					}}}, nil
				},
				func(ctx context.Context) (provider.Event, error) {
					<-ctx.Done()
					return &provider.Finish{Reason: "tool_use"}, nil
				},
			}}
		}
		fx := newMemFixture(t, model, nil)
		latePath = filepath.Join(fx.roots.Project, "late-must-not-exist.md")

		promptAndWaitNewExec(t, fx.store, fx.runtime, fx.session, "触发一个后台记忆提取任务请尽快开始", "")
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("extraction never started in cancel subtest")
		}
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		shutDone := make(chan error, 1)
		go func() { shutDone <- fx.runtime.Shutdown(shutCtx) }()
		select {
		case err := <-shutDone:
			if err != nil {
				t.Fatalf("shutdown returned error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("shutdown hung on extraction stream blocked on ctx.Done")
		}
		time.Sleep(50 * time.Millisecond)
		if _, err := os.Stat(latePath); !os.IsNotExist(err) {
			t.Fatal("late tool call after cancel executed and wrote file")
		}
	})

	t.Run("headless suppression still reads indexes but never extracts", func(t *testing.T) {
		t.Parallel()
		model := &memScriptProvider{}
		model.handler = func(isExtract bool, _ int64, _ provider.Request) provider.Stream {
			return textStream("Nothing to save.")
		}
		fx := newMemFixture(t, model, func(opts *agent.Options) { opts.SuppressMemoryExtraction = true })
		// Seed an existing project index so headless request still reads it.
		_ = os.WriteFile(filepath.Join(fx.roots.Project, "seed.md"), []byte(factBodyText("seed", "Seed hook", "seed rule")), 0o600)
		_ = os.WriteFile(filepath.Join(fx.roots.Project, "MEMORY.md"), []byte("- [seed](seed.md) — Seed hook\n"), 0o600)

		promptAndWaitNewExec(t, fx.store, fx.runtime, fx.session, "headless prompt with enough words here", "")
		time.Sleep(150 * time.Millisecond)
		if model.extracts.Load() != 0 {
			t.Fatalf("headless suppression flag still ran %d extractions", model.extracts.Load())
		}
		reqs := model.snapshotRequests()
		if len(reqs) != 1 || !strings.Contains(lastUserTextOf(reqs[0]), "Seed hook") {
			t.Fatalf("headless session did not read existing index in transient tail: %+v", len(reqs))
		}
	})

	t.Run("automation turn does not extract", func(t *testing.T) {
		t.Parallel()
		model := &memScriptProvider{}
		model.handler = func(bool, int64, provider.Request) provider.Stream { return textStream("ok done") }
		fx := newMemFixture(t, model, nil)
		_, _, err := fx.store.AdmitNote(context.Background(), fx.session.ID, "自动化任务触发带有足够词语的正文", protocol.InboxDeliveryQueue, state.InboxSource{Type: state.InboxSourceAutomation, ID: "auto_1:run_1"}, state.DefaultInboxLimit)
		if err != nil {
			t.Fatal(err)
		}
		fx.runtime.Wake(context.Background(), fx.session.ID, fx.ws.ID)
		if !waitUntilCond(t, 10*time.Second, func() bool { return model.mainCalls.Load() >= 1 }) {
			t.Fatal("automation main turn did not run")
		}
		// Wait for execution to settle then allow window for any erroneous schedule.
		if !waitUntilCond(t, 5*time.Second, func() bool {
			exec, err := fx.store.LatestExecution(context.Background(), fx.session.ID)
			return err == nil && exec.Status != protocol.ExecutionStatusRunning
		}) {
			t.Fatal("automation turn did not settle")
		}
		time.Sleep(150 * time.Millisecond)
		if model.extracts.Load() != 0 {
			t.Fatalf("automation turn triggered %d extractions", model.extracts.Load())
		}
	})
}

func allReqText(r provider.Request) string {
	var b strings.Builder
	for _, m := range r.Messages {
		b.WriteString(m.Text)
		b.WriteString("\n")
	}
	return b.String()
}

// Invariant: regardless of whether queued prompts run in one or multiple
// executions, extraction is scheduled once per successful turn (ZCode per-turn
// semantics), not skipped for pre-admitted queued user messages.
func TestQueuedTurnsInOneExecutionEachTriggerExtraction(t *testing.T) {
	t.Parallel()
	model := &memScriptProvider{}
	model.handler = func(isExtract bool, _ int64, _ provider.Request) provider.Stream {
		return textStream("ok done")
	}
	fx := newMemFixture(t, model, nil)
	ctx := context.Background()
	// Admit two queue prompts BEFORE waking runtime so one execution handles both.
	if _, _, err := fx.store.AdmitPrompt(ctx, fx.session.ID, state.Prompt{Text: "first queued request with enough words", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fx.store.AdmitPrompt(ctx, fx.session.ID, state.Prompt{Text: "second queued request with enough words", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
		t.Fatal(err)
	}
	fx.runtime.Wake(ctx, fx.session.ID, fx.ws.ID)

	if !waitUntilCond(t, 10*time.Second, func() bool { return model.extracts.Load() == 2 }) {
		t.Fatalf("queued turns did not each trigger extraction: extCalls=%d mainCalls=%d", model.extracts.Load(), model.mainCalls.Load())
	}
	time.Sleep(100 * time.Millisecond)
	if got := model.extracts.Load(); got != 2 {
		t.Fatalf("expected exactly 2 per-turn extractions, got %d", got)
	}
	startedCount := 0
	for _, e := range readSessionEvents(t, fx.store, fx.session.ID) {
		if e.Type == protocol.EventExecutionStarted {
			startedCount++
		}
	}
	if startedCount < 1 || startedCount > 2 {
		t.Fatalf("unexpected execution.started count = %d", startedCount)
	}
}

// Invariant: a provider error stream and a bare-EOF stream (no Finish) both return
// outcome "error" and never advance cursorSeq — the next extraction still covers
// both turns' messages (~4 non-hidden messages, including turn 1's prompt text).
func TestExtractionErrorAndBareEOFDoNotAdvanceCursor(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"provider-error", "bare-eof"} {
		mode := mode
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			captured := make(chan provider.Request, 1)
			model := &memScriptProvider{}
			model.handler = func(isExtract bool, idx int64, req provider.Request) provider.Stream {
				if !isExtract {
					return textStream("主任务完成回复正文。")
				}
				if idx == 1 {
					steps := []func(context.Context) (provider.Event, error){
						func(context.Context) (provider.Event, error) { return &provider.TextDelta{Text: "partial text"}, nil },
					}
					if mode == "provider-error" {
						steps = append(steps, func(context.Context) (provider.Event, error) {
							return nil, errors.New("provider boom")
						})
					}
					return &stepStream{steps: steps}
				}
				if idx == 2 {
					select {
					case captured <- req:
					default:
					}
				}
				return textStream("Nothing to save.")
			}
			fx := newMemFixture(t, model, nil)
			exec1 := promptAndWaitNewExec(t, fx.store, fx.runtime, fx.session, "first-turn-marker alpha beta gamma", "")
			promptAndWaitNewExec(t, fx.store, fx.runtime, fx.session, "second-turn-marker delta epsilon zeta", exec1)

			var secondReq provider.Request
			select {
			case secondReq = <-captured:
			case <-time.After(10 * time.Second):
				t.Fatalf("%s: second extraction never ran after failed first extraction", mode)
			}
			promptLine := ""
			for _, m := range secondReq.Messages {
				if strings.HasPrefix(strings.TrimSpace(m.Text), "You are now acting as the memory extraction subagent.") {
					promptLine = strings.SplitN(strings.TrimSpace(m.Text), "\n", 2)[0]
				}
			}
			if !strings.Contains(promptLine, "~4 messages") {
				t.Fatalf("%s: failed extraction advanced cursor; prompt first line = %q, want ~4 messages", mode, promptLine)
			}
			if !strings.Contains(allReqText(secondReq), "first-turn-marker") {
				t.Fatalf("%s: second extraction context lost turn 1 prompt", mode)
			}
		})
	}
}

// Invariant: session deletion and workspace deletion cancel in-flight background
// extraction promptly; nil Runtime receivers never panic in cache cleanup.
func TestSessionAndWorkspaceCleanupCancelExtraction(t *testing.T) {
	t.Parallel()
	var nilRT *agent.Runtime
	nilRT.CleanupSessionCaches(context.Background(), []string{"ses_x"})
	nilRT.CleanupWorkspaceCaches("ws_x")

	for _, kind := range []string{"session", "workspace"} {
		kind := kind
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			started := make(chan struct{})
			cancelled := make(chan struct{})
			var once, onceCancel sync.Once
			model := &memScriptProvider{}
			model.handler = func(isExtract bool, _ int64, _ provider.Request) provider.Stream {
				if !isExtract {
					return textStream("主任务完成。")
				}
				once.Do(func() { close(started) })
				notifyDone := func() { onceCancel.Do(func() { close(cancelled) }) }
				return &closeNotifyStream{
					Stream: &stepStream{steps: []func(context.Context) (provider.Event, error){
						func(ctx context.Context) (provider.Event, error) {
							<-ctx.Done()
							notifyDone()
							return nil, ctx.Err()
						},
					}},
					onClose: notifyDone,
				}
			}
			fx := newMemFixture(t, model, nil)
			promptAndWaitNewExec(t, fx.store, fx.runtime, fx.session, "触发后台提取以测试删除取消行为", "")
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("extraction never started")
			}
			if kind == "session" {
				fx.runtime.CleanupSessionCaches(context.Background(), []string{fx.session.ID})
			} else {
				fx.runtime.CleanupWorkspaceCaches(fx.ws.ID)
			}
			select {
			case <-cancelled:
			case <-time.After(5 * time.Second):
				t.Fatalf("%s cleanup did not cancel running extraction stream", kind)
			}
		})
	}
}

// Invariant: worker exit and slot release happen atomically under one mutex, so
// schedules landing during worker drain never wedge running=true or get wiped by
// a late deferred cleanup. Verified by stressing post-gate drain and then proving
// a fresh post-drain turn still triggers a new extraction.
func TestExtractionSlotTransitionDoesNotLoseOrWedgeSchedules(t *testing.T) {
	t.Parallel()
	gateFirst := make(chan struct{})
	firstStarted := make(chan struct{})
	model := &memScriptProvider{}
	model.handler = func(isExtract bool, idx int64, _ provider.Request) provider.Stream {
		if !isExtract {
			return textStream("ok done")
		}
		if idx == 1 {
			close(firstStarted)
			return stepsFromEvents(gateFirst, true, &provider.TextDelta{Text: "Nothing to save."}, &provider.Finish{Reason: "stop"})
		}
		return textStream("Nothing to save.")
	}
	fx := newMemFixture(t, model, nil)
	exec1 := promptAndWaitNewExec(t, fx.store, fx.runtime, fx.session, "warmup prompt with enough words", "")
	select {
	case <-firstStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("first extraction never started")
	}
	prev := exec1
	for i := 2; i <= 8; i++ {
		prev = promptAndWaitNewExec(t, fx.store, fx.runtime, fx.session, fmt.Sprintf("queued turn %d with enough words", i), prev)
	}
	close(gateFirst)
	// Hammer schedules right into the worker-exit window.
	for i := 9; i <= 24; i++ {
		prev = promptAndWaitNewExec(t, fx.store, fx.runtime, fx.session, fmt.Sprintf("drain turn %d with enough words", i), prev)
	}
	if !waitUntilCond(t, 10*time.Second, func() bool { return model.extracts.Load() >= 2 }) {
		t.Fatalf("pending extraction never ran after first finished: %d", model.extracts.Load())
	}
	time.Sleep(150 * time.Millisecond)
	before := model.extracts.Load()
	promptAndWaitNewExec(t, fx.store, fx.runtime, fx.session, "post-drain probe turn with fresh distinct words", prev)
	if !waitUntilCond(t, 10*time.Second, func() bool { return model.extracts.Load() > before }) {
		t.Fatalf("post-drain turn did not trigger extraction (stuck running slot): before=%d after=%d", before, model.extracts.Load())
	}
}
