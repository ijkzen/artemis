package tool

import (
	"context"
	"time"
)

// Stage names reported to StageObserver. They are coarse phase labels, never
// tool arguments, outputs, or permission resource strings.
const (
	StagePrepare    = "prepare"
	StagePermission = "permission"
	StageRun        = "run"
)

// StageObserver receives coarse tool execution stage durations for opt-in
// telemetry. It runs synchronously on the tool caller's goroutine after each
// stage finishes (including failed stages) and must be fast and non-blocking.
// Panics from an observer are recovered so telemetry can never break tool
// execution or its terminal ledger. A nil observer disables stage timing.
type StageObserver func(stage string, d time.Duration)

type stageObserverContextKey struct{}

// WithStageObserver returns a context carrying obs. A nil obs or nil ctx-safe
// value returns ctx unchanged without allocating.
func WithStageObserver(ctx context.Context, obs StageObserver) context.Context {
	if obs == nil {
		return ctx
	}
	return context.WithValue(ctx, stageObserverContextKey{}, obs)
}

func stageObserverFromContext(ctx context.Context) StageObserver {
	if ctx == nil {
		return nil
	}
	obs, _ := ctx.Value(stageObserverContextKey{}).(StageObserver)
	return obs
}

func callStageObserver(obs StageObserver, stage string, d time.Duration) {
	defer func() {
		_ = recover()
	}()
	obs(stage, d)
}
