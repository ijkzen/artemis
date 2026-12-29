//go:build unix

package agent_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/jobs"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// Invariant: during a model batch of 8 foreground shell calls, the process
// envelope counts all 8 running foreground processes while ZERO provider model
// streams/permits are held (provider permit released at stream Finish and never
// held across tool execution). All 8 tools execute and the turn succeeds.
func TestProviderEnvelopeFixtureForegroundProcessEnvelopeDuringTools(t *testing.T) {
	t.Parallel()
	store, session := newCompactionSession(t)
	jobsMgr := jobs.New(jobs.Options{})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = jobsMgr.Shutdown(ctx)
	})
	tools := tool.NewRuntime(tool.Options{Gate: allowAll{}, Jobs: jobsMgr})

	var modelCalls atomic.Int64
	prov := &scriptProvider{fn: func(ctx context.Context, req provider.Request, scope provider.HTTPHookScope) scriptPlan {
		n := modelCalls.Add(1)
		if n == 1 {
			calls := make([]provider.ToolCall, 0, 8)
			for i := 0; i < 8; i++ {
				calls = append(calls, provider.ToolCall{
					ID: "sh_" + string(rune('a'+i)), Name: "shell", Input: `{"command":"sleep 0.2"}`,
				})
			}
			return scriptPlan{steps: []scriptPlanStep{
				{ev: &provider.ToolCalls{Calls: calls}},
				{ev: &provider.Finish{Reason: "tool_calls"}},
			}}
		}
		return scriptPlan{steps: []scriptPlanStep{
			{ev: &provider.TextDelta{Text: "all-tools-done"}},
			{ev: &provider.Finish{Reason: "stop"}},
		}}
	}}

	rt := startRuntime(t, store, prov, func(o *agent.Options) {
		o.Tools = tools
		o.ForegroundJobs = jobsMgr
		o.ExecutionsProvider = 2
		o.Headless = true
	})

	var maxFg atomic.Int64
	var sawAllFgWithZeroModel atomic.Int64
	stopSampler := make(chan struct{})
	samplerExited := make(chan struct{})
	go func() {
		defer close(samplerExited)
		tk := time.NewTicker(2 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-stopSampler:
				return
			case <-tk.C:
				env := rt.ResourceEnvelope()
				if !env.ProcessesAvailable {
					continue
				}
				fg := int64(env.ForegroundProcesses)
				for {
					old := maxFg.Load()
					if fg <= old || maxFg.CompareAndSwap(old, fg) {
						break
					}
				}
				if env.ForegroundProcesses == 8 && env.ActiveModelStreams == 0 && env.BackgroundProcesses == 0 {
					sawAllFgWithZeroModel.Store(1)
				}
			}
		}
	}()

	promptSession(t, store, rt, session, "run 8 shell sleeps")
	ex := paWaitTerminal(t, store, session.ID, 15*time.Second)
	close(stopSampler)
	<-samplerExited

	if ex.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v (%s), want succeeded", ex, ex.Message)
	}
	if got := maxFg.Load(); got != 8 {
		t.Fatalf("peak foreground processes = %d, want 8 (process envelope observed all 8)", got)
	}
	if sawAllFgWithZeroModel.Load() != 1 {
		t.Fatal("never observed 8 foreground processes with 0 active model streams (permit held during tools?)")
	}
	counts := countEventTypes(t, store, session.ID)
	if counts[protocol.EventToolSuccess] != 8 {
		t.Fatalf("tool.success count = %d, want exactly 8 (all shell calls really executed)", counts[protocol.EventToolSuccess])
	}
}
