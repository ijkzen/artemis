package ui

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// wireReviewChanges is the review tab's changes read: two changed files,
// the second added, each with its own diff.
func wireReviewChanges() string {
	return `{"baseSnapshotID":"snap_0192f3a0-7b1c-7d2e-8f3a-123456789abc","files":[
	  {"path":"main.go","status":"modified","added":2,"removed":1,"binary":false,
	   "diff":"diff --git a/main.go b/main.go\nindex 111..222 100644\n--- a/main.go\n+++ b/main.go\n@@ -1,2 +1,3 @@\n package main\n-func old() {}\n+func new() {}\n+// added\n"},
	  {"path":"lib/new.go","status":"added","added":1,"removed":0,"binary":false,
	   "diff":"diff --git a/lib/new.go b/lib/new.go\nnew file mode 100644\nindex 000..333\n--- /dev/null\n+++ b/lib/new.go\n@@ -0,0 +1,1 @@\n+package lib\n"
	  }]}`
}

// TestSnapshotDesktopSurfacesReview writes the desktop surfaces that the
// spacing cleanup touches: the shell (window, transcript, composer), the
// side pane and its review tab, the terminal panel, and the approval
// sheet. It writes nothing unless ARTEMIS_UI_SNAPSHOT names an output
// directory.
func TestSnapshotDesktopSurfacesReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}

	// The side pane on the launcher: the strip's tabs and the tool grid.
	pane := newDesktopHarness(t)
	openPaneOn(t, pane, paneTabLauncher)
	writeSnapshot(t, dir, "side-pane-light.png", pane.tt)
	pane.tt.SetDark(true)
	pane.tt.Frame()
	writeSnapshot(t, dir, "side-pane-dark.png", pane.tt)

	// The review tab: the source select over the changed-file list, one
	// row expanded to its inline diff, in both themes and at 200% text.
	review := newDesktopHarness(t)
	review.fake.setRoute("GET", "/api/v1/sessions/"+wireSession+"/changes", 200, wireReviewChanges())
	openPaneOn(t, review, paneTabReview)
	awaitPanel(t, review, func(tt *ui.Tester) bool { return tt.HasText("main.go") },
		"the changed-file list")
	if err := review.tt.Click("main.go"); err != nil {
		t.Fatalf("expand the first file's diff: %v", err)
	}
	awaitPanel(t, review, func(tt *ui.Tester) bool { return tt.HasText("-func old() {}") },
		"the inline diff")
	writeSnapshot(t, dir, "review-pane-light.png", review.tt)
	review.tt.SetDark(true)
	review.tt.Frame()
	writeSnapshot(t, dir, "review-pane-dark.png", review.tt)
	review.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	review.tt.Frame()
	writeSnapshot(t, dir, "review-pane-text-200.png", review.tt)

	// The terminal panel with its tab strip, shell label and replay.
	terminal := newDesktopHarness(t)
	terminal.fake.setPTYs(wirePTYS())
	terminal.fake.setPTYReplay("hello from the fake\r\n$ ", false)
	openTerminalPanel(t, terminal)
	awaitPanel(t, terminal, func(tt *ui.Tester) bool {
		return tt.HasText("hello from the fake") && tt.HasText("repo")
	}, "the terminal replay")
	if err := terminal.tt.Click("New terminal"); err != nil {
		t.Fatalf("start a second terminal: %v", err)
	}
	awaitPanel(t, terminal, func(tt *ui.Tester) bool { return tt.HasText("repo 2") },
		"the second tab")
	writeSnapshot(t, dir, "terminal-panel-light.png", terminal.tt)
	terminal.tt.SetDark(true)
	terminal.tt.Frame()
	writeSnapshot(t, dir, "terminal-panel-dark.png", terminal.tt)

	// The approval dock: the reference's PermissionDialog as the composer's
	// stand-in, in both themes and at 200% text.
	approval := newDesktopHarnessFull(t, wireSessionSync(), wireApprovalWithMetadata(false), "")
	awaitSheetOrNotice(t, approval, func(tt *ui.Tester) bool { return tt.HasText("Confirm") },
		"the approval dock")
	writeSnapshot(t, dir, "approval-dock-light.png", approval.tt)
	approval.tt.SetDark(true)
	approval.tt.Frame()
	writeSnapshot(t, dir, "approval-dock-dark.png", approval.tt)
	approval.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	approval.tt.Frame()
	writeSnapshot(t, dir, "approval-dock-text-200.png", approval.tt)

	// The edit ask: the collapsed file-chip row, then the expanded diff.
	edit := newDesktopHarnessFull(t, wireSessionSync(), wireEditApproval(), "")
	awaitSheetOrNotice(t, edit, func(tt *ui.Tester) bool { return tt.HasText("Confirm") },
		"the edit dock")
	writeSnapshot(t, dir, "approval-edit-light.png", edit.tt)
	if err := edit.tt.Click("Awaiting approval"); err != nil {
		t.Fatalf("expand the edit diff: %v", err)
	}
	awaitSheetOrNotice(t, edit, func(tt *ui.Tester) bool {
		return edit.tt.HasText(`fmt.Println("hello")`)
	}, "the diff to expand")
	edit.tt.SetDark(true)
	edit.tt.Frame()
	writeSnapshot(t, dir, "approval-edit-expanded-dark.png", edit.tt)
}

// TestSnapshotQuestionDockReview writes the question dock's state matrix:
// the untouched single-select card, a multi-select with a chosen box, the
// paged card's second prompt, each in both themes and at 200% text. It
// writes nothing unless ARTEMIS_UI_SNAPSHOT names an output directory.
func TestSnapshotQuestionDockReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	asked := `{"question":{"id":"` + wireQuestionID + `","sessionID":"` + wireSession + `",` +
		`"workspaceID":"` + wireWorkspace + `","callID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",` +
		`"messageID":"msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc","createdAt":5,"questions":[%s]}}`

	// The untouched single-select card: numbered rows, the free-text row,
	// the note and the hint-and-actions footer.
	dock := newDesktopHarness(t)
	dock.fake.publish(wireEnvelope("question.asked", wireSession, fmt.Sprintf(asked,
		`{"header":"Deploy","question":"Ship to staging now?","options":[`+
			`{"label":"Ship it","description":"deploy now"},{"label":"Hold"}],"multiple":false}`)))
	awaitSheetOrNotice(t, dock, func(tt *ui.Tester) bool { return tt.HasText("Ship to staging now?") },
		"the question dock")
	writeSnapshot(t, dir, "question-dock-light.png", dock.tt)
	dock.tt.SetDark(true)
	dock.tt.Frame()
	writeSnapshot(t, dir, "question-dock-dark.png", dock.tt)
	dock.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	dock.tt.Frame()
	writeSnapshot(t, dir, "question-dock-text-200.png", dock.tt)

	// The multi-select with one box chosen, at 200% too.
	multi := newDesktopHarness(t)
	multi.fake.publish(wireEnvelope("question.asked", wireSession, fmt.Sprintf(asked,
		`{"header":"Deploy","question":"What ships?","options":[`+
			`{"label":"Pick A","description":"the safe one"},{"label":"Pick B"}],"multiple":true}`)))
	awaitSheetOrNotice(t, multi, func(tt *ui.Tester) bool { return tt.HasText("What ships?") },
		"the multi dock")
	if err := multi.tt.Click("Pick A"); err != nil {
		t.Fatalf("choose the option: %v", err)
	}
	multi.tt.Frame()
	writeSnapshot(t, dir, "question-dock-multi-light.png", multi.tt)
	multi.tt.SetDark(true)
	multi.tt.Frame()
	writeSnapshot(t, dir, "question-dock-multi-dark.png", multi.tt)

	// The paged card's second prompt: the stepper on 2 / 2 and Submit.
	paged := newDesktopHarness(t)
	paged.fake.publish(wireEnvelope("question.asked", wireSession, fmt.Sprintf(asked,
		`{"header":"Deploy","question":"Ship to staging now?","options":[{"label":"Ship it"}],"multiple":false},`+
			`{"header":"Tag","question":"Name the release?","options":[{"label":"v1"}],"multiple":false}`)))
	awaitSheetOrNotice(t, paged, func(tt *ui.Tester) bool { return tt.HasText("Ship to staging now?") },
		"the paged dock")
	if err := paged.tt.Click("Continue"); err != nil {
		t.Fatalf("advance the page: %v", err)
	}
	awaitSheetOrNotice(t, paged, func(tt *ui.Tester) bool { return paged.tt.HasText("Name the release?") },
		"the second prompt")
	writeSnapshot(t, dir, "question-dock-page2-light.png", paged.tt)
	paged.tt.SetDark(true)
	paged.tt.Frame()
	writeSnapshot(t, dir, "question-dock-page2-dark.png", paged.tt)
}

// TestSnapshotSettingsPageReview writes the Settings page as the shell's
// second level: the back row over the category list, the session view it
// replaces, and the return trip, in both themes and at 200% text.
func TestSnapshotSettingsPageReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}

	settings := newDesktopHarness(t)
	settings.tt.Frame()
	if err := settings.tt.Click("Settings"); err != nil {
		t.Fatalf("open the Settings page: %v", err)
	}
	settings.tt.Frame()
	writeSnapshot(t, dir, "settings-page-light.png", settings.tt)
	settings.tt.SetDark(true)
	settings.tt.Frame()
	writeSnapshot(t, dir, "settings-page-dark.png", settings.tt)
	settings.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	settings.tt.Frame()
	writeSnapshot(t, dir, "settings-page-text-200.png", settings.tt)
	settings.tt.SetPreferences(ui.Preferences{})
	settings.tt.SetDark(false)
	settings.tt.Frame()
	if err := settings.tt.Click("Close settings"); err != nil {
		t.Fatalf("close the Settings page: %v", err)
	}
	settings.tt.Frame()
	if !settings.tt.HasText("New session") {
		t.Fatalf("the back row did not return to the session view: %q", settings.tt.Texts())
	}
}

// TestSnapshotTranscriptBadgesReview writes the transcript badge states: a
// turn whose prompt carries a skill token, and one the server expanded from
// a command, in both themes. It writes nothing unless ARTEMIS_UI_SNAPSHOT
// names an output directory.
func TestSnapshotTranscriptBadgesReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	sync := strings.Replace(wireSessionSync(),
		`{"id":"`+wireUserMsg+`","role":"user","text":"fix the failing test","status":"complete","created":5}`,
		`{"id":"`+wireUserMsg+`","role":"user","text":"$code-review fix the failing test","status":"complete","created":5,"source":"review"}`, 1)
	h := newDesktopHarnessFull(t, sync, "", "")
	h.tt.Frame()
	if !h.tt.HasText("Code Review") {
		t.Fatalf("the skill badge is missing: %q", h.tt.Texts())
	}
	if !h.tt.HasText("Review") {
		t.Fatalf("the command badge is missing: %q", h.tt.Texts())
	}
	writeSnapshot(t, dir, "transcript-badges-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "transcript-badges-dark.png", h.tt)
}

// TestSnapshotServersSettingsReview writes the rebuilt Servers settings
// page: the two tile cards, in both themes and at 200% text, with the
// invite dialog's open state.
func TestSnapshotServersSettingsReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}

	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/devices", 200, `{"items":[
		{"id":"dev_0192f3a0-7b1c-7d2e-8f3a-123456789abc","name":"Phone","createdAt":5,
		 "metadata":{"os":"darwin","osVersion":"15.2","hostname":"phone.local","appVersion":"1.0","clientKind":"desktop"}},
		{"id":"dev_0192f3a0-7b1c-7d2e-8f3a-123456789abd","name":"Tablet","createdAt":6,
		 "metadata":{"os":"android","osVersion":"15","hostname":"tablet.local","appVersion":"1.0","clientKind":"mobile"}}]}`)
	h.fake.setRoute("POST", "/api/v1/pair", 200, `{"code":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"expiresAt":10,"server":{"endpoint":"https://artemis.example.test","protocolVersion":"1.0.0",
		"serverVersion":"1","fingerprint":"sha256:0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"},
		"link":{"kind":"direct","endpoint":"https://artemis.example.test"},
		"pairLink":"artemis://pair?version=1&endpoint=https%3A%2F%2Fartemis.example.test%3A443&code=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA&fingerprint=sha256%3A0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20&protocol=1"}`)
	for _, entry := range []struct{ id, name, endpoint string }{
		{"sha256:0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20", "Build box", "https://build.example.test"},
		{"sha256:02030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f2021", "Relay box", "https://relay.example.test"},
		{"sha256:030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f202122", "Laptop", "https://laptop.example.test"},
	} {
		if err := h.d.registry.Put(clientcore.ServerEntry{
			ID: entry.id, Name: entry.name, Endpoint: entry.endpoint, Pin: entry.id,
			Link: clientcore.LinkDirect,
		}); err != nil {
			t.Fatalf("registry.Put: %v", err)
		}
	}
	h.tt.Frame()
	if err := h.tt.Click("Settings"); err != nil {
		t.Fatalf("open the Settings page: %v", err)
	}
	if err := h.tt.Click("Servers"); err != nil {
		t.Fatalf("open the Servers category: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return textsContain(h.tt.Texts(), "Saved servers")
	}, "the Servers page")
	h.tt.Frame()
	writeSnapshot(t, dir, "servers-settings-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "servers-settings-dark.png", h.tt)
	h.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	h.tt.Frame()
	writeSnapshot(t, dir, "servers-settings-text-200.png", h.tt)
	h.tt.SetPreferences(ui.Preferences{})
	h.tt.SetDark(false)
	h.tt.Frame()
	// The invite dialog's open state: the minted link and code.
	if err := h.tt.Click("Invite a device"); err != nil {
		t.Fatalf("the invite trigger is not clickable: %v", err)
	}
	h.tt.Frame()
	if err := h.tt.Click("Direct"); err != nil {
		t.Fatalf("the invite menu's direct flavor is not clickable: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return textsContain(h.tt.Texts(), "Pairing code")
	}, "the invite dialog")
	overlaySettle(h.tt)
	writeSnapshot(t, dir, "servers-settings-invite-light.png", h.tt)

	// The managed child's fixed tile, synthesized beside the saved ones —
	// attached, live, and selected, the state a running app actually shows.
	if err := h.tt.Click("Close"); err != nil {
		t.Fatalf("the invite dialog's close is not clickable: %v", err)
	}
	h.d.managed = &ManagedServer{}
	h.d.managed.mu.Lock()
	h.d.managed.fingerprint = "sha256:0405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20212223"
	h.d.managed.endpoint = "https://127.0.0.1:5201"
	h.d.managed.mu.Unlock()
	h.fake.setRoute("GET", "/api/v1/devices", 200, `{"items":[]}`)
	cfg := wireConnection(h.fake)
	cfg.Tokens = clientcore.StaticTokenSource("managed-token")
	cfg.Link = clientcore.LinkManaged
	managed, err := h.d.Core().Attach(h.d.managed.Fingerprint(), cfg)
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	if err := managed.Connection().Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	awaitLive(t, managed)
	h.d.mu.Lock()
	h.d.activeServerID = h.d.managed.Fingerprint()
	h.d.mu.Unlock()
	awaitSettings(t, h.tt, func() bool {
		return textsContain(h.tt.Texts(), "Connected") || textsContain(h.tt.Texts(), "connected")
	}, "the managed tile's live state")
	h.tt.Frame()
	writeSnapshot(t, dir, "servers-settings-managed-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "servers-settings-managed-dark.png", h.tt)
	h.tt.SetDark(false)
}
