package ui

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func desktopSessionSyncVariant(t *testing.T, directory, worktreeRoot string, available *bool) string {
	t.Helper()
	var raw map[string]any
	if err := json.Unmarshal([]byte(wireSessionSync()), &raw); err != nil {
		t.Fatalf("parse sync fixture: %v", err)
	}
	sess, ok := raw["session"].(map[string]any)
	if !ok {
		t.Fatalf("sync fixture lacks session object: %v", raw)
	}
	sess["status"] = "idle"
	sess["directory"] = directory
	if worktreeRoot != "" {
		sess["worktreeRoot"] = worktreeRoot
	}
	if available != nil {
		sess["directoryAvailable"] = *available
	}
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func countRole(tt *ui.Tester, role ui.Role) int {
	n := 0
	for _, a := range tt.AccessAll() {
		if a.Role == role && a.Bounds.W > 0 && a.Bounds.H > 0 {
			n++
		}
	}
	return n
}

// TestDesktopWorktreeDeletedDirectoryHidesComposer proves a worktree session
// whose directory is gone renders the read-only banner instead of the composer,
// while an ordinary healthy session renders its composer input.
func TestDesktopWorktreeDeletedDirectoryHidesComposer(t *testing.T) {
	falseVal := false
	roSync := desktopSessionSyncVariant(t, "/state/worktrees/ws123456/ab12", "/state/worktrees/ws123456/ab12", &falseVal)
	hRO := newDesktopHarnessWith(t, roSync)
	hRO.tt.Frame()
	if !hRO.tt.HasText("Worktree directory deleted") {
		t.Error("read-only banner text not rendered for missing worktree directory")
	}
	roVisible := false
	for _, a := range hRO.tt.AccessAll() {
		if strings.Contains(a.Name, "Worktree directory deleted") && a.Bounds.W > 0 {
			roVisible = true
		}
	}
	if !roVisible {
		t.Error("read-only banner not visible in a11y tree")
	}
	if n := countRole(hRO.tt, ui.RoleTextField); n != 0 {
		t.Errorf("read-only session rendered %d editable text fields, want 0", n)
	}

	okSync := desktopSessionSyncVariant(t, "/repo", "", nil)
	hOK := newDesktopHarnessWith(t, okSync)
	hOK.tt.Frame()
	if hOK.tt.HasText("Worktree directory deleted") {
		t.Error("healthy session rendered the worktree deleted banner")
	}
	if n := countRole(hOK.tt, ui.RoleTextField); n == 0 {
		t.Error("healthy session rendered no composer text field (control failed)")
	}
}

func waitDesktopCond(t *testing.T, h *desktopHarness, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		h.tt.Frame()
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	h.tt.Frame()
	t.Fatalf("timed out waiting for %s", what)
}

// TestDesktopWorktreeDraftToggleSelectAndSendThroughOrchestration drives the
// real draft UI: checkbox click, branch dropdown pick of feature, Send click.
// It must call /worktree-creations with base=feature and never legacy POST /sessions.
func TestDesktopWorktreeDraftToggleSelectAndSendThroughOrchestration(t *testing.T) {
	h := newDesktopHarness(t)
	wsPath := "/api/v1/workspaces/" + wireWorkspace + "/worktree-refs"
	h.fake.setRoute(http.MethodGet, wsPath, http.StatusOK, `{
		"isGit":true,"head":{"sha":"abcdef1234567890","branch":"main"},
		"localBranches":["main","feature"],"remoteBranches":[],"includeEntries":[".env"]
	}`)
	targetSession := draftTestSession
	h.fake.setRoute(http.MethodPost, "/api/v1/worktree-creations", http.StatusOK, `{
		"id":"wtc_desktop1","clientRequestID":"cr-x","workspaceID":"`+wireWorkspace+`",
		"phase":"done","sessionID":"`+targetSession+`","created":20
	}`)
	okSync := desktopSessionSyncVariant(t, "/state/worktrees/ws123456/abcd", "/state/worktrees/ws123456/abcd", nil)
	var syncMap map[string]any
	_ = json.Unmarshal([]byte(okSync), &syncMap)
	syncMap["session"].(map[string]any)["id"] = targetSession
	newSync, _ := json.Marshal(syncMap)
	h.fake.setSync(targetSession, string(newSync))
	h.fake.setSummaries(`{"items":[{"id":"` + targetSession + `","workspaceID":"` + wireWorkspace +
		`","directory":"/state/worktrees/ws123456/abcd","title":"WT session","status":"idle","depth":0,"created":20,"updated":20}]}`)

	h.d.startDraft(wireWorkspace)
	h.tt.Frame()
	waitDesktopCond(t, h, "worktree toggle to load Git refs", func() bool {
		return h.tt.HasText("worktree")
	})
	// Placement: checkbox sits on the SAME repository row as the project chip, to its right.
	var projectBtn ui.AccessInfo
	foundProj := false
	for _, a := range h.tt.AccessAll() {
		if strings.HasPrefix(a.Name, "Project: ") {
			projectBtn = a
			foundProj = true
			break
		}
	}
	wtBox, hasWT := h.tt.Access("worktree")
	if !foundProj || !hasWT {
		t.Fatalf("repo row geometry lookup failed: project=%v worktree=%v", foundProj, hasWT)
	}
	assertSameRepoRow(t, projectBtn.Bounds, wtBox.Bounds, "unchecked worktree toggle")
	if _, hasBranch := h.tt.Access("worktree: main"); hasBranch {
		t.Error("branch capsule should not appear while worktree unchecked")
	}

	if err := h.tt.Click("worktree"); err != nil {
		t.Fatalf("click worktree checkbox: %v", err)
	}
	h.tt.Frame()
	if draft := h.d.drafts[wireWorkspace]; draft == nil || !draft.worktree {
		t.Fatal("worktree toggle click did not set draft.worktree")
	}
	// Branch capsule sits on the SAME row as project chip (not below it).
	if branchBox, ok := h.tt.Access("worktree: main"); !ok {
		t.Fatal("branch capsule label missing when checked")
	} else {
		assertSameRepoRow(t, projectBtn.Bounds, branchBox.Bounds, "branch capsule")
	}
	// Open branch dropdown and pick feature.
	if err := h.tt.Click("worktree: main"); err != nil {
		t.Fatalf("open branch menu: %v", err)
	}
	// ChooseMenuItem selects from the open popover menu.
	if err := h.tt.ChooseMenuItem("feature"); err != nil {
		t.Fatalf("ChooseMenuItem feature: %v", err)
	}
	h.tt.Frame()
	if draft := h.d.drafts[wireWorkspace]; draft == nil || draft.worktreeRef != "feature" {
		t.Fatalf("draft worktreeRef after choosing feature = %+v", h.d.drafts[wireWorkspace])
	}
	// User decision: no verbose caption text below the repository row when checked.
	if h.tt.HasText("Uncommitted changes are not included") || h.tt.HasText(".worktreeinclude") {
		t.Error("verbose explanatory caption rendered on desktop draft card")
	}

	h.d.composer.setPrompt("worktree hello from ui")
	h.tt.Frame()
	if err := h.tt.Click("Send"); err != nil {
		t.Fatalf("click Send: %v", err)
	}
	waitDesktopCond(t, h, "navigation to worktree session", func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		return h.d.activeSessionID == targetSession && h.d.draftWorkspace == ""
	})
	if h.fake.postHits("/worktree-creations") != 1 {
		t.Errorf("worktree-creations POST count = %d, want 1", h.fake.postHits("/worktree-creations"))
	}
	if h.fake.postHits("/sessions") != 0 {
		t.Errorf("legacy POST /sessions count = %d, want 0", h.fake.postHits("/sessions"))
	}
	if h.fake.requestOrder("POST /api/v1/worktree-creations") < 0 {
		t.Error("worktree draft never called POST /api/v1/worktree-creations")
	}
	if order := h.fake.requestOrder("POST /api/v1/sessions"); order >= 0 {
		t.Errorf("worktree draft called legacy POST /api/v1/sessions at order %d", order)
	}
	last := h.fake.lastPost("/worktree-creations")
	var sent map[string]any
	if err := json.Unmarshal([]byte(last), &sent); err != nil {
		t.Fatalf("decode sent creation body: %v (%s)", err, last)
	}
	if sent["base"] != "feature" || !strings.Contains(sent["promptText"].(string), "worktree hello from ui") {
		t.Errorf("creation request body = %v, want base=feature and prompt text", sent)
	}
	// Draft map cleared after successful send.
	if _, kept := h.d.drafts[wireWorkspace]; kept {
		t.Error("worktree draft still present in drafts map after successful creation")
	}
}

func assertSameRepoRow(t *testing.T, project, item ui.Rect, what string) {
	t.Helper()
	cy := item.Y + item.H/2
	if cy < project.Y-2 || cy > project.Y+project.H+2 {
		t.Errorf("%s center Y %.1f outside repo row band [%.1f, %.1f] — not on the repository row", what, cy, project.Y, project.Y+project.H)
	}
}
