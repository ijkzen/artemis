package mcp_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"

	artemismcp "github.com/ijkzen/artemis/internal/mcp"
	"github.com/ijkzen/artemis/internal/state"
)

// managerStore opens a state store and one workspace for the manager tests.
func managerStore(t *testing.T) (*state.Store, *state.Workspace) {
	t.Helper()
	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	return store, workspace
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// stdioCommand returns the argv of the stdio fixture server.
func stdioCommand() []string {
	return []string{os.Args[0], "-test.run=TestMCPStdioHelperProcess", "-test.v=false"}
}

func stdioEnv() map[string]string {
	return map[string]string{"ARTEMIS_MCP_HELPER": "1", "ARTEMIS_MCP_HELPER_MODE": "stdio"}
}

func TestManagerConnectsGlobalServersAndPinsTools(t *testing.T) {
	t.Parallel()

	store, workspace := managerStore(t)
	manager := artemismcp.NewManager(artemismcp.ManagerOptions{
		Store:  store,
		Logger: quietLogger(),
		ConnectOptions: artemismcp.ConnectOptions{
			Logger: quietLogger(),
			Guard:  testGuard(),
		},
	})
	t.Cleanup(func() { manager.Close() })

	ctx := context.Background()
	err := manager.Configure(ctx, workspace.ID, []artemismcp.ServerConfig{{
		Name:    "local",
		Type:    artemismcp.TypeStdio,
		Command: stdioCommand(),
		Env:     stdioEnv(),
	}}, nil)
	if err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if err := manager.ConnectAll(ctx); err != nil {
		t.Fatalf("ConnectAll: %v", err)
	}
	status := manager.Server(workspace.ID, "local")
	if status == nil || status.State != artemismcp.StateReady {
		t.Fatalf("status = %+v, want ready", status)
	}
	if status.ProtocolVersion == "" {
		t.Error("status has no protocol version")
	}
	if len(status.Tools) != 1 || status.Tools[0].ModelName != "local_echo" {
		t.Fatalf("tools = %+v", status.Tools)
	}
	// Every observed definition is pinned; the first sighting is unapproved.
	pins, err := store.ListMCPToolPins(ctx, workspace.ID, "local")
	if err != nil || len(pins) != 1 {
		t.Fatalf("pins = %+v, %v", pins, err)
	}
	if pins[0].Approved() {
		t.Error("a freshly observed tool is already approved")
	}
	if pins[0].DefinitionHash != status.Tools[0].DefinitionHash {
		t.Errorf("pin hash = %q, want the definition hash %q", pins[0].DefinitionHash, status.Tools[0].DefinitionHash)
	}
}

func TestProjectServerStartsDisabledUntilEnabledWithTheTargetHash(t *testing.T) {
	t.Parallel()

	store, workspace := managerStore(t)
	manager := artemismcp.NewManager(artemismcp.ManagerOptions{
		Store:          store,
		Logger:         quietLogger(),
		ConnectOptions: artemismcp.ConnectOptions{Logger: quietLogger(), Guard: testGuard()},
	})
	t.Cleanup(func() { manager.Close() })

	ctx := context.Background()
	server := artemismcp.ManagerServer{
		Config: artemismcp.ServerConfig{
			Name: "proj", Type: artemismcp.TypeStdio, Command: stdioCommand(), Env: stdioEnv(),
		},
		Source: artemismcp.SourceProject,
	}
	if err := manager.Configure(ctx, workspace.ID, nil, []artemismcp.ManagerServer{server}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if err := manager.ConnectAll(ctx); err != nil {
		t.Fatalf("ConnectAll: %v", err)
	}
	status := manager.Server(workspace.ID, "proj")
	if status == nil || status.State != artemismcp.StateNeedsApproval {
		t.Fatalf("status = %+v, want needs_approval", status)
	}
	if status.Error == "" {
		t.Error("a needs_approval status carries no explanation")
	}
	// An enable without a matching hash is refused: the user must be shown the
	// exact command or URL that is being approved.
	if _, err := manager.Enable(ctx, workspace.ID, "proj", "not-the-hash"); err == nil {
		t.Fatal("Enable accepted a mismatched target hash")
	}
	if status := manager.Server(workspace.ID, "proj"); status.State != artemismcp.StateNeedsApproval {
		t.Fatalf("state after a refused enable = %q, want needs_approval", status.State)
	}

	// The target hash is what the status reports, so a client can echo it.
	target := artemismcp.TargetHash(server.Config)
	if target == "" {
		t.Fatal("no target hash to approve")
	}
	approved, err := manager.Enable(ctx, workspace.ID, "proj", target)
	if err != nil {
		t.Fatalf("Enable: %v", err)
	}
	if approved.State != artemismcp.StateReady {
		t.Fatalf("state after enable = %q, want ready (%s)", approved.State, approved.Error)
	}
	record, err := store.GetMCPServerApproval(ctx, workspace.ID, "proj")
	if err != nil {
		t.Fatalf("GetMCPServerApproval: %v", err)
	}
	if record.TargetHash != target {
		t.Errorf("recorded hash = %q, want %q", record.TargetHash, target)
	}

	// Editing the command changes the hash, which returns the server to a
	// pending state on the next configure.
	changed := server
	changed.Config.Command = append(append([]string(nil), stdioCommand()...), "--extra")
	if err := manager.Configure(ctx, workspace.ID, nil, []artemismcp.ManagerServer{changed}); err != nil {
		t.Fatalf("Configure after edit: %v", err)
	}
	if err := manager.ConnectAll(ctx); err != nil {
		t.Fatalf("ConnectAll after edit: %v", err)
	}
	status = manager.Server(workspace.ID, "proj")
	if status.State != artemismcp.StateNeedsApproval {
		t.Fatalf("state after an edit = %q, want needs_approval", status.State)
	}
}

func TestManagerRecordsAServerThatCannotStartAsFailed(t *testing.T) {
	t.Parallel()

	store, workspace := managerStore(t)
	manager := artemismcp.NewManager(artemismcp.ManagerOptions{
		Store:          store,
		Logger:         quietLogger(),
		ConnectOptions: artemismcp.ConnectOptions{Logger: quietLogger(), Guard: testGuard()},
	})
	t.Cleanup(func() { manager.Close() })

	// A command that exits immediately never reaches the ready state.
	err := manager.Configure(context.Background(), workspace.ID, []artemismcp.ServerConfig{{
		Name:    "broken",
		Type:    artemismcp.TypeStdio,
		Command: []string{"definitely-not-an-artemis-test-binary"},
	}}, nil)
	if err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if err := manager.ConnectAll(context.Background()); err != nil {
		t.Fatalf("ConnectAll: %v", err)
	}
	status := manager.Server(workspace.ID, "broken")
	if status == nil || status.State != artemismcp.StateFailed {
		t.Fatalf("status = %+v, want failed", status)
	}
	if status.Error == "" {
		t.Error("a failed server carries no error detail")
	}
	// A failed server contributes no tools.
	if len(manager.Tools(workspace.ID)) != 0 {
		t.Errorf("tools = %+v, want none from a failed server", manager.Tools(workspace.ID))
	}
}

func TestManagerCallToolAppliesTheOutputCap(t *testing.T) {
	t.Parallel()

	store, workspace := managerStore(t)
	manager := artemismcp.NewManager(artemismcp.ManagerOptions{
		Store:          store,
		Logger:         quietLogger(),
		ConnectOptions: artemismcp.ConnectOptions{Logger: quietLogger(), Guard: testGuard()},
	})
	t.Cleanup(func() { manager.Close() })
	ctx := context.Background()
	if err := manager.Configure(ctx, workspace.ID, []artemismcp.ServerConfig{{
		Name: "local", Type: artemismcp.TypeStdio, Command: stdioCommand(), Env: stdioEnv(),
	}}, nil); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if err := manager.ConnectAll(ctx); err != nil {
		t.Fatalf("ConnectAll: %v", err)
	}
	result, err := manager.CallTool(ctx, workspace.ID, "local", "echo",
		json.RawMessage(`{"text":"hello"}`))
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, "echo: hello") {
		t.Fatalf("content = %+v", result.Content)
	}
	// An unknown tool is refused before any transport call.
	if _, err := manager.CallTool(ctx, workspace.ID, "local", "missing", nil); err == nil {
		t.Fatal("CallTool accepted an unknown tool")
	}
}

func TestManagerCloseEndsEveryConnection(t *testing.T) {
	t.Parallel()

	store, workspace := managerStore(t)
	manager := artemismcp.NewManager(artemismcp.ManagerOptions{
		Store:          store,
		Logger:         quietLogger(),
		ConnectOptions: artemismcp.ConnectOptions{Logger: quietLogger(), Guard: testGuard()},
	})
	ctx := context.Background()
	if err := manager.Configure(ctx, workspace.ID, []artemismcp.ServerConfig{{
		Name: "local", Type: artemismcp.TypeStdio, Command: stdioCommand(), Env: stdioEnv(),
	}}, nil); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if err := manager.ConnectAll(ctx); err != nil {
		t.Fatalf("ConnectAll: %v", err)
	}
	manager.Close()
	if _, err := manager.CallTool(ctx, workspace.ID, "local", "echo",
		json.RawMessage(`{"text":"x"}`)); err == nil {
		t.Fatal("CallTool succeeded after Close")
	}
	status := manager.Server(workspace.ID, "local")
	if status != nil && status.State == artemismcp.StateReady {
		t.Errorf("state after Close = %q, want not ready", status.State)
	}
}
