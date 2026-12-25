package mobileui

import (
	"testing"
	"time"

	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// Deleting an open session leaves the session page even when navigation
// stacked more than one route for that session, and clears saved session.
func TestDeleteOpenSessionPopsEveryStackedRoute(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setSync(wireSession, strings.Replace(wireSessionSync(), `"status":"busy"`, `"status":"idle"`, 1))
	reloadSummaries(t, h, strings.Replace(wireSummaries(), `"status":"busy"`, `"status":"idle"`, 1))
	h.fake.setRoute("DELETE", "/api/v1/sessions/"+wireSession, 204, "")
	h.openWorkspacesPage()

	h.m.pushSessionsPath(sessionDetailPath(wireWorkspace, wireSession))
	h.m.mu.Lock()
	h.m.deleteSessionID = wireSession
	h.m.mu.Unlock()

	h.m.deleteSession(wireSession)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		h.tt.Frame()
		top := h.m.topRoute()
		stillOpen := h.m.activeSessionID == wireSession || h.m.deleteSessionID != "" ||
			(top.kind == routeSessionPage && string(top.session) == wireSession)
		if !stillOpen {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if h.m.activeSessionID == wireSession {
		t.Fatal("deleted session is still the active session")
	}
	top := h.m.topRoute()
	if top.kind == routeSessionPage && string(top.session) == wireSession {
		t.Fatalf("router still on the deleted session: %+v (path %q)", top, h.m.sessionsRouter.Path())
	}
}

// Opening a specific panel tab from a session route keeps that tab across
// the next workspace-panel sync, and uses the route's workspace when the
// session projection is not cached yet.
func TestOpenMobilePanelTabSurvivesWorkspaceSync(t *testing.T) {
	m := &Mobile{}
	ws := clientcore.ParseID("ws_tab_test")
	m.sessionsRouter = ui.NewRouter(sessionDetailPath(string(ws), "ses_tab_test"))
	m.curSessionsPath = sessionDetailPath(string(ws), "ses_tab_test")
	m.activeSessionID = "ses_tab_test"

	m.openMobilePanelTab(mobilePanelTabFiles)
	m.syncMobilePanelWorkspace()

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.panelTab != mobilePanelTabFiles {
		t.Fatalf("panel tab after sync = %q, want files", m.panelTab)
	}
	if m.panelWorkspaceKey != string(ws) {
		t.Errorf("panel workspace key = %q, want %q", m.panelWorkspaceKey, ws)
	}
}

// ARTEMIS_MOBILE_WINDOW_SIZE overrides the phone-sized desktop window only
// for plausible phone/tablet dimensions. Uses Setenv, so not parallel.
func TestMobileWindowSizeEnv(t *testing.T) {
	t.Setenv("ARTEMIS_MOBILE_WINDOW_SIZE", "")
	if w, h := mobileWindowSize(); w != 390 || h != 844 {
		t.Errorf("default mobile window = %dx%d, want 390x844", w, h)
	}
	t.Setenv("ARTEMIS_MOBILE_WINDOW_SIZE", "1100x800")
	if w, h := mobileWindowSize(); w != 1100 || h != 800 {
		t.Errorf("tablet mobile window = %dx%d, want 1100x800", w, h)
	}
	t.Setenv("ARTEMIS_MOBILE_WINDOW_SIZE", "bad")
	if w, h := mobileWindowSize(); w != 390 || h != 844 {
		t.Errorf("malformed mobile window = %dx%d, want default 390x844", w, h)
	}
}
