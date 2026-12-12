package ui

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// TestSnapshotReview renders the shell to PNG files for a human or agent to
// look at. It writes nothing unless ARTEMIS_UI_SNAPSHOT names an output
// directory, so the ordinary test run stays side-effect free.
func TestSnapshotReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	h := newDesktopHarness(t)
	items := make([]string, 0, 5)
	titles := []string{
		"Fix the relay reconnect loop",
		"Add workspace switcher",
		"Review the pairing flow",
		"Refactor the transcript paging",
		"Update the mobile composer",
	}
	now := time.Now()
	for i, title := range titles {
		id := fmt.Sprintf("ses_0192f3a1-7b1c-7d2e-8f3a-123456789%03d", i)
		if i == 0 {
			id = wireSession
		}
		items = append(items, fmt.Sprintf(
			`{"id":"%s","workspaceID":"%s","directory":"/repo","title":"%s","status":"%s","depth":0,"created":%d,"updated":%d}`,
			id, wireWorkspace, title, map[bool]string{true: "busy", false: "idle"}[i == 0],
			now.Add(-time.Duration(7-i)*24*time.Hour).UnixMilli(),
			now.Add(-time.Duration(i)*time.Minute-time.Duration(i)*time.Hour).UnixMilli()))
	}
	items = append(items, fmt.Sprintf(
		`{"id":"ses_0192f3a1-7b1c-7d2e-8f3a-123456789abc","workspaceID":"%s","parentID":"%s","directory":"/repo","title":"Child: reproduce the flake","status":"idle","depth":1,"created":%d,"updated":%d}`,
		wireWorkspace, wireSession, now.Add(-6*time.Hour).UnixMilli(), now.Add(-5*time.Minute).UnixMilli()))
	h.fake.setSummaries(`{"items":[` + strings.Join(items, ",") + `]}`)
	syncBody := strings.Replace(wireSessionSync(), `"title":"Wire test"`, `"title":"Fix the relay reconnect loop"`, 1)
	syncBody = strings.Replace(syncBody, `"updated":9`, fmt.Sprintf(`"updated":%d`, now.UnixMilli()), 1)
	h.fake.setSync(wireSession, syncBody)
	server, err := h.d.Core().Server("wire")
	if err != nil {
		t.Fatalf("attach the fixture server: %v", err)
	}
	server.Connection().Suspend()
	server.Connection().Resume()
	awaitLive(t, server)
	for range 20 {
		h.tt.Frame()
		if h.tt.HasText("Child: reproduce the flake") {
			break
		}
	}
	if !h.tt.HasText("Child: reproduce the flake") {
		t.Fatalf("the fixture sessions never rendered: %q", h.tt.Texts())
	}
	h.tt.SetSize(1200, 800)
	// macOS hides the system title bar: the traffic lights float over the
	// sidebar's top band. The headless tester draws the band, not the
	// system's lights.
	if runtime.GOOS == "darwin" {
		h.tt.SetTitleBar(macTrafficLights())
	}
	h.tt.Frame()

	writeSnapshot(t, dir, "shell-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "shell-dark.png", h.tt)

	// The closed panel swaps the header's toggle to the collapsed glyph.
	if err := h.tt.Click("Toggle context panel"); err != nil {
		t.Fatalf("close the context panel for the review images: %v", err)
	}
	h.tt.Frame()
	writeSnapshot(t, dir, "shell-panel-closed-dark.png", h.tt)
	if err := h.tt.Click("Toggle context panel"); err != nil {
		t.Fatalf("reopen the context panel for the review images: %v", err)
	}
	h.tt.Frame()

	// A running turn is the one state the header's status pill appears in.
	busy := newDesktopHarnessFull(t, wireBusySessionSync(), "", "")
	busy.tt.SetSize(1200, 800)
	busy.tt.Frame()
	writeSnapshot(t, dir, "shell-busy-light.png", busy.tt)
	busy.tt.SetDark(true)
	busy.tt.Frame()
	writeSnapshot(t, dir, "shell-busy-dark.png", busy.tt)

	// The sidebar closed: the action keeps the window's top-left corner and
	// the header takes the width back.
	h.tt.SetDark(false)
	h.tt.Frame()
	if err := h.tt.Click("Collapse sidebar"); err != nil {
		t.Fatalf("collapse the sidebar for the review images: %v", err)
	}
	h.tt.Advance(sidebarAnimation)
	h.tt.Frame()
	writeSnapshot(t, dir, "shell-sidebar-closed-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "shell-sidebar-closed-dark.png", h.tt)
	if err := h.tt.Click("Expand sidebar"); err != nil {
		t.Fatalf("expand the sidebar for the review images: %v", err)
	}
	h.tt.Advance(sidebarAnimation)
	h.tt.Frame()

	rightClickSidebarRow(t, h.tt, "Project repo")
	writeSnapshot(t, dir, "project-menu-dark.png", h.tt)
	h.tt.Key(0, ui.KeyEscape)
	h.tt.SetDark(false)
	h.tt.Frame()
	rightClickSidebarRow(t, h.tt, "Session Fix the relay reconnect loop")
	writeSnapshot(t, dir, "session-menu-light.png", h.tt)
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()

	// The server switcher's popover: it takes the footer button's width and
	// its group divider spans the panel.
	if err := h.tt.Click("Server Build box"); err != nil {
		t.Fatalf("open the server switcher: %v", err)
	}
	h.tt.Frame()
	writeSnapshot(t, dir, "server-menu-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "server-menu-dark.png", h.tt)
	h.tt.Key(0, ui.KeyEscape)
	h.tt.SetDark(false)
	h.tt.Frame()

	// A server that never connects: its hollow yellow dot shows the state
	// beside the live one.
	if _, err := h.d.Core().Attach("down", wireConnection(h.fake)); err != nil {
		t.Fatalf("attach an offline server for the review image: %v", err)
	}
	h.d.setServerName("down", "Offline box")
	h.tt.Frame()
	if err := h.tt.Click("Server Build box"); err != nil {
		t.Fatalf("open the server switcher with an offline server: %v", err)
	}
	h.tt.Frame()
	writeSnapshot(t, dir, "server-menu-offline-light.png", h.tt)
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()

	// The sidebar's delete confirmations are dialogs over the shell, not
	// inline rows: review both in both themes.
	rightClickSidebarRow(t, h.tt, "Project repo")
	if err := h.tt.ChooseMenuItem("Delete project"); err != nil {
		t.Fatalf("open the project delete dialog: %v", err)
	}
	h.tt.Frame()
	writeSnapshot(t, dir, "project-delete-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "project-delete-dark.png", h.tt)
	h.tt.Key(0, ui.KeyEscape)
	h.tt.SetDark(false)
	h.tt.Frame()

	rightClickSidebarRow(t, h.tt, "Session Review the pairing flow")
	if err := h.tt.ChooseMenuItem("Delete session"); err != nil {
		t.Fatalf("open the session delete dialog: %v", err)
	}
	h.tt.Frame()
	writeSnapshot(t, dir, "session-delete-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "session-delete-dark.png", h.tt)
	h.tt.Key(0, ui.KeyEscape)
	h.tt.SetDark(false)
	h.tt.Frame()

	for _, width := range []int{320, 768, 1280} {
		for _, dark := range []bool{false, true} {
			tt := ui.NewTester(func(c *ui.Context) {
				c.SetTheme(h.d.themeFor(c))
				h.d.sidebar(c, sidebarWidth)
			}, width, 800)
			tt.SetDark(dark)
			tt.Frame()
			name := fmt.Sprintf("sidebar-%d-%s.png", width, map[bool]string{false: "light", true: "dark"}[dark])
			writeSnapshot(t, dir, name, tt)
		}
	}
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(h.d.themeFor(c))
		h.d.sidebar(c, sidebarWidth)
	}, 320, 800)
	tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	tt.Frame()
	writeSnapshot(t, dir, "sidebar-320-text-200.png", tt)

	// The draft state: New session opens a local conversation, and the list
	// stays unchanged until its first prompt creates the session.
	h.d.startDraft(wireWorkspace)
	h.tt.SetSize(1200, 800)
	h.tt.SetDark(false)
	h.tt.Frame()
	writeSnapshot(t, dir, "shell-draft-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "shell-draft-dark.png", h.tt)

	// The session-less landing is the same draft page: clearing the open
	// session lets ensureDraft open one. Review it at the desktop's minimum
	// width and at a wide window, in both themes.
	h.d.leaveDraft()
	h.d.mu.Lock()
	h.d.activeSessionID = ""
	h.d.mu.Unlock()
	for _, width := range []int{960, 1280} {
		for _, dark := range []bool{false, true} {
			h.tt.SetSize(width, 800)
			h.tt.SetDark(dark)
			h.tt.Frame()
			name := fmt.Sprintf("landing-%d-%s.png", width, map[bool]string{false: "light", true: "dark"}[dark])
			writeSnapshot(t, dir, name, h.tt)
		}
	}
	h.tt.SetDark(false)

	// The add-project dialog and the Settings browser that shares it. The
	// dialog is the component under review, so it gets both themes, the
	// desktop's minimum window width, and a hovered folder row.
	directories := `{"path":"/home/server","home":"/home/server","parent":"/home","items":[` +
		`{"name":"artemis","path":"/home/server/artemis","symlink":false},` +
		`{"name":"cmd","path":"/home/server/cmd","symlink":false},` +
		`{"name":"docs","path":"/home/server/docs","symlink":false},` +
		`{"name":"internal","path":"/home/server/internal","symlink":false},` +
		`{"name":".git","path":"/home/server/.git","symlink":false}],"truncated":false}`
	h.fake.setRoute("GET", "/api/v1/server/directories", 200, directories)
	h.tt.SetSize(1280, 820)
	h.tt.SetDark(false)
	h.d.quickAddWorkspace()
	awaitSettings(t, h.tt, func() bool { return h.tt.HasText("artemis") },
		"the picker's folder list")
	writeSnapshot(t, dir, "picker-light.png", h.tt)
	h.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	h.tt.Frame()
	writeSnapshot(t, dir, "picker-text-200.png", h.tt)
	h.tt.SetPreferences(ui.Preferences{})
	h.tt.Frame()
	if rect, ok := h.tt.Find("artemis"); ok {
		h.tt.Move(rect.X+rect.W/2, rect.Y+rect.H/2)
		h.tt.Frame()
		writeSnapshot(t, dir, "picker-hover-light.png", h.tt)
	}
	if err := h.tt.Click("artemis"); err != nil {
		t.Fatalf("select a folder for the review image: %v", err)
	}
	h.tt.Frame()
	writeSnapshot(t, dir, "picker-selected-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "picker-dark.png", h.tt)
	h.tt.SetSize(960, 620)
	h.tt.Frame()
	writeSnapshot(t, dir, "picker-min-dark.png", h.tt)
	h.tt.SetDark(false)
	h.tt.SetSize(1280, 820)
	h.tt.Frame()
	h.fake.setRoute("GET", "/api/v1/server/directories", 500,
		`{"error":{"type":"internal","code":"internal","message":"the folder is unreadable"}}`)
	h.d.workspaceBrowsePath = "/nope"
	if err := h.tt.Click("Folder path"); err != nil {
		t.Fatalf("focus the picker's path: %v", err)
	}
	h.tt.Key(0, ui.KeyEnter)
	awaitSettings(t, h.tt, func() bool { return h.tt.HasText("Could not open") },
		"the picker's load failure")
	writeSnapshot(t, dir, "picker-error-light.png", h.tt)
	if err := h.tt.Click("Cancel"); err != nil {
		t.Fatalf("close the picker: %v", err)
	}
	h.tt.Frame()

	h.fake.setRoute("GET", "/api/v1/server/directories", 200, directories)
	settings := settingsTester(t, h)
	settings.Frame()
	if err := settings.Click("Projects"); err != nil {
		t.Fatalf("open the Projects page: %v", err)
	}
	settings.Frame()
	if err := settings.Click("Browse folders"); err != nil {
		t.Fatalf("open the settings folder browser: %v", err)
	}
	awaitSettings(t, settings, func() bool { return settings.HasText("artemis") },
		"the settings folder list")
	writeSnapshot(t, dir, "settings-projects-light.png", settings)
	settings.SetDark(true)
	settings.Frame()
	writeSnapshot(t, dir, "settings-projects-dark.png", settings)
}
