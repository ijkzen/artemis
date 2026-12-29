package telemetry

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Metric names use OpenTelemetry-style dotted names internally and render to
// Prometheus text names (underscores, _seconds for durations, _total for
// counters). Labels are never accepted verbatim: each metric declares its label
// keys and every positional value passes through a prebuilt enum normalizer, so
// high-cardinality IDs or unexpected strings collapse to "other" (ZCode
// allowMetricAttributes, strengthened with value allowlists).
type metricKind uint8

const (
	kindDuration metricKind = iota
	kindCount
	kindAttempts
)

type labelSpec struct {
	key       string
	normalize func(string) string
}

type metricSpec struct {
	name     string
	promBase string
	help     string
	kind     metricKind
	labels   []labelSpec
	bounds   []float64
	self     bool // always tracked even when business metrics are disabled
}

var defaultDurationBounds = []float64{
	0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60,
}

var attemptCountBounds = []float64{1, 2, 3, 5, 10, 20}

var providerAndRuntimeCodes = []string{
	"none",
	"provider_unavailable", "rate_limited", "provider_error", "provider_auth",
	"invalid_request", "context_overflow", "payload_too_large", "policy_denied",
	"quota_exceeded", "unsupported", "incomplete_stream", "model_repetition_loop",
	"internal_error", "panic", "inactivity", "compaction_failed", "compaction.failed",
	"compaction.interrupted", "nothing_to_compact", "resume_exhausted", "budget_exceeded",
}

var (
	outcomeNormalizer         = enumNormalizer("succeeded", "failed", "interrupted", "skipped", "aborted", "abandoned", "outcome_unknown")
	modelRoleNormalizer       = enumNormalizer("primary", "compaction")
	triggerNormalizer         = enumNormalizer("auto", "manual", "overflow")
	errorCodeNormalizer       = enumNormalizer(providerAndRuntimeCodes...)
	errorTypeNormalizer       = enumNormalizer("aborted", "internal_error", "permission_denied", "permission_rejected", "policy_denied", "tool_error", "unknown_tool", "invalid_tool_input", "outcome_unknown")
	interruptReasonNormalizer = enumNormalizer("user", "shutdown", "superseded", "inactivity", "server_restarted")
	finishReasonNormalizer    = enumNormalizer("stop", "tool_calls", "tool-call", "length", "max_tokens", "content_filter", "end_turn", "stop_sequence", "pause_turn", "error")
	causeNormalizer           = enumNormalizer("initial", "retry", "continuation", "repetition_resend", "overflow_compaction", "summary", "nudge", "shrink", "text_fallback")
	tokenTypeNormalizer       = enumNormalizer("input", "output", "reasoning", "cache_read", "cache_write")
	dropReasonNormalizer      = enumNormalizer("capacity", "queue_full")
	genAIOperationNormalizer  = enumNormalizer("invoke_agent", "chat", "execute_tool", "compaction")

	requestKindNormalizer     = enumNormalizer("primary", "compaction", "title", "generate")
	admissionQueueOutcome     = enumNormalizer("granted", "aborted")
	admissionAttemptOutcome   = enumNormalizer("succeeded", "throttled", "failed_transient", "ended")
	budgetDimensionNormalizer = enumNormalizer("steps", "tokens", "cost_usd", "wall_clock")

	outcomeLabel = labelSpec{key: "outcome", normalize: normalizeOutcome}
	roleLabel    = labelSpec{key: "model_role", normalize: normalizeModelRole}
	triggerLabel = labelSpec{key: "trigger", normalize: normalizeTrigger}
	toolLabel    = labelSpec{key: "tool_kind", normalize: normalizeToolKind}
)

var metricSpecs = []metricSpec{
	durationMetric("artemis.agent.turn.duration", "Execution actor lifetime duration.", outcomeLabel),
	durationMetric("artemis.agent.context_build.duration", "Context build span duration.", outcomeLabel),
	durationMetric("artemis.agent.compaction.duration", "Compaction execution duration.", triggerLabel, outcomeLabel),
	durationMetric("artemis.model.call.duration", "Logical model call duration.", roleLabel, outcomeLabel),
	durationMetric("artemis.model.attempt.duration", "Physical provider request duration.", roleLabel, outcomeLabel, labelSpec{key: "error_code", normalize: normalizeErrorCodeLabel}),
	durationMetric("artemis.tool.execution.duration", "Tool call lifecycle duration.", toolLabel, outcomeLabel),
	durationMetric("artemis.agent.snapshot_capture.duration", "Snapshot capture or diff duration.", outcomeLabel),
	durationMetric("artemis.agent.event_append.duration", "Durable event append transaction duration.", outcomeLabel),
	durationMetric("artemis.model.attempt.ttft", "Time from physical attempt start to first non-empty text or reasoning delta.", roleLabel),
	durationMetric("artemis.model.attempt.time_to_first_provider_event", "Time from physical attempt start to first provider stream event.", roleLabel),
	durationMetric("artemis.model.attempt.time_to_first_text", "Time from physical attempt start to first non-empty text delta.", roleLabel),
	durationMetric("artemis.model.attempt.stream_max_idle", "Maximum idle gap during stream (initial response wait included).", roleLabel),
	durationMetric("artemis.tool.permission.duration", "Time spent inside permission Gate.Authorize (policy evaluation plus any pending ask).", toolLabel),
	durationMetric("artemis.tool.cleanup.duration", "Time spent joining started tools during step cleanup.", outcomeLabel),
	durationMetric("artemis.model.retry.backoff.duration", "Retry backoff sleep duration.", roleLabel),
	durationMetric("artemis.agent.context_load.duration", "One loadConversation full snapshot load duration."),
	durationMetric("artemis.provider.admission.queue_wait.duration", "Strict provider admission queue wait duration before a stream permit is granted (or aborted while queued).",
		labelSpec{key: "outcome", normalize: admissionQueueOutcome}),
	counterMetric("artemis.provider.admission.attempts", "Physical provider model attempts by request kind and admission-controller settle signal.", false,
		labelSpec{key: "request_kind", normalize: requestKindNormalizer},
		labelSpec{key: "outcome", normalize: admissionAttemptOutcome}),
	counterMetric("artemis.agent.budget.exceeded", "Hard agent-tree budget exhaustions by tripping dimension.", false,
		labelSpec{key: "budget", normalize: budgetDimensionNormalizer}),
	{
		name: "artemis.model.call.attempts", help: "Physical provider attempts per logical model call.",
		kind: kindAttempts, labels: []labelSpec{roleLabel}, bounds: attemptCountBounds,
	},
	{
		name: "artemis.model.tokens", help: "Provider-reported token usage by token type (counted once per physical attempt).",
		kind: kindCount, labels: []labelSpec{
			{key: "token_type", normalize: tokenTypeNormalizer},
			roleLabel,
		},
	},
	counterMetric("artemis.telemetry.spans.dropped", "Span records dropped before export.", true, labelSpec{
		key: "reason", normalize: dropReasonNormalizer,
	}),
	counterMetric("artemis.telemetry.spans.abandoned", "Spans still open at recorder shutdown, closed as abandoned.", true),
	counterMetric("artemis.telemetry.export.errors", "Span exporter errors, panics, or handler panics.", true),
}

var metricIndex = func() map[string]int {
	m := make(map[string]int, len(metricSpecs))
	for i := range metricSpecs {
		m[metricSpecs[i].name] = i
	}
	return m
}()

func durationMetric(name, help string, labels ...labelSpec) metricSpec {
	return metricSpec{
		name: name, help: help, kind: kindDuration, labels: labels,
		bounds: defaultDurationBounds,
	}
}

func counterMetric(name, help string, self bool, labels ...labelSpec) metricSpec {
	return metricSpec{name: name, help: help, kind: kindCount, labels: labels, self: self}
}

func enumNormalizer(values ...string) func(string) string {
	set := make(map[string]struct{}, len(values))
	for _, v := range values {
		set[v] = struct{}{}
	}
	return func(value string) string {
		if _, ok := set[value]; ok {
			return value
		}
		return "other"
	}
}

func normalizeOutcome(value string) string         { return outcomeNormalizer(value) }
func normalizeModelRole(value string) string       { return modelRoleNormalizer(value) }
func normalizeTrigger(value string) string         { return triggerNormalizer(value) }
func normalizeErrorCode(value string) string       { return errorCodeNormalizer(value) }
func normalizeErrorType(value string) string       { return errorTypeNormalizer(value) }
func normalizeInterruptReason(value string) string { return interruptReasonNormalizer(value) }
func normalizeFinishReason(value string) string    { return finishReasonNormalizer(value) }
func normalizeCause(value string) string           { return causeNormalizer(value) }

func normalizeErrorCodeLabel(value string) string {
	if value == "" {
		return "none"
	}
	return normalizeErrorCode(value)
}

func normalizeToolKind(value string) string {
	switch value {
	case "read", "write", "edit", "patch", "glob", "grep", "shell", "todo", "question", "skill", "subagent",
		"CronCreate", "CronUpdate", "CronList", "CronDelete", "CronPauseSelf":
		return value
	}
	if strings.HasPrefix(value, "mcp") {
		return "mcp"
	}
	return "other"
}

// seriesKey is a fixed-size comparable key with no map allocation per observation.
// Normalized label values are always string constants from finite enum sets, so
// the number of distinct series is mathematically bounded.
type seriesKey struct {
	metric int
	a, b   string
	c      string
}

type histogramData struct {
	buckets []uint64 // non-cumulative per-bound counts; overflow is count - sum(buckets)
	sum     float64
	count   uint64
}

type metricsRegistry struct {
	enabled    atomic.Bool
	mu         sync.Mutex
	histograms map[seriesKey]*histogramData
	counters   map[seriesKey]uint64
}

func newMetricsRegistry(enableBusiness bool) *metricsRegistry {
	m := &metricsRegistry{
		histograms: make(map[seriesKey]*histogramData),
		counters:   make(map[seriesKey]uint64),
	}
	m.enabled.Store(enableBusiness)
	// Pre-populate self-health series so operators can scrape explicit zeros.
	m.counters[seriesKey{metric: metricIndex["artemis.telemetry.spans.dropped"], a: "capacity"}] = 0
	m.counters[seriesKey{metric: metricIndex["artemis.telemetry.spans.dropped"], a: "queue_full"}] = 0
	m.counters[seriesKey{metric: metricIndex["artemis.telemetry.spans.abandoned"]}] = 0
	m.counters[seriesKey{metric: metricIndex["artemis.telemetry.export.errors"]}] = 0
	return m
}

func (m *metricsRegistry) makeKey(metricIdx int, vals []string) seriesKey {
	spec := metricSpecs[metricIdx]
	norm := [3]string{}
	for i, ls := range spec.labels {
		if i >= 3 {
			break
		}
		v := ""
		if i < len(vals) {
			v = vals[i]
		}
		norm[i] = ls.normalize(v)
	}
	return seriesKey{metric: metricIdx, a: norm[0], b: norm[1], c: norm[2]}
}

func (m *metricsRegistry) observeDuration(name string, d time.Duration, vals ...string) {
	if m == nil || d < 0 {
		return
	}
	idx, ok := metricIndex[name]
	if !ok {
		return
	}
	spec := metricSpecs[idx]
	if spec.kind != kindDuration || !spec.self && !m.enabled.Load() {
		return
	}
	seconds := d.Seconds()
	key := m.makeKey(idx, vals)

	m.mu.Lock()
	h := m.histograms[key]
	if h == nil {
		h = &histogramData{buckets: make([]uint64, len(spec.bounds))}
		m.histograms[key] = h
	}
	for i, bound := range spec.bounds {
		if seconds <= bound {
			h.buckets[i]++
			break
		}
	}
	h.sum += seconds
	h.count++
	m.mu.Unlock()
}

func (m *metricsRegistry) observeAttempts(name string, attempts int64, vals ...string) {
	if m == nil || attempts < 0 || !m.enabled.Load() {
		return
	}
	idx, ok := metricIndex[name]
	if !ok || metricSpecs[idx].kind != kindAttempts {
		return
	}
	spec := metricSpecs[idx]
	key := m.makeKey(idx, vals)
	m.mu.Lock()
	h := m.histograms[key]
	if h == nil {
		h = &histogramData{buckets: make([]uint64, len(spec.bounds))}
		m.histograms[key] = h
	}
	v := float64(attempts)
	for i, bound := range spec.bounds {
		if v <= bound {
			h.buckets[i]++
			break
		}
	}
	h.sum += v
	h.count++
	m.mu.Unlock()
}

func (m *metricsRegistry) addCounter(name string, delta uint64, vals ...string) {
	if m == nil || delta == 0 {
		return
	}
	idx, ok := metricIndex[name]
	if !ok || metricSpecs[idx].kind != kindCount {
		return
	}
	if !metricSpecs[idx].self && !m.enabled.Load() {
		return
	}
	key := m.makeKey(idx, vals)
	m.mu.Lock()
	m.counters[key] += delta
	m.mu.Unlock()
}

func (m *metricsRegistry) incrementSelf(name string) {
	m.addCounter(name, 1)
}

func (m *metricsRegistry) snapshot() string {
	m.mu.Lock()
	defer m.mu.Unlock()

	present := make(map[int][]seriesKey)
	for k := range m.histograms {
		present[k.metric] = append(present[k.metric], k)
	}
	for k := range m.counters {
		present[k.metric] = append(present[k.metric], k)
	}

	metricIDs := make([]int, 0, len(present))
	seen := make(map[int]bool)
	for id := range present {
		spec := metricSpecs[id]
		if spec.self || m.enabled.Load() {
			metricIDs = append(metricIDs, id)
			seen[id] = true
		}
	}
	// Emit HELP/TYPE headers for every enabled metric family even with zero
	// samples so dashboards and operators see the complete declared catalog.
	for id := range metricSpecs {
		spec := metricSpecs[id]
		if (spec.self || m.enabled.Load()) && !seen[id] {
			metricIDs = append(metricIDs, id)
		}
	}
	sort.Slice(metricIDs, func(i, j int) bool {
		return metricSpecs[metricIDs[i]].promBase < metricSpecs[metricIDs[j]].promBase
	})

	var b strings.Builder
	for _, id := range metricIDs {
		spec := metricSpecs[id]
		promBase := spec.promBase
		keys := present[id]
		sort.Slice(keys, func(i, j int) bool {
			x, y := keys[i], keys[j]
			if x.a != y.a {
				return x.a < y.a
			}
			if x.b != y.b {
				return x.b < y.b
			}
			return x.c < y.c
		})
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", promBase, spec.help, promBase, promType(spec.kind))
		switch spec.kind {
		case kindCount:
			for _, k := range keys {
				fmt.Fprintf(&b, "%s%s %d\n", promBase, promLabels(spec.labels, k), m.counters[k])
			}
		case kindDuration, kindAttempts:
			for _, k := range keys {
				h := m.histograms[k]
				var cumulative uint64
				for i, bound := range spec.bounds {
					cumulative += h.buckets[i]
					fmt.Fprintf(&b, "%s_bucket%s %d\n", promBase, promBucketLabels(spec.labels, k, strconv.FormatFloat(bound, 'g', -1, 64)), cumulative)
				}
				fmt.Fprintf(&b, "%s_bucket%s %d\n", promBase, promBucketLabels(spec.labels, k, "+Inf"), h.count)
				fmt.Fprintf(&b, "%s_sum%s %s\n", promBase, promLabels(spec.labels, k), strconv.FormatFloat(h.sum, 'g', -1, 64))
				fmt.Fprintf(&b, "%s_count%s %d\n", promBase, promLabels(spec.labels, k), h.count)
			}
		}
	}
	return b.String()
}

func promType(kind metricKind) string {
	if kind == kindCount {
		return "counter"
	}
	return "histogram"
}

func promLabels(specs []labelSpec, k seriesKey) string {
	if len(specs) == 0 {
		return ""
	}
	vals := [3]string{k.a, k.b, k.c}
	var b strings.Builder
	b.WriteByte('{')
	for i, ls := range specs {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(ls.key)
		b.WriteByte('=')
		b.WriteString(strconv.Quote(vals[i]))
	}
	b.WriteByte('}')
	return b.String()
}

func promBucketLabels(specs []labelSpec, k seriesKey, le string) string {
	vals := [3]string{k.a, k.b, k.c}
	var b strings.Builder
	b.WriteByte('{')
	for i, ls := range specs {
		b.WriteString(ls.key)
		b.WriteByte('=')
		b.WriteString(strconv.Quote(vals[i]))
		b.WriteByte(',')
	}
	b.WriteString("le=")
	b.WriteString(strconv.Quote(le))
	b.WriteByte('}')
	return b.String()
}

func init() {
	for i := range metricSpecs {
		spec := &metricSpecs[i]
		base := strings.ReplaceAll(spec.name, ".", "_")
		switch spec.kind {
		case kindDuration:
			spec.promBase = base + "_seconds"
		case kindCount:
			spec.promBase = base + "_total"
		case kindAttempts:
			spec.promBase = base
		}
	}
}

// metricsHandler serves the Prometheus exposition with GET semantics only.
// Network exposure (loopback binding, browser/Host guard) belongs to daemon.
func (r *Recorder) metricsHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write([]byte(r.SnapshotMetrics()))
	})
}
