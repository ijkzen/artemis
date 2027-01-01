package mobileui

import (
	"encoding/json"
	"testing"

	"github.com/egoist/mygo/ui"
)

// TestMobileWorktreeDeletedDirectoryHidesComposer proves mobile session pages
// swap the composer for the read-only banner only when directoryAvailable=false.
func TestMobileWorktreeDeletedDirectoryHidesComposer(t *testing.T) {
	var raw map[string]any
	if err := json.Unmarshal([]byte(wireSessionSync()), &raw); err != nil {
		t.Fatalf("parse mobile sync: %v", err)
	}
	sess := raw["session"].(map[string]any)
	sess["status"] = "idle"
	sess["directory"] = "/state/worktrees/abcd"
	sess["worktreeRoot"] = "/state/worktrees/abcd"
	sess["directoryAvailable"] = false
	roBytes, _ := json.Marshal(raw)
	hRO := newMobileHarnessSync(t, string(roBytes), "")
	hRO.tt.Frame()
	if !hRO.tt.HasText("The worktree directory was deleted") {
		t.Error("mobile read-only session did not render worktree read-only banner")
	}
	for _, a := range hRO.tt.AccessAll() {
		if a.Role == ui.RoleTextField && a.Bounds.W > 0 {
			t.Errorf("mobile read-only session still rendered an editable text field: %+v", a.Name)
		}
	}

	sess["directoryAvailable"] = true
	okBytes, _ := json.Marshal(raw)
	hOK := newMobileHarnessSync(t, string(okBytes), "")
	hOK.tt.Frame()
	if hOK.tt.HasText("The worktree directory was deleted") {
		t.Error("mobile healthy session rendered read-only banner")
	}
	foundField := false
	for _, a := range hOK.tt.AccessAll() {
		if a.Role == ui.RoleTextField && a.Bounds.W > 0 {
			foundField = true
		}
	}
	if !foundField {
		t.Error("mobile healthy session rendered no composer text field (control failed)")
	}
}
