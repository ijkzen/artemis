package mobileui

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
)

// looseSummaries is the session list with one project session and one loose
// task, so the sidebar tests prove where each row lands.
func looseSummaries(looseID, looseSessionID string) string {
	return `{"items":[
	  {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	   "title":"Wire test","status":"busy","depth":0,"created":5,"updated":900},
	  {"id":"` + looseSessionID + `","workspaceID":"` + looseID + `","directory":"/tasks",
	   "title":"Loose errand","status":"idle","depth":0,"created":6,"updated":1000}
	]}`
}

// reloadSummaries suspends and resumes the connection after swapping the
// session list, so the shell refetches summaries.
func reloadSummaries(t *testing.T, h *mobileHarness, body string) {
	t.Helper()
	h.m.Suspend()
	deadline := time.Now().Add(10 * time.Second)
	for h.server.State() != clientkit.StateSuspended {
		if time.Now().After(deadline) {
			t.Fatalf("after suspend the connection is %s, want suspended", h.server.State())
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.fake.setSummaries(body)
	h.m.Resume()
	awaitLive(t, h.server)
}

// TestTabletSidebarTasksGroupAndLooseDraft protects the tablet sidebar's
// Tasks section: a loose session renders there, and its own action opens a
// loose draft labelled Tasks rather than a project.
func TestTabletSidebarTasksGroupAndLooseDraft(t *testing.T) {
	const looseSessionID = "ses_0192f3a2-7b1c-7d2e-8f3a-1234567890ab"
	h := newMobileHarness(t)
	looseID := string(clientcore.LooseWorkspaceID)
	reloadSummaries(t, h, looseSummaries(looseID, looseSessionID))
	h.tt.SetSize(1100, 844)

	deadline := time.Now().Add(10 * time.Second)
	for {
		h.tt.Frame()
		if _, ok := h.tt.Access("Session Loose errand"); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the loose task row never appeared in the tablet sidebar: %q", h.tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !h.tt.HasText("Tasks") {
		t.Fatalf("the tablet sidebar has no Tasks section: %q", h.tt.Texts())
	}
	if err := h.tt.Click("New task"); err != nil {
		t.Fatalf("start a loose task on the tablet: %v", err)
	}
	h.tt.Frame()
	top := h.m.topRoute()
	if !top.draft || string(top.workspace) != looseID {
		t.Fatalf("tablet new task opened route %+v, want a draft in %s", top, looseID)
	}
	if !h.tt.HasText("Tasks") {
		t.Errorf("the loose draft page did not name its section: %q", h.tt.Texts())
	}
}

// TestPhoneTasksCardOpensLooseTasksAndCreatesOne protects the phone entry
// point: the workspaces page leads with a single-line Tasks row that opens
// the loose list, and the new-session action there opens a loose draft whose
// send creates the session in the reserved workspace.
func TestPhoneTasksCardOpensLooseTasksAndCreatesOne(t *testing.T) {
	const created = "ses_0192f3a2-7b1c-7d2e-8f3a-1234567890ac"
	h := newMobileHarness(t)
	looseID := string(clientcore.LooseWorkspaceID)
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions", http.StatusCreated, fmt.Sprintf(
		`{"id":%q,"workspaceID":%q,"directory":"/tasks","title":"","status":"idle","depth":0,"created":10,"updated":10}`,
		created, looseID))
	h.fake.setSync(created, fmt.Sprintf(`{
	  "session": {"id":%q,"workspaceID":%q,"directory":"/tasks","title":"Loose errand","status":"idle","depth":0,"created":10,"updated":10},
	  "watermark": 3,
	  "messages": [], "inbox": [], "questions": [], "todos": [], "compactions": []
	}`, created, looseID))
	h.openWorkspacesPage()
	if h.tt.HasText("Tasks not bound to a project") {
		t.Fatalf("the Tasks row still shows its hint subtitle: %q", h.tt.Texts())
	}
	if err := h.tt.Click("Tasks"); err != nil {
		t.Fatalf("open the loose tasks list: %v", err)
	}
	h.tt.Frame()
	if top := h.m.topRoute(); top.kind != routeSessions || string(top.workspace) != looseID {
		t.Fatalf("Tasks card opened route %+v, want the loose session list", top)
	}
	if err := h.tt.Click("New session"); err != nil {
		t.Fatalf("open a loose draft: %v", err)
	}
	h.tt.Frame()
	if top := h.m.topRoute(); !top.draft || string(top.workspace) != looseID {
		t.Fatalf("new session opened route %+v, want a loose draft", top)
	}
	if err := h.tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the loose draft composer: %v", err)
	}
	h.tt.Type("loose errand")
	if err := h.tt.Click("Send"); err != nil {
		t.Fatalf("send the loose draft: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if body := h.fake.lastPost("/sessions"); strings.Contains(body, `"workspaceID":"`+looseID+`"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the phone never created a loose session: %q", h.fake.lastPost("/sessions"))
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Let the send's UI continuation settle before TempDir cleanup: the
	// draft page turns into the created session and saves navigation.
	for {
		if top := h.m.topRoute(); top.kind == routeSessionPage && !top.draft &&
			string(top.session) == created {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the phone stayed on %+v, want the created session", h.m.topRoute())
		}
		h.tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
	// The send continuation holds the shell's view lock through its final
	// navigation save; one more frame waits for it to finish before cleanup.
	h.tt.Frame()
}
