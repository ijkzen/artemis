package daemon_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// permissionFixture returns a handler and gate over a real store with one
// workspace and session.
func permissionFixture(t *testing.T, cfg permission.Config) (*daemon.Handler, *permission.Gate, *state.Workspace, *state.Session) {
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
	gate := permission.NewGate(permission.Options{Config: cfg})
	handler := daemon.NewHandler(store, protocol.Meta{}, nil, agent.New(store, agent.Options{}), gate, false)
	return handler, gate, workspace, session
}

// ask starts one pending request and returns it once it is visible.
func ask(t *testing.T, gate *permission.Gate, workspace *state.Workspace, session *state.Session, req permission.Request) protocol.PermissionRequestData {
	t.Helper()
	req.SessionID = session.ID
	req.WorkspaceID = workspace.ID
	if req.ToolCallID == "" {
		req.ToolCallID = protocol.NewID(protocol.PrefixToolCall)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = gate.Authorize(ctx, req)
	}()
	// permissionFixture registers store.Close before ask runs, so this LIFO
	// cleanup runs first: cancel the wait and join the goroutine before the
	// store closes, even when the test ends with the request still pending.
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("permission Authorize did not exit after context cancellation")
		}
	})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if pending := gate.Pending(session.ID); len(pending) > 0 {
			return pending[0]
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("the request never became pending")
	return protocol.PermissionRequestData{}
}

func TestReplyAlwaysWithoutAPatternResolves(t *testing.T) {
	t.Parallel()

	// The base policy allows shell like OpenCode V2, so this test supplies its
	// own ask to exercise the patternless always reply.
	cfg := permission.Config{Global: []permission.Rule{{
		Action: permission.ActionShell, Resource: "*", Effect: permission.Ask, Layer: permission.LayerGlobal,
	}}}
	handler, gate, workspace, session := permissionFixture(t, cfg)
	request := ask(t, gate, workspace, session, permission.Request{
		Tool: "shell",
		Checks: []permission.Check{{
			Action: permission.ActionShell, Resource: "make test",
		}},
	})
	if len(request.Resources) != 1 || len(request.Resources[0].Patterns) != 0 {
		t.Fatalf("request = %+v, want a shell ask with no pattern", request)
	}

	reply, err := handler.ReplyPermission(context.Background(), &protocol.PermissionReplyRequest{
		Decision: protocol.PermissionDecisionAlways,
	}, protocol.ReplyPermissionParams{ID: protocol.ID(session.ID), RequestID: protocol.ID(request.ID)})
	if err != nil {
		t.Fatalf("ReplyPermission: %v", err)
	}
	if len(reply.SavedRules) != 0 {
		t.Fatalf("saved rules = %v, want none", reply.SavedRules)
	}
	if len(gate.Pending(session.ID)) != 0 {
		t.Error("the always reply left the request pending")
	}
}

func TestReplyRequiredRefusesAlways(t *testing.T) {
	t.Parallel()

	handler, gate, workspace, session := permissionFixture(t, permission.Config{})
	request := ask(t, gate, workspace, session, permission.Request{
		Tool:     "read",
		Required: true,
		Checks: []permission.Check{{
			Action: permission.ActionRead, Resource: "/w/repo/main.go",
			Candidates: []string{"main.go", "/w/repo/main.go"},
		}},
	})
	if !request.Required || request.Reason != string(permission.ReasonRequired) {
		t.Fatalf("request = %+v, want required", request)
	}
	_, err := handler.ReplyPermission(context.Background(), &protocol.PermissionReplyRequest{
		Decision: protocol.PermissionDecisionAlways,
	}, protocol.ReplyPermissionParams{ID: protocol.ID(session.ID), RequestID: protocol.ID(request.ID)})
	var api *apierr.Error
	if !errors.As(err, &api) || api.Code != "always_not_available" {
		t.Fatalf("ReplyPermission = %v, want always_not_available", err)
	}
}

func TestReplySecondTimeReturnsTheWinner(t *testing.T) {
	t.Parallel()

	handler, gate, workspace, session := permissionFixture(t, permission.Config{})
	request := ask(t, gate, workspace, session, permission.Request{
		Tool: "read",
		Checks: []permission.Check{{
			Action: permission.ActionRead, Resource: "/w/repo/.env",
			Candidates: []string{".env", "/w/repo/.env"},
		}},
	})
	params := protocol.ReplyPermissionParams{ID: protocol.ID(session.ID), RequestID: protocol.ID(request.ID)}
	if _, err := handler.ReplyPermission(context.Background(), &protocol.PermissionReplyRequest{
		Decision: protocol.PermissionDecisionReject,
		Message:  protocol.NewOptString("no"),
	}, params); err != nil {
		t.Fatalf("first reply: %v", err)
	}
	_, err := handler.ReplyPermission(context.Background(), &protocol.PermissionReplyRequest{
		Decision: protocol.PermissionDecisionOnce,
	}, params)
	var api *apierr.Error
	if !errors.As(err, &api) || api.Code != "already_replied" {
		t.Fatalf("second reply = %v, want already_replied", err)
	}
	if api.Details["decision"] != string(permission.DecisionReject) {
		t.Errorf("details = %+v, want the winning reject", api.Details)
	}
}
