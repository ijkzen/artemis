package agent

import (
	"context"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/protocol"
)

// defaultOutputLimit is the output allowance used when the catalog has no
// per-model limit.
const defaultOutputLimit int64 = 32_000

// outputBudget fits the output allowance to the selected model's remaining
// window. The result is at least 1,024 tokens and at most 262,144.
func (r *Runtime) outputBudget(execution *activeExecution, messages []provider.Message) int64 {
	window := execution.contextWindow
	if window <= 0 {
		window = r.opts.ContextWindow
	}
	limit := execution.outputLimit
	if limit <= 0 {
		limit = defaultOutputLimit
	}
	estimated := r.estimateRequestTokens(messages, execution.workspaceID) + estimateTextTokens(execution.system)
	remaining := window - estimated - 1_024
	if remaining < 1_024 {
		remaining = 1_024
	}
	if limit > remaining {
		limit = remaining
	}
	if limit < 1_024 {
		limit = 1_024
	}
	if limit > 262_144 {
		limit = 262_144
	}
	return limit
}

// normalizeUsage converts the provider's raw report for the pinned model.
// Without a configured normalizer the raw counts stand and a missing report
// stays nil, which is the pre-catalog behavior.
func (r *Runtime) normalizeUsage(ctx context.Context, workspaceID, model string, usage *provider.Usage) *protocol.UsageData {
	if r.opts.NormalizeUsage == nil {
		if usage == nil {
			return nil
		}
		return &protocol.UsageData{
			InputTokens:          usage.InputTokens,
			OutputTokens:         usage.OutputTokens,
			ReasoningTokens:      usage.ReasoningTokens,
			CacheReadTokens:      usage.CacheReadTokens,
			CacheWriteTokens:     usage.CacheWriteTokens,
			TotalTokens:          usage.TotalTokens,
			NonCachedInputTokens: usage.NonCachedInputTokens,
		}
	}
	return r.opts.NormalizeUsage(ctx, workspaceID, model, usage)
}
