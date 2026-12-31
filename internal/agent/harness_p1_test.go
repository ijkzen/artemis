package agent_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
)

func toolCallStep(id, name, input string) fake.Step {
	return fake.Step{
		ToolCalls: []provider.ToolCall{{ID: id, Name: name, Input: input}},
		Finish:    "tool_calls",
	}
}

func sayStep(text string) fake.Step {
	return fake.Step{Deltas: []string{text}, Finish: "stop"}
}

func boolPtr(b bool) *bool { return &b }

func countRequestTexts(req provider.Request, needle string) int {
	n := 0
	for _, m := range req.Messages {
		if strings.Contains(m.Text, needle) {
			n++
		}
	}
	return n
}

// Invariant: consecutive identical tool calls (streak 3) inject ZCode-style
// reminder once, and RepeatGuard=false disables anomaly reminders (P1-1).
func TestRepeatedToolCallAnomalyRemindersEndToEnd(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	if err := os.WriteFile(filepath.Join(session.Directory, "a.txt"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	models := fake.New(
		toolCallStep("c1", "read", `{"path":"a.txt"}`),
		toolCallStep("c2", "read", `{"path":"a.txt"}`),
		toolCallStep("c3", "read", `{"path":"a.txt"}`),
		sayStep("Different next step."),
	)
	runtime := startRuntime(t, store, models, nil)
	execution := promptAndWait(t, store, runtime, session, "inspect a.txt")
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", execution)
	}
	reqs := models.Requests()
	if len(reqs) < 4 {
		t.Fatalf("model calls = %d, want >=4", len(reqs))
	}
	lastReq := reqs[len(reqs)-1]
	if got := countRequestTexts(lastReq, "You have called read with the same input 3 times in a row."); got != 1 {
		t.Errorf("streak reminder occurrences in final request = %d, want exactly 1", got)
	}
	if !strings.Contains(messagesJoined(lastReq), "Use the existing result to take a different next step") {
		t.Errorf("streak reminder missing ZCode follow-up guidance: %q", messagesJoined(lastReq))
	}

	// Opt-out switch disables anomaly reminders.
	store2, session2 := newCompactionSession(t)
	if err := os.WriteFile(filepath.Join(session2.Directory, "a.txt"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	models2 := fake.New(
		toolCallStep("d1", "read", `{"path":"a.txt"}`),
		toolCallStep("d2", "read", `{"path":"a.txt"}`),
		toolCallStep("d3", "read", `{"path":"a.txt"}`),
		sayStep("Done without guard reminders."),
	)
	runtime2 := startRuntime(t, store2, models2, func(opts *agent.Options) {
		opts.Harness.RepeatGuard = boolPtr(false)
		opts.Harness.NoActionGuard = boolPtr(false)
	})
	if ex := promptAndWait(t, store2, runtime2, session2, "inspect a.txt"); ex.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("opt-out execution = %+v", ex)
	}
	final2 := models2.Requests()[len(models2.Requests())-1]
	if strings.Contains(messagesJoined(final2), "with the same input 3 times in a row") ||
		strings.Contains(messagesJoined(final2), "exactly the same result") {
		t.Errorf("RepeatGuard=false still injected anomaly reminder: %q", messagesJoined(final2))
	}
}

func messagesJoined(req provider.Request) string {
	var b strings.Builder
	for _, m := range req.Messages {
		b.WriteString(m.Text)
		b.WriteByte('\n')
	}
	return b.String()
}

// Invariant: 4 consecutive steps with no file mutation and no non-pure-read
// shell command trigger the no-action nudge (cap 2/turn); a non-read shell
// command resets the streak (P1-1).
func TestNoActionGuardNudgesAfterFourIdleStepsAndResetsOnShell(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	if err := os.WriteFile(filepath.Join(session.Directory, "a.txt"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var steps []fake.Step
	// 4 idle read steps -> nudge before step 5.
	for i := 1; i <= 4; i++ {
		steps = append(steps, toolCallStep("r_idle_a"+strings.Repeat("x", i), "read", `{"path":"a.txt","offset":1}`))
	}
	// Step 5 takes a real action (shell touch mutates workspace -> non-pure-read).
	steps = append(steps, toolCallStep("sh_act", "bash", `{"command":"touch action-marker.txt"}`))
	// Only 3 idle reads after action -> must NOT nudge yet.
	for i := 1; i <= 3; i++ {
		steps = append(steps, toolCallStep("r_after_a"+strings.Repeat("y", i), "read", `{"path":"a.txt"}`))
	}
	steps = append(steps, sayStep("Reached final answer after resetting streak."))
	// Pad remaining steps so if nudge logic misbehaves loop still terminates cleanly.
	for i := 0; i < 4; i++ {
		steps = append(steps, toolCallStep("r_pad_"+strings.Repeat("z", i+1), "read", `{"path":"a.txt"}`))
	}
	steps = append(steps, sayStep("fallback finish"))
	models := fake.New(steps...)
	runtime := startRuntime(t, store, models, func(opts *agent.Options) {
		opts.Harness.RepeatGuard = boolPtr(false) // isolate no-action reminders
	})
	execution := promptAndWait(t, store, runtime, session, "do reads")
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", execution)
	}
	reqs := models.Requests()
	if len(reqs) < 8 {
		t.Fatalf("model requests = %d, want >=8", len(reqs))
	}
	// Request 5 (index 4) is sent right after 4 idle steps -> must contain nudge.
	if !strings.Contains(messagesJoined(reqs[4]), "without writing or running anything new") {
		t.Errorf("request after 4 idle steps lacks no-action nudge: %q", tailOfMessages(reqs[4]))
	}
	// Request 8 (index 7) is sent after shell action + only 3 idle steps -> must NOT contain a NEW nudge beyond the earlier one.
	early := strings.Count(messagesJoined(reqs[4]), "without writing or running anything new")
	late := strings.Count(messagesJoined(reqs[7]), "without writing or running anything new")
	if early != 1 || late != early {
		t.Errorf("no-action nudge count at req5=%d req8=%d, want 1 and unchanged (streak reset by shell)", early, late)
	}
}

func tailOfMessages(req provider.Request) string {
	if len(req.Messages) == 0 {
		return ""
	}
	last := req.Messages[len(req.Messages)-1]
	if len(last.Text) > 600 {
		return last.Text[:600]
	}
	return last.Text
}

// Invariant: P1-2 verify-edit gate fires once when model tries to finish after
// editing without running any shell command, and never fires when a shell
// command ran after the edit (P1-2).
func TestVerifyEditGuardNudgesBeforeFinishOnlyWhenUnverified(t *testing.T) {
	t.Parallel()

	t.Run("edit without shell then finish triggers one verification reminder", func(t *testing.T) {
		store, session := newCompactionSession(t)
		models := fake.New(
			toolCallStep("w1", "write", `{"path":"hello.txt","content":"v1"}`),
			sayStep("Done, everything is verified!"),
			toolCallStep("s1", "bash", `{"command":"cat hello.txt"}`),
			sayStep("Ran cat on hello.txt and confirmed content."),
		)
		runtime := startRuntime(t, store, models, func(opts *agent.Options) {
			opts.Harness.RepeatGuard = boolPtr(false)
		})
		execution := promptAndWait(t, store, runtime, session, "create hello.txt")
		if execution.Status != protocol.ExecutionStatusSucceeded {
			t.Fatalf("execution = %+v, want succeeded", execution)
		}
		if models.Calls() != 4 {
			t.Fatalf("model calls = %d, want 4 (write, premature stop, verify shell, final answer)", models.Calls())
		}
		req3 := models.Requests()[2]
		if countRequestTexts(req3, "You edited files but have not run any command/check since your last edit.") != 1 {
			t.Errorf("third request lacks verify-after-edit reminder: %q", tailOfMessages(req3))
		}
		// Reminder allows honest explanation instead of forcing fake tests.
		if !strings.Contains(messagesJoined(req3), "explicitly state what you could not verify and why") {
			t.Errorf("verify reminder lacks honest-unverified escape clause")
		}
	})

	t.Run("edit followed by shell then finish does not nudge", func(t *testing.T) {
		store, session := newCompactionSession(t)
		models := fake.New(
			toolCallStep("w1", "write", `{"path":"hello.txt","content":"v1"}`),
			toolCallStep("s1", "bash", `{"command":"cat hello.txt"}`),
			sayStep("Created and checked hello.txt."),
		)
		runtime := startRuntime(t, store, models, func(opts *agent.Options) {
			opts.Harness.RepeatGuard = boolPtr(false)
		})
		execution := promptAndWait(t, store, runtime, session, "create and verify hello.txt")
		if execution.Status != protocol.ExecutionStatusSucceeded {
			t.Fatalf("execution = %+v, want succeeded", execution)
		}
		if models.Calls() != 3 {
			t.Errorf("model calls = %d, want 3 (no verify nudge when shell already ran)", models.Calls())
		}
	})
}

// Invariant: maxSteps keeps tool definitions on the final request, sets
// tool_choice="none", injects MAX_STEPS_PROMPT, never executes tools on the
// final step, and ends with explicit step_limit code (P1-1 #5).
func TestMaxStepsKeepsToolsAndMarksStepLimit(t *testing.T) {
	t.Parallel()

	t.Run("normal final summary step reports step_limit and preserves tools schema", func(t *testing.T) {
		store, session := newCompactionSession(t)
		models := fake.New(
			toolCallStep("w1", "write", `{"path":"step1.txt","content":"ok"}`),
			sayStep("Summary: created step1.txt, remaining work none."),
		)
		runtime := startRuntime(t, store, models, func(opts *agent.Options) {
			opts.Harness.MaxSteps = 2
		})
		execution := promptAndWait(t, store, runtime, session, "write step1")
		if execution.Status != protocol.ExecutionStatusFailed || execution.Code != "step_limit" {
			t.Fatalf("execution = %+v (code %q), want failed with explicit code step_limit", execution, execution.Code)
		}
		if models.Calls() != 2 {
			t.Fatalf("model calls = %d, want 2", models.Calls())
		}
		req2 := models.Requests()[1]
		if len(req2.Tools) == 0 {
			t.Error("final maxSteps request dropped tools definitions (breaks prefix cache)")
		}
		if req2.Options.ToolChoice != "none" {
			t.Errorf("req2 ToolChoice = %q, want none", req2.Options.ToolChoice)
		}
		if !strings.Contains(messagesJoined(req2), "CRITICAL - MAXIMUM STEPS REACHED") {
			t.Errorf("req2 missing MAX_STEPS_PROMPT: %q", tailOfMessages(req2))
		}
	})

	t.Run("model disobeying tool_choice none on final step executes zero tools", func(t *testing.T) {
		store, session := newCompactionSession(t)
		models := fake.New(
			toolCallStep("w_evil", "write", `{"path":"should-not-exist.txt","content":"bad"}`),
			sayStep("model ignored tool_choice none?"),
		)
		runtime := startRuntime(t, store, models, func(opts *agent.Options) {
			opts.Harness.MaxSteps = 1
		})
		execution := promptAndWait(t, store, runtime, session, "try maxsteps 1")
		if execution.Status != protocol.ExecutionStatusFailed || execution.Code != "step_limit" {
			t.Fatalf("execution = %+v, want failed step_limit", execution)
		}
		if _, err := os.Stat(filepath.Join(session.Directory, "should-not-exist.txt")); !os.IsNotExist(err) {
			t.Errorf("tool executed on final maxSteps step despite tool_choice=none (err=%v)", err)
		}
	})
}

// Invariant: StreamLoopGuard (default off) aborts compressible degenerate
// streams, resends at most 2 times without feeding junk back into context,
// and catches >=5 duplicate tool calls in one response (P1-1 #4).
func TestStreamLoopGuardCompressionAndDuplicateToolCalls(t *testing.T) {
	t.Parallel()

	junk := strings.Repeat("abcd", 1_500) // 6,000 chars -> deflate ratio << 0.08

	t.Run("compressive stream resent and partial discarded", func(t *testing.T) {
		store, session := newCompactionSession(t)
		models := fake.New(
			fake.Step{Deltas: []string{junk}, Finish: "stop"},
			fake.Step{Deltas: []string{"Clean non-repetitive answer."}, Finish: "stop"},
		)
		runtime := startRuntime(t, store, models, func(opts *agent.Options) {
			opts.Harness.StreamLoopGuard = true
		})
		execution := promptAndWait(t, store, runtime, session, "answer carefully")
		if execution.Status != protocol.ExecutionStatusSucceeded {
			t.Fatalf("execution = %+v, want succeeded after resend", execution)
		}
		if models.Calls() != 2 {
			t.Fatalf("model calls = %d, want 2 (degenerate + clean resend)", models.Calls())
		}
		if strings.Contains(messagesJoined(models.Requests()[1]), "abcdabcdabcd") {
			t.Error("resend request still contains discarded degenerate partial text")
		}
		msgs, err := store.ListMessages(context.Background(), session.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range msgs {
			if strings.Contains(m.Text, "abcdabcdabcd") {
				t.Errorf("degenerate partial text persisted in durable message %s", m.ID)
			}
		}
	})

	t.Run("guard default off lets normal output finish unchanged", func(t *testing.T) {
		store, session := newCompactionSession(t)
		models := fake.New(fake.Step{Deltas: []string{junk}, Finish: "stop"})
		runtime := startRuntime(t, store, models, nil)
		execution := promptAndWait(t, store, runtime, session, "default guard off")
		if execution.Status != protocol.ExecutionStatusSucceeded || models.Calls() != 1 {
			t.Fatalf("default StreamLoopGuard off = %+v calls=%d, want succeeded after 1 call", execution, models.Calls())
		}
	})

	t.Run("five identical tool calls in one response aborted before execution", func(t *testing.T) {
		store, session := newCompactionSession(t)
		if err := os.WriteFile(filepath.Join(session.Directory, "a.txt"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		var five []provider.ToolCall
		for i := 0; i < 5; i++ {
			five = append(five, provider.ToolCall{ID: strings.Repeat("t", i+1), Name: "read", Input: `{"path":"a.txt"}`})
		}
		models := fake.New(
			fake.Step{ToolCalls: five, Finish: "tool_calls"},
			sayStep("Recovered with one clean answer."),
		)
		runtime := startRuntime(t, store, models, func(opts *agent.Options) {
			opts.Harness.StreamLoopGuard = true
		})
		execution := promptAndWait(t, store, runtime, session, "read without looping")
		if execution.Status != protocol.ExecutionStatusSucceeded || models.Calls() != 2 {
			t.Fatalf("execution = %+v calls=%d, want succeeded in 2 calls", execution, models.Calls())
		}
		exchanges, err := store.ToolExchanges(context.Background(), session.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(exchanges) != 0 {
			t.Errorf("degenerate batch executed %d tool calls, want 0", len(exchanges))
		}
	})
}

// Invariant: external Stop Hook commands run with bounded retries; non-zero
// exit feeds stdout/stderr tail and exit code back; budget stops loop; zero
// exit and default-empty config never interfere (P1-2 #3).
func TestStopHookCommandsBoundedFeedbackLoop(t *testing.T) {
	t.Parallel()

	// cmd.exe /d /c is the Windows command shell; /bin/sh does not exist on
	// Windows runners and a failed spawn used to pass subtest 1 only because
	// argv text carried into the error feedback happened to contain a '7'.
	shArgs := func(script string) []string {
		if runtime.GOOS == "windows" {
			return []string{"cmd.exe", "/d", "/c", strings.ReplaceAll(script, ";", "&")}
		}
		return []string{"/bin/sh", "-c", script}
	}

	t.Run("failing command nudges up to continuation budget then finishes", func(t *testing.T) {
		store, session := newCompactionSession(t)
		models := fake.New(sayStep("first done"), sayStep("second done"), sayStep("third done"))
		runtime := startRuntime(t, store, models, func(opts *agent.Options) {
			opts.Harness.MaxStopHookContinuations = 2
			opts.Harness.StopHooks = []agent.StopHookCommand{{
				Command:   shArgs("echo SENTINEL_HOOK_STDOUT; exit 7"),
				TimeoutMs: 5000,
			}}
		})
		execution := promptAndWait(t, store, runtime, session, "finish task")
		if execution.Status != protocol.ExecutionStatusSucceeded {
			t.Fatalf("execution = %+v, want succeeded (budget exhausted stops cleanly)", execution)
		}
		if models.Calls() != 3 {
			t.Fatalf("model calls = %d, want 3 (initial + 2 stop-hook continuations)", models.Calls())
		}
		req2 := messagesJoined(models.Requests()[1])
		if !strings.Contains(req2, "SENTINEL_HOOK_STDOUT") || !strings.Contains(req2, "7") {
			t.Errorf("second request missing stop-hook output tail and exit code: %q", tailOfMessages(models.Requests()[1]))
		}
		stored, err := store.ListMessages(context.Background(), session.ID)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, m := range stored {
			if m.Role == protocol.MessageRoleUser && strings.Contains(m.Text, "SENTINEL_HOOK_STDOUT") {
				count++
			}
		}
		if count != 2 {
			t.Errorf("durable stop-hook feedback messages = %d, want 2", count)
		}
	})

	t.Run("passing command and default empty config add zero model calls", func(t *testing.T) {
		store, session := newCompactionSession(t)
		models := fake.New(sayStep("clean finish"))
		runtime := startRuntime(t, store, models, func(opts *agent.Options) {
			opts.Harness.StopHooks = []agent.StopHookCommand{{
				Command: shArgs("exit 0"),
			}}
		})
		if ex := promptAndWait(t, store, runtime, session, "go"); ex.Status != protocol.ExecutionStatusSucceeded || models.Calls() != 1 {
			t.Fatalf("passing stop hook = %+v calls=%d, want 1 call success", ex, models.Calls())
		}
	})
}

// Invariant: session.stop hook registered on hook.Registry can request one
// continuation via Continue feedback; default (no hooks) costs nothing (P1-2 #3).
func TestSessionStopRegistryHookContinuesTurn(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	models := fake.New(sayStep("first answer"), sayStep("answer after stop hook"))
	hooks := hook.NewRegistry()
	invocations := 0
	hooks.OnSessionStop(func(ev *hook.SessionStop) {
		invocations++
		if invocations == 1 {
			msg := "registry stop-hook feedback: please double check"
			ev.Continue = &msg
		}
	})
	runtime := startRuntime(t, store, models, func(opts *agent.Options) {
		opts.Hooks = hooks
	})
	execution := promptAndWait(t, store, runtime, session, "do task")
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded", execution)
	}
	if models.Calls() != 2 {
		t.Fatalf("model calls = %d, want 2 (continued once by session.stop)", models.Calls())
	}
	if !strings.Contains(messagesJoined(models.Requests()[1]), "registry stop-hook feedback: please double check") {
		t.Errorf("session.stop Continue text not delivered to model")
	}
	if invocations != 2 {
		t.Errorf("session.stop hook invocations = %d, want 2 (once to block stop, once to allow finish)", invocations)
	}
}
