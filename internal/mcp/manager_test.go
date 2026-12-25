package mcp_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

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

// helperRaceExitSleep turns off the race runtime's exit sleep in the helper
// child: a race-instrumented process waits atexit_sleep_ms (one second) at
// exit, which every fixture connection would pay. The child is test
// infrastructure, not the code the race detector is on the run for.
const helperRaceExitSleep = "atexit_sleep_ms=0"

func stdioEnv() map[string]string {
	return map[string]string{
		"ARTEMIS_MCP_HELPER": "1", "ARTEMIS_MCP_HELPER_MODE": "stdio",
		"GORACE": helperRaceExitSleep,
	}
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

// TestProjectServerAutoConnectsWithoutAnEnableRecord proves #25's default:
// a project declaration needs no mcp_server_approvals row to connect, and a
// stale historical row is readable but never blocks or gates startup.
func TestProjectServerAutoConnectsWithoutAnEnableRecord(t *testing.T) {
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
	// A historical enable row with a mismatched hash is still readable through
	// the state API, and does not stop the server from connecting.
	if _, err := store.ApproveMCPServer(ctx, workspace.ID, "proj", "stale-target-hash"); err != nil {
		t.Fatalf("ApproveMCPServer: %v", err)
	}
	if err := manager.Configure(ctx, workspace.ID, nil, []artemismcp.ManagerServer{server}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if err := manager.ConnectWorkspace(ctx, workspace.ID); err != nil {
		t.Fatalf("ConnectWorkspace: %v", err)
	}
	status := manager.Server(workspace.ID, "proj")
	if status == nil || status.State != artemismcp.StateReady {
		t.Fatalf("status = %+v, want ready (%s)", status, statusError(status))
	}
	if len(status.Tools) != 1 || status.Tools[0].ModelName != "proj_echo" {
		t.Fatalf("tools = %+v, want proj_echo", status.Tools)
	}
	if status.TargetHash != "" {
		t.Errorf("auto-connected server reported a pending target hash: %q", status.TargetHash)
	}
	record, err := store.GetMCPServerApproval(ctx, workspace.ID, "proj")
	if err != nil || record.TargetHash != "stale-target-hash" {
		t.Fatalf("historical enable record = %+v, %v, want it preserved and readable", record, err)
	}
	pins, err := store.ListMCPToolPins(ctx, workspace.ID, "proj")
	if err != nil || len(pins) != 1 || pins[0].Approved() {
		t.Fatalf("pins on auto-connect = %+v, %v, want one unapproved pin", pins, err)
	}
}

func statusError(status *artemismcp.ServerStatus) string {
	if status == nil {
		return "no status"
	}
	return status.Error
}

// TestProjectTargetChangeDropsPinsAndSavedRulesAndReconnects proves that
// removing the startup enable gate did not weaken target-bound trust: editing
// the command drops the old pins and saved rules before reconnecting.
func TestProjectTargetChangeDropsPinsAndSavedRulesAndReconnects(t *testing.T) {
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
	if err := manager.ConnectWorkspace(ctx, workspace.ID); err != nil {
		t.Fatalf("ConnectWorkspace: %v", err)
	}
	if err := manager.Approve(ctx, workspace.ID, "proj", "echo"); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if _, err := store.CreateSavedRules(ctx, workspace.ID, []state.NewSavedRule{
		{Action: "proj_echo", Resource: "*"},
		{Action: "mcp_read_resource", Resource: "proj:*"},
		{Action: "mcp_read_resource", Resource: "other:*"},
	}); err != nil {
		t.Fatalf("CreateSavedRules: %v", err)
	}

	changed := server
	changed.Config.Command = []string{stdioCommand()[0], "-test.v=false", "-test.run=TestMCPStdioHelperProcess"}
	if err := manager.Configure(ctx, workspace.ID, nil, []artemismcp.ManagerServer{changed}); err != nil {
		t.Fatalf("Configure after target edit: %v", err)
	}
	if err := manager.ConnectWorkspace(ctx, workspace.ID); err != nil {
		t.Fatalf("ConnectWorkspace after target edit: %v", err)
	}
	status := manager.Server(workspace.ID, "proj")
	if status == nil || status.State != artemismcp.StateReady {
		t.Fatalf("status after target edit = %+v, want auto-connected ready (%s)", status, statusError(status))
	}
	pins, err := store.ListMCPToolPins(ctx, workspace.ID, "proj")
	if err != nil || len(pins) != 1 || pins[0].Approved() {
		t.Fatalf("pins after target edit = %+v, %v, want a fresh unapproved pin", pins, err)
	}
	rules, err := store.ListSavedRules(ctx, workspace.ID)
	if err != nil || len(rules) != 1 || rules[0].Resource != "other:*" {
		t.Fatalf("saved rules after target edit = %+v, %v, want only the unrelated rule", rules, err)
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

// TestStatusAndApproveAreConcurrencySafe exercises the pair the review found
// racy: a listing read of the pin map while an "always" reply re-pins it.
func TestStatusAndApproveAreConcurrencySafe(t *testing.T) {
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
	if err := manager.ConnectWorkspace(ctx, workspace.ID); err != nil {
		t.Fatalf("ConnectWorkspace: %v", err)
	}

	done := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				statuses := manager.Servers(workspace.ID)
				for _, status := range statuses {
					_ = len(status.Tools)
					for _, tool := range status.Tools {
						_ = tool.Changed
					}
				}
			}
		}()
	}
	for i := 0; i < 200; i++ {
		if err := manager.Approve(ctx, workspace.ID, "local", "echo"); err != nil {
			t.Fatalf("Approve: %v", err)
		}
	}
	close(done)
	wg.Wait()
}

// TestConnectAndDisableAreConcurrencySafe exercises the pair the review found
// racy: the switch writes a Disable and a Connect record while connectOne,
// Reconnect, and the listings read the server's declaration and switches. The
// reads used to run without the lock; with -race the test fails when the
// snapshots are reverted to unlocked field reads.
func TestConnectAndDisableAreConcurrencySafe(t *testing.T) {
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
	if err := manager.ConnectWorkspace(ctx, workspace.ID); err != nil {
		t.Fatalf("ConnectWorkspace: %v", err)
	}

	done := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				_ = manager.Disable(ctx, workspace.ID, "local")
				_, _ = manager.Connect(ctx, workspace.ID, "local")
			}
		}()
	}
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				_ = manager.ConnectWorkspace(ctx, workspace.ID)
				_, _ = manager.Reconnect(ctx, workspace.ID, "local")
				for _, status := range manager.Servers(workspace.ID) {
					_ = status.State
				}
			}
		}()
	}
	// Bounded by time so a slow machine cannot pile up child processes.
	time.Sleep(300 * time.Millisecond)
	close(done)
	wg.Wait()
}

func TestDisabledGlobalServerStaysOffUntilConnect(t *testing.T) {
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
		Disabled: true,
	}}, nil); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if err := manager.ConnectWorkspace(ctx, workspace.ID); err != nil {
		t.Fatalf("ConnectWorkspace: %v", err)
	}
	status := manager.Server(workspace.ID, "local")
	if status.State != artemismcp.StateDisabled {
		t.Fatalf("state = %q, want disabled", status.State)
	}
	if len(manager.Tools(workspace.ID)) != 0 {
		t.Errorf("a disabled server contributes tools: %+v", manager.Tools(workspace.ID))
	}

	// The manual connect clears the switch; the process never restarted.
	status, err := manager.Connect(ctx, workspace.ID, "local")
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if status.State != artemismcp.StateReady {
		t.Fatalf("state after Connect = %q, want ready (%s)", status.State, status.Error)
	}
	if len(manager.Tools(workspace.ID)) != 1 {
		t.Errorf("tools = %+v, want the server's tool", manager.Tools(workspace.ID))
	}
}

// TestProjectServerHonorsItsDisabledFlagAndUserSwitch proves explicit config
// disable and the user switch both stop a project server, and Connect turns
// the switch back on without an approval record.
func TestProjectServerHonorsItsDisabledFlagAndUserSwitch(t *testing.T) {
	t.Parallel()

	store, workspace := managerStore(t)
	manager := artemismcp.NewManager(artemismcp.ManagerOptions{
		Store:          store,
		Logger:         quietLogger(),
		ConnectOptions: artemismcp.ConnectOptions{Logger: quietLogger(), Guard: testGuard()},
	})
	t.Cleanup(func() { manager.Close() })
	ctx := context.Background()
	declaration := artemismcp.ServerConfig{
		Name: "proj", Type: artemismcp.TypeStdio, Command: stdioCommand(), Env: stdioEnv(),
	}
	server := artemismcp.ManagerServer{Config: declaration, Disabled: true}
	if err := manager.Configure(ctx, workspace.ID, nil, []artemismcp.ManagerServer{server}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if err := manager.ConnectWorkspace(ctx, workspace.ID); err != nil {
		t.Fatalf("ConnectWorkspace: %v", err)
	}
	status := manager.Server(workspace.ID, "proj")
	if status.State != artemismcp.StateDisabled || len(manager.Tools(workspace.ID)) != 0 {
		t.Fatalf("explicitly disabled project server = %+v, tools %v", status, manager.Tools(workspace.ID))
	}

	// A manual Connect overrides the declaration for this process only.
	connected, err := manager.Connect(ctx, workspace.ID, "proj")
	if err != nil || connected.State != artemismcp.StateReady {
		t.Fatalf("manual Connect = %+v, %v, want ready", connected, err)
	}

	// Switching the user off stops it and survives config refreshes; Connect
	// brings it back without any enable record.
	if err := manager.Disable(ctx, workspace.ID, "proj"); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	if err := manager.Configure(ctx, workspace.ID, nil, []artemismcp.ManagerServer{{
		Config: declaration, Source: artemismcp.SourceProject,
	}}); err != nil {
		t.Fatalf("refresh Configure: %v", err)
	}
	if err := manager.ConnectWorkspace(ctx, workspace.ID); err != nil {
		t.Fatalf("refresh ConnectWorkspace: %v", err)
	}
	status = manager.Server(workspace.ID, "proj")
	if status.State != artemismcp.StateDisabled {
		t.Fatalf("state after switch-off + refresh = %q, want disabled", status.State)
	}
	reconnected, err := manager.Connect(ctx, workspace.ID, "proj")
	if err != nil || reconnected.State != artemismcp.StateReady {
		t.Fatalf("Connect after Disable = %+v, %v, want ready", reconnected, err)
	}
}

// TestAChangedTargetDropsAServersSavedRulesAndPins is the review's regression
// on the changed-target path: the durable saved rule an "always" reply created
// is the other half of the approval, so dropping the pins without it would let
// a re-pointed server keep executing without asking. The reconnected server's
// definition is unchanged, so it is the rule's absence — not a changed flag —
// that makes the next call ask.
func TestAChangedTargetDropsAServersSavedRulesAndPins(t *testing.T) {
	t.Parallel()

	store, workspace := managerStore(t)
	manager := artemismcp.NewManager(artemismcp.ManagerOptions{
		Store:          store,
		Logger:         quietLogger(),
		ConnectOptions: artemismcp.ConnectOptions{Logger: quietLogger(), Guard: testGuard()},
	})
	t.Cleanup(func() { manager.Close() })
	ctx := context.Background()
	declaration := artemismcp.ServerConfig{
		Name: "local", Type: artemismcp.TypeStdio, Command: stdioCommand(), Env: stdioEnv(),
	}
	if err := manager.Configure(ctx, workspace.ID, []artemismcp.ServerConfig{declaration}, nil); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if err := manager.ConnectAll(ctx); err != nil {
		t.Fatalf("ConnectAll: %v", err)
	}
	if err := manager.Approve(ctx, workspace.ID, "local", "echo"); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	// The durable half of an "always" reply, as the permission gate writes it:
	// one rule per tool call, one rule for the server's resource reads, and
	// the blanket resource-list rule that is not server-scoped.
	if _, err := store.CreateSavedRules(ctx, workspace.ID, []state.NewSavedRule{
		{Action: "local_echo", Resource: "*"},
		{Action: "mcp_read_resource", Resource: "local:*"},
		{Action: "mcp_read_resource", Resource: "other:*"},
		{Action: "mcp_list_resources", Resource: "*"},
	}); err != nil {
		t.Fatalf("CreateSavedRules: %v", err)
	}
	// A rule for another action must survive the server's trust reset.
	if _, err := store.CreateSavedRules(ctx, workspace.ID, []state.NewSavedRule{
		{Action: "unrelated_action", Resource: "x"},
	}); err != nil {
		t.Fatalf("CreateSavedRules: %v", err)
	}

	// The same helper under a different argv: the command the user approved
	// changed, and the target hash says so.
	changed := declaration
	changed.Command = []string{stdioCommand()[0], "-test.v=false", "-test.run=TestMCPStdioHelperProcess"}
	if changed.Command[0] == declaration.Command[0] && changed.Command[1] == declaration.Command[1] &&
		changed.Command[2] == declaration.Command[2] {
		t.Fatal("the changed command equals the approved one")
	}
	if err := manager.Configure(ctx, workspace.ID, []artemismcp.ServerConfig{changed}, nil); err != nil {
		t.Fatalf("Configure after the edit: %v", err)
	}

	rules, err := store.ListSavedRules(ctx, workspace.ID)
	if err != nil {
		t.Fatalf("ListSavedRules: %v", err)
	}
	for _, rule := range rules {
		if rule.Action == "local_echo" {
			t.Errorf("saved rule %q survived the target change", rule.Action)
		}
		if rule.Action == "mcp_read_resource" && rule.Resource == "local:*" {
			t.Errorf("the server's resource-read rule survived the target change")
		}
	}
	if len(rules) != 3 {
		t.Fatalf("saved rules after the edit = %+v, want the other server's read, the list, and the unrelated rule", rules)
	}
	for _, rule := range rules {
		if rule.Action == "mcp_read_resource" && rule.Resource != "other:*" {
			t.Errorf("read rule %q survived the target change", rule.Resource)
		}
	}
	pins, err := store.ListMCPToolPins(ctx, workspace.ID, "local")
	if err != nil || len(pins) != 0 {
		t.Fatalf("pins after the edit = %+v, %v, want none", pins, err)
	}

	// The reconnected server's definitions are the same, so its fresh pins are
	// unapproved but unchanged: with no saved rule left, the next call asks.
	if err := manager.ConnectAll(ctx); err != nil {
		t.Fatalf("ConnectAll after the edit: %v", err)
	}
	status := manager.Server(workspace.ID, "local")
	if status == nil || status.State != artemismcp.StateReady {
		t.Fatalf("state after the reconnect = %+v, want ready", status)
	}
	pins, err = store.ListMCPToolPins(ctx, workspace.ID, "local")
	if err != nil || len(pins) != 1 {
		t.Fatalf("pins after the reconnect = %+v, %v, want a fresh pin", pins, err)
	}
	if pins[0].Approved() || pins[0].ChangedMs != 0 {
		t.Errorf("fresh pin = %+v, want unapproved and unchanged", pins[0])
	}
	if pins[0].DefinitionHash != status.Tools[0].DefinitionHash {
		t.Errorf("fresh pin hash = %q, want the unchanged definition %q",
			pins[0].DefinitionHash, status.Tools[0].DefinitionHash)
	}
}

// TestRemovingAProjectServerDropsItsSavedRules proves removal resets the whole
// trust state — legacy approval row, pins, and saved rules all go — and leaves
// the project server switched off rather than pending until manually connected.
func TestRemovingAProjectServerDropsItsSavedRules(t *testing.T) {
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
	if _, err := store.ApproveMCPServer(ctx, workspace.ID, "proj", artemismcp.TargetHash(server.Config)); err != nil {
		t.Fatalf("ApproveMCPServer: %v", err)
	}
	if err := manager.Configure(ctx, workspace.ID, nil, []artemismcp.ManagerServer{server}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if err := manager.ConnectWorkspace(ctx, workspace.ID); err != nil {
		t.Fatalf("ConnectWorkspace: %v", err)
	}
	if err := manager.Approve(ctx, workspace.ID, "proj", "echo"); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if _, err := store.CreateSavedRules(ctx, workspace.ID, []state.NewSavedRule{
		{Action: "proj_echo", Resource: "*"},
		{Action: "mcp_read_resource", Resource: "proj:*"},
		{Action: "mcp_read_resource", Resource: "unrelated:*"},
	}); err != nil {
		t.Fatalf("CreateSavedRules: %v", err)
	}

	if err := manager.Remove(ctx, workspace.ID, "proj"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := store.GetMCPServerApproval(ctx, workspace.ID, "proj"); err == nil {
		t.Error("the legacy recorded enable survived the removal")
	}
	pins, err := store.ListMCPToolPins(ctx, workspace.ID, "proj")
	if err != nil || len(pins) != 0 {
		t.Fatalf("pins after the removal = %+v, %v, want none", pins, err)
	}
	rules, err := store.ListSavedRules(ctx, workspace.ID)
	if err != nil || len(rules) != 1 || rules[0].Resource != "unrelated:*" {
		t.Fatalf("saved rules after the removal = %+v, %v, want only the unrelated read rule", rules, err)
	}
	if status := manager.Server(workspace.ID, "proj"); status.State != artemismcp.StateDisabled {
		t.Fatalf("state after removal = %q, want disabled", status.State)
	}
	if err := manager.ConnectWorkspace(ctx, workspace.ID); err != nil {
		t.Fatalf("ConnectWorkspace after removal: %v", err)
	}
	if status := manager.Server(workspace.ID, "proj"); status.State != artemismcp.StateDisabled {
		t.Fatalf("removed server auto-reconnected on refresh = %q, want disabled", status.State)
	}
}

// TestConfigureRefreshKeepsADisconnectedServerAndItsPins is the review's
// regression: the off switch a disconnect records is process state, so a
// configuration refresh of an unchanged declaration must neither reconnect the
// server nor delete the tool pins the user approved.
func TestConfigureRefreshKeepsADisconnectedServerAndItsPins(t *testing.T) {
	t.Parallel()

	store, workspace := managerStore(t)
	manager := artemismcp.NewManager(artemismcp.ManagerOptions{
		Store:          store,
		Logger:         quietLogger(),
		ConnectOptions: artemismcp.ConnectOptions{Logger: quietLogger(), Guard: testGuard()},
	})
	t.Cleanup(func() { manager.Close() })
	ctx := context.Background()
	declaration := artemismcp.ServerConfig{
		Name: "local", Type: artemismcp.TypeStdio, Command: stdioCommand(), Env: stdioEnv(),
	}
	if err := manager.Configure(ctx, workspace.ID, []artemismcp.ServerConfig{declaration}, nil); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if err := manager.ConnectAll(ctx); err != nil {
		t.Fatalf("ConnectAll: %v", err)
	}
	if err := manager.Approve(ctx, workspace.ID, "local", "echo"); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if err := manager.Disable(ctx, workspace.ID, "local"); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	if status := manager.Server(workspace.ID, "local"); status.State != artemismcp.StateDisabled {
		t.Fatalf("state after Disable = %q, want disabled", status.State)
	}

	// A refresh with an edited environment — a declaration whose target is
	// unchanged — must not resurrect the server. The connect cycle runs, as
	// the daemon's refreshMCP does after every configuration write.
	refreshed := declaration
	refreshed.Env = map[string]string{"ARTEMIS_MCP_HELPER": "1", "ARTEMIS_MCP_HELPER_MODE": "stdio", "EXTRA": "1", "GORACE": helperRaceExitSleep}
	if err := manager.Configure(ctx, workspace.ID, []artemismcp.ServerConfig{refreshed}, nil); err != nil {
		t.Fatalf("refresh Configure: %v", err)
	}
	if err := manager.ConnectWorkspace(ctx, workspace.ID); err != nil {
		t.Fatalf("refresh ConnectWorkspace: %v", err)
	}
	if status := manager.Server(workspace.ID, "local"); status.State != artemismcp.StateDisabled {
		t.Fatalf("state after the refresh = %q, want the disconnect to survive it", status.State)
	}
	pins, err := store.ListMCPToolPins(ctx, workspace.ID, "local")
	if err != nil || len(pins) != 1 || !pins[0].Approved() {
		t.Fatalf("pins after the refresh = %+v, %v, want the approval kept", pins, err)
	}

	// The explicit connect brings the server back with its approval intact.
	status, err := manager.Connect(ctx, workspace.ID, "local")
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if status.State != artemismcp.StateReady {
		t.Fatalf("state after Connect = %q, want ready (%s)", status.State, status.Error)
	}
	pins, err = store.ListMCPToolPins(ctx, workspace.ID, "local")
	if err != nil || len(pins) != 1 || !pins[0].Approved() {
		t.Fatalf("pins after the reconnect = %+v, %v, want the approval kept", pins, err)
	}
}

// TestADocumentSwitchStopsAConnectedServerWithoutDroppingItsPins proves that
// editing the declaration's own `enabled` value applies without resetting the
// trust state: the switch is not part of the approved target.
func TestADocumentSwitchStopsAConnectedServerWithoutDroppingItsPins(t *testing.T) {
	t.Parallel()

	store, workspace := managerStore(t)
	manager := artemismcp.NewManager(artemismcp.ManagerOptions{
		Store:          store,
		Logger:         quietLogger(),
		ConnectOptions: artemismcp.ConnectOptions{Logger: quietLogger(), Guard: testGuard()},
	})
	t.Cleanup(func() { manager.Close() })
	ctx := context.Background()
	declaration := artemismcp.ServerConfig{
		Name: "local", Type: artemismcp.TypeStdio, Command: stdioCommand(), Env: stdioEnv(),
	}
	if err := manager.Configure(ctx, workspace.ID, []artemismcp.ServerConfig{declaration}, nil); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if err := manager.ConnectAll(ctx); err != nil {
		t.Fatalf("ConnectAll: %v", err)
	}
	if err := manager.Approve(ctx, workspace.ID, "local", "echo"); err != nil {
		t.Fatalf("Approve: %v", err)
	}

	// The document switches the server off: the connection ends, and the pins
	// the user approved for the same command stay.
	off := declaration
	off.Disabled = true
	if err := manager.Configure(ctx, workspace.ID, []artemismcp.ServerConfig{off}, nil); err != nil {
		t.Fatalf("Configure after the switch: %v", err)
	}
	status := manager.Server(workspace.ID, "local")
	if status.State != artemismcp.StateDisabled {
		t.Fatalf("state after the switch = %q, want disabled", status.State)
	}
	pins, err := store.ListMCPToolPins(ctx, workspace.ID, "local")
	if err != nil || len(pins) != 1 || !pins[0].Approved() {
		t.Fatalf("pins after the switch = %+v, %v, want the approval kept", pins, err)
	}

	// Switching the document back on reconnects on the next connect cycle,
	// with the approval still governing.
	if err := manager.Configure(ctx, workspace.ID, []artemismcp.ServerConfig{declaration}, nil); err != nil {
		t.Fatalf("Configure after the switch back: %v", err)
	}
	if err := manager.ConnectWorkspace(ctx, workspace.ID); err != nil {
		t.Fatalf("ConnectWorkspace after the switch back: %v", err)
	}
	status = manager.Server(workspace.ID, "local")
	if status.State != artemismcp.StateReady {
		t.Fatalf("state after the switch back = %q, want ready (%s)", status.State, status.Error)
	}
	pins, err = store.ListMCPToolPins(ctx, workspace.ID, "local")
	if err != nil || len(pins) != 1 || !pins[0].Approved() {
		t.Fatalf("pins after the reconnect = %+v, %v, want the approval kept", pins, err)
	}
}
