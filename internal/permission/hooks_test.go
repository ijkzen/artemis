package permission_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/protocol"
)

func newHookGate(t *testing.T, cfg permission.Config, hooks *hook.Registry) *permission.Gate {
	t.Helper()
	gate := permission.NewGate(permission.Options{
		Config:  cfg,
		Hooks:   hooks,
		Publish: func(string, string, string, protocol.EventData) {},
	})
	t.Cleanup(func() { gate.CancelSession("ses_1", permission.CancelShutdown) })
	return gate
}

// waitPending polls the gate's pending list while an Authorize blocks on an
// ask. Permission requests are published synchronously before the wait, so a
// bounded poll keeps the test independent of event ordering.
func waitPending(t *testing.T, gate *permission.Gate, sessionID string) []protocol.PermissionRequestData {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if pending := gate.Pending(sessionID); len(pending) > 0 {
			return pending
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("no pending permission request for %s", sessionID)
	return nil
}

// TestPermissionEvaluateCanForceAnAsk proves the evaluate hook runs on an
// allowed decision, may change it to ask with a message, and receives the
// session, agent, source, and metadata fields.
func TestPermissionEvaluateCanForceAnAsk(t *testing.T) {
	t.Parallel()

	registry := hook.NewRegistry()
	var seen hook.PermissionEvaluation
	registry.OnPermissionEvaluate(func(event *hook.PermissionEvaluation) {
		seen = *event
		seen.Resources = append([]string(nil), event.Resources...)
		seen.Metadata = map[string]any{"k": event.Metadata["k"]}
		event.Effect = hook.PermissionEffectAsk
		event.Message = "confirm from hook"
	})
	gate := newHookGate(t, permission.Config{}, registry)

	done := make(chan error, 1)
	go func() {
		done <- gate.Authorize(context.Background(), permission.Request{
			SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "read",
			AgentID: "plan", MessageID: "msg_1",
			Metadata: json.RawMessage(`{"k":"v"}`),
			Checks: []permission.Check{{
				Action: permission.ActionRead, Resource: "/w/repo/main.go",
				Candidates: []string{"main.go", "/w/repo/main.go"},
			}},
		})
	}()

	pending := waitPending(t, gate, "ses_1")
	request := pending[0]
	if request.Message != "confirm from hook" || request.Action != permission.ActionRead {
		t.Errorf("pending request = %+v, want the hook's message for read", request)
	}
	if len(request.Resources) != 1 || request.Resources[0].Resource != "/w/repo/main.go" {
		t.Errorf("pending resources = %+v, want the allowed resource escalated", request.Resources)
	}
	if _, err := gate.Reply(context.Background(), "ses_1", request.ID, permission.DecisionOnce, "", "test"); err != nil {
		t.Fatalf("Reply: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Authorize after once reply = %v, want nil", err)
	}

	if seen.Effect != hook.PermissionEffectAllow {
		t.Errorf("hook effect = %q, want the initial allow decision", seen.Effect)
	}
	if seen.SessionID != "ses_1" || seen.Agent != "plan" || seen.Action != permission.ActionRead {
		t.Errorf("hook identity = %+v, want ses_1/plan/read", seen)
	}
	if seen.Source == nil || seen.Source.Type != "tool" || seen.Source.ID != "call_1" || seen.Source.MessageID != "msg_1" {
		t.Errorf("hook source = %+v, want tool/msg_1/call_1", seen.Source)
	}
	if len(seen.Resources) != 1 || seen.Resources[0] != "/w/repo/main.go" {
		t.Errorf("hook resources = %v, want the check resource", seen.Resources)
	}
	if seen.Metadata["k"] != "v" {
		t.Errorf("hook metadata = %v, want k=v", seen.Metadata)
	}
}

// TestPermissionEvaluateCanAllowAnAsk proves one hook event covers all
// resources of one action and that an allow override skips the gate prompt.
func TestPermissionEvaluateCanAllowAnAsk(t *testing.T) {
	t.Parallel()

	registry := hook.NewRegistry()
	calls := 0
	var seen hook.PermissionEvaluation
	registry.OnPermissionEvaluate(func(event *hook.PermissionEvaluation) {
		calls++
		seen = *event
		seen.Resources = append([]string(nil), event.Resources...)
		event.Effect = hook.PermissionEffectAllow
	})
	gate := newHookGate(t, permission.Config{Global: []permission.Rule{{
		Action: permission.ActionShell, Resource: "*", Effect: permission.Ask, Layer: permission.LayerGlobal,
	}}}, registry)

	request := permission.Request{
		SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "shell",
		Checks: []permission.Check{
			{Action: permission.ActionShell, Resource: "git status"},
			{Action: permission.ActionShell, Resource: "go test ./..."},
		},
	}
	if err := gate.Authorize(context.Background(), request); err != nil {
		t.Fatalf("Authorize with allowing hook = %v, want nil", err)
	}
	if calls != 1 {
		t.Errorf("hook calls = %d, want one event per action", calls)
	}
	if seen.Action != permission.ActionShell || seen.Effect != hook.PermissionEffectAsk {
		t.Errorf("hook event = %+v, want an aggregate ask for shell", seen)
	}
	if len(seen.Resources) != 2 || seen.Resources[0] != "git status" || seen.Resources[1] != "go test ./..." {
		t.Errorf("hook resources = %v, want both shell commands", seen.Resources)
	}
	if pending := gate.Pending("ses_1"); len(pending) != 0 {
		t.Errorf("pending = %+v, want none after the hook allowed the call", pending)
	}
}

// TestPermissionEvaluateCanDeny proves a hook deny returns a HookDeniedError
// carrying its reason and never opens a prompt.
func TestPermissionEvaluateCanDeny(t *testing.T) {
	t.Parallel()

	registry := hook.NewRegistry()
	registry.OnPermissionEvaluate(func(event *hook.PermissionEvaluation) {
		event.Effect = hook.PermissionEffectDeny
		event.Message = "not today"
	})
	gate := newHookGate(t, permission.Config{}, registry)
	err := gate.Authorize(context.Background(), permission.Request{
		SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "read",
		Checks: []permission.Check{{
			Action: permission.ActionRead, Resource: "/w/repo/main.go",
			Candidates: []string{"main.go", "/w/repo/main.go"},
		}},
	})
	var denied *permission.HookDeniedError
	if !errors.As(err, &denied) || denied.Message != "not today" || denied.Action != permission.ActionRead {
		t.Fatalf("Authorize = %v, want HookDeniedError for read with not today", err)
	}
	if pending := gate.Pending("ses_1"); len(pending) != 0 {
		t.Errorf("pending = %+v, want none after a hook denial", pending)
	}
}

// TestPermissionEvaluateSkipsConfiguredDeny proves an explicit rule deny is
// final and never invokes the hook, matching OpenCode.
func TestPermissionEvaluateSkipsConfiguredDeny(t *testing.T) {
	t.Parallel()

	registry := hook.NewRegistry()
	calls := 0
	registry.OnPermissionEvaluate(func(event *hook.PermissionEvaluation) {
		calls++
		event.Effect = hook.PermissionEffectAllow
	})
	gate := newHookGate(t, permission.Config{Global: []permission.Rule{{
		Action: permission.ActionRead, Resource: "*.env", Effect: permission.Deny, Layer: permission.LayerGlobal,
	}}}, registry)
	err := gate.Authorize(context.Background(), permission.Request{
		SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "read",
		Checks: []permission.Check{readCheck},
	})
	if !errors.Is(err, permission.ErrDeniedByRule) {
		t.Fatalf("Authorize = %v, want ErrDeniedByRule", err)
	}
	if calls != 0 {
		t.Errorf("hook calls = %d, want 0 on a configured deny", calls)
	}
}

// TestPermissionEvaluateInvalidEffectFailsClosed proves an unrecognized
// effect from a hook denies rather than allowing the call.
func TestPermissionEvaluateInvalidEffectFailsClosed(t *testing.T) {
	t.Parallel()

	registry := hook.NewRegistry()
	registry.OnPermissionEvaluate(func(event *hook.PermissionEvaluation) {
		event.Effect = hook.PermissionEffect("maybe")
	})
	gate := newHookGate(t, permission.Config{}, registry)
	err := gate.Authorize(context.Background(), permission.Request{
		SessionID: "ses_1", WorkspaceID: "ws_1", ToolCallID: "call_1", Tool: "read",
		Checks: []permission.Check{{
			Action: permission.ActionRead, Resource: "/w/repo/main.go",
			Candidates: []string{"main.go", "/w/repo/main.go"},
		}},
	})
	var denied *permission.HookDeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("Authorize = %v, want HookDeniedError for an invalid effect", err)
	}
}
