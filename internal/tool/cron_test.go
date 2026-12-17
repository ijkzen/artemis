package tool_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/automation"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

type cronHarness struct {
	store       *state.Store
	service     *automation.Service
	workspaceID string
	sessionID   string
	gate        *fakeGate
	runtime     *tool.Runtime
	env         *tool.Env
}

func newCronHarness(t *testing.T) *cronHarness {
	t.Helper()
	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	service := automation.New(store, nil, automation.Options{})
	gate := &fakeGate{}
	env, _ := newEnv(t)
	env.SessionID = session.ID
	env.WorkspaceID = workspace.ID
	env.Model = "anthropic/claude-test"
	return &cronHarness{
		store: store, service: service, workspaceID: workspace.ID, sessionID: session.ID,
		gate: gate, runtime: tool.NewRuntime(tool.Options{Gate: gate, Automations: service}), env: env,
	}
}

func (h *cronHarness) execute(t *testing.T, name, input string) (*tool.Result, *tool.Failure) {
	t.Helper()
	return h.runtime.Execute(context.Background(), h.env, tool.Call{
		ID: "call_cron", Name: name, Input: json.RawMessage(input),
	})
}

type cronToolOutput struct {
	Automation  *tool.CronAutomation  `json:"automation"`
	Automations []tool.CronAutomation `json:"automations"`
	Deleted     bool                  `json:"deleted"`
	Paused      bool                  `json:"paused"`
	ID          string                `json:"id"`
	Message     string                `json:"message"`
}

func decodeCronResult(t *testing.T, result *tool.Result) cronToolOutput {
	t.Helper()
	var out cronToolOutput
	if err := json.Unmarshal([]byte(resultText(t, result)), &out); err != nil {
		t.Fatalf("decode result %q: %v", resultText(t, result), err)
	}
	return out
}

// A CronCreate from a session binds the task to that session, inherits the
// session's model, and freezes the conversation title to the task title.
func TestCronCreateBindsSessionModelAndTitle(t *testing.T) {
	t.Parallel()
	h := newCronHarness(t)
	result, failure := h.execute(t, tool.CronCreateName,
		`{"cron":"0 9 * * *","prompt":"Summarize the changes","title":"Daily digest"}`)
	if failure != nil {
		t.Fatalf("CronCreate: %+v", failure)
	}
	out := decodeCronResult(t, result)
	if out.Automation == nil || !strings.HasPrefix(out.Automation.AutomationID, protocol.PrefixAutomation) {
		t.Fatalf("result = %+v", out)
	}
	if out.Automation.Title != "Daily digest" || out.Automation.CronExpr != "0 9 * * *" ||
		!out.Automation.Enabled || out.Automation.LifecycleStatus != state.AutomationActive ||
		!out.Automation.Recurring || out.Automation.NextRunAt == nil {
		t.Errorf("automation = %+v", out.Automation)
	}
	if out.Message != "Created automation "+out.Automation.AutomationID+"." {
		t.Errorf("message = %q", out.Message)
	}
	// The ZCode CronAutomation output shape has no `model` field.
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(result.Metadata, &raw); err != nil {
		t.Fatal(err)
	}
	rawAutomation, ok := raw["automation"]
	if !ok {
		t.Fatalf("metadata = %s", result.Metadata)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(rawAutomation, &fields); err != nil {
		t.Fatal(err)
	}
	if _, exists := fields["model"]; exists {
		t.Errorf("automation output unexpectedly carries model: %s", rawAutomation)
	}
	if len(h.gate.requests) != 1 || len(h.gate.requests[0].Checks) != 1 ||
		h.gate.requests[0].Checks[0].Action != permission.ActionAutomationCreate ||
		h.gate.requests[0].Checks[0].Resource != "*" {
		t.Errorf("permission checks = %+v", h.gate.requests)
	}
	task, err := h.service.Get(context.Background(), out.Automation.AutomationID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if task.TargetSessionID != h.sessionID || task.WorkspaceID != h.workspaceID ||
		task.Model != "anthropic/claude-test" || task.Prompt != "Summarize the changes" {
		t.Errorf("stored task = %+v", task)
	}
	session, err := h.store.GetSession(context.Background(), h.sessionID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if session.Title != "Daily digest" {
		t.Errorf("bound session title = %q, want the automation title", session.Title)
	}
}

// Relative delays are anchored by the host clock and produce a one-shot task;
// interval carriers store their authoritative rule instead of only a cron.
func TestCronCreateRelativeDelayAndIntervalCarrier(t *testing.T) {
	t.Parallel()
	h := newCronHarness(t)
	before := time.Now()
	result, failure := h.execute(t, tool.CronCreateName,
		`{"delayMinutes":5,"prompt":"Remind me","title":"In 5 minutes"}`)
	if failure != nil {
		t.Fatalf("relative CronCreate: %+v", failure)
	}
	relative := decodeCronResult(t, result).Automation
	if relative == nil || relative.Recurring || relative.MaxRuns != nil || relative.ScheduleRule == nil ||
		relative.ScheduleRule.Unit != "minute" || relative.ScheduleRule.Interval != 5 {
		t.Fatalf("relative automation = %+v", relative)
	}
	if relative.NextRunAt == nil {
		t.Fatal("relative automation has no next run")
	}
	delay := time.Duration(*relative.NextRunAt-before.UnixMilli()) * time.Millisecond
	if delay < 4*time.Minute || delay > 6*time.Minute {
		t.Errorf("relative next run = %v, want about five minutes from now", time.UnixMilli(*relative.NextRunAt))
	}

	carrierHarness := newCronHarness(t)
	result, failure = carrierHarness.execute(t, tool.CronCreateName,
		`{"cron":"49 * * * *","prompt":"Ping","title":"Every 31 hours","intervalUnit":"hourly","interval":31}`)
	if failure != nil {
		t.Fatalf("carrier CronCreate: %+v", failure)
	}
	carrier := decodeCronResult(t, result).Automation
	if carrier == nil || !carrier.Recurring || carrier.ScheduleRule == nil ||
		carrier.ScheduleRule.Unit != "hourly" || carrier.ScheduleRule.Interval != 31 ||
		carrier.ScheduleRule.Minute != 49 {
		t.Errorf("carrier automation = %+v", carrier)
	}
}

// Invalid create payloads fail before the permission gate or the service runs.
func TestCronCreateValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{name: "missing cron", input: `{"prompt":"p","title":"t"}`, want: "cron is required when delayMinutes is not set"},
		{name: "unknown field", input: `{"prompt":"p","title":"t","cron":"0 9 * * *","extra":1}`, want: "unknown field"},
		{name: "relative with cron", input: `{"delayMinutes":3,"cron":"0 9 * * *","prompt":"p","title":"t"}`, want: "a relative delay must omit cron"},
		{name: "relative recurring", input: `{"delayMinutes":3,"recurring":true,"prompt":"p","title":"t"}`, want: "cannot use recurring=true"},
		{name: "relative maxRuns", input: `{"delayMinutes":3,"maxRuns":2,"prompt":"p","title":"t"}`, want: "cannot use maxRuns"},
		{name: "relative interval", input: `{"delayMinutes":3,"intervalUnit":"hourly","interval":1,"prompt":"p","title":"t"}`, want: "cannot combine with a relative delayMinutes"},
		{name: "interval pair", input: `{"cron":"0 9 * * *","intervalUnit":"hourly","prompt":"p","title":"t"}`, want: "intervalUnit and interval must be set together"},
		{name: "interval finite", input: `{"cron":"0 9 * * *","intervalUnit":"hourly","interval":2,"recurring":false,"prompt":"p","title":"t"}`, want: "requires recurring=true"},
		{name: "interval maxRuns", input: `{"cron":"0 9 * * *","intervalUnit":"hourly","interval":2,"maxRuns":3,"prompt":"p","title":"t"}`, want: "cannot combine with maxRuns"},
		{name: "recurring maxRuns", input: `{"cron":"0 9 * * *","recurring":true,"maxRuns":3,"prompt":"p","title":"t"}`, want: "recurring=true cannot be combined with maxRuns"},
		{name: "interval range", input: `{"cron":"0 9 * * *","intervalUnit":"hourly","interval":201,"prompt":"p","title":"t"}`, want: "1 to 200"},
		{name: "invalid cron", input: `{"cron":"99 9 * * *","prompt":"p","title":"t"}`, want: "invalid schedule"},
		{name: "empty prompt", input: `{"cron":"0 9 * * *","prompt":" ","title":"t"}`, want: "prompt is required"},
		{name: "empty title", input: `{"cron":"0 9 * * *","prompt":"p","title":" "}`, want: "title is required"},
		{name: "too many title runes", input: `{"cron":"0 9 * * *","prompt":"p","title":"` + strings.Repeat("x", 201) + `"}`, want: "longer than 200"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newCronHarness(t)
			_, failure := h.execute(t, tool.CronCreateName, tc.input)
			if failure == nil || failure.Type != "invalid_tool_input" {
				t.Fatalf("failure = %+v, want invalid_tool_input", failure)
			}
			if !strings.Contains(failure.Message, tc.want) {
				t.Errorf("message = %q, want it to contain %q", failure.Message, tc.want)
			}
			if len(h.gate.requests) != 0 {
				t.Errorf("invalid input reached the gate: %+v", h.gate.requests)
			}
			list, err := h.service.List(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if len(list) != 0 {
				t.Errorf("invalid input created tasks: %+v", list)
			}
		})
	}
}

// A session already bound to an automation cannot create a second one; the
// guard is fail-closed and does not invoke creation.
func TestCronCreateRejectsBoundSession(t *testing.T) {
	t.Parallel()
	h := newCronHarness(t)
	if _, failure := h.execute(t, tool.CronCreateName,
		`{"cron":"0 9 * * *","prompt":"first","title":"First task"}`); failure != nil {
		t.Fatalf("first CronCreate: %+v", failure)
	}
	_, failure := h.execute(t, tool.CronCreateName,
		`{"cron":"0 10 * * *","prompt":"second","title":"Second task"}`)
	if failure == nil || failure.Type != "tool_error" {
		t.Fatalf("second CronCreate failure = %+v, want tool_error", failure)
	}
	if !strings.Contains(failure.Message, "already belongs to a scheduled task") {
		t.Errorf("message = %q", failure.Message)
	}
	list, err := h.service.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Errorf("tasks after rejected create = %d, want 1", len(list))
	}
}

// CronList is workspace-scoped; CronUpdate preserves fields the model did not
// change, merges recurrence limits, and refuses another workspace's task.
func TestCronListUpdateAndDeleteOwnership(t *testing.T) {
	t.Parallel()
	h := newCronHarness(t)
	ctx := context.Background()
	created, err := h.service.Create(ctx, automation.CreateInput{
		WorkspaceID: h.workspaceID, TargetSessionID: h.sessionID, Title: "Finite", Prompt: "Run",
		CronExpr: "0 * * * *", Recurring: false, MaxRuns: ptrInt64ForTest(3), Model: "anthropic/claude-test",
	})
	if err != nil {
		t.Fatalf("Create current workspace: %v", err)
	}
	otherWorkspace, err := h.store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := h.service.Create(ctx, automation.CreateInput{
		WorkspaceID: otherWorkspace.ID, Title: "Foreign", Prompt: "Run",
		CronExpr: "0 * * * *", Recurring: true,
	})
	if err != nil {
		t.Fatalf("Create foreign workspace: %v", err)
	}

	result, failure := h.execute(t, tool.CronListName, `{}`)
	if failure != nil {
		t.Fatalf("CronList: %+v", failure)
	}
	listed := decodeCronResult(t, result).Automations
	if len(listed) != 1 || listed[0].AutomationID != created.ID {
		t.Fatalf("CronList = %+v, want only the current workspace task %s", listed, created.ID)
	}
	if len(h.gate.requests) != 1 || h.gate.requests[0].Checks[0].Action != permission.ActionAutomationRead {
		t.Errorf("CronList checks = %+v", h.gate.requests)
	}

	// Switching to recurring=true clears the old finite limit.
	result, failure = h.execute(t, tool.CronUpdateName,
		`{"id":"`+created.ID+`","title":"Indefinite","recurring":true}`)
	if failure != nil {
		t.Fatalf("CronUpdate: %+v", failure)
	}
	updated := decodeCronResult(t, result).Automation
	if updated == nil || updated.Title != "Indefinite" || !updated.Recurring || updated.MaxRuns != nil {
		t.Errorf("updated = %+v", updated)
	}
	stored, err := h.service.Get(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Model != "anthropic/claude-test" || stored.TargetSessionID != h.sessionID || stored.Prompt != "Run" {
		t.Errorf("update lost unmodified fields: %+v", stored)
	}
	if len(h.gate.requests) != 2 || h.gate.requests[1].Checks[0].Action != permission.ActionAutomationUpdate ||
		h.gate.requests[1].Checks[0].Resource != created.ID {
		t.Errorf("CronUpdate checks = %+v", h.gate.requests)
	}

	// Changing cron + prompt + interval carrier updates schedule and rule.
	result, failure = h.execute(t, tool.CronUpdateName,
		`{"id":"`+created.ID+`","title":"Every 6 minutes","cron":"*/6 * * * *","prompt":"New prompt","intervalUnit":"minute","interval":6}`)
	if failure != nil {
		t.Fatalf("carrier CronUpdate: %+v", failure)
	}
	carrier := decodeCronResult(t, result).Automation
	if carrier == nil || carrier.CronExpr != "*/6 * * * *" || carrier.Prompt != "New prompt" ||
		carrier.ScheduleRule == nil || carrier.ScheduleRule.Unit != "minute" || carrier.ScheduleRule.Interval != 6 {
		t.Errorf("carrier updated = %+v", carrier)
	}

	// Invalid update combinations fail before the gate.
	for _, input := range []string{
		`{"id":"` + created.ID + `","title":"Bad","maxRuns":null}`,
		`{"id":"` + created.ID + `","title":"Bad","recurring":true,"maxRuns":2}`,
		`{"id":"` + created.ID + `","title":"Bad","cron":"0 9 * * *","intervalUnit":"hourly","interval":2,"maxRuns":2}`,
		`{"id":"` + created.ID + `","title":"Bad","intervalUnit":"hourly"}`,
	} {
		_, failure = h.execute(t, tool.CronUpdateName, input)
		if failure == nil || failure.Type != "invalid_tool_input" {
			t.Errorf("CronUpdate %s failure = %+v, want invalid_tool_input", input, failure)
		}
	}
	// Missing title is rejected even when another field is supplied.
	if _, failure := h.execute(t, tool.CronUpdateName, `{"id":"`+created.ID+`","prompt":"No title"}`); failure == nil ||
		failure.Type != "invalid_tool_input" {
		t.Errorf("missing title failure = %+v", failure)
	}

	// Another workspace's task is neither updatable nor deletable here.
	_, failure = h.execute(t, tool.CronUpdateName,
		`{"id":"`+foreign.ID+`","title":"Hijack"}`)
	if failure == nil || failure.Type != "tool_error" {
		t.Errorf("foreign update failure = %+v, want tool_error", failure)
	}
	result, failure = h.execute(t, tool.CronDeleteName, `{"id":"`+foreign.ID+`"}`)
	if failure != nil {
		t.Fatalf("foreign delete: %+v", failure)
	}
	if out := decodeCronResult(t, result); out.Deleted || !strings.Contains(out.Message, "not found in the current workspace") {
		t.Errorf("foreign delete = %+v, want deleted=false", out)
	}
	got, err := h.service.Get(ctx, foreign.ID)
	if err != nil || got.Title != "Foreign" {
		t.Errorf("foreign task changed: %+v, %v", got, err)
	}

	result, failure = h.execute(t, tool.CronDeleteName, `{"id":"`+created.ID+`"}`)
	if failure != nil {
		t.Fatalf("CronDelete: %+v", failure)
	}
	if out := decodeCronResult(t, result); !out.Deleted || out.ID != created.ID ||
		out.Message != "Deleted automation "+created.ID+"." {
		t.Errorf("delete result = %+v", out)
	}
	if _, err := h.service.Get(ctx, created.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("deleted task Get = %v, want ErrNotFound", err)
	}
	result, failure = h.execute(t, tool.CronDeleteName, `{"id":"`+created.ID+`"}`)
	if failure != nil {
		t.Fatalf("second CronDelete: %+v", failure)
	}
	if out := decodeCronResult(t, result); out.Deleted {
		t.Errorf("second delete = %+v, want deleted=false", out)
	}
}

// Automation turns reject all three mutation tools even if a provider emits
// them directly; read tools stay available and CronPauseSelf pauses only the
// executor-injected automation identity.
func TestCronAutomationTurnGuardsAndPauseSelf(t *testing.T) {
	t.Parallel()
	h := newCronHarness(t)
	ctx := context.Background()
	task, err := h.service.Create(ctx, automation.CreateInput{
		WorkspaceID: h.workspaceID, Title: "Watched", Prompt: "Check",
		CronExpr: "0 9 * * *", Recurring: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Without the executor-injected identity CronPauseSelf is denied before
	// input parsing and never touches the task.
	_, failure := h.execute(t, tool.CronPauseSelfName, `{}`)
	if failure == nil || failure.Type != "permission_denied" {
		t.Fatalf("CronPauseSelf without identity = %+v, want permission_denied", failure)
	}
	if len(h.gate.requests) != 0 {
		t.Errorf("identity-less CronPauseSelf reached the gate: %+v", h.gate.requests)
	}

	h.env.AutomationID = task.ID
	for _, call := range []struct{ name, input string }{
		{tool.CronCreateName, `{"cron":"0 9 * * *","prompt":"Recursive","title":"Recursive"}`},
		{tool.CronUpdateName, `{"id":"` + task.ID + `","title":"Changed"}`},
		{tool.CronDeleteName, `{"id":"` + task.ID + `"}`},
	} {
		_, failure := h.execute(t, call.name, call.input)
		if failure == nil || failure.Type != "permission_denied" {
			t.Errorf("%s in automation turn = %+v, want permission_denied", call.name, failure)
		}
	}
	if len(h.gate.requests) != 0 {
		t.Errorf("mutation tools reached the gate during an automation turn: %+v", h.gate.requests)
	}
	// CronList remains a read-only tool in an automation turn.
	if _, failure := h.execute(t, tool.CronListName, `{}`); failure != nil {
		t.Errorf("CronList in automation turn: %+v", failure)
	}

	// CronPauseSelf has a strict empty input: the model cannot target another task.
	if _, failure := h.execute(t, tool.CronPauseSelfName, `{"id":"`+task.ID+`"}`); failure == nil ||
		failure.Type != "invalid_tool_input" {
		t.Errorf("CronPauseSelf with input = %+v, want invalid_tool_input", failure)
	}
	listed, _ := h.service.Get(ctx, task.ID)
	if listed.LifecycleStatus != state.AutomationActive {
		t.Fatalf("invalid CronPauseSelf changed task: %+v", listed)
	}

	result, failure := h.execute(t, tool.CronPauseSelfName, `{}`)
	if failure != nil {
		t.Fatalf("CronPauseSelf: %+v", failure)
	}
	out := decodeCronResult(t, result)
	if !out.Paused || out.ID != task.ID ||
		out.Message != "Paused automation "+task.ID+". It will not run on schedule until the user resumes it." {
		t.Errorf("pause result = %+v", out)
	}
	lastCheck := h.gate.requests[len(h.gate.requests)-1].Checks[0]
	if lastCheck.Action != permission.ActionAutomationPause || lastCheck.Resource != task.ID {
		t.Errorf("pause check = %+v", lastCheck)
	}
	paused, err := h.service.Get(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if paused.LifecycleStatus != state.AutomationPaused || paused.Enabled {
		t.Errorf("task after pause = %+v", paused)
	}

	result, failure = h.execute(t, tool.CronPauseSelfName, `{}`)
	if failure != nil {
		t.Fatalf("second CronPauseSelf: %+v", failure)
	}
	out = decodeCronResult(t, result)
	if out.Paused || out.Message != "Automation "+task.ID+" is not active (already paused, completed, failed, or deleted), so nothing changed." {
		t.Errorf("second pause result = %+v", out)
	}
}

// An automation turn marker without an injected task ID still rejects
// mutation tools, and CronPauseSelf remains denied without an identity.
func TestCronAutomationTurnMarkerAloneRejectsMutations(t *testing.T) {
	t.Parallel()
	h := newCronHarness(t)
	h.env.AutomationTurn = true
	for _, call := range []struct{ name, input string }{
		{tool.CronCreateName, `{"cron":"0 9 * * *","prompt":"Recursive","title":"Recursive"}`},
		{tool.CronUpdateName, `{"id":"aut_x","title":"Changed"}`},
		{tool.CronDeleteName, `{"id":"aut_x"}`},
	} {
		_, failure := h.execute(t, call.name, call.input)
		if failure == nil || failure.Type != "permission_denied" {
			t.Errorf("%s with automation turn marker = %+v, want permission_denied", call.name, failure)
		}
	}
	_, failure := h.execute(t, tool.CronPauseSelfName, `{}`)
	if failure == nil || failure.Type != "permission_denied" {
		t.Errorf("CronPauseSelf without identity = %+v, want permission_denied", failure)
	}
	if len(h.gate.requests) != 0 {
		t.Errorf("guarded calls reached the gate: %+v", h.gate.requests)
	}
}

// A task in another workspace is not paused even when its ID is injected.
func TestCronPauseSelfRequiresSameWorkspace(t *testing.T) {
	t.Parallel()
	h := newCronHarness(t)
	ctx := context.Background()
	otherWorkspace, err := h.store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := h.service.Create(ctx, automation.CreateInput{
		WorkspaceID: otherWorkspace.ID, Title: "Foreign", Prompt: "Check",
		CronExpr: "0 9 * * *", Recurring: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.env.AutomationID = foreign.ID
	result, failure := h.execute(t, tool.CronPauseSelfName, `{}`)
	if failure != nil {
		t.Fatalf("CronPauseSelf: %+v", failure)
	}
	if out := decodeCronResult(t, result); out.Paused {
		t.Errorf("foreign pause = %+v, want paused=false", out)
	}
	stored, err := h.service.Get(ctx, foreign.ID)
	if err != nil || stored.LifecycleStatus != state.AutomationActive {
		t.Errorf("foreign task = %+v, %v", stored, err)
	}
}

// CronUpdate replaces cron and drops a stale schedule rule so the new
// expression schedules normally.
func TestCronUpdateClearsStaleRuleOnCronChange(t *testing.T) {
	t.Parallel()
	h := newCronHarness(t)
	ctx := context.Background()
	task, err := h.service.Create(ctx, automation.CreateInput{
		WorkspaceID: h.workspaceID, Title: "Every 6 minutes", Prompt: "Run",
		CronExpr: "*/6 * * * *", Recurring: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, failure := h.execute(t, tool.CronUpdateName,
		`{"id":"`+task.ID+`","title":"Daily","cron":"0 9 * * *"}`)
	if failure != nil {
		t.Fatalf("CronUpdate: %+v", failure)
	}
	updated := decodeCronResult(t, result).Automation
	if updated == nil || updated.CronExpr != "0 9 * * *" || updated.ScheduleRule != nil {
		t.Errorf("updated = %+v, want the daily cron without the old minute rule", updated)
	}
	stored, err := h.service.Get(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	rule, err := automation.ParseRule(stored.ScheduleRuleJSON)
	if err != nil {
		t.Fatal(err)
	}
	if rule != nil && rule.Interval > 0 && rule.Unit == "minute" {
		t.Errorf("stored rule = %+v, want no inferred minute rule for a daily cron", rule)
	}
}

func ptrInt64ForTest(value int64) *int64 { return &value }
