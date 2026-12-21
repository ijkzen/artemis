package mobileui

import (
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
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
	// The workspaces page and its server switcher: the phone's home, in
	// its rewritten platform form.
	h.tt.SetSize(320, 844)
	h.tt.Frame()
	write := func(name string) { writeMobileSnapshot(t, dir, name, h.tt) }
	write("mobile-workspaces-320-light.png")
	// A project row's long-press action sheet, in both platform looks.
	for _, look := range []struct {
		name  string
		look  mobile.Look
		width int
	}{{"320", mobile.Cupertino, 320}, {"material-390", mobile.Material, 390}} {
		mobile.SetLook(look.look)
		h.tt.SetSize(look.width, 844)
		h.tt.Frame()
		if row, ok := h.tt.Access("Workspace repo"); ok {
			cx, cy := row.Bounds.X+row.Bounds.W/2, row.Bounds.Y+row.Bounds.H/2
			h.tt.FingerDown(cx, cy)
			h.tt.Advance(600 * time.Millisecond)
			h.tt.Frame()
			h.tt.FingerUp(cx, cy)
			for range 20 {
				h.tt.Advance(20 * time.Millisecond)
				h.tt.Frame()
			}
			write("mobile-workspace-actions-" + look.name + "-light.png")
			h.tt.FingerDown(float32(look.width)/2, 100)
			h.tt.FingerUp(float32(look.width)/2, 100)
			for range 20 {
				h.tt.Advance(20 * time.Millisecond)
				h.tt.Frame()
			}
		}
	}
	mobile.SetLook(mobile.Automatic)
	h.tt.SetSize(320, 844)
	h.tt.Frame()
	if err := h.tt.Click("Switch server"); err != nil {
		t.Fatalf("open the switcher: %v", err)
	}
	overlaySettle(h.tt)
	write("mobile-switcher-320-light.png")
	// Dismiss the sheet the way the platform does — a tap above the
	// panel's detent — and advance past its spring exit.
	h.tt.FingerDown(160, 100)
	h.tt.FingerUp(160, 100)
	h.tt.Frame()
	h.tt.Advance(2 * time.Second)
	h.tt.Frame()
	if err := h.tt.Click("Workspace repo"); err != nil {
		t.Fatalf("open the session list: %v", err)
	}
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
	longPressElement(t, h.tt, "Session Wire test")
	h.tt.Frame()
	write("mobile-session-actions-light.png")

	h.tt.Key(0, ui.KeyEscape)
	overlaySettle(h.tt)
	h.m.clearMenu()
	h.tt.Move(160, 700)
	h.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	for range 12 {
		h.tt.Advance(25 * time.Millisecond)
		h.tt.Frame()
	}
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

	// The settings page: the tab's rewritten single column.
	h.m.setTab(2)
	h.tt.SetSize(320, 844)
	h.tt.SetDark(false)
	h.tt.Frame()
	write("mobile-settings-320-light.png")
	h.tt.SetDark(true)
	h.tt.Frame()
	write("mobile-settings-320-dark.png")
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

// TestSnapshotSurfacesReview writes the session page, the todo sheet, and
// the workspace editor, the mobile surfaces the spacing cleanup touches
// beyond the list and draft pages.
func TestSnapshotSurfacesReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}

	// The session page: the left-aligned title header, transcript, tool rows,
	// and the composer across the review widths and both themes.
	session := newMobileHarness(t)
	for _, width := range []int{320, 768, 1280} {
		for _, dark := range []bool{false, true} {
			session.tt.SetSize(width, 844)
			session.tt.SetDark(dark)
			session.tt.Frame()
			writeMobileSnapshot(t, dir,
				fmt.Sprintf("mobile-session-%d-%s.png", width, map[bool]string{false: "light", true: "dark"}[dark]),
				session.tt)
		}
	}
	session.tt.SetSize(320, 844)
	session.tt.SetDark(false)
	session.tt.Frame()

	// The floating slash panel over the composer: the workspace's commands
	// and skills in the same sections the desktop floats.
	slash := newMobileHarness(t)
	slash.tt.SetSize(320, 844)
	slash.fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/commands", 200,
		`{"items":[{"id":"review","description":"Review code"}]}`)
	slash.fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/skills", 200,
		`{"items":[{"id":"go-review","description":"Check the diff"}]}`)
	slash.openWorkspacesPage()
	if err := slash.tt.Click("Workspace repo"); err != nil {
		t.Fatalf("open sessions: %v", err)
	}
	slash.tt.Frame()
	if err := slash.tt.Click("Session Wire test"); err != nil {
		t.Fatalf("open session: %v", err)
	}
	slash.tt.Frame()
	if err := slash.tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	slash.tt.Type("/")
	waitMobileText(t, slash.tt, "/review")
	overlaySettle(slash.tt)
	writeMobileSnapshot(t, dir, "mobile-slash-320-light.png", slash.tt)
	slash.tt.SetDark(true)
	slash.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-slash-320-dark.png", slash.tt)
	// The todo sheet on its own harness: the capsule's tap opens the list in
	// the shared bottom sheet, captured across the review's text scale.
	details := newMobileHarnessSync(t, wireTodoSessionSync(), "")
	details.tt.SetSize(320, 844)
	details.tt.SetDark(false)
	details.tt.Frame()
	clickMobileLabelled(t, details.tt, "Todos: ")
	details.tt.Frame()
	overlaySettle(details.tt)
	writeMobileSnapshot(t, dir, "mobile-todo-sheet-320-light.png", details.tt)
	details.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	details.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-todo-sheet-320-text-200.png", details.tt)

	// The mention tokens: a draft whose leading token carries its badge —
	// glyph and colored label, no sigil — in both themes.
	token := newMobileHarness(t)
	token.tt.SetSize(320, 844)
	token.openWorkspacesPage()
	if err := token.tt.Click("Workspace repo"); err != nil {
		t.Fatalf("open the session list: %v", err)
	}
	token.tt.Frame()
	if err := token.tt.Click("New session"); err != nil {
		t.Fatalf("open a draft: %v", err)
	}
	token.m.composer.setPrompt("$go-review fix the failing test")
	token.m.composer.focus()
	token.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-composer-token-light.png", token.tt)
	token.tt.SetDark(true)
	token.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-composer-token-dark.png", token.tt)

	// A transcript turn whose prompt carries a skill token, and one the
	// server expanded from a command: the badges ride the bubbles.
	badges := newMobileHarnessSync(t, func() string {
		now := time.Now().UnixMilli()
		return fmt.Sprintf(`{
		  "session": {"id":"%s","workspaceID":"%s","directory":"/repo",
		    "title":"Wire test","status":"idle","agentID":"build","model":"openai/gpt-test","depth":0,"created":%d,"updated":%d},
		  "watermark": 10,
		  "messages": [
		    {"id":"msg_mobile_u2","role":"user","text":"$code-review fix the failing test","status":"complete","created":%d},
		    {"id":"msg_mobile_a2","role":"assistant","status":"complete","created":%d,
		     "text":"The failing test is the reconnect backoff; fixed in the connection loop."},
		    {"id":"msg_mobile_u3","role":"user","text":"check the build","status":"complete","created":%d,"source":"review"},
		    {"id":"msg_mobile_a3","role":"assistant","status":"complete","created":%d,
		     "text":"Build is green."}
		  ],
		  "inbox": [], "questions": [], "todos": [], "compactions": []
		}`, wireSession, wireWorkspace, now-60000, now-50000, now-40000, now-30000, now-20000, now-10000)
	}(), "")
	badges.tt.SetSize(320, 844)
	badges.tt.Frame()
	if !badges.tt.HasText("Code Review") {
		t.Fatalf("the skill badge is missing: %q", badges.tt.Texts())
	}
	if !badges.tt.HasText("Review") {
		t.Fatalf("the command badge is missing: %q", badges.tt.Texts())
	}
	writeMobileSnapshot(t, dir, "mobile-transcript-badges-320-light.png", badges.tt)
	badges.tt.SetDark(true)
	badges.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-transcript-badges-320-dark.png", badges.tt)

}

// TestSnapshotWorkspaceEditorReview renders the Add project sheet in its
// default, browsing, error, and 200%-text states across phone and tablet
// widths and both themes (DESIGN.md §10.1).
func TestSnapshotWorkspaceEditorReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	editor := newMobileHarness(t)
	editor.openWorkspacesPage()
	editor.fake.setRoute("GET", "/api/v1/server/directories", 200,
		`{"path":"/Users/artemis","home":"/Users/artemis","parent":"/Users","items":[`+
			`{"name":"artemis","path":"/Users/artemis/artemis","symlink":false},`+
			`{"name":"llm-gateway","path":"/Users/artemis/llm-gateway","symlink":false},`+
			`{"name":"notes","path":"/Users/artemis/notes","symlink":false}],"truncated":false}`)
	editor.fake.setRoute("POST", "/api/v1/workspaces", 400,
		`{"error":{"type":"invalid_request","code":"invalid_path","message":"path must name an existing readable directory"}}`)

	for _, width := range []int{320, 768} {
		editor.tt.SetSize(width, 844)
		if err := editor.tt.Click("Add project"); err != nil {
			t.Fatalf("open Add project at %d: %v", width, err)
		}
		overlaySettle(editor.tt)
		writeMobileSnapshot(t, dir, fmt.Sprintf("mobile-workspace-editor-%d-light.png", width), editor.tt)
		editor.tt.SetDark(true)
		editor.tt.Frame()
		writeMobileSnapshot(t, dir, fmt.Sprintf("mobile-workspace-editor-%d-dark.png", width), editor.tt)
		editor.tt.SetDark(false)

		if width == 320 {
			if err := editor.tt.Click("Browse folders"); err != nil {
				t.Fatalf("open the folder browser: %v", err)
			}
			waitMobileText(t, editor.tt, "llm-gateway")
			if err := editor.tt.Click("llm-gateway"); err != nil {
				t.Fatalf("select llm-gateway: %v", err)
			}
			overlaySettle(editor.tt)
			writeMobileSnapshot(t, dir, "mobile-workspace-editor-browse-320-light.png", editor.tt)
			editor.tt.SetDark(true)
			editor.tt.Frame()
			writeMobileSnapshot(t, dir, "mobile-workspace-editor-browse-320-dark.png", editor.tt)
			editor.tt.SetDark(false)

			clickMobileSheetButton(t, editor.tt, "Cancel")
			overlaySettle(editor.tt)
			if err := editor.tt.Click("Add project"); err != nil {
				t.Fatalf("reopen Add project for the error state: %v", err)
			}
			overlaySettle(editor.tt)
			if err := editor.tt.Click("Folder path"); err != nil {
				t.Fatalf("focus Folder path: %v", err)
			}
			editor.tt.Type("/missing")
			editor.tt.Frame()
			clickMobileSheetButton(t, editor.tt, "Add project")
			waitMobileText(t, editor.tt, "Could not add the project: path must name an existing readable directory")
			overlaySettle(editor.tt)
			writeMobileSnapshot(t, dir, "mobile-workspace-editor-error-320-light.png", editor.tt)

			editor.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
			editor.tt.Frame()
			if err := editor.tt.Click("Browse folders"); err != nil {
				t.Fatalf("reopen the folder browser: %v", err)
			}
			waitMobileText(t, editor.tt, "llm-gateway")
			overlaySettle(editor.tt)
			writeMobileSnapshot(t, dir, "mobile-workspace-editor-200pct-320-light.png", editor.tt)
			editor.tt.SetPreferences(ui.Preferences{})
		}

		clickMobileSheetButton(t, editor.tt, "Cancel")
		overlaySettle(editor.tt)
		editor.openWorkspacesPage()
	}
}

// TestSnapshotTranscriptReview writes the phone's transcript rows: the
// prompt bubble with its visible copy action, the folded history, the tool
// run, and an unfolded diff.
func TestSnapshotTranscriptReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	h := newMobileHarnessSync(t, wireMobileTranscriptReview(), "")
	h.tt.SetSize(320, 844)
	settle := func() {
		for range 12 {
			h.tt.Advance(20 * time.Millisecond)
			h.tt.Frame()
		}
	}
	settle()
	if !h.tt.HasText("Worked for 1m") {
		t.Fatalf("the mobile transcript fixture never rendered: %q", h.tt.Texts())
	}
	writeMobileSnapshot(t, dir, "mobile-transcript-320-light.png", h.tt)

	// Open the history, its run, and the edit's diff: the touch layout
	// shows the same rows without hover.
	if err := h.tt.Click("Worked for 1m"); err != nil {
		t.Fatalf("open the history: %v", err)
	}
	settle()
	if err := h.tt.Click("Explored 1 item, Ran 1 command, Changed 1 file"); err != nil {
		t.Fatalf("open the grouped work: %v", err)
	}
	settle()
	if err := h.tt.Click("Edited internal/clientkit/connection.go"); err != nil {
		t.Fatalf("open the edit diff: %v", err)
	}
	settle()
	writeMobileSnapshot(t, dir, "mobile-transcript-expanded-320-light.png", h.tt)
}

// wireMobileTranscriptReview is one finished turn with reasoning, a read, a
// shell run, and an edit, stamped near now for a believable duration.
func wireMobileTranscriptReview() string {
	now := time.Now().UnixMilli()
	return fmt.Sprintf(`{
	  "session": {"id":"%s","workspaceID":"%s","directory":"/repo",
	    "title":"Wire test","status":"idle","agentID":"build","model":"openai/gpt-test","depth":0,"created":%d,"updated":%d},
	  "watermark": 100,
	  "messages": [
	    {"id":"msg_mobile_u1","role":"user","text":"Fix the relay reconnect backoff and explain the change.","status":"complete","created":%d},
	    {"id":"msg_mobile_a1","role":"assistant","status":"complete","created":%d,"text":"",
	     "reasoning":[{"text":"The test fails because the client reuses the first delay after every failed attempt; the fix belongs in the connection loop."}],
	     "toolCalls":[
	       {"toolCallID":"call_mobile_read","tool":"read","input":{"path":"internal/clientkit/connection.go"},"status":"success",
	        "content":[{"type":"text","text":"Read file internal/clientkit/connection.go, lines 1120-1122\n1120: func (c *Connection) backoff() time.Duration {\n1121: \treturn c.delay\n1122: }"}],"durationMs":12},
	       {"toolCallID":"call_mobile_shell","tool":"shell","input":{"command":"go test ./internal/clientkit/ -run TestReconnect"},"status":"success",
	        "content":[{"type":"text","text":"ok  github.com/ijkzen/artemis/internal/clientkit  1.204s"}],"durationMs":2400},
	       {"toolCallID":"call_mobile_edit","tool":"edit","input":{"path":"internal/clientkit/connection.go","oldString":"func (c *Connection) backoff() time.Duration {\n\treturn c.delay\n}","newString":"func (c *Connection) backoff() time.Duration {\n\tc.delay = min(c.delay*2, maxReconnectDelay)\n\treturn c.delay\n}"},"status":"success",
	        "content":[{"type":"text","text":"Edited internal/clientkit/connection.go (1 replacement)"}],"durationMs":30}
	     ]},
	    {"id":"msg_mobile_a1_reply","role":"assistant","status":"complete","created":%d,
	     "text":"The reconnect loop now backs off exponentially and resets after a successful frame, so a flapping relay no longer puts every tab in the same retry burst."}
	  ],
	  "inbox": [],
	  "questions": [],
	  "todos": [],
	  "compactions": []
	}`, wireSession, wireWorkspace, now-120000, now-30000, now-90000, now-40000, now-30000)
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

// TestSnapshotApprovalReview writes the approval card's states for the
// DESIGN.md review: the dock over the transcript at both widths and
// themes, and at 200% text.
func TestSnapshotApprovalReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	h := newMobileHarnessSync(t, wireSessionSync(), wirePermission())
	waitMobileText(t, h.tt, "Confirm")
	overlaySettle(h.tt)
	for _, width := range []int{320, 768} {
		for _, dark := range []bool{false, true} {
			h.tt.SetSize(width, 844)
			h.tt.SetDark(dark)
			h.tt.Frame()
			overlaySettle(h.tt)
			writeMobileSnapshot(t, dir,
				fmt.Sprintf("mobile-approval-%d-%s.png", width, map[bool]string{false: "light", true: "dark"}[dark]),
				h.tt)
		}
	}
	h.tt.SetSize(320, 844)
	h.tt.SetDark(false)
	h.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	h.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-approval-320-text-200.png", h.tt)
}

// TestSnapshotQuestionReview writes the question card's states for the
// DESIGN.md review: the sheet over the transcript at both widths and
// themes.
func TestSnapshotQuestionReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	h := newMobileHarnessSync(t, wireQuestionSessionSync(), "")
	waitMobileText(t, h.tt, "Submit")
	overlaySettle(h.tt)
	for _, width := range []int{320, 768} {
		for _, dark := range []bool{false, true} {
			h.tt.SetSize(width, 844)
			h.tt.SetDark(dark)
			h.tt.Frame()
			overlaySettle(h.tt)
			writeMobileSnapshot(t, dir,
				fmt.Sprintf("mobile-question-%d-%s.png", width, map[bool]string{false: "light", true: "dark"}[dark]),
				h.tt)
		}
	}
}

// TestSnapshotAttachmentDialogReview writes the text preview dialog the
// mobile shell falls back to, light and dark.
func TestSnapshotAttachmentDialogReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	path := filepath.Join(os.TempDir(), "artemis-snapshot-mobile-notes.md")
	if err := os.WriteFile(path, []byte("# Draft\n\nThe bounded text the preview dialog reads, wrapped, inside the reference's 72-percent panel.\n"), 0o600); err != nil {
		t.Fatalf("write the review text: %v", err)
	}
	h := newMobileHarnessConfig(t, wireSessionSync(), "", MobileConfig{
		PickFiles: func() ([]AttachedFile, error) {
			return []AttachedFile{{Name: "notes.md", Path: path}}, nil
		},
	})
	h.tt.Frame()
	if err := h.tt.Click("Add attachment"); err != nil {
		t.Fatalf("attach is not clickable: %v", err)
	}
	h.tt.Frame()
	if err := h.tt.Click("Open text preview"); err != nil {
		t.Fatalf("open the preview: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !h.tt.HasText("The bounded text") {
		h.tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("the dialog never loaded: %q", h.tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
	overlaySettle(h.tt)
	writeMobileSnapshot(t, dir, "mobile-attachment-dialog-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-attachment-dialog-dark.png", h.tt)
}

// TestSnapshotCompactingReview writes the phone's in-progress compaction
// divider in both themes.
func TestSnapshotCompactingReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	h := newMobileHarness(t)
	h.tt.SetSize(320, 844)
	h.fake.publish(`{"id":"evt_0192f3a0-7b1c-7d2e-8f3a-123456789abc","created":9,` +
		`"type":"session.compacting","data":{"active":true,"trigger":"manual"},"sessionID":"` + wireSession + `"}`)
	waitMobileText(t, h.tt, "Compressing context")
	for range 12 {
		h.tt.Advance(20 * time.Millisecond)
		h.tt.Frame()
	}
	writeMobileSnapshot(t, dir, "mobile-transcript-compacting-light.png", h.tt)
	h.tt.SetDark(true)
	for range 12 {
		h.tt.Advance(20 * time.Millisecond)
		h.tt.Frame()
	}
	writeMobileSnapshot(t, dir, "mobile-transcript-compacting-dark.png", h.tt)
}

// TestSnapshotSessionListStatesReview writes the rewritten project session
// list across the review widths (320 / 768 / 1280), light and dark themes,
// 200% text, Chinese, and its state matrix: rich status rows, action sheet
// (busy-disabled delete and idle delete), rename sheet, delete confirmation
// with safe Cancel focus, active filter and no-results clear, project empty,
// loading skeleton after 300 ms, and non-blocking offline banner over cached
// rows (DESIGN.md §10.1).
func TestSnapshotSessionListStatesReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	now := time.Now().UnixMilli()
	groups := []groupSession{
		{ID: "ses_0192f3aa-7b1c-7d2e-8f3a-1234567890b0", Title: "重构移动端项目会话列表并补齐深浅主题与无障碍评审截图的长标题", Status: "busy", Updated: now - 2*60*1000, workspace: wireWorkspace},
		{ID: testIdleSessionID, Title: "Fix relay reconnect backoff and cover flapping links", Status: "busy", Updated: now - 12*60*1000, workspace: wireWorkspace},
		{ID: "ses_0192f3aa-7b1c-7d2e-8f3a-1234567890b1", Title: "探索权限门禁的缓存与收紧规则", Status: "busy", Updated: now - 42*60*1000, workspace: wireWorkspace},
		{ID: "ses_0192f3aa-7b1c-7d2e-8f3a-1234567890b2", Title: "internal/clientkit/connection_reconnect_backoff_integration_test.go", Status: "idle", Updated: now - 3*3600*1000, workspace: wireWorkspace},
		{ID: "ses_0192f3aa-7b1c-7d2e-8f3a-1234567890b3", Title: "Update SDK pairing docs", Status: "idle", Updated: now - 26*3600*1000, workspace: wireWorkspace},
		{ID: "ses_0192f3aa-7b1c-7d2e-8f3a-1234567890b4", Title: "Triage flaky relay tests", Status: "idle", Updated: now - 49*3600*1000, workspace: wireWorkspace},
		{ID: "ses_0192f3aa-7b1c-7d2e-8f3a-1234567890b5", Title: "Sixth session reveals Show more", Status: "idle", Updated: now - 60*3600*1000, workspace: wireWorkspace},
	}
	h := newMobileHarnessSync(t, wireSessionSync(), wirePermission())
	if err := h.server.SetFocus(nil); err != nil {
		t.Fatalf("clear server focus for rich fixture: %v", err)
	}
	reloadSummaries(t, h, summariesForGroups(groups))
	h.openWorkspacesPage()
	if err := h.tt.Click("Workspace repo"); err != nil {
		t.Fatalf("open session list: %v", err)
	}
	h.tt.Frame()
	// One unfocused approval intent gives groups[1] a real pending count on its row.
	pendingSession := groups[1].ID
	h.fake.publish(wireTransientEnvelope("permission.asked", pendingSession,
		`{"request":{"id":"per_0192f3a1-7b1c-7d2e-8f3a-1234567890c1","sessionID":"`+pendingSession+`",`+
			`"workspaceID":"`+wireWorkspace+`","toolCallID":"call_0192f3a1-7b1c-7d2e-8f3a-1234567890c1",`+
			`"tool":"shell","action":"shell","resources":[],"required":false,"reason":"rule","createdAt":11}}`))
	{
		deadline := time.Now().Add(5 * time.Second)
		for !h.tt.HasText("1 pending") {
			h.tt.Frame()
			if time.Now().After(deadline) {
				t.Fatalf("rich fixture pending badge never showed: %q", h.tt.Texts())
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	write := func(name string) { writeMobileSnapshot(t, dir, name, h.tt) }
	settle := func() {
		for range 16 {
			h.tt.Advance(20 * time.Millisecond)
			h.tt.Frame()
		}
	}
	restPointer := func() { h.tt.Move(10, 700) }

	// Default list at 320, 768, 1280 in light and dark.
	for _, width := range []int{320, 768, 1280} {
		for _, dark := range []bool{false, true} {
			h.tt.SetSize(width, 844)
			h.tt.SetDark(dark)
			restPointer()
			settle()
			name := "light"
			if dark {
				name = "dark"
			}
			write(fmt.Sprintf("mobile-sessions-rich-%d-%s.png", width, name))
		}
	}

	// 200% text and Chinese at 320.
	h.tt.SetSize(320, 844)
	h.tt.SetDark(false)
	h.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	settle()
	write("mobile-sessions-rich-320-text-200.png")
	h.tt.SetPreferences(ui.Preferences{})
	h.tt.SetLocale("zh-Hans")
	settle()
	write("mobile-sessions-zh-320-light.png")
	h.tt.SetDark(true)
	settle()
	write("mobile-sessions-zh-320-dark.png")
	h.tt.SetDark(false)
	h.tt.SetLocale("en")

	// Action sheet on a busy row: Delete disabled with reason, on Cupertino and Material.
	longPressElement(t, h.tt, "Session "+groups[0].Title)
	settle()
	write("mobile-sessions-busy-actions-320-light.png")
	h.tt.SetDark(true)
	settle()
	write("mobile-sessions-busy-actions-320-dark.png")
	h.tt.SetDark(false)
	h.tt.Key(0, ui.KeyEscape)
	overlaySettle(h.tt)
	h.m.clearMenu()
	settle()

	defer mobile.SetLook(mobile.Automatic)
	mobile.SetLook(mobile.Material)
	h.tt.SetSize(390, 844)
	h.tt.Frame()
	longPressElement(t, h.tt, "Session "+groups[0].Title)
	settle()
	write("mobile-sessions-actions-material-390-light.png")
	h.tt.Key(0, ui.KeyEscape)
	overlaySettle(h.tt)
	h.m.clearMenu()
	mobile.SetLook(mobile.Cupertino)
	h.tt.SetSize(320, 844)
	settle()

	// Rename sheet in light, dark, and 200% text.
	h.m.beginRename(testIdleSessionID, groups[1].Title)
	overlaySettle(h.tt)
	settle()
	write("mobile-sessions-rename-sheet-320-light.png")
	h.tt.SetDark(true)
	settle()
	write("mobile-sessions-rename-sheet-320-dark.png")
	h.tt.SetDark(false)
	h.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	settle()
	write("mobile-sessions-rename-sheet-320-text-200.png")
	h.tt.SetPreferences(ui.Preferences{})
	h.m.cancelRename()
	overlaySettle(h.tt)
	settle()

	// Delete confirmation on an idle session: Cancel focused, Delete enabled.
	h.m.beginDeleteSession(groups[4].ID)
	overlaySettle(h.tt)
	settle()
	write("mobile-sessions-delete-confirm-320-light.png")
	h.tt.SetDark(true)
	settle()
	write("mobile-sessions-delete-confirm-320-dark.png")
	h.tt.SetDark(false)
	h.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	settle()
	write("mobile-sessions-delete-confirm-320-text-200.png")
	h.tt.SetPreferences(ui.Preferences{})
	h.m.closeDeleteDialog()
	settle()

	// Active filter with clear icon, then no-results with Clear search.
	if err := h.tt.Click("Filter sessions"); err != nil {
		t.Fatalf("focus filter for snapshot: %v", err)
	}
	h.tt.Type("relay")
	restPointer()
	settle()
	write("mobile-sessions-filtering-320-light.png")
	h.tt.SetDark(true)
	settle()
	write("mobile-sessions-filtering-320-dark.png")
	h.tt.SetDark(false)
	h.tt.Type("zzz")
	restPointer()
	settle()
	write("mobile-sessions-no-matches-320-light.png")
	h.m.filter = ""
	h.tt.Frame()

	// Suspended non-blocking banner over cached rows, including 200% text.
	h.m.Suspend()
	deadline := time.Now().Add(5 * time.Second)
	for h.server.State() != clientkit.StateSuspended {
		if time.Now().After(deadline) {
			t.Fatalf("server did not suspend for banner snapshot")
		}
		time.Sleep(5 * time.Millisecond)
	}
	settle()
	write("mobile-sessions-suspended-320-light.png")
	h.tt.SetDark(true)
	settle()
	write("mobile-sessions-suspended-320-dark.png")
	h.tt.SetDark(false)
	h.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	settle()
	write("mobile-sessions-suspended-320-text-200.png")
	h.tt.SetPreferences(ui.Preferences{})
	h.m.Resume()
	awaitLive(t, h.server)

	// Empty project state after clearing server focus so sync does not re-upsert.
	if err := h.server.SetFocus(nil); err != nil {
		t.Fatalf("clear focus for empty snapshot: %v", err)
	}
	reloadSummaries(t, h, `{"items":[]}`)
	h.m.popToWorkspaces()
	h.tt.Frame()
	if err := h.tt.Click("Workspace repo"); err != nil {
		t.Fatalf("reopen sessions for empty snapshot: %v", err)
	}
	restPointer()
	settle()
	write("mobile-sessions-empty-320-light.png")
	h.tt.SetDark(true)
	settle()
	write("mobile-sessions-empty-320-dark.png")

	// Loading state after the 300 ms threshold, rendered from the page's own
	// header, search field, and loading body with the shell's clock advanced.
	loadingQuery := ""
	darkLoading := false
	loaderM := &Mobile{}
	loader := ui.NewTesterWith(func(c *ui.Context) {
		c.SetTheme(clientui.ThemeFor(darkLoading))
		th := c.Theme()
		ui.Column(c).Fill().Background(th.Background).Children(func() {
			loaderM.pageTitleBar(c, "repo",
				func() {
					clientui.QuietIcon(c, "snap-lb", "Back", "Back", icons.ArrowLeft, clientui.QuietIconOptions{Density: clientui.DensityComfortable})
				},
				func() {
					clientui.QuietIcon(c, "snap-ln", "New session", "New session", icons.Plus, clientui.QuietIconOptions{Density: clientui.DensityComfortable})
				})
			ui.Column(c).FillWidth().Padding(clientui.Space4, clientui.Space16, clientui.Space8, clientui.Space16).Children(func() {
				clientui.SearchField(c, clientui.SearchFieldOptions{
					Key: "snap-filter", Query: &loadingQuery, Label: "Filter sessions",
					Placeholder: "Search sessions", Density: clientui.DensityComfortable,
					ClearLabel: "Clear session filter",
				})
			})
			ui.Column(c).FillWidth().Padding(clientui.Space4, clientui.Space16, clientui.Space24, clientui.Space16).Children(func() {
				loaderM.sessionsLoading(c)
			})
		})
	}, 320, 844, ui.TesterOptions{Now: time.Unix(1_700_000_000, 0)})
	loader.Frame()
	loader.Advance(350 * time.Millisecond)
	loader.Frame()
	writeMobileSnapshot(t, dir, "mobile-sessions-loading-320-light.png", loader)
	darkLoading = true
	loader.Frame()
	writeMobileSnapshot(t, dir, "mobile-sessions-loading-320-dark.png", loader)
}

// TestSnapshotLongTitleActionSheetReview renders the session row action sheet
// for a long prompt-derived title in both platform looks and themes
// (DESIGN.md §10.1): the header caps at two lines and Delete session stays
// visible above the bottom safe area.
func TestSnapshotLongTitleActionSheetReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	defer mobile.SetLook(mobile.Automatic)
	const longTitle = "当前设备硬件信息： | 项目 | 信息 || --- | --- || 机型 | MacBook Pro（Mac16,8 / Z1FE0007ZCH/A） || 芯片 | Apple M4 Pro || CPU | 12 核（8 性能核 + 4 能效核） || GPU | M4 Pro 集成显卡，16 核，Metal 3 || 内存 | 48 GB 统一内存 || 存储 | 内部 SSD（Apple Fabric），460 GB 容量"
	for _, look := range []struct {
		name  string
		look  mobile.Look
		width int
	}{{"cupertino-320", mobile.Cupertino, 320}, {"material-390", mobile.Material, 390}} {
		mobile.SetLook(look.look)
		h := newMobileHarness(t)
		if err := h.server.SetFocus(nil); err != nil {
			t.Fatalf("clear server focus for long-title fixture: %v", err)
		}
		reloadSummaries(t, h, summariesForGroups([]groupSession{
			{ID: wireSession, Title: longTitle, Status: "idle", Updated: 900, workspace: wireWorkspace},
		}))
		h.tt.SetSize(look.width, 844)
		openProjectSessionList(t, h)
		h.tt.SetSize(look.width, 844)
		h.tt.Frame()
		longPressElement(t, h.tt, "Session "+longTitle)
		for range 12 {
			h.tt.Advance(20 * time.Millisecond)
			h.tt.Frame()
		}
		writeMobileSnapshot(t, dir, "mobile-sessions-long-title-actions-"+look.name+"-light.png", h.tt)
		h.tt.SetDark(true)
		h.tt.Frame()
		writeMobileSnapshot(t, dir, "mobile-sessions-long-title-actions-"+look.name+"-dark.png", h.tt)
	}
}
