package permission_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/protocol"
)

// harness wraps a gate with an in-memory saved-rule store and an event log.
type harness struct {
	gate *permission.Gate

	mu      sync.Mutex
	events  []protocol.EventData
	rules   []permission.SavedRule
	created []permission.NewRule
	actor   string
}

func newHarness(t *testing.T, cfg permission.Config) *harness {
	t.Helper()
	h := &harness{}
	h.gate = permission.NewGate(permission.Options{
		Config: cfg,
		Publish: func(eventType, sessionID, workspaceID string, data protocol.EventData) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.events = append(h.events, data)
		},
		ListRules: func(context.Context, string) ([]permission.SavedRule, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			return append([]permission.SavedRule(nil), h.rules...), nil
		},
		CreateRules: func(_ context.Context, _ string, rules []permission.NewRule, actor string) ([]permission.SavedRule, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.created = append(h.created, rules...)
			h.actor = actor
			var stored []permission.SavedRule
			for _, rule := range rules {
				stored = append(stored, permission.SavedRule{
					ID:       protocol.NewID(protocol.PrefixRule),
					Action:   rule.Action,
					Resource: rule.Resource,
				})
			}
			h.rules = append(h.rules, stored...)
			return stored, nil
		},
	})
	t.Cleanup(func() { h.gate.CancelSession("ses_1", permission.CancelShutdown) })
	return h
}

func (h *harness) findEvent[T protocol.EventData](t *testing.T) T {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		for _, event := range h.events {
			if typed, ok := event.(T); ok {
				h.mu.Unlock()
				return typed
			}
		}
		h.mu.Unlock()
		time.Sleep(time.Millisecond)
	}
	var zero T
	t.Fatalf("event %T not published", zero)
	return zero
}

var readCheck = permission.Check{
	Action:     permission.ActionRead,
	Resource:   "/work/repo/.env",
	Candidates: []string{".env", "/work/repo/.env"},
}

// shellAsks keeps the ask-path tests independent of the shipped base policy,
// which allows shell like OpenCode V2.
func shellAsks() permission.Config {
	return permission.Config{Global: []permission.Rule{{
		Action: permission.ActionShell, Resource: "*", Effect: permission.Ask, Layer: permission.LayerGlobal,
	}}}
}

func TestEvaluateLastMatchWinsAndLayers(t *testing.T) {
	t.Parallel()

	evaluator := permission.NewEvaluator(permission.Config{
		Global:  []permission.Rule{{Action: permission.ActionRead, Resource: "*", Effect: permission.Allow, Layer: permission.LayerGlobal}},
		Project: []permission.Rule{{Action: permission.ActionRead, Resource: "*.env", Effect: permission.Ask, Layer: permission.LayerProject}},
		Agent:   []permission.Rule{{Action: permission.ActionRead, Resource: "*.env", Effect: permission.Deny, Layer: permission.LayerAgent}},
	})
	if got := evaluator.Evaluate(permission.ActionRead, []string{".env", "/work/repo/.env"}, false); got.Effect != permission.Deny {
		t.Errorf("effect = %q, want deny from the later agent layer", got.Effect)
	}

	evaluator = permission.NewEvaluator(permission.Config{
		Base:    []permission.Rule{{Action: permission.ActionRead, Resource: "*", Effect: permission.Allow, Layer: permission.LayerBase}},
		Project: []permission.Rule{{Action: permission.ActionRead, Resource: "*.env", Effect: permission.Ask, Layer: permission.LayerProject}},
	})
	got := evaluator.Evaluate(permission.ActionRead, []string{".env"}, false)
	if got.Effect != permission.Ask || got.Reason != permission.ReasonRule {
		t.Errorf("evaluation = %+v, want ask/rule", got)
	}
}

// TestDefaultRulesAllowShellAndAskForSensitiveFilesAndExternalDirectories
// protects the OpenCode-parity base policy: shell runs without an ask, while
// external directories and credential-bearing files still ask.
func TestDefaultRulesAllowShellAndAskForSensitiveFilesAndExternalDirectories(t *testing.T) {
	t.Parallel()

	evaluator := permission.NewEvaluator(permission.Config{})
	cases := []struct {
		action     string
		candidates []string
		effect     permission.Effect
		reason     permission.Reason
	}{
		{permission.ActionShell, []string{"go test ./..."}, permission.Allow, permission.ReasonDefault},
		{permission.ActionShell, []string{"git push origin main"}, permission.Allow, permission.ReasonDefault},
		{permission.ActionRead, []string{"src/main.go", "/work/repo/src/main.go"}, permission.Allow, permission.ReasonDefault},
		{permission.ActionRead, []string{".env", "/work/repo/.env"}, permission.Ask, permission.ReasonSensitiveFile},
		{permission.ActionRead, []string{".env.example"}, permission.Allow, permission.ReasonDefault},
		{permission.ActionRead, []string{"/home/u/.ssh/id_rsa"}, permission.Ask, permission.ReasonSensitiveFile},
		{permission.ActionRead, []string{"backup_id_rsa"}, permission.Ask, permission.ReasonSensitiveFile},
		{permission.ActionRead, []string{"/home/u/.aws/credentials"}, permission.Ask, permission.ReasonSensitiveFile},
		{permission.ActionEdit, []string{"certs/server.pem"}, permission.Ask, permission.ReasonSensitiveFile},
		{permission.ActionExternalDirectory, []string{"/other/*"}, permission.Ask, permission.ReasonDefault},
		{permission.ActionRead, []string{"notes.txt"}, permission.Allow, permission.ReasonDefault},
		{permission.ActionAutomationRead, []string{"*"}, permission.Allow, permission.ReasonDefault},
		{permission.ActionAutomationPause, []string{"aut_1"}, permission.Allow, permission.ReasonDefault},
		{permission.ActionAutomationCreate, []string{"*"}, permission.Ask, permission.ReasonDefault},
		{permission.ActionAutomationUpdate, []string{"aut_1"}, permission.Ask, permission.ReasonDefault},
		{permission.ActionAutomationDelete, []string{"aut_1"}, permission.Ask, permission.ReasonDefault},
	}
	for _, tc := range cases {
		got := evaluator.Evaluate(tc.action, tc.candidates, false)
		if got.Effect != tc.effect || got.Reason != tc.reason {
			t.Errorf("%s %v = %+v, want %s/%s", tc.action, tc.candidates, got, tc.effect, tc.reason)
		}
	}
}

func TestPatternMatching(t *testing.T) {
	t.Parallel()

	cases := []struct {
		pattern, value string
		want           bool
	}{
		{"*", "anything", true},
		{"src/*.go", "src/main.go", true},
		{"src/*.go", "src/deep/main.go", true},
		{"src/?.go", "src/a.go", true},
		{"src/?.go", "src/ab.go", false},
		{"git status *", "git status", true},
		{"git status *", "git status --short", true},
		{"git status *", "git stash", false},
		{"*.env", ".env", true},
		{"*.env", "/work/repo/.env", true},
		{"*.env.example", ".env.example", true},
	}
	for _, tc := range cases {
		rule := permission.Rule{Action: permission.ActionAll, Resource: tc.pattern}
		if got := rule.Matches("read", []string{tc.value}, false); got != tc.want {
			t.Errorf("pattern %q against %q = %v, want %v", tc.pattern, tc.value, got, tc.want)
		}
	}
}

// TestRuleActionsAreWildcardsAndNormalizeSlashes protects OpenCode's matcher:
// the action is a wildcard pattern, and backslashes normalize to "/".
func TestRuleActionsAreWildcardsAndNormalizeSlashes(t *testing.T) {
	t.Parallel()

	rule := permission.Rule{Action: "she*", Resource: "git *"}
	if !rule.Matches("shell", []string{"git push"}, false) {
		t.Error("a wildcard action did not match shell")
	}
	if rule.Matches("read", []string{"git push"}, false) {
		t.Error("a wildcard action matched read")
	}
	rule = permission.Rule{Action: permission.ActionRead, Resource: `C:\work\*`}
	if !rule.Matches("read", []string{"C:/work/a.txt"}, false) {
		t.Error("a backslash pattern did not match the slash resource")
	}
}

func TestAuthorizeAllowRunsWithoutAsk(t *testing.T) {
	t.Parallel()

	h := newHarness(t, permission.Config{})
	check := permission.Check{Action: permission.ActionRead, Resource: "/w/repo/main.go",
		Candidates: []string{"main.go", "/w/repo/main.go"}}
	if err := h.gate.Authorize(context.Background(), permission.Request{
		SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "read",
		Checks: []permission.Check{check},
	}); err != nil {
		t.Fatalf("Authorize: %v", err)
	}
}

// The session profile's agent rules ride the request: without them the base
// layer's `* allow` answers a shell call, with them plan's `shell * ask`
// asks, and an agent deny refuses the call outright.
func TestAgentRulesRideTheRequest(t *testing.T) {
	t.Parallel()

	h := newHarness(t, permission.Config{})
	request := func(rules []permission.Rule) permission.Request {
		return permission.Request{
			SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "shell",
			Checks:     []permission.Check{{Action: permission.ActionShell, Resource: "git status"}},
			AgentRules: rules,
		}
	}
	planRules := []permission.Rule{{
		Action: permission.ActionShell, Resource: "*", Effect: permission.Ask, Layer: permission.LayerAgent,
	}}

	// Without the profile's rules the base allow answers.
	if err := h.gate.Authorize(context.Background(), request(nil)); err != nil {
		t.Fatalf("Authorize without agent rules: %v", err)
	}

	// With them the call blocks on an ask until a reply lands.
	done := make(chan error, 1)
	go func() {
		done <- h.gate.Authorize(context.Background(), request(planRules))
	}()
	pending := h.waitPending(t, "ses_1", 1)
	if pending[0].Reason != string(permission.ReasonRule) {
		t.Errorf("the ask's reason is %q, want rule", pending[0].Reason)
	}
	if _, err := h.gate.Reply(context.Background(), "ses_1", pending[0].ID,
		permission.DecisionOnce, "", permission.LocalActor); err != nil {
		t.Fatalf("Reply: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Authorize after reply: %v", err)
	}

	// An agent deny refuses the call without an ask.
	deny := []permission.Rule{{
		Action: permission.ActionShell, Resource: "*", Effect: permission.Deny, Layer: permission.LayerAgent,
	}}
	if err := h.gate.Authorize(context.Background(), request(deny)); err == nil {
		t.Fatalf("an agent deny authorized the call")
	}
}

func TestAskOnceAndSecondReplyLoses(t *testing.T) {
	t.Parallel()

	h := newHarness(t, permission.Config{})
	done := make(chan error, 1)
	go func() {
		done <- h.gate.Authorize(context.Background(), permission.Request{
			SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "read",
			Checks: []permission.Check{readCheck},
		})
	}()

	asked := h.findEvent[*protocol.PermissionAskedData](t)
	request := asked.Request
	if request.Reason != string(permission.ReasonSensitiveFile) {
		t.Errorf("reason = %q, want sensitive_file", request.Reason)
	}
	if len(request.Resources) != 1 || request.Resources[0].Resource != "/work/repo/.env" {
		t.Errorf("resources = %+v", request.Resources)
	}
	if request.Required {
		t.Error("request unexpectedly required")
	}
	pending := h.gate.Pending("ses_1")
	if len(pending) != 1 || pending[0].ID != request.ID {
		t.Fatalf("Pending = %+v", pending)
	}

	reply, err := h.gate.Reply(context.Background(), "ses_1", request.ID, permission.DecisionOnce, "", "")
	if err != nil {
		t.Fatalf("Reply: %v", err)
	}
	if reply.Decision != string(permission.DecisionOnce) {
		t.Errorf("decision = %q", reply.Decision)
	}
	if err := <-done; err != nil {
		t.Fatalf("Authorize after reply: %v", err)
	}

	_, err = h.gate.Reply(context.Background(), "ses_1", request.ID, permission.DecisionReject, "", "")
	var already *permission.AlreadyRepliedError
	if !errors.As(err, &already) {
		t.Fatalf("second Reply error = %v, want AlreadyRepliedError", err)
	}
	if already.Reply.Decision != string(permission.DecisionOnce) {
		t.Errorf("winner = %q, want once", already.Reply.Decision)
	}
}

func TestRejectFailsTheCall(t *testing.T) {
	t.Parallel()

	h := newHarness(t, permission.Config{})
	done := make(chan error, 1)
	go func() {
		done <- h.gate.Authorize(context.Background(), permission.Request{
			SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "read",
			Checks: []permission.Check{readCheck},
		})
	}()
	asked := h.findEvent[*protocol.PermissionAskedData](t)
	if _, err := h.gate.Reply(context.Background(), "ses_1", asked.Request.ID,
		permission.DecisionReject, "use the example file", "dev_1"); err != nil {
		t.Fatalf("Reply: %v", err)
	}
	err := <-done
	var rejected *permission.RejectedError
	if !errors.As(err, &rejected) {
		t.Fatalf("Authorize error = %v, want RejectedError", err)
	}
	if rejected.Message != "use the example file" {
		t.Errorf("message = %q", rejected.Message)
	}
}

func TestAlwaysSavesEveryAskedResource(t *testing.T) {
	t.Parallel()

	external := permission.Check{
		Action:     permission.ActionExternalDirectory,
		Resource:   "/other/*",
		ReasonHint: permission.ReasonExternalDirectory,
	}
	checks := []permission.Check{external, readCheck}
	h := newHarness(t, permission.Config{})
	done := make(chan error, 1)
	go func() {
		done <- h.gate.Authorize(context.Background(), permission.Request{
			SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "read",
			Checks: checks,
		})
	}()
	asked := h.findEvent[*protocol.PermissionAskedData](t)
	reply, err := h.gate.Reply(context.Background(), "ses_1", asked.Request.ID,
		permission.DecisionAlways, "", "dev_1")
	if err != nil {
		t.Fatalf("Reply: %v", err)
	}
	if len(reply.SavedRules) != 2 {
		t.Errorf("saved rules = %v, want 2", reply.SavedRules)
	}
	if err := <-done; err != nil {
		t.Fatalf("Authorize: %v", err)
	}
	h.mu.Lock()
	created := append([]permission.NewRule(nil), h.created...)
	actor := h.actor
	h.mu.Unlock()
	if actor != "dev_1" {
		t.Errorf("CreateRules actor = %q, want dev_1; the answering device owns the rule", actor)
	}
	want := map[string]string{
		permission.ActionRead:              "/work/repo/.env",
		permission.ActionExternalDirectory: "/other/*",
	}
	if len(created) != len(want) {
		t.Fatalf("created = %+v, want one rule per asked resource", created)
	}
	for _, rule := range created {
		if want[rule.Action] != rule.Resource {
			t.Errorf("created rule = %+v, want %v", rule, want)
		}
	}

	// The saved rules now allow both checks without asking.
	if err := h.gate.Authorize(context.Background(), permission.Request{
		SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_2", Tool: "read",
		Checks: checks,
	}); err != nil {
		t.Fatalf("Authorize after always: %v", err)
	}
}

func TestSavedRuleNeverOverridesADeny(t *testing.T) {
	t.Parallel()

	h := newHarness(t, permission.Config{
		Global: []permission.Rule{{
			Action: permission.ActionRead, Resource: "*", Effect: permission.Deny, Layer: permission.LayerGlobal,
		}},
	})
	h.mu.Lock()
	h.rules = []permission.SavedRule{{ID: "rule_1", Action: permission.ActionRead, Resource: "/work/repo/.env"}}
	h.mu.Unlock()
	err := h.gate.Authorize(context.Background(), permission.Request{
		SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "read",
		Checks: []permission.Check{readCheck},
	})
	if !errors.Is(err, permission.ErrDeniedByRule) {
		t.Fatalf("Authorize error = %v, want ErrDeniedByRule", err)
	}
}

func TestRequiredForcesAskAndRefusesAlways(t *testing.T) {
	t.Parallel()

	h := newHarness(t, permission.Config{})
	h.mu.Lock()
	h.rules = []permission.SavedRule{{ID: "rule_1", Action: permission.ActionRead, Resource: "/work/repo/.env"}}
	h.mu.Unlock()

	allowed := permission.Check{Action: permission.ActionRead, Resource: "/w/repo/main.go",
		Candidates: []string{"main.go", "/w/repo/main.go"}}
	done := make(chan error, 1)
	go func() {
		done <- h.gate.Authorize(context.Background(), permission.Request{
			SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "read",
			Checks: []permission.Check{readCheck, allowed}, Required: true,
		})
	}()
	asked := h.findEvent[*protocol.PermissionAskedData](t)
	if !asked.Request.Required {
		t.Error("request is not marked required")
	}
	if asked.Request.Reason != string(permission.ReasonRequired) {
		t.Errorf("reason = %q, want required", asked.Request.Reason)
	}
	if len(asked.Request.Resources) != 2 {
		t.Errorf("resources = %d, want both checks asked under required", len(asked.Request.Resources))
	}
	for _, resource := range asked.Request.Resources {
		if len(resource.Patterns) != 0 {
			t.Errorf("required resource %+v carries a saved pattern", resource)
		}
	}

	_, err := h.gate.Reply(context.Background(), "ses_1", asked.Request.ID,
		permission.DecisionAlways, "", "dev_1")
	var unavailable *permission.AlwaysNotAvailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("always error = %v, want AlwaysNotAvailableError", err)
	}
	if len(h.gate.Pending("ses_1")) != 1 {
		t.Error("the request did not stay pending after a refused always")
	}

	if _, err := h.gate.Reply(context.Background(), "ses_1", asked.Request.ID,
		permission.DecisionOnce, "", "dev_1"); err != nil {
		t.Fatalf("once Reply: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Authorize: %v", err)
	}
}

func TestPolicyDenyFailsBeforeAsking(t *testing.T) {
	t.Parallel()

	h := newHarness(t, permission.Config{
		Policies: []permission.Policy{{
			Action: "tool.use", Resource: "read:/work/repo/.env", Effect: permission.Deny,
		}},
	})
	err := h.gate.Authorize(context.Background(), permission.Request{
		SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "read",
		Checks: []permission.Check{readCheck},
	})
	if !errors.Is(err, permission.ErrPolicyDenied) {
		t.Fatalf("Authorize error = %v, want ErrPolicyDenied", err)
	}
	if len(h.gate.Pending("ses_1")) != 0 {
		t.Error("a policy deny produced a pending request")
	}
}

func TestRuleDenyFailsTheCall(t *testing.T) {
	t.Parallel()

	h := newHarness(t, permission.Config{
		Global: []permission.Rule{{Action: permission.ActionRead, Resource: "*", Effect: permission.Deny, Layer: permission.LayerGlobal}},
	})
	err := h.gate.Authorize(context.Background(), permission.Request{
		SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "read",
		Checks: []permission.Check{readCheck},
	})
	if !errors.Is(err, permission.ErrDeniedByRule) {
		t.Fatalf("Authorize error = %v, want ErrDeniedByRule", err)
	}
}

func TestCancelSessionEndsAPendingAsk(t *testing.T) {
	t.Parallel()

	h := newHarness(t, permission.Config{})
	done := make(chan error, 1)
	go func() {
		done <- h.gate.Authorize(context.Background(), permission.Request{
			SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "read",
			Checks: []permission.Check{readCheck},
		})
	}()
	asked := h.findEvent[*protocol.PermissionAskedData](t)
	if n := h.gate.CancelSession("ses_1", permission.CancelInterrupted); n != 1 {
		t.Fatalf("CancelSession = %d, want 1", n)
	}
	if err := <-done; !errors.Is(err, permission.ErrCancelled) {
		t.Fatalf("Authorize error = %v, want ErrCancelled", err)
	}
	cancelled := h.findEvent[*protocol.PermissionCancelledData](t)
	if cancelled.RequestID != asked.Request.ID || cancelled.Reason != permission.CancelInterrupted {
		t.Errorf("cancelled = %+v", cancelled)
	}
	if _, err := h.gate.Reply(context.Background(), "ses_1", asked.Request.ID,
		permission.DecisionOnce, "", ""); !errors.Is(err, permission.ErrNotPending) {
		t.Fatalf("Reply after cancel = %v, want ErrNotPending", err)
	}
}

func TestRacingRepliesHaveOneWinner(t *testing.T) {
	t.Parallel()

	h := newHarness(t, permission.Config{})
	done := make(chan error, 1)
	go func() {
		done <- h.gate.Authorize(context.Background(), permission.Request{
			SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "read",
			Checks: []permission.Check{readCheck},
		})
	}()
	asked := h.findEvent[*protocol.PermissionAskedData](t)

	const clients = 2
	var wg sync.WaitGroup
	results := make(chan error, clients)
	for i := 0; i < clients; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := h.gate.Reply(context.Background(), "ses_1", asked.Request.ID,
				permission.DecisionOnce, "", "")
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	ok, conflicts := 0, 0
	for err := range results {
		var already *permission.AlreadyRepliedError
		switch {
		case err == nil:
			ok++
		case errors.As(err, &already):
			conflicts++
		default:
			t.Errorf("unexpected reply error: %v", err)
		}
	}
	if ok != 1 || conflicts != 1 {
		t.Errorf("ok=%d conflicts=%d, want 1 and 1", ok, conflicts)
	}
	if err := <-done; err != nil {
		t.Fatalf("Authorize: %v", err)
	}
}

func TestOneDeniedResourceFailsTheWholeCall(t *testing.T) {
	t.Parallel()

	h := newHarness(t, permission.Config{
		Global: []permission.Rule{{
			Action: permission.ActionShell, Resource: "*", Effect: permission.Deny, Layer: permission.LayerGlobal,
		}},
	})
	err := h.gate.Authorize(context.Background(), permission.Request{
		SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "shell",
		Checks: []permission.Check{
			readCheck,
			{Action: permission.ActionShell, Resource: "git push"},
		},
	})
	if !errors.Is(err, permission.ErrDeniedByRule) {
		t.Fatalf("Authorize error = %v, want ErrDeniedByRule", err)
	}
	if len(h.gate.Pending("ses_1")) != 0 {
		t.Error("a denied call left a pending request")
	}
}

// TestAlwaysSavesThePatternsItHas protects OpenCode's always reply: the
// request's save list contributes every pattern, and a resource without one
// does not refuse the reply.
func TestAlwaysSavesThePatternsItHas(t *testing.T) {
	t.Parallel()

	h := newHarness(t, shellAsks())
	done := make(chan error, 1)
	go func() {
		done <- h.gate.Authorize(context.Background(), permission.Request{
			SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "shell",
			Checks: []permission.Check{
				readCheck,
				{Action: permission.ActionShell, Resource: "make test"},
			},
		})
	}()
	asked := h.findEvent[*protocol.PermissionAskedData](t)
	if len(asked.Request.Resources) != 2 {
		t.Fatalf("resources = %+v, want both asks", asked.Request.Resources)
	}
	reply, err := h.gate.Reply(context.Background(), "ses_1", asked.Request.ID,
		permission.DecisionAlways, "", "dev_1")
	if err != nil {
		t.Fatalf("always Reply: %v", err)
	}
	if len(reply.SavedRules) != 1 {
		t.Fatalf("saved rules = %v, want only the read rule", reply.SavedRules)
	}
	h.mu.Lock()
	created := append([]permission.NewRule(nil), h.created...)
	h.mu.Unlock()
	if len(created) != 1 || created[0].Action != permission.ActionRead ||
		created[0].Resource != "/work/repo/.env" {
		t.Fatalf("created = %+v, want the read pattern only", created)
	}
	if err := <-done; err != nil {
		t.Fatalf("Authorize: %v", err)
	}
}

func TestShellAlwaysSavesTheScannerPattern(t *testing.T) {
	t.Parallel()

	h := newHarness(t, shellAsks())
	check := permission.Check{
		Action:        permission.ActionShell,
		Resource:      "git push origin main",
		Candidates:    []string{"git push origin main"},
		SavedPatterns: []string{"git push *"},
	}
	done := make(chan error, 1)
	go func() {
		done <- h.gate.Authorize(context.Background(), permission.Request{
			SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "shell",
			Checks: []permission.Check{check},
		})
	}()
	asked := h.findEvent[*protocol.PermissionAskedData](t)
	if len(asked.Request.Resources) != 1 {
		t.Fatalf("resources = %+v, want one", asked.Request.Resources)
	}
	patterns := asked.Request.Resources[0].Patterns
	if len(patterns) != 1 || patterns[0] != "git push *" {
		t.Fatalf("patterns = %q, want [git push *]", patterns)
	}
	if _, err := h.gate.Reply(context.Background(), "ses_1", asked.Request.ID,
		permission.DecisionAlways, "", "dev_1"); err != nil {
		t.Fatalf("Reply: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Authorize: %v", err)
	}
	h.mu.Lock()
	created := append([]permission.NewRule(nil), h.created...)
	h.mu.Unlock()
	if len(created) != 1 || created[0].Action != permission.ActionShell || created[0].Resource != "git push *" {
		t.Fatalf("created = %+v, want the scanner pattern", created)
	}
	// The saved rule covers a later push without asking.
	next := permission.Check{
		Action:     permission.ActionShell,
		Resource:   "git push --force origin main",
		Candidates: []string{"git push --force origin main"},
	}
	if err := h.gate.Authorize(context.Background(), permission.Request{
		SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_2", Tool: "shell",
		Checks: []permission.Check{next},
	}); err != nil {
		t.Fatalf("Authorize with the saved shell rule: %v", err)
	}
}

// TestAlwaysWithoutAPatternActsAsOnce protects OpenCode's always reply: a
// request with no saved pattern contributes no rule and still resolves.
func TestAlwaysWithoutAPatternActsAsOnce(t *testing.T) {
	t.Parallel()

	h := newHarness(t, permission.Config{})
	done := make(chan error, 1)
	go func() {
		done <- h.gate.Authorize(context.Background(), permission.Request{
			SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "shell",
			Checks: []permission.Check{{
				Action:         permission.ActionExternalDirectory,
				Resource:       "*",
				Candidates:     []string{"*"},
				ReasonHint:     permission.ReasonExternalDirectory,
				NoSavedPattern: true,
			}},
		})
	}()
	asked := h.findEvent[*protocol.PermissionAskedData](t)
	if patterns := asked.Request.Resources[0].Patterns; len(patterns) != 0 {
		t.Fatalf("patterns = %q, want none", patterns)
	}
	reply, err := h.gate.Reply(context.Background(), "ses_1", asked.Request.ID,
		permission.DecisionAlways, "", "dev_1")
	if err != nil {
		t.Fatalf("always Reply: %v", err)
	}
	if len(reply.SavedRules) != 0 {
		t.Fatalf("saved rules = %v, want none", reply.SavedRules)
	}
	h.mu.Lock()
	created := len(h.created)
	h.mu.Unlock()
	if created != 0 {
		t.Errorf("created %d rules for a patternless always; want none", created)
	}
	if err := <-done; err != nil {
		t.Fatalf("Authorize: %v", err)
	}
}

func TestUnanalyzableRequestReportsItsReason(t *testing.T) {
	t.Parallel()

	h := newHarness(t, permission.Config{})
	checks := []permission.Check{
		{
			Action:         permission.ActionExternalDirectory,
			Resource:       "*",
			Candidates:     []string{"*"},
			ReasonHint:     permission.ReasonUnanalyzable,
			NoSavedPattern: true,
		},
		{
			Action:         permission.ActionShell,
			Resource:       "$CMD --help",
			Candidates:     []string{"$CMD --help"},
			ReasonHint:     permission.ReasonUnanalyzable,
			NoSavedPattern: true,
		},
	}
	done := make(chan error, 1)
	go func() {
		done <- h.gate.Authorize(context.Background(), permission.Request{
			SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "shell",
			Checks: checks, Required: true,
		})
	}()
	asked := h.findEvent[*protocol.PermissionAskedData](t)
	if !asked.Request.Required {
		t.Error("the request is not required")
	}
	if asked.Request.Reason != string(permission.ReasonUnanalyzable) {
		t.Errorf("reason = %q, want unanalyzable", asked.Request.Reason)
	}
	for _, resource := range asked.Request.Resources {
		if len(resource.Patterns) != 0 {
			t.Errorf("resource %+v offers a saved pattern", resource)
		}
	}
	_, err := h.gate.Reply(context.Background(), "ses_1", asked.Request.ID,
		permission.DecisionAlways, "", "dev_1")
	var unavailable *permission.AlwaysNotAvailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("always error = %v, want AlwaysNotAvailableError", err)
	}
	if _, err := h.gate.Reply(context.Background(), "ses_1", asked.Request.ID,
		permission.DecisionOnce, "", "dev_1"); err != nil {
		t.Fatalf("once Reply: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Authorize: %v", err)
	}
}

func TestWhollyDeniedOnlyForAUniversalDeny(t *testing.T) {
	t.Parallel()

	evaluator := permission.NewEvaluator(permission.Config{
		Agent: []permission.Rule{
			{Action: permission.ActionEdit, Resource: "*", Effect: permission.Deny, Layer: permission.LayerAgent},
			{Action: permission.ActionShell, Resource: "*", Effect: permission.Deny, Layer: permission.LayerAgent},
			{Action: permission.ActionShell, Resource: "pwd", Effect: permission.Allow, Layer: permission.LayerAgent},
			{Action: permission.ActionAll, Resource: "*", Effect: permission.Deny, Layer: permission.LayerAgent},
		},
	})
	// The last universal deny covers every action, including the one a later
	// specific allow names, because last-match-wins applies per resource.
	if !evaluator.WhollyDenied(permission.ActionRead) {
		t.Error("read is not wholly denied, want the universal agent deny")
	}

	scoped := permission.NewEvaluator(permission.Config{
		Agent: []permission.Rule{
			{Action: permission.ActionEdit, Resource: "*", Effect: permission.Deny, Layer: permission.LayerAgent},
			{Action: permission.ActionShell, Resource: "*", Effect: permission.Deny, Layer: permission.LayerAgent},
			{Action: permission.ActionShell, Resource: "pwd", Effect: permission.Allow, Layer: permission.LayerAgent},
		},
	})
	if !scoped.WhollyDenied(permission.ActionEdit) {
		t.Error("edit is not wholly denied, want the universal edit deny")
	}
	if scoped.WhollyDenied(permission.ActionShell) {
		t.Error("shell is wholly denied, want the read-only allow to keep it visible")
	}
	if scoped.WhollyDenied(permission.ActionRead) {
		t.Error("read is wholly denied, want the default allow")
	}
}

func TestMCPToolCheckAsksByDefaultAndSavesAnApproval(t *testing.T) {
	t.Parallel()

	h := newHarness(t, permission.Config{})
	// An MCP tool action has no configured rule, so it asks by default even
	// though the base layer allows "*".
	check := permission.Check{
		Action:        "docs_search",
		Resource:      "*",
		AskByDefault:  true,
		ReasonHint:    permission.ReasonMCPTool,
		SavedPatterns: []string{"*"},
	}
	done := make(chan error, 1)
	go func() {
		done <- h.gate.Authorize(context.Background(), permission.Request{
			SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "docs_search",
			Checks: []permission.Check{check},
		})
	}()
	asked := h.findEvent[*protocol.PermissionAskedData](t)
	if got := asked.Request.Resources[0].Action; got != "docs_search" {
		t.Errorf("action = %q, want the model-visible tool name", got)
	}
	if got := asked.Request.Reason; got != string(permission.ReasonMCPTool) {
		t.Errorf("reason = %q, want mcp_tool", got)
	}
	if _, err := h.gate.Reply(context.Background(), "ses_1", asked.Request.ID,
		permission.DecisionAlways, "", "dev_1"); err != nil {
		t.Fatalf("always Reply: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Authorize: %v", err)
	}
	h.mu.Lock()
	created := append([]permission.NewRule(nil), h.created...)
	h.mu.Unlock()
	if len(created) != 1 || created[0].Action != "docs_search" || created[0].Resource != "*" {
		t.Fatalf("created rules = %+v, want one per-tool allow", created)
	}
}

func TestMCPChangedDefinitionBypassesASavedAllow(t *testing.T) {
	t.Parallel()

	h := newHarness(t, permission.Config{})
	h.mu.Lock()
	h.rules = []permission.SavedRule{{ID: "rule_1", Action: "docs_search", Resource: "*"}}
	h.mu.Unlock()

	// A changed definition makes the check required, which is exactly how the
	// runtime expresses "the saved approval no longer covers this tool".
	check := permission.Check{
		Action:        "docs_search",
		Resource:      "*",
		AskByDefault:  true,
		IgnoreSaved:   true,
		ReasonHint:    permission.ReasonMCPChanged,
		SavedPatterns: []string{"*"},
	}
	done := make(chan error, 1)
	go func() {
		done <- h.gate.Authorize(context.Background(), permission.Request{
			SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "docs_search",
			Checks: []permission.Check{check}, Required: true,
			Message: "The tool definition changed since it was approved.",
		})
	}()
	asked := h.findEvent[*protocol.PermissionAskedData](t)
	if !asked.Request.Required {
		t.Error("a changed definition did not force a required ask")
	}
	if asked.Request.Reason != string(permission.ReasonMCPChanged) {
		t.Errorf("reason = %q, want mcp_changed", asked.Request.Reason)
	}
	if asked.Request.Message == "" {
		t.Error("the changed-definition banner is missing")
	}
	if _, err := h.gate.Reply(context.Background(), "ses_1", asked.Request.ID,
		permission.DecisionOnce, "", "dev_1"); err != nil {
		t.Fatalf("once Reply: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Authorize: %v", err)
	}
}

// waitPending waits for n open requests in one session.
func (h *harness) waitPending(t *testing.T, sessionID string, n int) []protocol.PermissionRequestData {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if pending := h.gate.Pending(sessionID); len(pending) == n {
			return pending
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("pending requests = %d, want %d", len(h.gate.Pending(sessionID)), n)
	return nil
}

// TestAlwaysResolvesOtherPendingRequests protects OpenCode's always behavior:
// after the rule is saved, the session's other open requests that now allow
// resolve themselves.
func TestAlwaysResolvesOtherPendingRequests(t *testing.T) {
	t.Parallel()

	h := newHarness(t, permission.Config{})
	check := permission.Check{
		Action:        permission.ActionExternalDirectory,
		Resource:      "/other/*",
		Candidates:    []string{"/other/*"},
		SavedPatterns: []string{"/other/*"},
	}
	done := make(chan error, 2)
	for _, callID := range []string{"call_1", "call_2"} {
		go func(callID string) {
			done <- h.gate.Authorize(context.Background(), permission.Request{
				SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: callID, Tool: "read",
				Checks: []permission.Check{check},
			})
		}(callID)
	}
	pending := h.waitPending(t, "ses_1", 2)
	if _, err := h.gate.Reply(context.Background(), "ses_1", pending[0].ID,
		permission.DecisionAlways, "", "dev_1"); err != nil {
		t.Fatalf("always Reply: %v", err)
	}
	for i := 0; i < 2; i++ {
		if err := <-done; err != nil {
			t.Fatalf("Authorize after always: %v", err)
		}
	}
}

// TestRejectResolvesOtherPendingRequests protects OpenCode's reject behavior:
// a reject with feedback rejects the session's other open requests too.
func TestRejectResolvesOtherPendingRequests(t *testing.T) {
	t.Parallel()

	h := newHarness(t, permission.Config{})
	done := make(chan error, 2)
	for _, callID := range []string{"call_1", "call_2"} {
		go func(callID string) {
			done <- h.gate.Authorize(context.Background(), permission.Request{
				SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: callID, Tool: "read",
				Checks: []permission.Check{readCheck},
			})
		}(callID)
	}
	pending := h.waitPending(t, "ses_1", 2)
	if _, err := h.gate.Reply(context.Background(), "ses_1", pending[0].ID,
		permission.DecisionReject, "stop", "dev_1"); err != nil {
		t.Fatalf("reject Reply: %v", err)
	}
	for i := 0; i < 2; i++ {
		err := <-done
		var rejected *permission.RejectedError
		if !errors.As(err, &rejected) || rejected.Message != "stop" {
			t.Fatalf("Authorize error = %v, want the shared rejection", err)
		}
	}
}

// TestIncludeAllCarriesAllowedResources protects OpenCode's request shape: a
// shell request lists every parsed command, with only the asking ones marked
// ask and offering patterns.
func TestIncludeAllCarriesAllowedResources(t *testing.T) {
	t.Parallel()

	h := newHarness(t, shellAsks())
	allowed := permission.Check{
		Action:     permission.ActionRead,
		Resource:   "/w/repo/main.go",
		Candidates: []string{"main.go", "/w/repo/main.go"},
	}
	asking := permission.Check{Action: permission.ActionShell, Resource: "make test"}
	done := make(chan error, 1)
	go func() {
		done <- h.gate.Authorize(context.Background(), permission.Request{
			SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "shell",
			Checks:     []permission.Check{allowed, asking},
			IncludeAll: true,
		})
	}()
	asked := h.findEvent[*protocol.PermissionAskedData](t)
	if len(asked.Request.Resources) != 2 {
		t.Fatalf("resources = %+v, want both checks", asked.Request.Resources)
	}
	if got := asked.Request.Resources[0]; got.Action != permission.ActionRead ||
		got.Effect != string(permission.Allow) || len(got.Patterns) != 1 ||
		got.Patterns[0] != "/w/repo/main.go" {
		t.Errorf("allowed resource = %+v, want read/allow with its pattern", got)
	}
	if got := asked.Request.Resources[1]; got.Action != permission.ActionShell ||
		got.Effect != string(permission.Ask) {
		t.Errorf("asking resource = %+v, want shell/ask", got)
	}
	if _, err := h.gate.Reply(context.Background(), "ses_1", asked.Request.ID,
		permission.DecisionOnce, "", "dev_1"); err != nil {
		t.Fatalf("Reply: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Authorize: %v", err)
	}
}
