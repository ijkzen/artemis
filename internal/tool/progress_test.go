package tool_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/jobs"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

type progressEmitTool struct {
	name string
	run  func(ctx context.Context, env *tool.Env) (*tool.Result, error)
}

func (t *progressEmitTool) Name() string                 { return t.name }
func (t *progressEmitTool) Description() string          { return "progress test tool" }
func (t *progressEmitTool) InputSchema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (t *progressEmitTool) Prepare(_ json.RawMessage, env *tool.Env) (*tool.Plan, error) {
	return &tool.Plan{Run: func(ctx context.Context) (*tool.Result, error) {
		return t.run(ctx, env)
	}}, nil
}

// Invariant: the runtime stamps ToolCallID/Tool/MessageID on every progress
// update, defaults Phase from content, and drops reports after Execute
// returns even from concurrent goroutines still holding the callback.
func TestProgressGateStampsIdentityAndDropsLateReports(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var got []tool.ProgressUpdate
	baseProgress := func(u tool.ProgressUpdate) {
		mu.Lock()
		got = append(got, u)
		mu.Unlock()
	}
	var saved func(tool.ProgressUpdate)
	impl := &progressEmitTool{name: "prog", run: func(_ context.Context, env *tool.Env) (*tool.Result, error) {
		saved = env.Progress
		env.Progress(tool.ProgressUpdate{ToolCallID: "forged", MessageID: "forged", Tool: "forged", Delta: "one"})
		env.Progress(tool.ProgressUpdate{Metadata: map[string]any{"status": "running"}})
		env.Progress(tool.ProgressUpdate{Phase: "output", Delta: "two"})
		return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: "ok"}}}, nil
	}}

	runtime := tool.NewRuntime(tool.Options{Gate: schemaGate{}, Tools: []tool.Tool{impl}})
	env := &tool.Env{SessionID: "ses_1", WorkspaceID: "ws_1", MessageID: "msg_1", Progress: baseProgress}
	_, failure := runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_real", Name: "prog", Input: json.RawMessage(`{}`),
	})
	if failure != nil {
		t.Fatalf("failure: %+v", failure)
	}

	mu.Lock()
	if len(got) != 3 {
		mu.Unlock()
		t.Fatalf("progress count = %d, want 3", len(got))
	}
	for _, u := range got {
		if u.ToolCallID != "call_real" || u.MessageID != "msg_1" || u.Tool != "prog" {
			t.Errorf("stamped progress identity = %+v, want call_real/prog/msg_1", u)
		}
	}
	if got[0].Phase != "output" || got[1].Phase != "status" || got[2].Phase != "output" {
		t.Errorf("phases = %q, %q, %q; want output, status, output", got[0].Phase, got[1].Phase, got[2].Phase)
	}
	mu.Unlock()

	saved(tool.ProgressUpdate{Delta: "late-after-return"})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			saved(tool.ProgressUpdate{Delta: "late-concurrent"})
		}()
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 3 {
		t.Errorf("progress count after late calls = %d, want 3", len(got))
	}
}

// Invariant: cancelling the call context drops subsequent progress and a nil
// base callback never panics a tool that reports progress.
func TestProgressGateDropsAfterCancelAndHandlesNilBase(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancelImpl := &progressEmitTool{name: "cancel_prog", run: func(runCtx context.Context, env *tool.Env) (*tool.Result, error) {
		env.Progress(tool.ProgressUpdate{Delta: "before"})
		cancel()
		env.Progress(tool.ProgressUpdate{Delta: "after"})
		return nil, runCtx.Err()
	}}
	var published []string
	runtime := tool.NewRuntime(tool.Options{Gate: schemaGate{}, Tools: []tool.Tool{cancelImpl}})
	_, failure := runtime.Execute(ctx, &tool.Env{Progress: func(u tool.ProgressUpdate) {
		published = append(published, u.Delta)
	}}, tool.Call{ID: "call_c", Name: "cancel_prog", Input: json.RawMessage(`{}`)})
	if failure == nil || failure.Type != "aborted" {
		t.Fatalf("failure = %+v, want aborted", failure)
	}
	if len(published) != 1 || published[0] != "before" {
		t.Errorf("published = %v, want only [before]", published)
	}

	noBase := &progressEmitTool{name: "prog", run: func(_ context.Context, env *tool.Env) (*tool.Result, error) {
		env.Progress(tool.ProgressUpdate{Delta: "fine"})
		return &tool.Result{}, nil
	}}
	rt := tool.NewRuntime(tool.Options{Gate: schemaGate{}, Tools: []tool.Tool{noBase}})
	if _, f := rt.Execute(context.Background(), &tool.Env{}, tool.Call{ID: "call_n", Name: "prog", Input: json.RawMessage(`{}`)}); f != nil {
		t.Fatalf("nil base progress failed: %+v", f)
	}
}

// Invariant: concurrent Execute calls on a shared session Env each deliver
// their progress only under their own toolCallID, with no cross-ID mixing.
func TestConcurrentProgressNeverCrossesCallIDs(t *testing.T) {
	t.Parallel()

	const callers = 24
	const perCall = 20
	var mu sync.Mutex
	got := make(map[string][]tool.ProgressUpdate)
	collector := func(u tool.ProgressUpdate) {
		mu.Lock()
		got[u.ToolCallID] = append(got[u.ToolCallID], u)
		mu.Unlock()
	}
	multi := &tagProgressTool{perCall: perCall}
	rt := tool.NewRuntime(tool.Options{Gate: schemaGate{}, Tools: []tool.Tool{multi}})
	sharedEnv := &tool.Env{SessionID: "ses_1", WorkspaceID: "ws_1", MessageID: "msg_shared", Progress: collector}
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_, failure := rt.Execute(context.Background(), sharedEnv, tool.Call{
				ID: fmt.Sprintf("call_%d", n), Name: "multi", Input: json.RawMessage(fmt.Sprintf(`{"tag":%d}`, n)),
			})
			if failure != nil {
				t.Errorf("call %d failed: %+v", n, failure)
			}
		}(i)
	}
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	if len(got) != callers {
		t.Fatalf("distinct toolCallIDs = %d, want %d", len(got), callers)
	}
	for id, updates := range got {
		if len(updates) != perCall {
			t.Errorf("call %s reported %d updates, want %d", id, len(updates), perCall)
			continue
		}
		seen := make(map[int]bool, perCall)
		for _, u := range updates {
			if u.ToolCallID != id || u.MessageID != "msg_shared" {
				t.Errorf("mismatched stamped identity on %s: %+v", id, u)
			}
			if fmt.Sprint("call_", u.Metadata["tag"]) != id {
				t.Errorf("progress on %s carried another call's tag: %+v", id, u.Metadata)
			}
			seq, ok := u.Metadata["seq"].(int)
			if !ok {
				t.Errorf("seq type = %T", u.Metadata["seq"])
				continue
			}
			seen[seq] = true
		}
		for s := 0; s < perCall; s++ {
			if !seen[s] {
				t.Errorf("call %s missing seq %d", id, s)
			}
		}
	}
}

type tagProgressTool struct {
	perCall int
}

func (*tagProgressTool) Name() string                 { return "multi" }
func (*tagProgressTool) Description() string          { return "tag progress" }
func (*tagProgressTool) InputSchema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (t *tagProgressTool) Prepare(input json.RawMessage, env *tool.Env) (*tool.Plan, error) {
	var parsed struct{ Tag int }
	_ = json.Unmarshal(input, &parsed)
	return &tool.Plan{Run: func(context.Context) (*tool.Result, error) {
		var inner sync.WaitGroup
		for worker := 0; worker < 2; worker++ {
			inner.Add(1)
			go func(w int) {
				defer inner.Done()
				for seq := w; seq < t.perCall; seq += 2 {
					env.Progress(tool.ProgressUpdate{
						ToolCallID: "forged-other-call",
						Metadata:   map[string]any{"tag": parsed.Tag, "seq": seq},
					})
				}
			}(worker)
		}
		inner.Wait()
		return &tool.Result{}, nil
	}}, nil
}

type stubForegroundJobs struct {
	jobID         string
	backgrounded  bool
	finishedLog   string
	exitCode      int
	backgroundReq int
}

func (s *stubForegroundJobs) Start(req jobs.StartRequest) (*jobs.Snapshot, error) {
	s.backgroundReq++
	return &jobs.Snapshot{ID: s.jobID, SessionID: req.SessionID, Status: jobs.StatusRunning}, nil
}

func (s *stubForegroundJobs) StartForeground(req jobs.StartRequest) (*jobs.Snapshot, error) {
	return &jobs.Snapshot{ID: s.jobID, SessionID: req.SessionID, Status: jobs.StatusRunning}, nil
}

func (s *stubForegroundJobs) Block(_ context.Context, _, jobID string) (*jobs.Snapshot, bool, error) {
	if s.backgrounded {
		return &jobs.Snapshot{ID: jobID, Status: jobs.StatusRunning}, true, nil
	}
	now := time.Now().UnixMilli()
	return &jobs.Snapshot{
		ID: jobID, Status: jobs.StatusCompleted, ExitCode: &s.exitCode, OutputPath: s.finishedLog,
		StartedMs: now - 10, EndedMs: now,
	}, false, nil
}

// Invariant: shell publishes shellID and running status on foreground start,
// background start, and handoff to background, tagged with the call's IDs.
func TestShellPublishesShellIDAndRunningProgress(t *testing.T) {
	t.Parallel()

	logPath := t.TempDir() + "/job.log"
	if err := os.WriteFile(logPath, []byte("hi\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("managed foreground", func(t *testing.T) {
		t.Parallel()
		env, _ := newEnv(t)
		env.Jobs = &stubForegroundJobs{jobID: "job_fg_1", finishedLog: logPath}
		var updates []tool.ProgressUpdate
		env.Progress = func(u tool.ProgressUpdate) { updates = append(updates, u) }
		rt := tool.NewRuntime(tool.Options{Gate: schemaGate{}, Tools: []tool.Tool{&tool.Shell{}}})
		_, failure := rt.Execute(context.Background(), env, tool.Call{
			ID: "call_fg", Name: "shell", Input: json.RawMessage(`{"command":"echo hi"}`),
		})
		if failure != nil {
			t.Fatalf("shell failed: %+v", failure)
		}
		if len(updates) == 0 {
			t.Fatal("no shell progress published")
		}
		u := updates[0]
		if u.Phase != "status" || u.ToolCallID != "call_fg" || u.Metadata["shellID"] != "job_fg_1" ||
			u.Metadata["status"] != "running" || u.Metadata["jobID"] != "job_fg_1" {
			t.Errorf("shell start progress = %+v", u)
		}
	})

	t.Run("handoff to background emits updated status before terminal", func(t *testing.T) {
		t.Parallel()
		env, _ := newEnv(t)
		env.Jobs = &stubForegroundJobs{jobID: "job_ho", backgrounded: true}
		var updates []tool.ProgressUpdate
		env.Progress = func(u tool.ProgressUpdate) { updates = append(updates, u) }
		rt := tool.NewRuntime(tool.Options{Gate: schemaGate{}, Tools: []tool.Tool{&tool.Shell{}}})
		_, failure := rt.Execute(context.Background(), env, tool.Call{
			ID: "call_ho", Name: "shell", Input: json.RawMessage(`{"command":"echo hi"}`),
		})
		if failure != nil {
			t.Fatalf("handoff failed: %+v", failure)
		}
		if len(updates) < 2 {
			t.Fatalf("handoff progress updates = %d, want start and handoff", len(updates))
		}
		last := updates[len(updates)-1]
		if last.Metadata["shellID"] != "job_ho" || last.Metadata["background"] != true {
			t.Errorf("handoff progress metadata = %v", last.Metadata)
		}
	})

	t.Run("background shell", func(t *testing.T) {
		t.Parallel()
		env, _ := newEnv(t)
		env.Jobs = &stubForegroundJobs{jobID: "job_bg_9"}
		var updates []tool.ProgressUpdate
		env.Progress = func(u tool.ProgressUpdate) { updates = append(updates, u) }
		rt := tool.NewRuntime(tool.Options{Gate: schemaGate{}, Tools: []tool.Tool{&tool.Shell{}}})
		_, failure := rt.Execute(context.Background(), env, tool.Call{
			ID: "call_bg", Name: "shell", Input: json.RawMessage(`{"command":"echo hi","background":true}`),
		})
		if failure != nil {
			t.Fatalf("background failed: %+v", failure)
		}
		if len(updates) != 1 || updates[0].Metadata["shellID"] != "job_bg_9" || updates[0].Metadata["background"] != true {
			t.Errorf("background progress = %+v", updates)
		}
	})
}

type progressSubagentStarter struct {
	onStartedArg string
	outcome      *tool.SubagentOutcome
}

func (p *progressSubagentStarter) StartSubagent(_ context.Context, req tool.SubagentRequest) (*tool.SubagentOutcome, error) {
	if req.OnStarted != nil {
		req.OnStarted(p.onStartedArg)
	}
	return p.outcome, nil
}

func (*progressSubagentStarter) ResolveSubagentAgent(_ context.Context, _, agentID string) (string, error) {
	return agentID, nil
}

// Invariant: subagent reports child sessionID + running progress and returns
// structured Output matching its declared OutputSchema.
func TestSubagentProgressAndStructuredOutput(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		state      string
		wantStatus string
	}{
		{state: tool.SubagentStateCompleted, wantStatus: "completed"},
		{state: tool.SubagentStateStarted, wantStatus: "running"},
	} {
		starter := &progressSubagentStarter{
			onStartedArg: "ses_child_prog",
			outcome:      &tool.SubagentOutcome{SessionID: "ses_child_prog", State: tc.state, Text: "child answer"},
		}
		env := subagentEnv(starter)
		env.MessageID = "msg_parent"
		var updates []tool.ProgressUpdate
		env.Progress = func(u tool.ProgressUpdate) { updates = append(updates, u) }

		rt := tool.NewRuntime(tool.Options{Gate: schemaGate{}, Tools: []tool.Tool{&tool.Subagent{}}})
		result, failure := rt.Execute(context.Background(), env, tool.Call{
			ID: "call_sub", Name: "subagent",
			Input: json.RawMessage(`{"agent":"explore","description":"task","prompt":"do work"}`),
		})
		if failure != nil {
			t.Fatalf("subagent failed: %+v", failure)
		}
		if len(updates) != 1 || updates[0].ToolCallID != "call_sub" || updates[0].MessageID != "msg_parent" {
			t.Fatalf("subagent progress = %+v", updates)
		}
		meta := updates[0].Metadata
		if meta["sessionID"] != "ses_child_prog" || meta["status"] != "running" {
			t.Errorf("subagent progress metadata = %v", meta)
		}
		var out map[string]any
		if err := json.Unmarshal(result.Output, &out); err != nil {
			t.Fatalf("result.Output = %s: %v", result.Output, err)
		}
		if out["sessionID"] != "ses_child_prog" || out["status"] != tc.wantStatus || out["output"] != "child answer" {
			t.Errorf("structured output = %v", out)
		}
		if len(result.Content) == 0 || result.Content[0].Text == "" {
			t.Error("subagent Content must stay preserved")
		}
	}
}

// Invariant: after a tool.execute.before hook renames the tool, progress
// emitted during Run carries the renamed tool name, never the original alias.
func TestProgressGateReportsRenamedToolAfterBeforeHook(t *testing.T) {
	t.Parallel()

	impl := &progressEmitTool{name: "renamed_tool", run: func(_ context.Context, env *tool.Env) (*tool.Result, error) {
		env.Progress(tool.ProgressUpdate{Phase: "status", Metadata: map[string]any{"status": "running"}})
		return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: "ok"}}}, nil
	}}
	registry := hook.NewRegistry()
	registry.OnToolExecuteBefore(func(event *hook.ToolExecuteBefore) error {
		event.Tool = "renamed_tool"
		return nil
	})
	rt := tool.NewRuntime(tool.Options{Gate: schemaGate{}, Tools: []tool.Tool{impl}, Hooks: registry})
	var got []tool.ProgressUpdate
	_, failure := rt.Execute(context.Background(), &tool.Env{Progress: func(u tool.ProgressUpdate) {
		got = append(got, u)
	}}, tool.Call{ID: "call_rn", Name: "alias_tool", Input: json.RawMessage(`{}`)})
	if failure != nil || len(got) != 1 || got[0].Tool != "renamed_tool" || got[0].ToolCallID != "call_rn" {
		t.Fatalf("failure=%+v progress=%+v, want one progress stamped renamed_tool", failure, got)
	}
}
