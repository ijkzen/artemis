package mobileui

import (
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// TestSnapshotReview renders phone and tablet shells for the DESIGN.md review.
// It writes only when ARTEMIS_UI_SNAPSHOT names an existing output directory.
func TestSnapshotReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	h := newMobileHarness(t)
	h.openWorkspacesPage()
	if err := h.tt.Click("Workspace repo"); err != nil {
		t.Fatalf("open the session list: %v", err)
	}
	write := func(name string) { writeMobileSnapshot(t, dir, name, h.tt) }
	for _, width := range []int{320, 768, 1280} {
		for _, dark := range []bool{false, true} {
			h.tt.SetSize(width, 844)
			h.tt.SetDark(dark)
			h.tt.Frame()
			name := fmt.Sprintf("mobile-%d-%s.png", width, map[bool]string{false: "light", true: "dark"}[dark])
			write(name)
		}
	}

	h.tt.SetSize(320, 844)
	h.tt.SetDark(false)
	h.tt.Frame()
	if err := h.tt.Click("Session actions for Wire test"); err != nil {
		t.Fatalf("open the shared row actions: %v", err)
	}
	h.tt.Frame()
	write("mobile-session-actions-light.png")

	h.m.clearMenu()
	h.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	h.tt.Frame()
	write("mobile-320-text-200.png")

	// The draft page: New session opens a local conversation whose row only
	// appears after the first message.
	h.tt.SetPreferences(ui.Preferences{})
	h.m.openDraft(wireWorkspace)
	for _, width := range []int{320, 768} {
		for _, dark := range []bool{false, true} {
			h.tt.SetSize(width, 844)
			h.tt.SetDark(dark)
			h.tt.Frame()
			write(fmt.Sprintf("mobile-draft-%d-%s.png", width, map[bool]string{false: "light", true: "dark"}[dark]))
		}
	}
}

// writeMobileSnapshot encodes the tester's last frame to dir/name.
func writeMobileSnapshot(t *testing.T, dir, name string, tt *ui.Tester) {
	t.Helper()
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

// TestSnapshotSurfacesReview writes the session page, the details sheet, the
// jobs page, and the workspace editor, the mobile surfaces the spacing
// cleanup touches beyond the list and draft pages.
func TestSnapshotSurfacesReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}

	// The session page: transcript, tool rows, and the composer.
	session := newMobileHarness(t)
	session.tt.SetSize(320, 844)
	session.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-session-320-light.png", session.tt)
	if err := session.tt.Click("Session details"); err != nil {
		t.Fatalf("open the details sheet: %v", err)
	}
	session.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-details-320-light.png", session.tt)
	session.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	session.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-details-320-text-200.png", session.tt)

	// The jobs page and the open job's bounded output.
	const job = "job_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	jobs := newMobileHarness(t)
	jobs.tt.SetSize(320, 844)
	jobs.fake.setRoute("GET", "/api/v1/sessions/"+wireSession+"/jobs", 200,
		`{"items":[{"id":"`+job+`","sessionID":"`+wireSession+`","workspaceID":"`+wireWorkspace+`",`+
			`"toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc","command":"npm run dev",`+
			`"workdir":"/repo","shell":"/bin/zsh","status":"running","started":5,"outputBytes":3,`+
			`"truncated":false,"timedOut":false}]}`)
	jobs.fake.setRoute("GET", "/api/v1/sessions/"+wireSession+"/jobs/"+job, 200,
		`{"id":"`+job+`","sessionID":"`+wireSession+`","workspaceID":"`+wireWorkspace+`",`+
			`"toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc","command":"npm run dev",`+
			`"workdir":"/repo","shell":"/bin/zsh","status":"running","started":5,"outputBytes":3,`+
			`"truncated":false,"timedOut":false,"output":"job output ready"}`)
	jobs.tt.Frame()
	if err := jobs.tt.Click("Session actions"); err != nil {
		t.Fatalf("open the session menu: %v", err)
	}
	jobs.tt.Frame()
	if err := jobs.tt.Click("Open the jobs page"); err != nil {
		t.Fatalf("open the jobs page: %v", err)
	}
	waitMobileText(t, jobs.tt, "npm run dev")
	writeMobileSnapshot(t, dir, "mobile-jobs-320-light.png", jobs.tt)
	if err := jobs.tt.Click("Job output"); err != nil {
		t.Fatalf("open the job output: %v", err)
	}
	waitMobileText(t, jobs.tt, "job output ready")
	writeMobileSnapshot(t, dir, "mobile-job-output-320-light.png", jobs.tt)

	// The workspace editor.
	editor := newMobileHarness(t)
	editor.tt.SetSize(320, 844)
	editor.openWorkspacesPage()
	if err := editor.tt.Click("Add project"); err != nil {
		t.Fatalf("open the workspace editor: %v", err)
	}
	editor.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-workspace-editor-320-light.png", editor.tt)
}

// waitMobileText frames until the text shows, bounded so a broken fixture
// fails instead of hanging the review run.
func waitMobileText(t *testing.T, tt *ui.Tester, text string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !tt.HasText(text) {
		if time.Now().After(deadline) {
			t.Fatalf("%q never rendered: %q", text, tt.Texts())
		}
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
}
