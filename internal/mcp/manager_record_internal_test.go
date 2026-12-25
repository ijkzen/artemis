package mcp

import (
	"context"
	"sync"
	"testing"
)

// statusRecord is one OnStatus delivery the test collects.
type statusRecord struct {
	workspace string
	server    string
	report    StatusReport
	change    StatusChange
}

// TestRecordAnnouncesReplacementConnectionDeltas proves the status callback
// reports every recorded transition but a connecting one, a first connection
// announces no delta, and a replacement connection diffs its tool and
// resource lists against the connection it replaced — added, changed, and
// the resource-list flag — with the announced set kept across a failure.
func TestRecordAnnouncesReplacementConnectionDeltas(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var reports []statusRecord
	manager := NewManager(ManagerOptions{
		OnStatus: func(workspaceID, server string, report StatusReport, change StatusChange) {
			mu.Lock()
			defer mu.Unlock()
			reports = append(reports, statusRecord{workspace: workspaceID, server: server, report: report, change: change})
		},
	})
	t.Cleanup(func() { manager.Close() })

	live := &liveServer{cfg: ManagerServer{
		Config: ServerConfig{Name: "local", Type: TypeStdio, Command: []string{"fixture"}},
	}}
	first := &Conn{
		tools:     []Tool{{Name: "echo", DefinitionHash: "hash-1"}},
		resources: []Resource{{URI: "stdio://doc"}},
	}
	manager.record("ws_1", live, StateConnecting, "", nil)
	manager.record("ws_1", live, StateReady, "", first)

	mu.Lock()
	got := append([]statusRecord(nil), reports...)
	reports = nil
	mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("the first connect produced %d reports, want only the ready one (connecting is silent)", len(got))
	}
	if got[0].report.State != StateReady || got[0].report.ToolCount != 1 || got[0].report.ProtocolVersion != "" {
		t.Fatalf("the first report = %+v, want the ready state and one tool", got[0].report)
	}
	if len(got[0].change.Added)+len(got[0].change.Removed)+len(got[0].change.Changed) != 0 || got[0].change.ResourcesChanged {
		t.Fatalf("the first connection announced a delta: %+v", got[0].change)
	}

	// A failure drops the connection but keeps the announced set.
	manager.record("ws_1", live, StateFailed, "boom", nil)
	mu.Lock()
	got = append([]statusRecord(nil), reports...)
	reports = nil
	mu.Unlock()
	if len(got) != 1 || got[0].report.State != StateFailed || got[0].report.Err != "boom" {
		t.Fatalf("the failure report = %+v, want the failed state and its error", got)
	}

	// The replacement presents a changed echo, a new grep, and a moved
	// resource list.
	second := &Conn{
		tools: []Tool{
			{Name: "echo", DefinitionHash: "hash-2"},
			{Name: "grep", DefinitionHash: "hash-3"},
		},
		resources: []Resource{{URI: "stdio://doc-2"}},
	}
	manager.record("ws_1", live, StateReady, "", second)
	mu.Lock()
	got = append([]statusRecord(nil), reports...)
	reports = nil
	mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("the replacement produced %d reports, want one", len(got))
	}
	change := got[0].change
	if len(change.Added) != 1 || change.Added[0] != "grep" {
		t.Errorf("added = %v, want [grep]", change.Added)
	}
	if len(change.Changed) != 1 || change.Changed[0] != "echo" {
		t.Errorf("changed = %v, want [echo]", change.Changed)
	}
	if len(change.Removed) != 0 {
		t.Errorf("removed = %v, want none", change.Removed)
	}
	if !change.ResourcesChanged {
		t.Errorf("the moved resource list did not report the change")
	}

	// A same-set reconnect announces nothing.
	manager.record("ws_1", live, StateReady, "", second)
	mu.Lock()
	got = append([]statusRecord(nil), reports...)
	reports = nil
	mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("the same-set reconnect produced %d reports, want one", len(got))
	}
	change = got[0].change
	if len(change.Added)+len(change.Removed)+len(change.Changed) != 0 || change.ResourcesChanged {
		t.Errorf("the same-set reconnect announced a delta: %+v", change)
	}
}

// TestConnectOneKeepsAnExistingReadyConnection proves an automatic
// ConnectWorkspace pass leaves an already-connected server untouched rather
// than opening and orphaning a replacement connection on every refresh.
func TestConnectOneKeepsAnExistingReadyConnection(t *testing.T) {
	t.Parallel()

	manager := NewManager(ManagerOptions{})
	t.Cleanup(func() { manager.Close() })
	conn := &Conn{}
	live := &liveServer{
		cfg:   ManagerServer{Config: ServerConfig{Name: "proj", Type: TypeHTTP, URL: "https://example.com/mcp"}},
		state: StateReady,
		conn:  conn,
	}
	manager.spaces["ws_1"] = map[string]*liveServer{"proj": live}
	if err := manager.connectOne(context.Background(), "ws_1", live); err != nil {
		t.Fatalf("connectOne: %v", err)
	}
	if live.conn != conn || live.state != StateReady {
		t.Fatalf("connectOne replaced a settled connection: conn=%p want %p, state=%q", live.conn, conn, live.state)
	}
}
