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
	if err := session.tt.Click("Session details"); err != nil {
		t.Fatalf("open the details sheet: %v", err)
	}
	session.tt.Frame()
	overlaySettle(session.tt)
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

	// The workspace editor.
	editor := newMobileHarness(t)
	editor.tt.SetSize(320, 844)
	editor.openWorkspacesPage()
	if err := editor.tt.Click("Add project"); err != nil {
		t.Fatalf("open the workspace editor: %v", err)
	}
	editor.tt.Frame()
	overlaySettle(editor.tt)
	writeMobileSnapshot(t, dir, "mobile-workspace-editor-320-light.png", editor.tt)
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
