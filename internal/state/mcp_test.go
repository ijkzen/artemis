package state_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
)

func TestMCPToolPinsRecordApprovalAndChange(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}

	// A tool seen for the first time is unapproved: the pin exists so a later
	// call can compare, but nothing was approved yet.
	pins, err := store.SyncMCPToolPins(ctx, workspace.ID, "docs", []state.MCPToolDefinition{
		{Tool: "search", Hash: "aaaa"},
	})
	if err != nil {
		t.Fatalf("SyncMCPToolPins: %v", err)
	}
	if len(pins) != 1 || pins[0].ApprovedMs != 0 || pins[0].ChangedMs != 0 {
		t.Fatalf("first pins = %+v, want an unapproved unchanged pin", pins)
	}
	if pins[0].ID() != "docs\x00search" {
		t.Errorf("pin ID = %q, want the server and tool", pins[0].ID())
	}

	// Approving records the current hash.
	approved, err := store.ApproveMCPTool(ctx, workspace.ID, "docs", "search", "aaaa")
	if err != nil {
		t.Fatalf("ApproveMCPTool: %v", err)
	}
	if approved.ApprovedMs == 0 || approved.ChangedMs != 0 {
		t.Fatalf("approved = %+v, want an approval and no change", approved)
	}

	// Re-advertising the same hash keeps the approval.
	same, err := store.SyncMCPToolPins(ctx, workspace.ID, "docs", []state.MCPToolDefinition{
		{Tool: "search", Hash: "aaaa"},
	})
	if err != nil {
		t.Fatalf("Sync again: %v", err)
	}
	if same[0].ApprovedMs != approved.ApprovedMs || same[0].ChangedMs != 0 {
		t.Fatalf("unchanged pin = %+v, want the approval preserved", same[0])
	}
	if !same[0].Approved() {
		t.Error("unchanged pin reports not approved")
	}

	// A different hash marks the change and forces re-approval.
	changed, err := store.SyncMCPToolPins(ctx, workspace.ID, "docs", []state.MCPToolDefinition{
		{Tool: "search", Hash: "bbbb"},
	})
	if err != nil {
		t.Fatalf("Sync changed: %v", err)
	}
	if changed[0].ChangedMs == 0 || changed[0].DefinitionHash != "bbbb" {
		t.Fatalf("changed pin = %+v, want the new hash and a change time", changed[0])
	}
	if changed[0].Approved() {
		t.Error("changed pin still reports approved")
	}

	// Approving the new definition clears the change marker.
	reapproved, err := store.ApproveMCPTool(ctx, workspace.ID, "docs", "search", "bbbb")
	if err != nil {
		t.Fatalf("ApproveMCPTool again: %v", err)
	}
	if reapproved.ChangedMs != 0 || !reapproved.Approved() {
		t.Fatalf("reapproved = %+v, want a cleared change marker", reapproved)
	}

	// A removed tool's pin is dropped, so a re-added tool starts unapproved.
	if _, err := store.SyncMCPToolPins(ctx, workspace.ID, "docs", nil); err != nil {
		t.Fatalf("Sync removed: %v", err)
	}
	remaining, err := store.ListMCPToolPins(ctx, workspace.ID, "docs")
	if err != nil || len(remaining) != 0 {
		t.Fatalf("pins after removal = %+v, %v", remaining, err)
	}
}

func TestMCPToolPinIsScopedToTheWorkspace(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	first, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	second, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	if _, err := store.SyncMCPToolPins(ctx, first.ID, "docs", []state.MCPToolDefinition{
		{Tool: "search", Hash: "aaaa"},
	}); err != nil {
		t.Fatalf("SyncMCPToolPins: %v", err)
	}
	if _, err := store.ApproveMCPTool(ctx, first.ID, "docs", "search", "aaaa"); err != nil {
		t.Fatalf("ApproveMCPTool: %v", err)
	}
	pins, err := store.ListMCPToolPins(ctx, second.ID, "docs")
	if err != nil {
		t.Fatalf("ListMCPToolPins: %v", err)
	}
	if len(pins) != 0 {
		t.Fatalf("second workspace pins = %+v, want none", pins)
	}
	// Approving a tool with no pin is an error, not a silent insert: the pin
	// is written only from an observed definition.
	if _, err := store.ApproveMCPTool(ctx, second.ID, "docs", "search", "aaaa"); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("approve without a pin = %v, want ErrNotFound", err)
	}
}

// TestDeleteMCPServerTrustDropsPinsAndSavedRules proves a server's recorded
// trust is one unit: the pins and the saved rules its tools earned go in one
// transaction, nothing of other servers or actions is touched.
func TestDeleteMCPServerTrustDropsPinsAndSavedRules(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	if _, err := store.SyncMCPToolPins(ctx, workspace.ID, "docs", []state.MCPToolDefinition{
		{Tool: "search", Hash: "aaaa"},
	}); err != nil {
		t.Fatalf("SyncMCPToolPins: %v", err)
	}
	if _, err := store.SyncMCPToolPins(ctx, workspace.ID, "other", []state.MCPToolDefinition{
		{Tool: "list", Hash: "bbbb"},
	}); err != nil {
		t.Fatalf("SyncMCPToolPins: %v", err)
	}
	if _, err := store.CreateSavedRules(ctx, workspace.ID, []state.NewSavedRule{
		{Action: "docs_search", Resource: "*"},
		{Action: "other_list", Resource: "*"},
		{Action: "unrelated_action", Resource: "x"},
		// The server-scoped resource reads: the wildcard and one a user edit
		// narrowed to a URI.
		{Action: "mcp_read_resource", Resource: "docs:*"},
		{Action: "mcp_read_resource", Resource: "docs:file:///notes"},
		// A read of another server, a read under another action, and the
		// blanket resource-list rule all outlive docs.
		{Action: "mcp_read_resource", Resource: "other:*"},
		{Action: "mcp_read_resource", Resource: "docs_extra:*"},
		{Action: "unrelated_action", Resource: "docs:*"},
		{Action: "mcp_list_resources", Resource: "*"},
	}); err != nil {
		t.Fatalf("CreateSavedRules: %v", err)
	}

	if err := store.DeleteMCPServerTrust(ctx, workspace.ID, "docs", "mcp_read_resource", "docs:", []string{"docs_search"}); err != nil {
		t.Fatalf("DeleteMCPServerTrust: %v", err)
	}
	pins, err := store.ListMCPToolPins(ctx, workspace.ID, "docs")
	if err != nil || len(pins) != 0 {
		t.Fatalf("docs pins after the drop = %+v, %v, want none", pins, err)
	}
	kept, err := store.ListMCPToolPins(ctx, workspace.ID, "other")
	if err != nil || len(kept) != 1 {
		t.Fatalf("other pins after the drop = %+v, %v, want one", kept, err)
	}
	rules, err := store.ListSavedRules(ctx, workspace.ID)
	if err != nil {
		t.Fatalf("ListSavedRules: %v", err)
	}
	keptRules := make([]string, 0, len(rules))
	for _, rule := range rules {
		keptRules = append(keptRules, rule.Action+" "+rule.Resource)
	}
	want := []string{
		"other_list *",
		"unrelated_action x",
		"mcp_read_resource other:*",
		"mcp_read_resource docs_extra:*",
		"unrelated_action docs:*",
		"mcp_list_resources *",
	}
	if len(keptRules) != len(want) {
		t.Fatalf("saved rules after the drop = %v, want %v", keptRules, want)
	}
	for i, rule := range keptRules {
		if rule != want[i] {
			t.Errorf("kept rule %d = %q, want %q", i, rule, want[i])
		}
	}

	// Dropping a server with no recorded actions still clears its pins.
	if _, err := store.SyncMCPToolPins(ctx, workspace.ID, "bare", []state.MCPToolDefinition{
		{Tool: "probe", Hash: "cccc"},
	}); err != nil {
		t.Fatalf("SyncMCPToolPins: %v", err)
	}
	if err := store.DeleteMCPServerTrust(ctx, workspace.ID, "bare", "mcp_read_resource", "bare:", nil); err != nil {
		t.Fatalf("DeleteMCPServerTrust without actions: %v", err)
	}
	pins, err = store.ListMCPToolPins(ctx, workspace.ID, "bare")
	if err != nil || len(pins) != 0 {
		t.Fatalf("bare pins after the drop = %+v, %v, want none", pins, err)
	}
}

func TestMCPServerApprovalsCoverTheTargetHash(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}

	if _, err := store.GetMCPServerApproval(ctx, workspace.ID, "files"); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("GetMCPServerApproval = %v, want ErrNotFound", err)
	}
	approved, err := store.ApproveMCPServer(ctx, workspace.ID, "files", "hash-1")
	if err != nil {
		t.Fatalf("ApproveMCPServer: %v", err)
	}
	if approved.WorkspaceID != workspace.ID || approved.Server != "files" ||
		approved.TargetHash != "hash-1" || approved.ApprovedMs == 0 {
		t.Fatalf("approval = %+v", approved)
	}

	// Re-enabling with the same target is idempotent; a different target
	// replaces the hash, which is what forces a fresh enable after an edit.
	again, err := store.ApproveMCPServer(ctx, workspace.ID, "files", "hash-2")
	if err != nil {
		t.Fatalf("ApproveMCPServer again: %v", err)
	}
	if again.TargetHash != "hash-2" {
		t.Fatalf("re-approval = %+v, want the new hash", again)
	}

	// The approval is durable.
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reopened, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	stored, err := reopened.GetMCPServerApproval(ctx, workspace.ID, "files")
	if err != nil {
		t.Fatalf("GetMCPServerApproval after reopen: %v", err)
	}
	if stored.TargetHash != "hash-2" {
		t.Errorf("stored = %+v, want the durable hash", stored)
	}
	if err := reopened.DeleteMCPServerApproval(ctx, workspace.ID, "files"); err != nil {
		t.Fatalf("DeleteMCPServerApproval: %v", err)
	}
	if _, err := reopened.GetMCPServerApproval(ctx, workspace.ID, "files"); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("Get after delete = %v, want ErrNotFound", err)
	}
}

func TestMCPTrustAnchorsAreNeverExported(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	if _, err := store.ApproveMCPServer(ctx, workspace.ID, "files", "hash-1"); err != nil {
		t.Fatalf("ApproveMCPServer: %v", err)
	}
	if _, err := store.SyncMCPToolPins(ctx, workspace.ID, "files", []state.MCPToolDefinition{
		{Tool: "read", Hash: "aaaa"},
	}); err != nil {
		t.Fatalf("SyncMCPToolPins: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	var archive bytes.Buffer
	if err := store.ExportSession(ctx, session.ID, false, &archive); err != nil {
		t.Fatalf("ExportSession: %v", err)
	}
	// The archive is a gzip tarball; a trust anchor from another machine must
	// not travel with it.
	for _, needle := range [][]byte{
		[]byte("mcp_server_approvals"), []byte("mcp_tool_pins"), []byte("hash-1"), []byte("aaaa"),
	} {
		if bytes.Contains(archive.Bytes(), needle) {
			t.Errorf("export contains %q", needle)
		}
	}
}
