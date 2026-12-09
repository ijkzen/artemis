package ui

import (
	"fmt"
	"image/png"
	"os"
	"path/filepath"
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
	h.tt.Frame()

	write := func(name string, tt *ui.Tester) {
		img := tt.Image()
		if img == nil {
			t.Fatalf("%s: the tester rendered no image", name)
		}
		file, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := png.Encode(file, img); err != nil {
			_ = file.Close()
			t.Fatalf("%s: %v", name, err)
		}
		if err := file.Close(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	write("shell-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	write("shell-dark.png", h.tt)

	rightClickSidebarRow(t, h.tt, "Project repo")
	write("project-menu-dark.png", h.tt)
	h.tt.Key(0, ui.KeyEscape)
	h.tt.SetDark(false)
	h.tt.Frame()
	rightClickSidebarRow(t, h.tt, "Session Fix the relay reconnect loop")
	write("session-menu-light.png", h.tt)
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()

	for _, width := range []int{320, 768, 1280} {
		for _, dark := range []bool{false, true} {
			tt := ui.NewTester(func(c *ui.Context) {
				c.SetTheme(h.d.themeFor(c))
				h.d.sidebar(c)
			}, width, 800)
			tt.SetDark(dark)
			tt.Frame()
			name := fmt.Sprintf("sidebar-%d-%s.png", width, map[bool]string{false: "light", true: "dark"}[dark])
			write(name, tt)
		}
	}
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(h.d.themeFor(c))
		h.d.sidebar(c)
	}, 320, 800)
	tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	tt.Frame()
	write("sidebar-320-text-200.png", tt)
}
