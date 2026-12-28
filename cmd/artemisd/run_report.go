package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/catalog"
	"github.com/ijkzen/artemis/internal/telemetry"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

// headlessTiming is the runtime execution trace's conserved wall-time
// breakdown in milliseconds. Unlike the legacy durationMs (which includes
// daemon startup, client connect, workspace/session setup, and Run's SSE
// follow), totalMs covers the execution actor trace and equals the exact sum
// of the other seven fields. Streaming tools overlap model stream time: their
// overlap is attributed to modelMs on the execution thread while their full
// independent durations live in per-tool spans / tool metrics.
type headlessTiming struct {
	TotalMS        int64 `json:"totalMs"`
	QueueMS        int64 `json:"queueMs"`
	ContextBuildMS int64 `json:"contextBuildMs"`
	CompactionMS   int64 `json:"compactionMs"`
	ModelMS        int64 `json:"modelMs"`
	ToolMS         int64 `json:"toolMs"`
	RetryBackoffMS int64 `json:"retryBackoffMs"`
	UnaccountedMS  int64 `json:"unaccountedMs"`
}

// headlessSpanCollector receives completed spans synchronously from the
// in-process telemetry recorder (no queue drops, no background goroutine).
type headlessSpanCollector struct {
	mu    sync.Mutex
	spans []telemetry.SpanRecord
	roots map[string]telemetry.SpanRecord
	ready map[string]chan struct{}
}

func newHeadlessSpanCollector() *headlessSpanCollector {
	return &headlessSpanCollector{
		roots: make(map[string]telemetry.SpanRecord),
		ready: make(map[string]chan struct{}),
	}
}

func (c *headlessSpanCollector) add(r telemetry.SpanRecord) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.spans = append(c.spans, r)
	if r.Name != "invoke_agent" || r.ExecutionID == "" {
		return
	}
	c.roots[r.ExecutionID] = r
	ch, ok := c.ready[r.ExecutionID]
	if !ok {
		ch = make(chan struct{})
		c.ready[r.ExecutionID] = ch
	}
	select {
	case <-ch:
	default:
		close(ch)
	}
}

func (c *headlessSpanCollector) waitRoot(ctx context.Context, executionID string) (telemetry.SpanRecord, bool) {
	c.mu.Lock()
	if r, ok := c.roots[executionID]; ok {
		c.mu.Unlock()
		return r, true
	}
	ch, ok := c.ready[executionID]
	if !ok {
		ch = make(chan struct{})
		c.ready[executionID] = ch
	}
	c.mu.Unlock()

	select {
	case <-ch:
		c.mu.Lock()
		defer c.mu.Unlock()
		r, ok := c.roots[executionID]
		return r, ok
	case <-ctx.Done():
		return telemetry.SpanRecord{}, false
	}
}

func (c *headlessSpanCollector) byTrace(traceID string) []telemetry.SpanRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []telemetry.SpanRecord
	for _, r := range c.spans {
		if r.TraceID == traceID {
			out = append(out, r)
		}
	}
	return out
}

type headlessDurableEvent struct {
	seq     int64
	created int64
	typ     string
	raw     json.RawMessage
}

// populateHeadlessReport enriches report additively from durable events after
// beforeWatermark and the execution's completed span tree. It never changes
// report.Outcome/Text/DurationMS and never fails the run on telemetry lookup
// errors: any missing span data degrades to durable timing in unaccountedMs.
// Post-run reads detach from a canceled signal ctx so Ctrl-C still produces a
// complete report.
func populateHeadlessReport(ctx context.Context, client *sdk.Client, sessionID protocol.ID, beforeWatermark int64, report *headlessReport, col *headlessSpanCollector, logger *slog.Logger) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()

	var events []headlessDurableEvent
	for env, iterErr := range client.SessionLog(rctx, sessionID, beforeWatermark, false) {
		if iterErr != nil {
			if logger != nil {
				logger.Warn("artemisd run: read session log for report", "error", iterErr)
			}
			break
		}
		if !env.Durable.Set {
			continue
		}
		events = append(events, headlessDurableEvent{
			seq: env.Durable.Value.Seq, created: env.Created, typ: env.Type, raw: json.RawMessage(env.Data),
		})
	}

	execStartSeq, execEndSeq := int64(0), int64(0)
	var execStartCreated, execEndCreated int64

	// Find the execution that delivered the first inbox item after watermark
	// (runHeadless creates a fresh session with a single prompt). Track the
	// most recent execution.started before that delivery as window start and
	// the first terminal event after it (never crossing into a successor
	// execution's start) as window end.
	lastStartSeq, lastStartCreated := int64(0), int64(0)
	for i := range events {
		ev := &events[i]
		if ev.typ == protocol.EventExecutionStarted {
			lastStartSeq, lastStartCreated = ev.seq, ev.created
			continue
		}
		if ev.typ == protocol.EventInboxDelivered {
			var d protocol.InboxDeliveredData
			if json.Unmarshal(ev.raw, &d) != nil || d.ExecutionID == "" {
				continue
			}
			report.ExecutionID = d.ExecutionID
			report.ResolvedModel = d.Model
			execStartSeq, execStartCreated = lastStartSeq, lastStartCreated
			if execStartSeq == 0 {
				execStartSeq, execStartCreated = ev.seq, ev.created
			}
			for j := i + 1; j < len(events); j++ {
				next := &events[j]
				if next.typ == protocol.EventExecutionStarted {
					break
				}
				if isExecutionTerminalType(next.typ) {
					execEndSeq, execEndCreated = next.seq, next.created
					break
				}
			}
			break
		}
	}

	// Fallback when no inbox.delivered was found in the log window (for
	// example transport failure or recovery continuation without delivery):
	// use SessionSync's latest execution and locate its execution.started seq.
	if report.ExecutionID == "" {
		if syncAfter, syncErr := client.SessionSync(rctx, sessionID); syncErr == nil && syncAfter.Execution.Set {
			report.ExecutionID = string(syncAfter.Execution.Value.ID)
			startedMs := syncAfter.Execution.Value.Started
			execStartSeq, execStartCreated = seqForExecutionStart(events, startedMs)
			execEndCreated = syncAfter.Execution.Value.Ended.Or(0)
			for _, ev := range events {
				if ev.seq <= execStartSeq {
					continue
				}
				if isExecutionTerminalType(ev.typ) {
					execEndSeq, execEndCreated = ev.seq, ev.created
					break
				}
			}
		}
	}
	if execStartSeq == 0 && len(events) > 0 {
		execStartSeq = events[0].seq
	}
	if execEndSeq == 0 {
		execEndSeq = 1 << 62 // unclosed tail up to log read boundary
	}

	compactionIDs := map[string]bool{}
	messageUsage := map[string]*protocol.UsageData{}
	compactionUsage := map[string]*protocol.UsageData{}
	for i := range events {
		ev := &events[i]
		if ev.seq < execStartSeq || ev.seq > execEndSeq {
			continue
		}
		switch ev.typ {
		case protocol.EventStepStarted:
			report.Steps++
		case protocol.EventToolCalled:
			report.ToolCalls++
		case protocol.EventToolFailed:
			report.ToolFailures++
		case protocol.EventSessionCompactionStarted:
			var d protocol.SessionCompactionStartedData
			if json.Unmarshal(ev.raw, &d) == nil && d.CompactionID != "" {
				compactionIDs[d.CompactionID] = true
			}
		case protocol.EventMessageCompleted:
			var d protocol.MessageCompletedData
			if json.Unmarshal(ev.raw, &d) == nil {
				if _, seen := messageUsage[d.MessageID]; !seen {
					messageUsage[d.MessageID] = d.Usage
				}
			}
		case protocol.EventSessionCompacted:
			var d protocol.SessionCompactedData
			if json.Unmarshal(ev.raw, &d) == nil {
				compactionUsage[d.CompactionID] = d.Usage
			}
		case protocol.EventSessionCompactionFailed:
			var d protocol.SessionCompactionFailedData
			if json.Unmarshal(ev.raw, &d) == nil {
				compactionUsage[d.CompactionID] = d.Usage
			}
		}
	}
	report.Compactions = len(compactionIDs)
	report.Usage, report.CostUSD = sumHeadlessUsage(messageUsage, compactionUsage)

	// Span-derived logical/physical call counts and trace timing. Root span
	// closes last in execute, so once it arrives every child span is present.
	var root telemetry.SpanRecord
	rootFound := false
	if col != nil && report.ExecutionID != "" {
		root, rootFound = col.waitRoot(rctx, report.ExecutionID)
	}
	var spans []telemetry.SpanRecord
	if rootFound {
		spans = col.byTrace(root.TraceID)
	}
	applySpanObservability(report, spans, root, rootFound, execStartCreated, execEndCreated)
}

// applySpanObservability populates TraceFound, span-derived model counters and
// Timing. Pure function extracted so tests exercise both the normal trace path
// and the missing-trace fallback without waiting on timeouts.
func applySpanObservability(report *headlessReport, spans []telemetry.SpanRecord, root telemetry.SpanRecord, rootFound bool, execStartCreated, execEndCreated int64) {
	report.TraceFound = rootFound
	if rootFound {
		for _, s := range spans {
			switch s.Name {
			case "model.attempt":
				switch s.Attrs["artemis.model_role"] {
				case "primary":
					report.ModelAttempts++
					switch s.Attrs["artemis.cause"] {
					case "retry":
						report.Retries++
					case "continuation":
						report.Continuations++
					case "repetition_resend":
						report.RepetitionResends++
					case "overflow_compaction":
						report.OverflowCompactions++
					}
				case "compaction":
					report.CompactionModelAttempts++
				}
			case "model.call":
				if s.Attrs["artemis.model_role"] == "primary" && s.Attrs["artemis.attempts"] != "0" {
					report.ModelCalls++
				}
			}
		}
		report.Timing = headlessTiming{
			TotalMS:        nonNegativeIntAttr(root.Attrs, "artemis.total_ms"),
			QueueMS:        nonNegativeIntAttr(root.Attrs, "artemis.queue_ms"),
			ContextBuildMS: nonNegativeIntAttr(root.Attrs, "artemis.context_build_ms"),
			CompactionMS:   nonNegativeIntAttr(root.Attrs, "artemis.compaction_ms"),
			ModelMS:        nonNegativeIntAttr(root.Attrs, "artemis.model_ms"),
			ToolMS:         nonNegativeIntAttr(root.Attrs, "artemis.tool_ms"),
			RetryBackoffMS: nonNegativeIntAttr(root.Attrs, "artemis.retry_backoff_ms"),
			UnaccountedMS:  nonNegativeIntAttr(root.Attrs, "artemis.unaccounted_ms"),
		}
	} else {
		totalMs := execEndCreated - execStartCreated
		if totalMs < 0 {
			totalMs = 0
		}
		report.Timing = headlessTiming{TotalMS: totalMs, UnaccountedMS: totalMs}
	}
	// Guarantee exact conservation on the wire even if attrs were incomplete.
	tm := &report.Timing
	tm.UnaccountedMS = tm.TotalMS - (tm.QueueMS + tm.ContextBuildMS + tm.CompactionMS + tm.ModelMS + tm.ToolMS + tm.RetryBackoffMS)
	if tm.UnaccountedMS < 0 {
		tm.UnaccountedMS = 0
	}
}

func isExecutionTerminalType(typ string) bool {
	switch typ {
	case protocol.EventExecutionSucceeded, protocol.EventExecutionFailed, protocol.EventExecutionInterrupted:
		return true
	}
	return false
}

func seqForExecutionStart(events []headlessDurableEvent, startedMs int64) (int64, int64) {
	for _, ev := range events {
		if ev.typ == protocol.EventExecutionStarted && ev.created == startedMs {
			return ev.seq, ev.created
		}
	}
	for _, ev := range events {
		if ev.typ == protocol.EventExecutionStarted {
			return ev.seq, ev.created
		}
	}
	return 0, 0
}

func nonNegativeIntAttr(attrs map[string]string, key string) int64 {
	v, err := strconv.ParseInt(attrs[key], 10, 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}

func sumHeadlessUsage(messageUsage map[string]*protocol.UsageData, compactionUsage map[string]*protocol.UsageData) (*protocol.UsageData, string) {
	agg := &protocol.UsageData{}
	hasUsage := false
	providerReported := false
	var cost float64
	costSet := false

	add := func(u *protocol.UsageData) {
		if u == nil {
			return
		}
		hasUsage = true
		if u.Source != "unavailable" {
			providerReported = true
		}
		agg.InputTokens += u.InputTokens
		agg.OutputTokens += u.OutputTokens
		agg.ReasoningTokens += u.ReasoningTokens
		agg.CacheReadTokens += u.CacheReadTokens
		agg.CacheWriteTokens += u.CacheWriteTokens
		agg.TotalTokens += u.TotalTokens
		agg.NonCachedInputTokens += u.NonCachedInputTokens
		if u.CostUSD != nil {
			if v, err := strconv.ParseFloat(*u.CostUSD, 64); err == nil {
				cost += v
				costSet = true
			}
		}
	}
	for _, u := range messageUsage {
		add(u)
	}
	for _, u := range compactionUsage {
		add(u)
	}
	if !hasUsage {
		return &protocol.UsageData{Source: "unavailable"}, ""
	}
	if providerReported {
		agg.Source = "provider"
	} else {
		agg.Source = "unavailable"
	}
	if costSet {
		formatted := catalog.FormatCost(cost)
		agg.CostUSD = &formatted
		return agg, formatted
	}
	return agg, ""
}
