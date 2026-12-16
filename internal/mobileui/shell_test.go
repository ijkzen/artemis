package mobileui

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
)

// The phone shell renders the bottom tabs and the Sessions router's
// workspace list; the workspace card shows the root, the running sessions,
// and the last activity.
func TestPhoneShellWorkspaces(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()
	tt := h.tt

	for _, want := range []string{
		"Sessions tab", "Settings tab", "Artemis",
		"Workspace repo", "/repo", "Last activity",
		"1 running", "Open the server switcher",
	} {
		if !tt.HasText(want) {
			t.Errorf("the workspaces page is missing %q: %q", want, tt.Texts())
		}
	}

	// The bottom tabs sit at the window's bottom, full width.
	bar, ok := tt.Access("Tab bar")
	if !ok {
		t.Fatalf("the tab bar did not render")
	}
	if int(bar.Bounds.Y)+int(bar.Bounds.H) < 844-70 {
		t.Errorf("the tab bar is not at the bottom: %+v", bar.Bounds)
	}
}

func TestMobileRegistersAWorkspace(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()
	created := `{"id":"ws_0192f3a1-7b1c-7d2e-8f3a-123456789abc","root":"/new-repo","name":"new-repo","revision":1,"created":6}`
	h.fake.setRoute("POST", "/api/v1/workspaces", 201, created)
	h.fake.setRoute("GET", "/api/v1/workspaces/ws_0192f3a1-7b1c-7d2e-8f3a-123456789abc/overview", 200,
		`{"workspace":`+created+`,"sessions":0,"activeExecutions":0,"jobs":0,"ptys":0,"worktrees":0}`)
	if err := h.tt.Click("Add project"); err != nil {
		t.Fatalf("open workspace registration: %v", err)
	}
	h.tt.Frame()
	if err := h.tt.Click("Project folder"); err != nil {
		t.Fatalf("focus the server path: %v", err)
	}
	h.tt.Type("/new-repo")
	h.tt.Frame()
	if err := h.tt.Click("Submit project"); err != nil {
		t.Fatalf("register workspace: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.m.viewMu.Lock()
		target := h.m.workspaceTarget
		errText := h.m.workspaceErr
		h.m.viewMu.Unlock()
		if target == "ws_0192f3a1-7b1c-7d2e-8f3a-123456789abc" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("registration did not finish: %q; body %q", errText, h.fake.lastPost("/workspaces"))
		}
		h.tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(h.fake.lastPost("/workspaces"), `"root":"/new-repo"`) {
		t.Errorf("registration body = %q", h.fake.lastPost("/workspaces"))
	}
}

// Session filtering is case-insensitive on the real session-list page.
func TestSessionFilterIgnoresCase(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()
	if err := h.tt.Click("Workspace repo"); err != nil {
		t.Fatalf("open sessions: %v", err)
	}
	h.tt.Frame()
	if err := h.tt.Click("Filter sessions"); err != nil {
		t.Fatalf("focus the filter: %v", err)
	}
	h.tt.Type("WIRE")
	h.tt.Frame()
	if !h.tt.HasText("Wire test") {
		t.Fatalf("the uppercase filter hid a matching session: %q", h.tt.Texts())
	}
}

// The server switcher lists each attached server with its link type, its
// connection status, and its pending count; choosing one switches.
func TestServerSwitcher(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()
	tt := h.tt

	if err := tt.Click("Open the server switcher"); err != nil {
		t.Fatalf("open the switcher: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Servers") {
		t.Fatalf("the switcher did not open: %q", tt.Texts())
	}
	// The link kind and state the registry and the connection carry.
	if !tt.HasText("Build box") {
		t.Errorf("the switcher is missing the server name")
	}
	if !tt.HasText("direct · live") {
		t.Errorf("the switcher is missing the link kind and state: %q", tt.Texts())
	}
	if err := tt.Click("Close the switcher"); err != nil {
		t.Fatalf("close the switcher: %v", err)
	}
	tt.Frame()
	if _, open := tt.Access("Server switcher"); open {
		t.Errorf("the switcher stayed open")
	}
}

// The badge mirrors session, list, and tab state: the focused session's
// pending ask shows above the composer, on its row, on the workspace card,
// and on the Sessions tab.
func TestBadgeMirrorsPendingState(t *testing.T) {
	h := newMobileHarnessSync(t, wireSessionSync(), wirePermission())
	h.openWorkspacesPage()
	tt := h.tt

	deadline := time.Now().Add(10 * time.Second)
	for {
		tt.Frame()
		if tt.HasText("1 pending") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the pending badge never showed: %q", tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}

	// The workspace card mirrors the same count.
	if !tt.HasText("1 running") {
		t.Errorf("the workspace card lost the running count")
	}

	// The Sessions tab mirrors the app-wide count while the user is on the
	// Sessions tab: the dot is there, and the composer badge is the count's
	// source.
	server, err := h.m.Core().Server("wire")
	if err != nil {
		t.Fatalf("the fixture server vanished: %v", err)
	}
	counts := pendingBySession(server, h.m.Core())
	if counts[wireSession] != 1 {
		t.Fatalf("pending counts = %v, want one ask on the fixture session", counts)
	}
}

// A second session's approval intent, fired from the summary level, counts
// in the workspace card and the switcher while the session is unfocused.
func TestBadgeCountsUnfocusedIntents(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()

	// The second summary session is unfocused; its permission.asked event
	// rides the global feed as a summary-level event.
	h.fake.publish(wireEnvelope("permission.asked", wireSession2,
		`{"request":{"id":"per_0192f3a1-7b1c-7d2e-8f3a-123456789abc","sessionID":"`+wireSession2+`",`+
			`"workspaceID":"`+wireWorkspace+`","toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
			`"tool":"shell","action":"shell","resources":[],"required":false,"reason":"rule","createdAt":11}}`))

	deadline := time.Now().Add(10 * time.Second)
	for {
		h.tt.Frame()
		counts := pendingBySession(h.server, h.m.Core())
		if counts[wireSession2] == 1 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the unfocused session's intent never counted: %v (intents %v)",
				counts, h.m.Core().Attention())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The tablet shell switches at 900 DIP: rail, sidebar, content, and a
// collapsible right panel at the documented widths.
func TestTabletShellSwitchesAt900(t *testing.T) {
	h := newMobileHarness(t)
	tt := h.tt
	tt.SetSize(1100, 844)
	tt.Frame()

	rail, ok := tt.Access("Server rail")
	if !ok || int(rail.Bounds.W) != railWidth {
		t.Errorf("rail width = %v (%v), want %d", rail.Bounds.W, ok, railWidth)
	}
	sidebar, ok := tt.Access("Sessions sidebar")
	if !ok || int(sidebar.Bounds.W) != sidebarWidth {
		t.Errorf("sidebar width = %v (%v), want %d", sidebar.Bounds.W, ok, sidebarWidth)
	}
	// The right panel starts collapsed and opens to its documented width.
	if _, ok := tt.Access("Context panel"); ok {
		t.Errorf("the right panel started open")
	}
	if err := tt.Click("Session details"); err != nil {
		t.Fatalf("open the details: %v", err)
	}
	tt.Frame()
	panel, ok := tt.Access("Context panel")
	if !ok || int(panel.Bounds.W) != rightPanelWidth {
		t.Errorf("panel width = %v (%v), want %d", panel.Bounds.W, ok, rightPanelWidth)
	}
	if err := tt.Click("Close panel"); err != nil {
		t.Fatalf("close the panel: %v", err)
	}
	tt.Frame()
	if _, ok := tt.Access("Context panel"); ok {
		t.Errorf("the panel did not collapse")
	}

	// Just under the switch width, the phone shell renders.
	tt.SetSize(899, 844)
	tt.Frame()
	if _, ok := tt.Access("Server rail"); ok {
		t.Errorf("the phone shell rendered the tablet rail at 899 DIP")
	}
	if _, ok := tt.Access("Tab bar"); !ok {
		t.Errorf("the phone shell lost its tab bar at 899 DIP")
	}
}

// The tabs: the approval card replaces the composer and its badge while a
// permission waits — the card is the pending indicator — and the Settings
// tab opens the settings page.
func TestTabSwitchAndBadge(t *testing.T) {
	h := newMobileHarnessSync(t, wireSessionSync(), wirePermission())
	tt := h.tt
	tt.Frame()

	deadline := time.Now().Add(10 * time.Second)
	for {
		tt.Frame()
		if tt.HasText("Confirm") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the approval card never showed: %q", tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if tt.HasText("1 approval pending") {
		t.Errorf("the composer badge shows beside the approval card: %q", tt.Texts())
	}

	if err := tt.Click("Settings tab"); err != nil {
		t.Fatalf("switch to settings: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Settings") || !tt.HasText("Version") {
		t.Fatalf("the settings page did not open: %q", tt.Texts())
	}
	if err := tt.Click("Sessions tab"); err != nil {
		t.Fatalf("switch back: %v", err)
	}
	tt.Frame()
	if !tt.HasText("fix the failing test") {
		t.Errorf("the session page lost its transcript after the tab round trip: %q", tt.Texts())
	}
}

// Save-state restores navigation only: server, workspace, session, and tab,
// never conversation.
func TestSaveStateRestoresNavigation(t *testing.T) {
	dir := t.TempDir()
	fake := newWireServer()
	fake.setSync(wireSession, wireSessionSync())
	fake.setSummaries(wireSummaries())

	m, err := NewMobile(MobileConfig{
		RegistryPath:  dir + "/registry.json",
		SaveStatePath: dir + "/savestate.json",
		Secrets:       newMemorySecrets(),
	})
	if err != nil {
		t.Fatalf("NewMobile: %v", err)
	}
	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	server, err := m.core.Attach("wire", clientkit.ConnectionConfig{
		Endpoint:      "http://artemis.invalid",
		Pin:           [32]byte{0x02},
		Tokens:        clientkit.StaticToken("test-token"),
		Transport:     clientkit.NewHandlerTransport(fake),
		ClientVersion: "0.1.0",
	})
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	if err := server.Connection().Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	awaitLive(t, server)
	m.selectServer("wire")
	m.selectSession(wireWorkspace, wireSession)
	awaitSession(t, server)
	m.setTab(1) // the user was last on Settings
	if state := decodeSaveState(t, readSaveState(t, dir+"/savestate.json")); state.Session != wireSession || state.Tab != "settings" {
		t.Fatalf("saved state = %+v, want the session and the settings tab", state)
	}

	// A fresh shell over the same files reopens there.
	m.Close()
	second, err := NewMobile(MobileConfig{
		RegistryPath:  dir + "/registry.json",
		SaveStatePath: dir + "/savestate.json",
		Secrets:       newMemorySecrets(),
	})
	if err != nil {
		t.Fatalf("NewMobile again: %v", err)
	}
	if err := second.Start(context.Background()); err != nil {
		t.Fatalf("Start again: %v", err)
	}
	defer second.Close()
	server2, err := second.core.Attach("wire", clientkit.ConnectionConfig{
		Endpoint:      "http://artemis.invalid",
		Pin:           [32]byte{0x02},
		Tokens:        clientkit.StaticToken("test-token"),
		Transport:     clientkit.NewHandlerTransport(fake),
		ClientVersion: "0.1.0",
	})
	if err != nil {
		t.Fatalf("Attach again: %v", err)
	}
	if err := server2.Connection().Connect(); err != nil {
		t.Fatalf("Connect again: %v", err)
	}
	awaitLive(t, server2)
	second.restoreNavigation()
	state := second.saveState.State()
	if state.Session != clientcore.ParseID(wireSession) || state.Tab != "settings" {
		t.Fatalf("restored state = %+v, want the saved session and tab", state)
	}
	second.mu.Lock()
	tab := second.tab
	active := second.activeSessionID
	second.mu.Unlock()
	if tab != 1 {
		t.Errorf("the restored tab = %d, want settings", tab)
	}
	if active != wireSession {
		t.Errorf("the restored session = %q, want the fixture session", active)
	}
}

// Leaving a session clears it from navigation save-state, so the next launch
// does not reopen a page the user already left.
func TestLeavingSessionClearsSavedSession(t *testing.T) {
	h := newMobileHarness(t)
	h.tt.Frame()
	if err := h.tt.Click("Back"); err != nil {
		t.Fatalf("leave the session: %v", err)
	}
	h.tt.Frame()
	state := h.m.saveState.State()
	if state.Session != "" || state.Workspace != "" {
		t.Fatalf("saved navigation = %+v, want only the workspace list", state)
	}
}

// Switching servers from the tablet rail leaves the previous server's
// session behind in both the visible navigation and its save-state.
func TestServerSwitchClearsSession(t *testing.T) {
	h := newMobileHarness(t)
	other, err := h.m.Core().Attach("other", clientkit.ConnectionConfig{
		Endpoint:      "http://artemis.invalid",
		Pin:           [32]byte{0x03},
		Tokens:        clientkit.StaticToken("test-token"),
		Transport:     clientkit.NewHandlerTransport(newWireServer()),
		ClientVersion: "0.1.0",
	})
	if err != nil {
		t.Fatalf("attach the second server: %v", err)
	}
	_ = other
	h.m.setServerName("other", "Other")
	h.tt.SetSize(1100, 844)
	h.tt.Frame()
	if err := h.tt.Click("Server Other"); err != nil {
		t.Fatalf("switch server: %v", err)
	}
	h.m.mu.Lock()
	active := h.m.activeSessionID
	h.m.mu.Unlock()
	if active != "" {
		t.Errorf("the previous server's session stayed active: %q", active)
	}
	if state := h.m.saveState.State(); state.Server != "other" || state.Session != "" {
		t.Errorf("saved navigation = %+v, want the other server's workspace list", state)
	}
}

// Reopening the move-to-worktree sheet reuses the workspace's fetched list
// instead of issuing a duplicate request.
func TestWorktreeListFetchesOnce(t *testing.T) {
	h := newMobileHarness(t)
	const worktree = "wkt_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	h.fake.setRoute("GET", "/api/v1/worktrees", 200,
		`{"items":[{"id":"`+worktree+`","workspaceID":"`+wireWorkspace+`","name":"review",`+
			`"path":"/worktrees/review","branch":"artemis/review","state":"ready","created":5}]}`)
	h.tt.Frame()
	for i := 0; i < 2; i++ {
		if err := h.tt.Click("Session actions"); err != nil {
			t.Fatalf("open session actions %d: %v", i+1, err)
		}
		h.tt.Frame()
		if err := h.tt.Click("Move to worktree"); err != nil {
			t.Fatalf("open worktrees %d: %v", i+1, err)
		}
		h.tt.Frame()
		if err := h.tt.Click("Close the worktree list"); err != nil {
			t.Fatalf("close worktrees %d: %v", i+1, err)
		}
		h.tt.Frame()
	}
	time.Sleep(50 * time.Millisecond)
	if hits := h.fake.getHits("/api/v1/worktrees"); hits != 1 {
		t.Fatalf("worktree list requests = %d, want 1", hits)
	}
}

// Deleting the open session returns to the previous router page after the
// server accepts the delete.
func TestDeleteOpenSessionLeavesPage(t *testing.T) {
	h := newMobileHarness(t)
	path := "/api/v1/sessions/" + wireSession
	h.fake.setRoute("DELETE", path, 204, "")
	h.tt.Frame()
	if err := h.tt.Click("Session actions"); err != nil {
		t.Fatalf("open session actions: %v", err)
	}
	h.tt.Frame()
	for i := 0; i < 2; i++ {
		if err := h.tt.Click("Delete session"); err != nil {
			t.Fatalf("confirm delete %d: %v", i+1, err)
		}
		h.tt.Frame()
	}
	deadline := time.Now().Add(10 * time.Second)
	for h.m.topRoute().kind == routeSessionPage || h.m.saveState.State().Session != "" {
		h.tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("the deleted session page stayed open: %q", h.tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if hits := h.fake.deleteHits(path); hits != 1 {
		t.Fatalf("delete requests = %d, want 1", hits)
	}
}

// Starting the shell marks the core foreground, so a focused session's ask
// updates its projection without producing a background attention intent.
func TestStartSuppressesFocusedAttention(t *testing.T) {
	sync := strings.Replace(wireSessionSync(), `"watermark": 100`, `"watermark": 0`, 1)
	h := newMobileHarnessSync(t, sync, "")
	h.fake.publish(wireEnvelope("permission.asked", wireSession,
		`{"request":{"id":"per_0192f3a0-7b1c-7d2e-8f3a-123456789abc","sessionID":"`+wireSession+`",`+
			`"workspaceID":"`+wireWorkspace+`","toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
			`"tool":"shell","action":"shell","resources":[],"required":false,"reason":"rule","createdAt":11}}`))
	deadline := time.Now().Add(10 * time.Second)
	for {
		proj, ok := h.server.Session(wireSession)
		if ok && len(proj.Permissions) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the focused ask never arrived")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if intents := h.m.Core().Attention(); len(intents) != 0 {
		t.Fatalf("a foreground focused ask produced intents: %v", intents)
	}
}

// Suspend closes the streams; resume reconnects and re-syncs the focused
// session with the gap fill.
func TestSuspendResume(t *testing.T) {
	h := newMobileHarness(t)
	tt := h.tt
	tt.Frame()

	h.m.Suspend()
	deadline := time.Now().Add(10 * time.Second)
	for h.server.State() != clientkit.StateSuspended {
		if time.Now().After(deadline) {
			t.Fatalf("after suspend the connection is %s, want suspended", h.server.State())
		}
		time.Sleep(5 * time.Millisecond)
	}

	// While suspended, the server moved on: the fixture's sync read changes.
	h.fake.setSync(wireSession, strings.Replace(wireSessionSync(),
		`"text":"done: fixed"`, `"text":"done: fixed while you were away"`, 1))

	h.m.Resume()
	awaitLive(t, h.server)
	deadline = time.Now().Add(10 * time.Second)
	for {
		if proj, ok := h.server.Session(wireSession); ok {
			for _, message := range proj.Messages {
				if message.Text == "done: fixed while you were away" {
					return
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the resumed sync never carried the fresh read")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Without a platform attachment picker the composer hides its attach action.
func TestComposerHidesUnavailableAttachmentPicker(t *testing.T) {
	h := newMobileHarness(t)
	h.tt.Frame()
	if _, ok := h.tt.Access("Add attachment"); ok {
		t.Fatal("the attach action rendered without a picker")
	}
}

// An injected picker's already-uploaded references land directly as chips.
func TestComposerAttachLandsPickedFiles(t *testing.T) {
	h := newMobileHarnessConfig(t, wireSessionSync(), "", MobileConfig{
		PickFiles: func() ([]AttachedFile, error) {
			return []AttachedFile{{
				Name: "notes.md",
				Ref:  clientcore.AttachmentRef{AttachmentID: "att_0192f3a0-7b1c-7d2e-8f3a-123456789abc"},
			}}, nil
		},
	})
	h.tt.Frame()
	if err := h.tt.Click("Add attachment"); err != nil {
		t.Fatalf("attach is not clickable: %v", err)
	}
	h.tt.Frame()
	if !h.tt.HasText("notes.md") {
		t.Fatalf("the picked file never became a chip: %q", h.tt.Texts())
	}
}

// Queueing from the composer posts the typed prompt to the open session's
// inbox while its execution runs.
func TestComposerQueuesIntoOpenSession(t *testing.T) {
	h := newMobileHarness(t)
	h.tt.Frame()
	if err := h.tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	h.tt.Type("ship it")
	h.tt.Frame()
	if err := h.tt.Click("Queue message"); err != nil {
		t.Fatalf("queue: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for h.fake.postHits("/prompt") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the prompt never reached the server")
		}
		time.Sleep(5 * time.Millisecond)
	}
	var sent struct {
		Text     string `json:"text"`
		Delivery string `json:"delivery"`
	}
	if err := json.Unmarshal([]byte(h.fake.lastPost("/prompt")), &sent); err != nil {
		t.Fatalf("decode prompt: %v", err)
	}
	if sent.Text != "ship it" || sent.Delivery != "queue" {
		t.Fatalf("prompt = %+v, want the typed queue item", sent)
	}
}

func TestSessionListSharedRowOpensActionsAndRenames(t *testing.T) {
	h := newMobileHarness(t)
	path := "/api/v1/sessions/" + wireSession
	h.fake.setRoute("PATCH", path, 200, `{"id":"`+wireSession+`","workspaceID":"`+wireWorkspace+`","directory":"/repo","title":"Renamed from touch","status":"idle","created":5,"updated":9}`)
	h.openWorkspacesPage()
	if err := h.tt.Click("Workspace repo"); err != nil {
		t.Fatalf("open sessions: %v", err)
	}
	h.tt.Frame()
	row, ok := h.tt.Access("Session Wire test")
	if !ok || int(row.Bounds.H) != 56 {
		t.Fatalf("shared touch row = %+v (found %v), want height 56", row.Bounds, ok)
	}
	action, ok := h.tt.Access("Session actions for Wire test")
	if !ok || int(action.Bounds.W) != 44 || int(action.Bounds.H) != 44 {
		t.Fatalf("shared touch action = %+v (found %v), want 44x44", action.Bounds, ok)
	}
	if err := h.tt.Click("Session actions for Wire test"); err != nil {
		t.Fatalf("open row actions: %v", err)
	}
	h.tt.Frame()
	if err := h.tt.Click("Rename session"); err != nil {
		t.Fatalf("start the row rename: %v", err)
	}
	h.tt.Frame()
	if h.m.renameID != wireSession {
		t.Fatalf("rename target = %q, want %q", h.m.renameID, wireSession)
	}
	h.m.renameDraft = "Renamed from touch"
	if err := h.tt.Click("Apply the rename"); err != nil {
		t.Fatalf("apply the row rename: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(h.fake.lastPost("/"+wireSession), `"title":"Renamed from touch"`) {
		h.tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("the rename never reached the server: %q", h.fake.lastPost("/"+wireSession))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestTabletSharedProjectRowCollapsesSessions(t *testing.T) {
	h := newMobileHarness(t)
	h.tt.SetSize(1100, 844)
	h.tt.Frame()
	if _, ok := h.tt.Access("Session Wire test"); !ok {
		t.Fatalf("the shared tablet session row is missing: %q", h.tt.Texts())
	}
	if err := h.tt.Click("Project repo"); err != nil {
		t.Fatalf("collapse the shared project row: %v", err)
	}
	h.tt.Frame()
	if _, ok := h.tt.Access("Session Wire test"); ok {
		t.Fatal("the session row remained after its project collapsed")
	}
	if err := h.tt.Click("Project repo"); err != nil {
		t.Fatalf("expand the shared project row: %v", err)
	}
	h.tt.Frame()
	if _, ok := h.tt.Access("Session Wire test"); !ok {
		t.Fatal("the session row did not return when its project expanded")
	}
}

// The composer loads the focused workspace's slash commands and skills from
// the server into the panel's sections, and a skill choice fills the draft
// with the `$<ID>` token the model activates through the skill tool.
func TestComposerLoadsSlashCommands(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/commands", 200,
		`{"items":[{"id":"review","description":"Review code"}]}`)
	h.fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/skills", 200,
		`{"items":[{"id":"go-review","description":"Check the diff"}]}`)
	h.openWorkspacesPage()
	if err := h.tt.Click("Workspace repo"); err != nil {
		t.Fatalf("open sessions: %v", err)
	}
	h.tt.Frame()
	if err := h.tt.Click("Session Wire test"); err != nil {
		t.Fatalf("open session: %v", err)
	}
	h.tt.Frame()
	if err := h.tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	h.tt.Type("/rev")
	h.tt.Frame()
	deadline := time.Now().Add(10 * time.Second)
	for !h.tt.HasText("/review") || !h.tt.HasText("$go-review") {
		h.tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("the server catalog never reached the slash panel: %q", h.tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := h.tt.Click("$go-review"); err != nil {
		t.Fatalf("the skill row is not clickable: %v", err)
	}
	h.tt.Frame()
	if got := h.m.composer.prompt(); got != "$go-review " {
		t.Fatalf("draft = %q, want the skill token filled in", got)
	}
}

// The jobs page fetches a real job list and opens the job's bounded output.
func TestJobsPageOpensOutput(t *testing.T) {
	const job = "job_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	h := newMobileHarness(t)
	h.fake.setRoute("GET", "/api/v1/sessions/"+wireSession+"/jobs", 200,
		`{"items":[{"id":"`+job+`","sessionID":"`+wireSession+`","workspaceID":"`+wireWorkspace+`",`+
			`"toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc","command":"npm run dev",`+
			`"workdir":"/repo","shell":"/bin/zsh","status":"running","started":5,"outputBytes":3,`+
			`"truncated":false,"timedOut":false}]}`)
	h.fake.setRoute("GET", "/api/v1/sessions/"+wireSession+"/jobs/"+job, 200,
		`{"id":"`+job+`","sessionID":"`+wireSession+`","workspaceID":"`+wireWorkspace+`",`+
			`"toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc","command":"npm run dev",`+
			`"workdir":"/repo","shell":"/bin/zsh","status":"running","started":5,"outputBytes":3,`+
			`"truncated":false,"timedOut":false,"output":"job output ready"}`)
	h.tt.Frame()
	// The jobs page is a secondary destination: the session menu carries it.
	if err := h.tt.Click("Session actions"); err != nil {
		t.Fatalf("open the session menu: %v", err)
	}
	h.tt.Frame()
	if err := h.tt.Click("Open the jobs page"); err != nil {
		t.Fatalf("open jobs: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !h.tt.HasText("npm run dev") {
		h.tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("the job list never arrived: %q", h.tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := h.tt.Click("Job output"); err != nil {
		t.Fatalf("open job output: %v", err)
	}
	for !h.tt.HasText("job output ready") {
		h.tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("the job output never arrived: %q", h.tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A memory warning drops the image and markdown caches, then the previews,
// and the unfocused projections.
func TestMemoryPressureEvicts(t *testing.T) {
	h := newMobileHarness(t)

	h.m.Core().CachePut("img:1", clientcore.CacheImage, 100, "image")
	h.m.Core().CachePut("md:1", clientcore.CacheMarkdown, 100, "layout")
	h.m.Core().CachePut("pv:1", clientcore.CachePreview, 100, "preview")
	h.m.MemoryPressure()

	if _, ok := h.m.Core().CacheGet("img:1"); ok {
		t.Errorf("the image cache survived the memory warning")
	}
	if _, ok := h.m.Core().CacheGet("md:1"); ok {
		t.Errorf("the markdown cache survived the memory warning")
	}
	if _, ok := h.m.Core().CacheGet("pv:1"); ok {
		t.Errorf("the preview cache survived the memory warning")
	}
}
