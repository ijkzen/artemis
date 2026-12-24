package tool_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/tool"
)

// fakeSubagentStarter records spawns and returns one scripted outcome.
type fakeSubagentStarter struct {
	requests   []tool.SubagentRequest
	outcome    *tool.SubagentOutcome
	err        error
	resolveErr error
	resolved   []string
}

func (f *fakeSubagentStarter) StartSubagent(_ context.Context, req tool.SubagentRequest) (*tool.SubagentOutcome, error) {
	f.requests = append(f.requests, req)
	return f.outcome, f.err
}

func (f *fakeSubagentStarter) ResolveSubagentAgent(_ context.Context, _ string, agentID string) (string, error) {
	f.resolved = append(f.resolved, agentID)
	if f.resolveErr != nil {
		return "", f.resolveErr
	}
	return agentID, nil
}

func subagentEnv(starter tool.SubagentStarter) *tool.Env {
	return &tool.Env{
		SessionID:   "ses_01a2459a-6a19-79c8-b568-cdece294fe2a",
		WorkspaceID: "ws_01a2459a-6a19-79c8-b568-cdece294fe2a",
		AgentID:     "build",
		Subagents:   starter,
	}
}

func TestSubagentForegroundReturnsTheChildResult(t *testing.T) {
	t.Parallel()

	gate := &fakeGate{}
	runtime := tool.NewRuntime(tool.Options{Gate: gate})
	starter := &fakeSubagentStarter{outcome: &tool.SubagentOutcome{
		SessionID: "ses_child",
		State:     tool.SubagentStateCompleted,
		Text:      "Found three call sites.\n",
	}}
	result, failure := executeTool(t, runtime, subagentEnv(starter), "subagent",
		`{"agent":"general","description":"find call sites","prompt":"Search for the function and report every caller."}`)
	if failure != nil {
		t.Fatalf("subagent failed: %+v", failure)
	}
	if len(starter.requests) != 1 {
		t.Fatalf("requests = %+v, want one spawn", starter.requests)
	}
	request := starter.requests[0]
	if request.ParentSessionID != "ses_01a2459a-6a19-79c8-b568-cdece294fe2a" ||
		request.Description != "find call sites" || request.Background ||
		request.Prompt != "Search for the function and report every caller." {
		t.Errorf("request = %+v", request)
	}
	text := resultText(t, result)
	if !strings.HasPrefix(text, `<subagent id="ses_child" state="completed" description="find call sites">`) {
		t.Errorf("result = %q, want the subagent block", text)
	}
	if !strings.Contains(text, "Found three call sites.") || !strings.HasSuffix(text, "</subagent>\n") {
		t.Errorf("result = %q, want the child text inside the block", text)
	}
	var metadata struct {
		SessionID   string `json:"sessionID"`
		State       string `json:"state"`
		Background  bool   `json:"background"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(result.Metadata, &metadata); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if metadata.SessionID != "ses_child" || metadata.State != "completed" ||
		metadata.Background || metadata.Description != "find call sites" {
		t.Errorf("metadata = %+v", metadata)
	}
	if len(gate.requests) != 1 {
		t.Fatalf("gate requests = %+v, want one", gate.requests)
	}
	check := gate.requests[0].Checks[0]
	if check.Action != permission.ActionSubagent || check.Resource != "general" {
		t.Errorf("check = %+v, want subagent:general (the selected agent, not the parent build)", check)
	}
	if gate.requests[0].Tool != "subagent" {
		t.Errorf("gate tool = %q, want subagent", gate.requests[0].Tool)
	}
}

func TestSubagentBackgroundStartsWithoutWaiting(t *testing.T) {
	t.Parallel()

	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	starter := &fakeSubagentStarter{outcome: &tool.SubagentOutcome{
		SessionID: "ses_child", State: tool.SubagentStateStarted,
	}}
	result, failure := executeTool(t, runtime, subagentEnv(starter), "subagent",
		`{"agent":"general","description":"long task","prompt":"Run the whole suite and report.","background":true}`)
	if failure != nil {
		t.Fatalf("subagent failed: %+v", failure)
	}
	if !starter.requests[0].Background {
		t.Errorf("request = %+v, want a background spawn", starter.requests[0])
	}
	text := resultText(t, result)
	if !strings.Contains(text, `state="started"`) || !strings.Contains(text, "running in the background") {
		t.Errorf("result = %q, want the background acknowledgement", text)
	}
}

func TestSubagentReportsFailedAndInterruptedChildren(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		outcome *tool.SubagentOutcome
		want    []string
	}{
		{
			name: "failed",
			outcome: &tool.SubagentOutcome{
				SessionID: "ses_child", State: tool.SubagentStateFailed,
				Text: "partial work\n", Code: "provider_error", Message: "the provider failed\n",
			},
			want: []string{`state="failed"`, "partial work", "The subagent failed: provider_error: the provider failed"},
		},
		{
			name: "interrupted",
			outcome: &tool.SubagentOutcome{
				SessionID: "ses_child", State: tool.SubagentStateInterrupted,
				Text: "", Message: "user",
			},
			want: []string{`state="interrupted"`, "without a final message", "The subagent was interrupted (user)."},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
			result, failure := executeTool(t, runtime, subagentEnv(&fakeSubagentStarter{outcome: tc.outcome}),
				"subagent", `{"agent":"general","description":"task","prompt":"do it"}`)
			if failure != nil {
				t.Fatalf("subagent failed: %+v", failure)
			}
			text := resultText(t, result)
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Errorf("result = %q, want %q", text, want)
				}
			}
		})
	}
}

func TestSubagentResultIsBounded(t *testing.T) {
	t.Parallel()

	var text strings.Builder
	for i := 0; i < 3000; i++ {
		text.WriteString("line\n")
	}
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	result, failure := executeTool(t, runtime,
		subagentEnv(&fakeSubagentStarter{outcome: &tool.SubagentOutcome{
			SessionID: "ses_child", State: tool.SubagentStateCompleted, Text: text.String(),
		}}), "subagent", `{"agent":"general","description":"big","prompt":"print a lot"}`)
	if failure != nil {
		t.Fatalf("subagent failed: %+v", failure)
	}
	got := resultText(t, result)
	if !strings.Contains(got, "[showing lines 1-2000 of 3000; the full result is in the child session]") {
		t.Errorf("result lacks the subagent truncation marker: %q", got[len(got)-200:])
	}
}

func TestSubagentBoundedResultSpillsToToolOutput(t *testing.T) {
	t.Parallel()

	var text strings.Builder
	for i := 0; i < 3000; i++ {
		text.WriteString("line\n")
	}
	outputDir := t.TempDir()
	env := subagentEnv(&fakeSubagentStarter{outcome: &tool.SubagentOutcome{
		SessionID: "ses_child", State: tool.SubagentStateCompleted, Text: text.String(),
	}})
	env.ToolOutputDir = outputDir
	env.CallID = "call_test"
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	result, failure := executeTool(t, runtime, env, "subagent", `{"agent":"general","description":"big","prompt":"print a lot"}`)
	if failure != nil {
		t.Fatalf("subagent failed: %+v", failure)
	}
	outputPath := filepath.Join(outputDir, "call_1")
	if got := resultText(t, result); !strings.Contains(got, "full output saved to "+outputPath) {
		t.Errorf("result = %q, want the tool-output path", got[len(got)-200:])
	}
	spilled, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("read spilled output: %v", err)
	}
	if got := strings.Count(string(spilled), "line\n"); got < 2999 || got > 3000 {
		t.Errorf("spilled output has %d lines, want 3000", got)
	}
}

func TestSubagentEscapesTheDescription(t *testing.T) {
	t.Parallel()

	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	result, failure := executeTool(t, runtime,
		subagentEnv(&fakeSubagentStarter{outcome: &tool.SubagentOutcome{
			SessionID: "ses_child", State: tool.SubagentStateCompleted, Text: "ok",
		}}), "subagent", `{"agent":"general","description":"a \"quoted\" <tag>\nnext","prompt":"go"}`)
	if failure != nil {
		t.Fatalf("subagent failed: %+v", failure)
	}
	if got := resultText(t, result); !strings.Contains(got, `description="a &quot;quoted&quot; &lt;tag&gt; next"`) {
		t.Errorf("result = %q, want the escaped description", got)
	}
}

func TestSubagentRejectsInvalidInput(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		input string
	}{
		{name: "missing description", input: `{"prompt":"go"}`},
		{name: "missing prompt", input: `{"agent":"general","description":"task"}`},
		{name: "blank prompt", input: `{"agent":"general","description":"task","prompt":"  "}`},
		{name: "missing agent", input: `{"description":"task","prompt":"go"}`},
		{name: "unknown field", input: `{"agent":"general","description":"task","prompt":"go","extra":true}`},
		{name: "trailing data", input: `{"agent":"general","description":"task","prompt":"go"} {}`},
		{name: "long description", input: `{"agent":"general","description":"` + strings.Repeat("x", 121) + `","prompt":"go"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
			_, failure := executeTool(t, runtime, subagentEnv(&fakeSubagentStarter{}), "subagent", tc.input)
			if failure == nil || failure.Type != "invalid_tool_input" {
				t.Fatalf("failure = %+v, want invalid_tool_input", failure)
			}
		})
	}
}

func TestSubagentLimitFailureKeepsItsType(t *testing.T) {
	t.Parallel()

	cases := []struct {
		failureType string
		message     string
	}{
		{failureType: "depth_exceeded", message: "A subagent cannot start another subagent."},
		{failureType: "fanout_exceeded", message: "Too many active subagents."},
	}
	for _, tc := range cases {
		t.Run(tc.failureType, func(t *testing.T) {
			t.Parallel()
			runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
			_, failure := executeTool(t, runtime, subagentEnv(&fakeSubagentStarter{
				err: &tool.Error{Type: tc.failureType, Message: tc.message},
			}), "subagent", `{"agent":"general","description":"task","prompt":"go"}`)
			if failure == nil || failure.Type != tc.failureType {
				t.Fatalf("failure = %+v, want %s", failure, tc.failureType)
			}
			if failure.Content[0].Text != tc.message {
				t.Errorf("content = %q, want %q", failure.Content[0].Text, tc.message)
			}
		})
	}
}

func TestSubagentWithoutARunnerFailsClosed(t *testing.T) {
	t.Parallel()

	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	env := subagentEnv(nil)
	_, failure := executeTool(t, runtime, env, "subagent", `{"agent":"general","description":"task","prompt":"go"}`)
	if failure == nil || failure.Type != "internal_error" {
		t.Fatalf("failure = %+v, want internal_error", failure)
	}
}

func TestSubagentPropagatesCancellation(t *testing.T) {
	t.Parallel()

	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	starter := &fakeSubagentStarter{err: context.Canceled}
	_, failure := executeTool(t, runtime, subagentEnv(starter), "subagent",
		`{"agent":"general","description":"task","prompt":"go"}`)
	if failure == nil || failure.Type != "aborted" {
		t.Fatalf("failure = %+v, want aborted", failure)
	}
}

// TestSubagentAcceptsAModelOverride proves the strict input carries an
// optional model reference to the starter.
func TestSubagentAcceptsAModelOverride(t *testing.T) {
	t.Parallel()

	starter := &fakeSubagentStarter{outcome: &tool.SubagentOutcome{
		SessionID: "ses_child", State: tool.SubagentStateCompleted,
	}}
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	_, failure := executeTool(t, runtime, subagentEnv(starter), "subagent",
		`{"agent":"general","description":"fast task","prompt":"do it","model":"p/child#fast"}`)
	if failure != nil {
		t.Fatalf("subagent failed: %+v", failure)
	}
	if len(starter.requests) != 1 || starter.requests[0].Model != "p/child#fast" {
		t.Errorf("requests = %+v, want the model override", starter.requests)
	}
}

// TestSubagentInputCarriesAgentAndSessionAndChecksSelectedResource protects the
// V2 selection and continuation fields from being dropped or checked against
// the parent profile.
func TestSubagentInputCarriesAgentAndSessionAndChecksSelectedResource(t *testing.T) {
	t.Parallel()

	gate := &fakeGate{}
	runtime := tool.NewRuntime(tool.Options{Gate: gate})
	starter := &fakeSubagentStarter{outcome: &tool.SubagentOutcome{
		SessionID: "ses_existing", State: tool.SubagentStateStarted,
	}}
	env := subagentEnv(starter)
	env.AgentID = "build"
	result, failure := executeTool(t, runtime, env, "subagent",
		`{"agent":"explore","sessionID":"ses_existing","description":"continue","prompt":"keep digging","background":true}`)
	if failure != nil {
		t.Fatalf("subagent failed: %+v", failure)
	}
	if len(starter.requests) != 1 || len(starter.resolved) != 1 || starter.resolved[0] != "explore" {
		t.Fatalf("requests = %+v, resolved = %v", starter.requests, starter.resolved)
	}
	request := starter.requests[0]
	if request.Agent != "explore" || request.SessionID != "ses_existing" || !request.Background ||
		request.Description != "continue" || request.Prompt != "keep digging" {
		t.Errorf("request = %+v", request)
	}
	if len(gate.requests) != 1 || gate.requests[0].Checks[0].Resource != "explore" {
		t.Fatalf("gate requests = %+v, want subagent resource explore", gate.requests)
	}
	if !strings.Contains(resultText(t, result), `state="started"`) {
		t.Errorf("background result = %q, want started block", resultText(t, result))
	}

	var schema map[string]any
	defs := runtime.Definitions()
	for _, def := range defs {
		if def.Name == "subagent" {
			if err := json.Unmarshal(def.InputSchema, &schema); err != nil {
				t.Fatal(err)
			}
		}
	}
	props := schema["properties"].(map[string]any)
	if props["agent"] == nil || props["sessionID"] == nil {
		t.Errorf("schema properties = %v, want agent and sessionID", props)
	}
	required := schema["required"].([]any)
	foundAgent := false
	for _, entry := range required {
		if entry == "agent" {
			foundAgent = true
		}
	}
	if !foundAgent {
		t.Errorf("required = %v, want agent", required)
	}
}

// TestSubagentAgentValidationRunsBeforePermission proves an unknown or primary
// profile rejected by the resolver never reaches the permission gate.
func TestSubagentAgentValidationRunsBeforePermission(t *testing.T) {
	t.Parallel()

	gate := &fakeGate{}
	runtime := tool.NewRuntime(tool.Options{Gate: gate})
	starter := &fakeSubagentStarter{
		resolveErr: &tool.Error{Type: "unknown_agent", Message: "Unknown agent: missing"},
	}
	_, failure := executeTool(t, runtime, subagentEnv(starter), "subagent",
		`{"agent":"missing","description":"task","prompt":"go"}`)
	if failure == nil || failure.Type != "unknown_agent" {
		t.Fatalf("failure = %+v, want unknown_agent", failure)
	}
	if len(gate.requests) != 0 || len(starter.requests) != 0 {
		t.Errorf("gate = %d requests, starter = %d calls; want neither", len(gate.requests), len(starter.requests))
	}
}
