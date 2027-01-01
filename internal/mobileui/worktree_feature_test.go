package mobileui

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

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

// TestMobileWorktreeToggleSitsOnRepositoryRow pins the repository-row placement:
// worktree checkbox and branch capsule share the project chip's row on mobile.
func TestMobileWorktreeToggleSitsOnRepositoryRow(t *testing.T) {
	h := newMobileHarnessSync(t, wireSessionSync(), "")
	refsBody := `{"isGit":true,"head":{"sha":"9e6d2f7a1b3c","branch":"main"},"localBranches":["main","feature/login"],"remoteBranches":[],"includeEntries":[]}`
	h.fake.setRoute(http.MethodGet, "/api/v1/workspaces/"+wireWorkspace+"/worktree-refs", http.StatusOK, refsBody)
	h.m.openDraft(wireWorkspace)
	h.tt.Advance(450 * time.Millisecond)
	h.tt.Frame()
	waitForCondition(t, h.tt, func() bool { return h.tt.HasText("worktree") }, "mobile worktree toggle loaded")
	h.tt.Frame()

	var proj ui.AccessInfo
	foundProj := false
	for _, a := range h.tt.AccessAll() {
		if strings.HasPrefix(a.Name, "Project: ") {
			proj, foundProj = a, true
			break
		}
	}
	wt, hasWT := h.tt.Access("worktree")
	if !foundProj || !hasWT {
		t.Fatalf("mobile repo row lookup failed: project=%v worktree=%v", foundProj, hasWT)
	}
	cy := wt.Bounds.Y + wt.Bounds.H/2
	if cy < proj.Bounds.Y-2 || cy > proj.Bounds.Y+proj.Bounds.H+2 {
		t.Errorf("mobile worktree toggle not on repo row: toggle Y=%.1f repo Y=[%.1f,%.1f]", cy, proj.Bounds.Y, proj.Bounds.Y+proj.Bounds.H)
	}
	if wt.Bounds.X <= proj.Bounds.X+proj.Bounds.W {
		t.Errorf("mobile worktree toggle should sit to the right of project chip: toggle X=%.1f proj right=%.1f", wt.Bounds.X, proj.Bounds.X+proj.Bounds.W)
	}
	if wt.Bounds.X+wt.Bounds.W > 390 {
		t.Errorf("mobile worktree toggle overflows screen width: right=%.1f", wt.Bounds.X+wt.Bounds.W)
	}
	if err := h.tt.Click("worktree"); err != nil {
		t.Fatalf("click mobile worktree: %v", err)
	}
	h.tt.Frame()
	// Composer is bottom-anchored: notes added below expand it upward, so re-read
	// the project chip bounds after checking before comparing rows.
	projAfter := proj
	for _, a := range h.tt.AccessAll() {
		if strings.HasPrefix(a.Name, "Project: ") {
			projAfter = a
			break
		}
	}
	if br, ok := h.tt.Access("worktree: main"); !ok {
		t.Error("mobile branch capsule missing when checked")
	} else {
		bcy := br.Bounds.Y + br.Bounds.H/2
		if bcy < projAfter.Bounds.Y-2 || bcy > projAfter.Bounds.Y+projAfter.Bounds.H+2 {
			t.Errorf("mobile branch capsule not on repo row: centerY=%.1f row=[%.1f,%.1f]", bcy, projAfter.Bounds.Y, projAfter.Bounds.Y+projAfter.Bounds.H)
		}
	}
	if wtAfter, ok := h.tt.Access("worktree"); !ok {
		t.Error("worktree toggle missing after check")
	} else if wcy := wtAfter.Bounds.Y + wtAfter.Bounds.H/2; wcy < projAfter.Bounds.Y-2 || wcy > projAfter.Bounds.Y+projAfter.Bounds.H+2 {
		t.Errorf("worktree toggle moved off repo row after check: centerY=%.1f row=[%.1f,%.1f]", wcy, projAfter.Bounds.Y, projAfter.Bounds.Y+projAfter.Bounds.H)
	}
	if _, ok := h.tt.Access("worktree"); !ok {
		t.Error("mobile worktree checkbox still present when branch capsule shown")
	}
}
