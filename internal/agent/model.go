package agent

import (
	"context"
	"math"
	"strconv"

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
	return fittedOutputLimit(window, execution.outputLimit, 0,
		estimateMessagesTokens(messages)+estimateToolTokens(r.toolDefinitionsIn(execution.workspaceID))+estimateTextTokens(execution.system), false)
}

// fittedOutputLimit implements SessionModelRequest.outputLimit: the model's
// output limit (32k fallback, 256k cap) leaves window room for measured input
// plus estimated input with a 15% error margin, never below 1,024 tokens.
func fittedOutputLimit(window, outputLimit, measured, estimated int64, summary bool) int64 {
	limit := outputLimit
	if limit <= 0 {
		limit = defaultOutputLimit
	}
	if limit > 256_000 {
		limit = 256_000
	}
	if summary && limit > 32_000 {
		limit = 32_000
	}
	if window <= 0 {
		return limit
	}
	room := window - measured - int64(math.Ceil(float64(estimated)*1.15))
	if room < 1_024 {
		room = 1_024
	}
	if limit > room {
		limit = room
	}
	if limit < 1_024 {
		return 1_024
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
		out := &protocol.UsageData{
			InputTokens:          usage.InputTokens,
			OutputTokens:         usage.OutputTokens,
			ReasoningTokens:      usage.ReasoningTokens,
			CacheReadTokens:      usage.CacheReadTokens,
			CacheWriteTokens:     usage.CacheWriteTokens,
			TotalTokens:          usage.TotalTokens,
			NonCachedInputTokens: usage.NonCachedInputTokens,
			Source:               "provider",
		}
		if usage.CostUSD != nil {
			cost := strconv.FormatFloat(*usage.CostUSD, 'f', -1, 64)
			out.CostUSD = &cost
		}
		fillUsageProvenance(out, model)
		return out
	}
	out := r.opts.NormalizeUsage(ctx, workspaceID, model, usage)
	if out != nil {
		fillUsageProvenance(out, model)
	}
	return out
}

func fillUsageProvenance(usage *protocol.UsageData, model string) {
	if usage == nil {
		return
	}
	ref := modelRef(model)
	if usage.ProviderID == "" {
		usage.ProviderID = ref.ProviderID
	}
	if usage.ModelID == "" {
		usage.ModelID = ref.ID
	}
	if usage.Variant == "" {
		usage.Variant = ref.Variant
	}
}
