package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/telemetry"
	"github.com/ijkzen/artemis/protocol"
)

// All tests in this file run sequentially (no t.Parallel) and call runHeadless
// synchronously because captureStdout redirects the process-wide os.Stdout.

// Invariant: artemisd run executes a real tool call in --workdir, applies the
// requested provider/model#variant settings on the upstream wire request, and
// reports outcome succeeded with exit code 0 without human approval.
func TestHeadlessRunWritesWorkspaceFileAndAppliesVariant(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	calls := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		mu.Lock()
		bodies = append(bodies, body)
		callIndex := calls
		calls++
		mu.Unlock()

		if callIndex == 0 {
			writeSSEChunks(t, w, []map[string]any{
				{"id": "c1", "object": "chat.completion.chunk", "created": 1, "model": "wire-model", "choices": []any{
					map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{
						map[string]any{"index": 0, "id": "call_w", "type": "function", "function": map[string]any{
							"name": "write", "arguments": `{"path":"result.txt","content":"benchmark payload"}`,
						}},
					}}, "finish_reason": nil},
				}},
				{"id": "c1", "object": "chat.completion.chunk", "created": 1, "model": "wire-model", "choices": []any{
					map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"},
				}, "usage": map[string]any{"prompt_tokens": 30, "completion_tokens": 12, "total_tokens": 42}},
			})
			return
		}
		writeSSEChunks(t, w, textChunks("Created result.txt"))
	}))
	defer srv.Close()

	workdir := t.TempDir()
	stateDir := t.TempDir()
	cfgPath := writeHeadlessConfig(t, srv.URL+"/v1")

	code, out := captureStdout(t, func() int {
		return runHeadless([]string{
			"--workdir", workdir,
			"--state-dir", stateDir,
			"--config", cfgPath,
			"--model", "localtest/wire-model#max",
			"--prompt", "Write the payload file.",
			"--json",
		})
	})

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stdout=%s", code, out)
	}
	var report headlessReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("decode JSON report: %v; raw=%s", err, out)
	}
	if report.Outcome != "succeeded" {
		t.Fatalf("outcome = %q (code=%s detail=%s err=%s), want succeeded", report.Outcome, report.Code, report.Detail, report.Error)
	}
	if !strings.Contains(report.Text, "Created result.txt") {
		t.Errorf("report text = %q, want final assistant text", report.Text)
	}
	assertHeadlessTimingConserved(t, report.Timing)
	if report.Timing.TotalMS > report.DurationMS {
		t.Errorf("execution trace totalMs = %d exceeds full command durationMs = %d", report.Timing.TotalMS, report.DurationMS)
	}
	if report.ExecutionID == "" || !strings.Contains(report.ResolvedModel, "wire-model") {
		t.Errorf("executionID/resolvedModel = %q/%q, want non-empty execution and resolved model", report.ExecutionID, report.ResolvedModel)
	}
	if report.Model != "localtest/wire-model#max" {
		t.Errorf("legacy model field changed semantics: got %q, want original --model flag value", report.Model)
	}

	// Independent ground truth from upstream HTTP requests (includes any
	// harness verify-edit follow-up step): every upstream call produced one
	// step, one logical call, and one physical attempt with zero retries.
	mu.Lock()
	upstreamCalls := len(bodies)
	mu.Unlock()
	if upstreamCalls < 2 {
		t.Fatalf("upstream requests = %d, want at least 2 (tool call roundtrip)", upstreamCalls)
	}
	if report.Steps != upstreamCalls || report.ModelCalls != upstreamCalls || report.ModelAttempts != upstreamCalls {
		t.Errorf("steps/modelCalls/modelAttempts = %d/%d/%d, want all equal to upstream HTTP requests %d",
			report.Steps, report.ModelCalls, report.ModelAttempts, upstreamCalls)
	}
	if report.ToolCalls != 1 || report.ToolFailures != 0 || report.Retries != 0 || report.Continuations != 0 || report.Compactions != 0 {
		t.Errorf("unexpected tool/retry/compaction counts: %+v", report)
	}
	assertHeadlessAttemptIdentity(t, report)
	// Call 0 reports 30/12 tokens; every later text call reports 20/5 tokens.
	wantInput := 30 + 20*(upstreamCalls-1)
	wantOutput := 12 + 5*(upstreamCalls-1)
	if report.Usage == nil || report.Usage.InputTokens != int64(wantInput) || report.Usage.OutputTokens != int64(wantOutput) {
		t.Errorf("aggregated usage = %+v, want input=%d output=%d summed once per completed message", report.Usage, wantInput, wantOutput)
	}
	assertHeadlessJSONKeys(t, out)
	if report.CostUSD == "" || report.Usage == nil || report.Usage.CostUSD == nil {
		t.Errorf("catalog-priced costUSD missing on report with cost config: costUSD=%q usage=%+v", report.CostUSD, report.Usage)
	}

	data, err := os.ReadFile(filepath.Join(workdir, "result.txt"))
	if err != nil {
		t.Fatalf("read tool output file: %v", err)
	}
	if string(data) != "benchmark payload" {
		t.Errorf("result.txt = %q, want %q", string(data), "benchmark payload")
	}

	mu.Lock()
	defer mu.Unlock()
	for i, body := range bodies {
		if body["model"] != "wire-model" {
			t.Errorf("request %d model = %v, want wire-model", i, body["model"])
		}
		if body["reasoning_effort"] != "max" {
			t.Errorf("request %d reasoning_effort = %v, want max from #max variant", i, body["reasoning_effort"])
		}
	}
}

// Invariant: a question tool call during `artemisd run` can neither block
// forever on a dialog nor interrupt the turn as a user decline.
func TestHeadlessRunQuestionCallCannotBlockOrInterruptTurn(t *testing.T) {
	calls := 0
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		idx := calls
		calls++
		mu.Unlock()
		if idx == 0 {
			writeSSEChunks(t, w, []map[string]any{
				{"id": "c1", "object": "chat.completion.chunk", "created": 1, "model": "wire-model", "choices": []any{
					map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{
						map[string]any{"index": 0, "id": "call_q", "type": "function", "function": map[string]any{
							"name":      "question",
							"arguments": `{"questions":[{"header":"Choice","question":"Which?","options":[{"label":"A"},{"label":"B"}]}]}`,
						}},
					}}, "finish_reason": nil},
				}},
				{"id": "c1", "object": "chat.completion.chunk", "created": 1, "model": "wire-model", "choices": []any{
					map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"},
				}},
			})
			return
		}
		writeSSEChunks(t, w, textChunks("Proceeded without human input"))
	}))
	defer srv.Close()

	workdir := t.TempDir()
	stateDir := t.TempDir()
	cfgPath := writeHeadlessConfig(t, srv.URL+"/v1")

	code, out := captureStdout(t, func() int {
		return runHeadless([]string{
			"--workdir", workdir,
			"--state-dir", stateDir,
			"--config", cfgPath,
			"--model", "localtest/wire-model#max",
			"--prompt", "Ask a question if needed, then finish.",
			"--json",
		})
	})

	if code != 0 {
		t.Fatalf("exit = %d, want 0; out=%s", code, out)
	}
	var report headlessReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("decode report: %v", err)
	}
	if report.Outcome != "succeeded" {
		t.Fatalf("outcome = %q (code=%s detail=%s), want succeeded", report.Outcome, report.Code, report.Detail)
	}
}

// Invariant: when the provider rejects the request and the turn ends failed,
// artemisd run exits 1 and still emits the structured outcome for logs.
func TestHeadlessRunFailedModelTurnReturnsExitOne(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"model rejected","type":"invalid_request_error","code":"model_not_found"}}`)
	}))
	defer srv.Close()

	workdir := t.TempDir()
	stateDir := t.TempDir()
	cfgPath := writeHeadlessConfig(t, srv.URL+"/v1")

	code, out := captureStdout(t, func() int {
		return runHeadless([]string{
			"--workdir", workdir,
			"--state-dir", stateDir,
			"--config", cfgPath,
			"--model", "localtest/wire-model#max",
			"--prompt", "Run something.",
			"--json",
		})
	})

	if code != headlessExitTurnFailed {
		t.Fatalf("exit code = %d, want %d; out=%s", code, headlessExitTurnFailed, out)
	}
	var report headlessReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("decode report: %v; raw=%s", err, out)
	}
	if report.Outcome != "failed" {
		t.Errorf("report outcome = %q, want failed (%+v)", report.Outcome, report)
	}
	if report.Steps != 1 || report.ModelCalls != 1 || report.ModelAttempts != 1 || report.Retries != 0 {
		t.Errorf("failed turn steps/calls/attempts/retries = %d/%d/%d/%d, want 1/1/1/0 (400 is not retryable)", report.Steps, report.ModelCalls, report.ModelAttempts, report.Retries)
	}
	if report.ExecutionID == "" || report.Model != "localtest/wire-model#max" || report.ResolvedModel == "" {
		t.Errorf("failed report legacy/new model & execution IDs unexpected: model=%q resolved=%q execID=%q", report.Model, report.ResolvedModel, report.ExecutionID)
	}
	assertHeadlessTimingConserved(t, report.Timing)
	assertHeadlessAttemptIdentity(t, report)
	assertHeadlessJSONKeys(t, out)
}

// Invariant: invalid flag combinations are rejected with usage exit code 2
// before any daemon or state directory is opened.
func TestHeadlessRunFlagValidation(t *testing.T) {
	cases := [][]string{
		{},
		{"--prompt", "a", "--prompt-file", "b"},
		{"--prompt", "   "},
		{"--prompt-file", filepath.Join(t.TempDir(), "missing.txt")},
		{"--prompt", "ok", "--workdir", filepath.Join(t.TempDir(), "missing-dir")},
		{"--prompt", "ok", "--log-level", "not-a-level"},
		{"--prompt", "ok", "extra-positional"},
	}
	for i, args := range cases {
		code, _ := captureStdout(t, func() int { return runHeadless(args) })
		if code != headlessExitUsage {
			t.Errorf("case %d (%v) exit = %d, want %d", i, args, code, headlessExitUsage)
		}
	}
}

func writeHeadlessConfig(t *testing.T, baseURL string) string {
	t.Helper()
	cfg := fmt.Sprintf(`{
  "providers": {
    "localtest": {
      "protocol": "openai-chat",
      "baseURL": %q,
      "auth": {"type": "none"},
      "models": {
        "wire-model": {
          "modelID": "wire-model",
          "tools": true,
          "limit": {"context": 200000, "output": 32000},
          "cost": {"input": 1, "output": 2},
          "variants": [{"id": "max", "settings": {"reasoningEffort": "max"}}]
        }
      }
    }
  }
}`, baseURL)
	path := filepath.Join(t.TempDir(), "artemis.jsonc")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeSSEChunks(t *testing.T, w http.ResponseWriter, chunks []map[string]any) {
	t.Helper()
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	for _, chunk := range chunks {
		raw, err := json.Marshal(chunk)
		if err != nil {
			t.Errorf("marshal SSE chunk: %v", err)
			return
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
			return
		}
	}
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
}

func textChunks(text string) []map[string]any {
	return []map[string]any{
		{"id": "c1", "object": "chat.completion.chunk", "created": 1, "model": "wire-model", "choices": []any{
			map[string]any{"index": 0, "delta": map[string]any{"content": text}, "finish_reason": nil},
		}},
		{"id": "c1", "object": "chat.completion.chunk", "created": 1, "model": "wire-model", "choices": []any{
			map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"},
		}, "usage": map[string]any{"prompt_tokens": 20, "completion_tokens": 5, "total_tokens": 25}},
	}
}

func assertHeadlessTimingConserved(t *testing.T, tm headlessTiming) {
	t.Helper()
	vals := []int64{tm.TotalMS, tm.QueueMS, tm.ContextBuildMS, tm.CompactionMS, tm.ModelMS, tm.ToolMS, tm.RetryBackoffMS, tm.UnaccountedMS}
	for i, v := range vals {
		if v < 0 {
			t.Fatalf("timing field index %d negative in %+v", i, tm)
		}
	}
	sum := tm.QueueMS + tm.ContextBuildMS + tm.CompactionMS + tm.ModelMS + tm.ToolMS + tm.RetryBackoffMS + tm.UnaccountedMS
	if sum != tm.TotalMS {
		t.Errorf("timing sum = %d, want totalMs %d (%+v)", sum, tm.TotalMS, tm)
	}
}

func assertHeadlessAttemptIdentity(t *testing.T, r headlessReport) {
	t.Helper()
	if !r.TraceFound {
		t.Errorf("TraceFound is false on normal runHeadless path: model counters degraded (%+v)", r)
		return
	}
	want := r.ModelCalls + r.Retries + r.Continuations + r.RepetitionResends + r.OverflowCompactions
	if r.ModelAttempts != want {
		t.Errorf("modelAttempts identity failed: modelAttempts=%d, want modelCalls+retries+continuations+repetition+overflow = %d (%+v)", r.ModelAttempts, want, r)
	}
}

func assertHeadlessJSONKeys(t *testing.T, raw string) {
	t.Helper()
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &top); err != nil {
		t.Fatalf("unmarshal raw report JSON: %v", err)
	}
	for _, key := range []string{
		"outcome", "sessionID", "durationMs", // legacy keys always present
		"steps", "modelCalls", "modelAttempts", "compactions", "compactionModelAttempts",
		"toolCalls", "toolFailures", "retries", "continuations", "repetitionResends", "overflowCompactions",
		"timing", "traceFound",
	} {
		if _, ok := top[key]; !ok {
			t.Errorf("raw JSON report missing always-present key %q: %s", key, raw)
		}
	}
	var timing map[string]json.RawMessage
	if err := json.Unmarshal(top["timing"], &timing); err != nil {
		t.Fatalf("decode timing object: %v", err)
	}
	for _, key := range []string{
		"totalMs", "queueMs", "contextBuildMs", "compactionMs", "modelMs", "toolMs", "retryBackoffMs", "unaccountedMs",
	} {
		if _, ok := timing[key]; !ok {
			t.Errorf("timing JSON missing key %q", key)
		}
	}
}

// Usage aggregation sums token counts once per completed message plus each
// compaction's usage once, and sums cost decimals into one costUSD string.
// Missing root trace sets TraceFound=false explicitly and falls back to
// durable timestamps in UnaccountedMS while preserving conservation.
func TestHeadlessSpanFallbackSetsTraceFoundFalse(t *testing.T) {
	rep := &headlessReport{Steps: 2, ToolCalls: 1}
	applySpanObservability(rep, nil, telemetry.SpanRecord{}, false, 100, 180)
	if rep.TraceFound {
		t.Error("TraceFound = true with rootFound=false, want false")
	}
	if rep.Timing.TotalMS != 80 || rep.Timing.UnaccountedMS != 80 {
		t.Errorf("fallback timing = %+v, want TotalMS=80 UnaccountedMS=80", rep.Timing)
	}
	assertHeadlessTimingConserved(t, rep.Timing)
	if rep.Steps != 2 || rep.ToolCalls != 1 {
		t.Errorf("durable counters clobbered in fallback: %+v", rep)
	}
}

func TestSumHeadlessUsageDeduplicatesAndSumsCost(t *testing.T) {
	c1, c2 := "0.000050", "0.000034"
	compCost := "0.000001"
	messageUsage := map[string]*protocol.UsageData{
		"msg1":          {InputTokens: 30, OutputTokens: 12, TotalTokens: 42, CostUSD: &c1, Source: "provider"},
		"msg2":          {InputTokens: 20, OutputTokens: 5, TotalTokens: 25, CostUSD: &c2, Source: "provider"},
		"msg3-no-usage": nil,
	}
	compactionUsage := map[string]*protocol.UsageData{
		"comp1": {InputTokens: 10, OutputTokens: 2, TotalTokens: 12, CostUSD: &compCost, Source: "provider"},
	}
	got, cost := sumHeadlessUsage(messageUsage, compactionUsage)
	if got.InputTokens != 60 || got.OutputTokens != 19 || got.TotalTokens != 79 {
		t.Errorf("aggregated tokens = in:%d out:%d total:%d, want 60/19/79", got.InputTokens, got.OutputTokens, got.TotalTokens)
	}
	if got.Source != "provider" {
		t.Errorf("usage source = %q, want provider", got.Source)
	}
	if cost != "0.000085" || got.CostUSD == nil || *got.CostUSD != cost {
		t.Errorf("summed cost = %q (usage.CostUSD=%v), want 0.000085", cost, got.CostUSD)
	}

	empty, emptyCost := sumHeadlessUsage(map[string]*protocol.UsageData{"m": nil}, nil)
	if empty == nil || empty.Source != "unavailable" || emptyCost != "" {
		t.Errorf("no-usage aggregate = %+v cost=%q, want Source=unavailable and empty cost", empty, emptyCost)
	}
}
