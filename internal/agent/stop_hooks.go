package agent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/childenv"
)

// Stop Hook output memory cap: only the last 8 KiB of stdout/stderr are kept
// in memory (fixed backing array, ADR-0020 bounded memory discipline).
const (
	maxStopHookTailBytes     = 8 * 1024
	defaultStopHookTimeoutMs = 60_000
	maxStopHookTimeoutMs     = 600_000
)

// tailRing keeps the last maxStopHookTailBytes bytes written in a fixed array.
type tailRing struct {
	data   [maxStopHookTailBytes]byte
	next   int
	filled int
}

func (t *tailRing) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		roomEnd := len(t.data) - t.next
		take := min(len(p), roomEnd)
		copy(t.data[t.next:t.next+take], p[:take])
		t.next = (t.next + take) % len(t.data)
		p = p[take:]
		if t.filled < len(t.data) {
			t.filled += take
		}
	}
	return n, nil
}

func (t *tailRing) String() string {
	if t.filled < len(t.data) {
		out := make([]byte, t.filled)
		copy(out, t.data[:t.filled])
		return string(out)
	}
	out := make([]byte, 0, len(t.data))
	out = append(out, t.data[t.next:]...)
	out = append(out, t.data[:t.next]...)
	return string(out)
}

// runExternalStopHooks runs configured deterministic check commands in order
// and returns model-facing feedback for the first failing command. A zero
// failed flag means every command passed (or none were configured).
func (r *Runtime) runExternalStopHooks(ctx context.Context, sessionID, workspaceID string, execution *activeExecution, commands []StopHookCommand) (feedback string, failed bool) {
	session, err := r.store.GetSession(ctx, sessionID)
	if err != nil || session.Directory == "" {
		return "", false
	}
	dir := session.Directory
	for _, hookCmd := range commands {
		if len(hookCmd.Command) == 0 || strings.TrimSpace(hookCmd.Command[0]) == "" {
			continue
		}
		if ctx.Err() != nil {
			return "", false
		}
		timeoutMs := hookCmd.TimeoutMs
		if timeoutMs <= 0 {
			timeoutMs = defaultStopHookTimeoutMs
		}
		if timeoutMs > maxStopHookTimeoutMs {
			timeoutMs = maxStopHookTimeoutMs
		}
		hctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
		argv := hookCmd.Command
		cmd := exec.CommandContext(hctx, argv[0], argv[1:]...)
		cmd.Dir = dir
		cmd.Env = childenv.Build(os.Environ(), childenv.Options{
			SessionID: sessionID, WorkspaceID: workspaceID, AgentID: executionAgentID(execution),
		})
		cmd.Stdin = nil
		var tail tailRing
		cmd.Stdout = &tail
		cmd.Stderr = &tail
		// WaitDelay bounds time spent waiting on pipes after cancellation so a
		// grandchild holding stdout cannot hang turn completion indefinitely.
		cmd.WaitDelay = 2 * time.Second
		runErr := cmd.Run()
		timedOut := hctx.Err() == context.DeadlineExceeded && ctx.Err() == nil
		cancel()
		if ctx.Err() != nil {
			return "", false
		}
		if runErr == nil && !timedOut {
			continue
		}
		statusText := "non-zero exit"
		if cmd.ProcessState != nil {
			statusText = cmd.ProcessState.String()
		}
		if timedOut {
			statusText = fmt.Sprintf("timed out after %d ms", timeoutMs)
		}
		msg := fmt.Sprintf("Stop hook check did not pass: %s\nStatus: %s (%s)\nRecent check output (tail):\n%s\nFix the underlying issue and verify with the check before finishing, or explain clearly what blocks it.",
			strings.Join(argv, " "), statusText, runErrString(runErr), strings.TrimSpace(tail.String()))
		if len(msg) > maxStopHookTailBytes+600 {
			msg = msg[:maxStopHookTailBytes+600]
		}
		return msg, true
	}
	return "", false
}

func runErrString(err error) string {
	if err == nil {
		return "ok"
	}
	return err.Error()
}
