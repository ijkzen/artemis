package tool_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

type stageProbeTool struct {
	prepareErr error
	runErr     error
}

func (*stageProbeTool) Name() string                 { return "stage_probe" }
func (*stageProbeTool) Description() string          { return "stage observer probe" }
func (*stageProbeTool) InputSchema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }

func (t *stageProbeTool) Prepare(json.RawMessage, *tool.Env) (*tool.Plan, error) {
	time.Sleep(2 * time.Millisecond)
	if t.prepareErr != nil {
		return nil, t.prepareErr
	}
	check := permission.Check{Action: "read", Resource: "/workspace/a.txt"}
	return &tool.Plan{
		// Two stages exercise that permission stage duration is reported once
		// for the whole authorization loop.
		Stages: []tool.Stage{{Checks: []permission.Check{check}}, {Checks: []permission.Check{check}}},
		Run: func(context.Context) (*tool.Result, error) {
			time.Sleep(2 * time.Millisecond)
			if t.runErr != nil {
				return nil, t.runErr
			}
			return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: "ok"}}}, nil
		},
	}, nil
}

type stageGateFunc func(context.Context, permission.Request) error

func (f stageGateFunc) Authorize(ctx context.Context, req permission.Request) error {
	return f(ctx, req)
}

// Stage observer reports prepare, permission (once for all stages), and run
// exactly when each stage runs, including failed stages, without changing
// execution results and while isolating observer panics.
func TestExecuteStageObserverLifecycleAndIsolation(t *testing.T) {
	t.Parallel()

	probe := &stageProbeTool{}
	tools := tool.NewRuntime(tool.Options{
		Tools: []tool.Tool{probe},
		Gate: stageGateFunc(func(context.Context, permission.Request) error {
			time.Sleep(2 * time.Millisecond)
			return nil
		}),
	})
	denyTools := tool.NewRuntime(tool.Options{
		Tools: []tool.Tool{probe},
		Gate: stageGateFunc(func(context.Context, permission.Request) error {
			return errors.New("denied by policy")
		}),
	})

	ctx := context.Background()
	if got := tool.WithStageObserver(ctx, nil); got != ctx {
		t.Error("WithStageObserver(ctx, nil) should return ctx unchanged")
	}

	t.Run("success reports three ordered stages", func(t *testing.T) {
		t.Parallel()
		var order []string
		durations := map[string]time.Duration{}
		var authCalls int
		gateTools := tool.NewRuntime(tool.Options{
			Tools: []tool.Tool{probe},
			Gate: stageGateFunc(func(context.Context, permission.Request) error {
				authCalls++
				time.Sleep(2 * time.Millisecond)
				return nil
			}),
		})
		ctx := tool.WithStageObserver(context.Background(), func(stage string, d time.Duration) {
			order = append(order, stage)
			durations[stage] = d
		})
		res, failure := gateTools.Execute(ctx, &tool.Env{SessionID: "s1", WorkspaceID: "w1"}, tool.Call{ID: "tc1", Name: "stage_probe", Input: json.RawMessage(`{}`)})
		if failure != nil || res == nil {
			t.Fatalf("Execute = res=%v failure=%+v, want success", res, failure)
		}
		if authCalls != 2 {
			t.Errorf("Authorize calls = %d, want 2 stages authorized", authCalls)
		}
		if len(order) != 3 || order[0] != tool.StagePrepare || order[1] != tool.StagePermission || order[2] != tool.StageRun {
			t.Fatalf("stage order = %v, want [prepare permission run]", order)
		}
		for _, stage := range []string{tool.StagePrepare, tool.StagePermission, tool.StageRun} {
			if durations[stage] < 2*time.Millisecond {
				t.Errorf("%s duration = %v, want >= 2ms (stage slept 2ms)", stage, durations[stage])
			}
		}
		_ = tools
	})

	t.Run("permission denial stops before run", func(t *testing.T) {
		t.Parallel()
		var order []string
		ctx := tool.WithStageObserver(context.Background(), func(stage string, _ time.Duration) {
			order = append(order, stage)
		})
		_, failure := denyTools.Execute(ctx, &tool.Env{SessionID: "s1", WorkspaceID: "w1"}, tool.Call{ID: "tc1", Name: "stage_probe", Input: json.RawMessage(`{}`)})
		if failure == nil {
			t.Fatal("permission denial returned nil failure")
		}
		if len(order) != 2 || order[0] != tool.StagePrepare || order[1] != tool.StagePermission {
			t.Fatalf("denied stages = %v, want [prepare permission]", order)
		}
	})

	t.Run("run failure still reports run stage", func(t *testing.T) {
		t.Parallel()
		failRun := &stageProbeTool{runErr: errors.New("boom")}
		rt := tool.NewRuntime(tool.Options{Tools: []tool.Tool{failRun}, Gate: stageGateFunc(func(context.Context, permission.Request) error { return nil })})
		var order []string
		ctx := tool.WithStageObserver(context.Background(), func(stage string, _ time.Duration) {
			order = append(order, stage)
		})
		_, failure := rt.Execute(ctx, &tool.Env{SessionID: "s1", WorkspaceID: "w1"}, tool.Call{ID: "tc1", Name: "stage_probe", Input: json.RawMessage(`{}`)})
		if failure == nil {
			t.Fatal("failing Run returned nil failure")
		}
		if len(order) != 3 || order[2] != tool.StageRun {
			t.Fatalf("run failure stages = %v, want run reported last", order)
		}
	})

	t.Run("observer panic never breaks execution", func(t *testing.T) {
		t.Parallel()
		ctx := tool.WithStageObserver(context.Background(), func(string, time.Duration) {
			panic("observer bug")
		})
		res, failure := tools.Execute(ctx, &tool.Env{SessionID: "s1", WorkspaceID: "w1"}, tool.Call{ID: "tc1", Name: "stage_probe", Input: json.RawMessage(`{}`)})
		if failure != nil || res == nil {
			t.Fatalf("panicking observer affected tool result: res=%v failure=%+v", res, failure)
		}
	})
}
