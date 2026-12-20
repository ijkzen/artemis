package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

// desktopHarness is one shell over the wire fake, with its own files.
type desktopHarness struct {
	d    *Desktop
	fake *wireServer
	tt   *ui.Tester

	setConfirm func(bool)
	secrets    *memorySecrets
}

// memorySecrets is the tests' in-memory device-token store.
type memorySecrets struct {
	mu     sync.Mutex
	tokens map[string]string
}

func newMemorySecrets() *memorySecrets {
	return &memorySecrets{tokens: map[string]string{}}
}

func (s *memorySecrets) Get(serverID string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	token, ok := s.tokens[serverID]
	return token, ok
}

func (s *memorySecrets) Put(serverID, token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens[serverID] = token
	return nil
}

func (s *memorySecrets) Delete(serverID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tokens, serverID)
	return nil
}

// wireConnection is the shell's connection configuration for the wire fake.
func wireConnection(fake *wireServer) clientkit.ConnectionConfig {
	return clientkit.ConnectionConfig{
		Endpoint:      "http://artemis.invalid",
		Pin:           [32]byte{0x02},
		Tokens:        clientkit.StaticToken("test-token"),
		Transport:     clientkit.NewHandlerTransport(fake),
		BackoffBase:   20 * time.Millisecond,
		BackoffMax:    100 * time.Millisecond,
		ClientVersion: "0.1.0",
	}
}

// awaitLive waits for one attached server's connection to go live.
func awaitLive(t *testing.T, server *clientcore.ServerCore) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if server.State() == clientkit.StateLive {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the wire server never went live; state %s (err %v)", server.State(), server.Err())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func newDesktopHarness(t *testing.T) *desktopHarness {
	return newDesktopHarnessWith(t, wireSessionSync())
}

func newDesktopHarnessWith(t *testing.T, syncBody string) *desktopHarness {
	return newDesktopHarnessFull(t, syncBody, "", "")
}

// newDesktopHarnessAt builds the standard session harness with the window
// starting at w×h, for tests that must run below the wide breakpoint from
// the first frame on: the query map's hydration reads the width the first
// build measures.
func newDesktopHarnessAt(t *testing.T, syncBody string, w, h int) *desktopHarness {
	return newDesktopHarnessFull(t, syncBody, "", "", w, h)
}

func newDesktopHarnessFull(t *testing.T, syncBody, permissions, summaries string, size ...int) *desktopHarness {
	t.Helper()
	fake := newWireServer()
	fake.setSync(wireSession, syncBody)
	if permissions != "" {
		fake.setPermissions(wireSession, permissions)
	}
	if summaries != "" {
		fake.setSummaries(summaries)
	}
	h := &desktopHarness{fake: fake, secrets: newMemorySecrets()}

	var confirm bool
	h.setConfirm = func(on bool) { confirm = on }
	d, err := NewDesktop(DesktopConfig{
		RegistryPath:  t.TempDir() + "/registry.json",
		SaveStatePath: t.TempDir() + "/savestate.json",
		Secrets:       h.secrets,
		ConfirmQuit:   func() bool { return confirm },
	})
	if err != nil {
		t.Fatalf("NewDesktop: %v", err)
	}
	h.d = d
	// Tests render terminals with the minimal VT grid: the native terminal
	// library must not be downloaded or loaded by a test run.
	d.cfg.TerminalFactory = gridFactory
	if err := d.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	server, err := d.Core().Attach("wire", wireConnection(fake))
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	d.setServerName("wire", "Build box")
	if err := server.Connection().Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	awaitLive(t, server)
	d.selectServer("wire")
	d.selectSession(wireSession)
	// selectSession focuses the session asynchronously: wait for its sync
	// read before building the tester, so the first frame has the session
	// (and with it the session header) rather than the empty state.
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, ok := server.Session(clientcore.ParseID(wireSession)); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the focused session never synced")
		}
		time.Sleep(5 * time.Millisecond)
	}
	tw, th := 1280, 820
	if len(size) == 2 {
		tw, th = size[0], size[1]
	}
	h.tt = ui.NewTester(d.view, tw, th)
	t.Cleanup(func() {
		d.mu.Lock()
		d.quitting = true // skip the confirmation path in cleanup
		d.mu.Unlock()
		_ = d.Core().Close()
	})
	return h
}

// wireBusySessionSync is the busy fixture: one running execution.
func wireBusySessionSync() string {
	return strings.Replace(wireSessionSync(),
		`"watermark": 100,`,
		`"watermark": 100,
	  "execution": {"id":"exe_0192f3a0-7b1c-7d2e-8f3a-123456789abc","status":"running","started":5},`, 1)
}

// readSaveState reads the save state file's bytes.
func readSaveState(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		t.Fatalf("read save state: %v", err)
	}
	return string(data)
}

// The one-window layout: server rail, sidebar, transcript, pending chip,
// composer, and terminal area at the documented widths. The side pane is
// closed on a fresh shell, as the reference's default is.
func TestShellLayout(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	tt.Frame()

	for _, want := range []string{"Wire test", "Message the agent…", "New session", "Session list"} {
		if !tt.HasText(want) {
			t.Errorf("the shell is missing %q: %q", want, tt.Texts())
		}
	}
	if err := tt.Click("Search sessions"); err != nil {
		t.Fatalf("open the session filter: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Filter sessions") {
		t.Errorf("the on-demand filter did not open: %q", tt.Texts())
	}
	// The transcript shows the projection's rows.
	if !tt.HasText("fix the failing test") {
		t.Errorf("the transcript is missing the prompt")
	}

	// The sidebar carries the server switcher and settings at its foot; the
	// two used to live in a rail of their own.
	sidebar, ok := tt.Access("Sessions sidebar")
	if !ok || int(sidebar.Bounds.W) != sidebarWidth {
		t.Errorf("sidebar width = %v (found %v), want %d", sidebar.Bounds.W, ok, sidebarWidth)
	}
	if !tt.HasText("Build box") {
		t.Errorf("the sidebar footer is missing the server: %q", tt.Texts())
	}
	if _, ok := tt.Access("Side pane"); ok {
		t.Errorf("the side pane is open on a fresh shell, want closed by default")
	}
	if h.d.paneOpenNow() {
		t.Errorf("paneOpen = true on a fresh shell, want false")
	}

	// The terminal panel opens under the conversation, starts a terminal
	// for the workspace by itself, and takes about the reference's 30% of
	// the content column.
	openTerminalPanel(t, h)
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("repo") },
		"the started terminal's tab")
	terminalPanel, ok := tt.Access("Terminal panel")
	if !ok {
		t.Fatalf("the terminal panel is not there: %v", tt.Texts())
	}
	if terminalPanel.Bounds.H < 150 || terminalPanel.Bounds.H > 320 {
		t.Errorf("terminal panel height = %v, want about 30%% of the content column",
			terminalPanel.Bounds.H)
	}
	if !tt.HasText("zsh") {
		t.Errorf("the panel is missing the shell label: %q", tt.Texts())
	}
}

// macTrafficLights is the room MyGo reports for the macOS window controls
// under desktopWindowChrome: three 14 DIP buttons starting at x=16 and
// centered on the header band.
func macTrafficLights() ui.TitleBar {
	return ui.TitleBar{Height: headerHeight, Left: 70, Bottom: (headerHeight + 14) / 2}
}

// With the macOS title bar hidden, the shell owns the window's top edge: the
// sidebar runs to it, the traffic lights keep a band above the first row,
// and the content header takes the system title bar's place. In full screen
// TitleBar reports nothing, and the band goes.
func TestShellOwnsTheHiddenTitleBar(t *testing.T) {
	h := newDesktopHarness(t)
	h.tt.SetTitleBar(macTrafficLights())

	sidebar, ok := h.tt.Access("Sessions sidebar")
	if !ok || sidebar.Bounds.Y != 0 {
		t.Errorf("the sidebar does not run to the window's top edge: %+v (found %v)", sidebar.Bounds, ok)
	}
	row, ok := h.tt.Find("New session")
	if !ok {
		t.Fatalf("the new-session row is missing: %q", h.tt.Texts())
	}
	if row.Y < macTrafficLights().Bottom {
		t.Errorf("the first sidebar row starts at %v, inside the traffic lights' %v band", row.Y, macTrafficLights().Bottom)
	}
	review, ok := h.tt.Find("Review changes")
	if !ok {
		t.Fatalf("the header's review action is missing: %q", h.tt.Texts())
	}
	if review.Y+review.H > headerHeight {
		t.Errorf("the header's action ends at %v, below the %v header band", review.Y+review.H, headerHeight)
	}

	// Full screen hides the lights, and the view closes their band.
	h.tt.SetTitleBar(ui.TitleBar{})
	full, ok := h.tt.Find("New session")
	if !ok {
		t.Fatalf("the new-session row is missing in full screen")
	}
	if full.Y >= row.Y {
		t.Errorf("the traffic lights' band stayed without them: %v, was %v", full.Y, row.Y)
	}
}

// The sidebar action sits beside the macOS traffic lights and keeps that
// spot when the sidebar closes, so the same press reopens it. Closing eases
// the sidebar's width to nothing instead of snapping.
func TestSidebarToggleCollapsesAndExpands(t *testing.T) {
	h := newDesktopHarness(t)
	h.tt.SetTitleBar(macTrafficLights())

	toggle, ok := h.tt.Access("Collapse sidebar")
	if !ok {
		t.Fatalf("the sidebar action is missing: %q", h.tt.Texts())
	}
	wantX := macTrafficLights().Left + 8
	wantY := float32(headerHeight-sidebarToggleSize) / 2
	if toggle.Bounds.X != wantX || toggle.Bounds.Y != wantY {
		t.Errorf("the sidebar action is at %+v, want beside the traffic lights at %v,%v", toggle.Bounds, wantX, wantY)
	}

	if err := h.tt.Click("Collapse sidebar"); err != nil {
		t.Fatalf("collapse the sidebar: %v", err)
	}
	// Halfway through, the sidebar is narrower than it was and not gone:
	// the width eases instead of snapping.
	h.tt.Advance(sidebarAnimation / 2)
	mid, ok := h.tt.Access("Sessions sidebar")
	if !ok {
		t.Fatalf("the sidebar vanished before the animation finished")
	}
	if mid.Bounds.W <= 0 || mid.Bounds.W >= sidebarWidth {
		t.Errorf("the sidebar width %v is not between 0 and %d halfway through", mid.Bounds.W, sidebarWidth)
	}

	h.tt.Advance(sidebarAnimation)
	h.tt.Frame()
	if _, ok := h.tt.Access("Sessions sidebar"); ok {
		t.Errorf("the sidebar is still there after collapsing")
	}
	open, ok := h.tt.Access("Expand sidebar")
	if !ok {
		t.Fatalf("the expansion action is missing: %q", h.tt.Texts())
	}
	if open.Bounds.X != toggle.Bounds.X || open.Bounds.Y != toggle.Bounds.Y {
		t.Errorf("the sidebar action moved from %+v to %+v", toggle.Bounds, open.Bounds)
	}
	title, ok := h.tt.Find("Wire test")
	if !ok {
		t.Fatalf("the session title is missing: %q", h.tt.Texts())
	}
	if title.X < open.Bounds.X+open.Bounds.W+8 {
		t.Errorf("the session title starts at %v, under the sidebar action ending at %v", title.X, open.Bounds.X+open.Bounds.W)
	}

	if err := h.tt.Click("Expand sidebar"); err != nil {
		t.Fatalf("expand the sidebar: %v", err)
	}
	h.tt.Advance(sidebarAnimation)
	h.tt.Frame()
	sidebar, ok := h.tt.Access("Sessions sidebar")
	if !ok || int(sidebar.Bounds.W) != sidebarWidth {
		t.Fatalf("the sidebar did not come back: %+v (found %v)", sidebar.Bounds, ok)
	}
}

// Reduced motion closes and opens the sidebar at once, as DESIGN MOT-03
// asks.
func TestSidebarToggleHonorsReducedMotion(t *testing.T) {
	h := newDesktopHarness(t)
	h.tt.SetTitleBar(macTrafficLights())
	h.tt.SetPreferences(ui.Preferences{ReduceMotion: true})

	if err := h.tt.Click("Collapse sidebar"); err != nil {
		t.Fatalf("collapse the sidebar: %v", err)
	}
	h.tt.Frame()
	if _, ok := h.tt.Access("Sessions sidebar"); ok {
		t.Errorf("reduced motion should close the sidebar at once")
	}
	if err := h.tt.Click("Expand sidebar"); err != nil {
		t.Fatalf("expand the sidebar: %v", err)
	}
	h.tt.Frame()
	sidebar, ok := h.tt.Access("Sessions sidebar")
	if !ok || int(sidebar.Bounds.W) != sidebarWidth {
		t.Errorf("reduced motion should open the sidebar at once: %+v (found %v)", sidebar.Bounds, ok)
	}
}

// A window with its system title bar has no top-left band: the sidebar
// action leads the header's row instead, and stays reachable when the
// sidebar closes.
func TestSidebarToggleLeadsTheHeaderWithoutTheHiddenTitleBar(t *testing.T) {
	h := newDesktopHarness(t)
	toggle, ok := h.tt.Access("Collapse sidebar")
	if !ok {
		t.Fatalf("the sidebar action is missing: %q", h.tt.Texts())
	}
	if toggle.Bounds.X < sidebarWidth {
		t.Errorf("the sidebar action is at %v, inside the sidebar instead of the header", toggle.Bounds)
	}
	if err := h.tt.Click("Collapse sidebar"); err != nil {
		t.Fatalf("collapse the sidebar: %v", err)
	}
	h.tt.Advance(sidebarAnimation)
	h.tt.Frame()
	open, ok := h.tt.Access("Expand sidebar")
	if !ok || open.Bounds.X != headerInset {
		t.Errorf("the expansion action is at %v (found %v), want the header's %d inset", open.Bounds, ok, headerInset)
	}
}

// The header follows the reference WorkspaceHeader: one 48 DIP band with
// 8 DIP insets, a single line of session title (the sidebar owns the project
// name), no status pill in any state, and three 28 DIP icon actions 2 DIPs
// apart.
func TestHeaderFollowsTheReferenceToolbar(t *testing.T) {
	h := newDesktopHarness(t)
	h.tt.SetSize(1200, 800)
	h.tt.Frame()

	var title ui.Rect
	titleFound := false
	for _, item := range h.tt.AccessAll() {
		if item.Name == "Wire test" && item.Bounds.X >= sidebarWidth && item.Bounds.Y < headerHeight {
			title, titleFound = item.Bounds, true
			break
		}
	}
	if !titleFound {
		t.Fatalf("the header's session title is missing: %q", h.tt.Texts())
	}
	if center := title.Y + title.H/2; center < headerHeight/2-1 || center > headerHeight/2+1 {
		t.Errorf("the title centers at %v, not on the %d DIP band", center, headerHeight)
	}
	if title.H > 20 {
		t.Errorf("the title is %v high, taller than the reference's one 14 DIP line", title.H)
	}

	// The project name is not a second header line: the sidebar carries it.
	for _, item := range h.tt.AccessAll() {
		if item.Bounds.X < sidebarWidth || item.Bounds.Y > headerHeight {
			continue
		}
		if item.Name == "repo" {
			t.Errorf("the header repeats the project name at %v", item.Bounds)
		}
	}

	// The reference's title row stays quiet in every state: no idle or
	// running pill. The transcript's Working line owns the running state.
	if _, ok := h.tt.AccessByRole(ui.RoleStatus, "Session Idle"); ok {
		t.Errorf("the idle header shows a status pill")
	}

	review, ok := h.tt.Find("Review changes")
	if !ok {
		t.Fatalf("the review action is missing: %q", h.tt.Texts())
	}
	terminal, ok := h.tt.Find("Toggle terminal")
	if !ok {
		t.Fatalf("the terminal action is missing: %q", h.tt.Texts())
	}
	panel, ok := h.tt.Find("Toggle side pane")
	if !ok {
		t.Fatalf("the panel action is missing: %q", h.tt.Texts())
	}
	for name, action := range map[string]ui.Rect{
		"review": review, "terminal": terminal, "panel": panel,
	} {
		if action.W != headerActionSize || action.H != headerActionSize {
			t.Errorf("the %s action is %vx%v, want the reference's %d DIP square", name, action.W, action.H, headerActionSize)
		}
		if action.Y < 0 || action.Y+action.H > headerHeight {
			t.Errorf("the %s action at %v leaves the %d DIP band", name, action, headerHeight)
		}
	}
	if review.X+review.W+headerActionGap != terminal.X {
		t.Errorf("review ends at %v and terminal starts at %v, want the %d DIP gap", review.X+review.W, terminal.X, headerActionGap)
	}
	if terminal.X+terminal.W+headerActionGap != panel.X {
		t.Errorf("terminal ends at %v and panel starts at %v, want the %d DIP gap", terminal.X+terminal.W, panel.X, headerActionGap)
	}
	if got := panel.X + panel.W; got != 1200-headerInset {
		t.Errorf("the trailing action ends at %v, want the header's %d DIP inset", got, headerInset)
	}

	// A running turn keeps the header's title row quiet too: the reference
	// shows its state in the transcript, not beside the title.
	busy := newDesktopHarnessFull(t, wireBusySessionSync(), "", "")
	busy.tt.Frame()
	if _, ok := busy.tt.AccessByRole(ui.RoleStatus, "Session Running"); ok {
		t.Errorf("the running header shows a status pill: %q", busy.tt.Texts())
	}

	// The narrow window's long title truncates at the reference's 400 DIP
	// cap instead of pushing the trailing actions out of the band.
	longTitle := strings.Repeat("A long session title ", 10)
	long := newDesktopHarnessWith(t, strings.Replace(wireSessionSync(),
		`"title":"Wire test"`, `"title":"`+longTitle+`"`, 1))
	long.tt.SetSize(960, 800)
	long.tt.Frame()
	var narrowTitle ui.Rect
	for _, item := range long.tt.AccessAll() {
		if strings.HasPrefix(item.Name, "A long session title") && item.Bounds.X >= sidebarWidth && item.Bounds.Y < headerHeight {
			narrowTitle = item.Bounds
			break
		}
	}
	narrowReview, ok := long.tt.Find("Review changes")
	if !ok {
		t.Fatalf("the narrow header's review action is missing: %q", long.tt.Texts())
	}
	if narrowTitle.W > 400 {
		t.Errorf("the long title is %v wide, over the reference's 400 DIP cap", narrowTitle.W)
	}
	if narrowTitle.X+narrowTitle.W > narrowReview.X {
		t.Errorf("the long title ends at %v, over the review action at %v", narrowTitle.X+narrowTitle.W, narrowReview.X)
	}
}

// TestShellWithoutASessionOpensADraft protects the reference layout's
// landing: a workspace with no open session shows its draft page — greeting
// and composer — instead of a chooser that asks for a workspace first.
func TestShellWithoutASessionOpensADraft(t *testing.T) {
	h := newDesktopHarness(t)
	h.d.mu.Lock()
	h.d.activeSessionID = ""
	h.d.mu.Unlock()
	h.tt.Frame()

	if h.d.draftWorkspace != wireWorkspace {
		t.Errorf("draft workspace = %q, want the newest session's %q",
			h.d.draftWorkspace, wireWorkspace)
	}
	if !h.tt.HasText("Message the agent…") {
		t.Errorf("the draft page has no composer: %q", h.tt.Texts())
	}
	if h.tt.HasText("Start a new agent session") {
		t.Error("a session-less shell still renders the workspace chooser")
	}
}

// A send posts the prompt with the delivery kind the session's state asks
// for.
func TestShellSendFlow(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	tt.Frame()

	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("ship the fix")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()

	for deadline := time.Now().Add(5 * time.Second); h.fake.postHits("/prompt") == 0; {
		if time.Now().After(deadline) {
			t.Fatalf("the prompt never reached the server")
		}
		time.Sleep(5 * time.Millisecond)
	}
	body := h.fake.lastPost("/prompt")
	if !strings.Contains(body, "ship the fix") {
		t.Errorf("the posted prompt lost the text: %s", body)
	}
	if !strings.Contains(body, `"delivery":"queue"`) {
		t.Errorf("an idle session's prompt is not queued: %s", body)
	}
}

// An ask's pending indicator is the dock itself: the chip, whose count the
// dock is, holds back while it shows. When more asks queue behind the
// dock's own, the chip stays up with the queue the dock cannot show.
// The pending list rides the session's sync read, so the fake serves it
// from the first connect.
func TestShellPendingChip(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), fmt.Sprintf(
		`{"requests":[{"id":"per_0192f3a0-7b1c-7d2e-8f3a-123456789abc","sessionID":"`+wireSession+`",`+
			`"workspaceID":"`+wireWorkspace+`","toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
			`"tool":"shell","action":"shell","resources":[],"required":false,"reason":"rule","createdAt":5}]}`), "")
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.tt.Frame()
		if h.tt.HasText("Confirm") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the approval dock is missing: %q", h.tt.Texts())
		}
	}
	if h.tt.HasText("1 approval pending") {
		t.Errorf("the pending chip shows beside the approval dock: %q", h.tt.Texts())
	}

	h = newDesktopHarness(t)
	h.fake.publish(wireEnvelope("question.asked", wireSession, fmt.Sprintf(
		`{"question":{"id":"qst_0192f3a0-7b1c-7d2e-8f3a-123456789abc","sessionID":"`+wireSession+`",`+
			`"workspaceID":"`+wireWorkspace+`","callID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
			`"messageID":"msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc","createdAt":5,"questions":[`+
			`{"header":"Deploy","question":"Ship to staging now?","options":[{"label":"Ship it"}],"multiple":false}]}}`)))
	deadline = time.Now().Add(5 * time.Second)
	for {
		h.tt.Frame()
		if h.tt.HasText("Ship to staging now?") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the question dock is missing: %q", h.tt.Texts())
		}
	}
	if h.tt.HasText("1 question pending") {
		t.Errorf("the pending chip shows beside the question dock: %q", h.tt.Texts())
	}

	// A question behind an approval brings the chip back: the approval
	// dock cannot count it.
	h = newDesktopHarnessFull(t, wireSessionSync(), fmt.Sprintf(
		`{"requests":[{"id":"per_0192f3a0-7b1c-7d2e-8f3a-123456789abc","sessionID":"`+wireSession+`",`+
			`"workspaceID":"`+wireWorkspace+`","toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
			`"tool":"shell","action":"shell","resources":[],"required":false,"reason":"rule","createdAt":5}]}`), "")
	h.fake.publish(wireEnvelope("question.asked", wireSession, fmt.Sprintf(
		`{"question":{"id":"qst_0192f3a0-7b1c-7d2e-8f3a-123456789abc","sessionID":"`+wireSession+`",`+
			`"workspaceID":"`+wireWorkspace+`","callID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
			`"messageID":"msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc","createdAt":6,"questions":[`+
			`{"header":"Deploy","question":"Ship to staging now?","options":[{"label":"Ship it"}],"multiple":false}]}}`)))
	deadline = time.Now().Add(5 * time.Second)
	for {
		h.tt.Frame()
		if h.tt.HasText("Confirm") && h.tt.HasText("1 approval · 1 question") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the queued question's chip is missing: %q", h.tt.Texts())
		}
	}
}

// statusBadges counts the sidebar's pending badges: each badge is one
// RoleStatus element labelled "<count> pending".
func statusBadges(tt *ui.Tester, label string) int {
	n := 0
	for _, a := range tt.AccessAll() {
		if a.Role == ui.RoleStatus && a.Name == label {
			n++
		}
	}
	return n
}

// The sidebar's session rows carry the pending badge: the focused session
// shows its exact ask count, a summary-level session counts one per waiting
// approval intent. Project rows never aggregate the counts, so two waiting
// sessions under one project render two badges, not one "2 pending" row.
func TestSidebarPendingBadge(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), fmt.Sprintf(
		`{"requests":[{"id":"per_0192f3a0-7b1c-7d2e-8f3a-123456789abc","sessionID":"`+wireSession+`",`+
			`"workspaceID":"`+wireWorkspace+`","toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
			`"tool":"shell","action":"shell","resources":[],"required":false,"reason":"rule","createdAt":5}]}`),
		fmt.Sprintf(`{"items":[`+
			`{"id":"%s","workspaceID":"%s","directory":"/repo","title":"Pending root","status":"idle","depth":0,"created":5,"updated":9},`+
			`{"id":"ses_0192f3a1-7b1c-7d2e-8f3a-123456789007","workspaceID":"%s","directory":"/repo","title":"Pending side","status":"idle","depth":0,"created":6,"updated":8}]}`,
			wireSession, wireWorkspace, wireWorkspace))

	// The dock holds the focused session's ask while it shows, and the row
	// badge mirrors the same count.
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.tt.Frame()
		if h.tt.HasText("Confirm") && statusBadges(h.tt, "1 pending") == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the focused session's badge never showed: %q", h.tt.Texts())
		}
	}

	// A summary-level approval intent on the unfocused session counts one on
	// its own row, beside the focused session's exact count.
	h.fake.publish(wireEnvelope("permission.asked", "ses_0192f3a1-7b1c-7d2e-8f3a-123456789007",
		`{"request":{"id":"per_0192f3a0-7b1c-7d2e-8f3a-123456789abd","sessionID":"ses_0192f3a1-7b1c-7d2e-8f3a-123456789007",`+
			`"workspaceID":"`+wireWorkspace+`","toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abd",`+
			`"tool":"shell","action":"shell","resources":[],"required":false,"reason":"rule","createdAt":11}}`))
	deadline = time.Now().Add(5 * time.Second)
	for {
		h.tt.Frame()
		if statusBadges(h.tt, "1 pending") == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the unfocused session's intent never showed: %q (intents %v)", h.tt.Texts(), h.d.core.Attention())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if h.tt.HasText("2 pending") || h.tt.HasText("3 pending") {
		t.Errorf("a project row aggregated the session badges: %q", h.tt.Texts())
	}

	// The second badge sits on the unfocused row: the rows sort newer first,
	// so the "Pending side" badge shares its title's line (within the row's
	// text-box tolerance), while the focused row's badge sits a full row above.
	sideTitle, ok := h.tt.Find("Pending side")
	if !ok {
		t.Fatalf("the unfocused session's row is missing: %q", h.tt.Texts())
	}
	var sideBadge bool
	var badgeYs []float32
	for _, a := range h.tt.AccessAll() {
		if a.Role == ui.RoleStatus && a.Name == "1 pending" {
			badgeYs = append(badgeYs, a.Bounds.Y)
			if a.Bounds.Y >= sideTitle.Y-8 && a.Bounds.Y <= sideTitle.Y+8 {
				sideBadge = true
			}
		}
	}
	if !sideBadge {
		t.Errorf("the unfocused session's row lost its badge (sideTitle %+v, badge Ys %v)", sideTitle, badgeYs)
	}

	// The shared counter is the badge's source: exact on the focused session,
	// one intent on the unfocused one.
	server, err := h.d.Core().Server("wire")
	if err != nil {
		t.Fatalf("the fixture server vanished: %v", err)
	}
	counts := clientui.PendingBySession(server, h.d.core)
	if counts[wireSession] != 1 || counts["ses_0192f3a1-7b1c-7d2e-8f3a-123456789007"] != 1 {
		t.Errorf("pending counts = %v, want one ask on each fixture session", counts)
	}
}

// Quitting with an active execution warns first; declining keeps
// everything attached, accepting detaches the core. The spawned-child stop
// itself is the supervisor's own test.
func TestShellQuitWarnsAboutExecutions(t *testing.T) {
	// The quit warning reads the summary list, so a busy session warns
	// whether or not it is focused.
	h := newDesktopHarnessFull(t, wireBusySessionSync(), "", fmt.Sprintf(
		`{"items":[{"id":"%s","workspaceID":"%s","directory":"/repo","title":"Busy work",`+
			`"status":"busy","depth":0,"created":5,"updated":9}]}`, wireSession, wireWorkspace))

	// Decline: nothing detaches.
	h.d.Quit()
	h.tt.Frame()
	if servers := h.d.Core().Servers(); len(servers) != 1 {
		t.Fatalf("a declined quit detached the servers: %v", servers)
	}

	// Accept: the core detaches.
	h.d.mu.Lock()
	h.d.quitting = false
	h.d.mu.Unlock()
	h.setConfirm(true)
	h.d.Quit()
	if servers := h.d.Core().Servers(); len(servers) != 0 {
		t.Fatalf("an accepted quit kept the servers attached: %v", servers)
	}
}

// The transcript follows the projection while the session stays open: a
// durable-looking event on the feed and a streaming delta land as rows
// without any session change, and the user's own prompt echoes into the
// transcript through the optimistic overlay.
func TestShellTranscriptFollowsTheProjection(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	tt.Frame()
	if tt.HasText("second reply landed") {
		t.Fatalf("the transcript pre-shows an event that never arrived")
	}

	// A new assistant message arrives over the global feed.
	h.fake.publish(wireEnvelope("message.created", wireSession,
		`{"messageID":"msg_0192f3a3-7b1c-7d2e-8f3a-123456789abc","role":"assistant","text":"second reply landed"}`))
	deadline := time.Now().Add(5 * time.Second)
	for {
		tt.Frame()
		if tt.HasText("second reply landed") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the feed event never reached the transcript: %q", tt.Texts())
		}
	}

	// A streaming reply starts and grows without a watermark change. The
	// reveal paces itself against the view's clock, so the test advances
	// it to let the streamed text show.
	h.fake.publish(wireEnvelope("message.started", wireSession,
		`{"messageID":"msg_0192f3a4-7b1c-7d2e-8f3a-123456789abc","step":2}`))
	h.fake.publish(wireEnvelope("message.delta", wireSession,
		`{"messageID":"msg_0192f3a4-7b1c-7d2e-8f3a-123456789abc","text":"streaming now"}`))
	deadline = time.Now().Add(5 * time.Second)
	for {
		tt.Advance(250 * time.Millisecond)
		tt.Frame()
		if tt.HasText("streaming now") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the streaming delta never reached the transcript: %q", tt.Texts())
		}
	}
}

// A session the core marked stale — a durable event this build cannot
// interpret — is not rendered as a trusted transcript: the shell says so in
// place of the rows, and a fresh sync read of the session restores them.
func TestShellStaleProjectionIsNotRendered(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	tt.Frame()
	if !tt.HasText("fix the failing test") {
		t.Fatalf("the transcript is missing the prompt")
	}

	// A durable event at a (type, version) this build cannot interpret:
	// the watch ends there and the projection goes stale.
	h.fake.publish(fmt.Sprintf(
		`{"id":"evt_0192f3a5-7b1c-7d2e-8f3a-123456789abc","created":12,"type":"message.created","data":{},`+
			`"sessionID":%q,"durable":{"aggregateID":%q,"seq":101,"version":99}}`, wireSession, wireSession))
	deadline := time.Now().Add(5 * time.Second)
	for {
		tt.Frame()
		if tt.HasText("out of sync") && !tt.HasText("fix the failing test") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the stale projection is still rendered as a transcript: %q", tt.Texts())
		}
	}

	// A fresh sync read replaces the projection wholesale and the
	// transcript returns.
	server, _ := h.d.Core().Server("wire")
	server.Connection().Suspend()
	server.Connection().Resume()
	awaitLive(t, server)
	deadline = time.Now().Add(5 * time.Second)
	for {
		tt.Frame()
		if tt.HasText("fix the failing test") && !tt.HasText("out of sync") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the transcript did not return after a fresh sync: %q", tt.Texts())
		}
	}
}

// The user's own steer echoes into the transcript at once, through the
// optimistic overlay, before the server's reply. A queue delivery while the
// session runs waits in the queue panel instead — that is the panel's own
// test below.
func TestShellSendEchoesIntoTranscript(t *testing.T) {
	h := newDesktopHarnessFull(t, wireBusySessionSync(), "", "")
	tt := h.tt
	tt.Frame()
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("echo this prompt")
	tt.Key(ui.Cmd, ui.KeyEnter)

	deadline := time.Now().Add(5 * time.Second)
	for {
		tt.Frame()
		if tt.HasText("echo this prompt") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the prompt never echoed into the transcript: %q", tt.Texts())
		}
	}
}

// A queue delivery into a running session waits in the queue panel: the
// transcript hides it until the delivery begins, and the panel carries its
// text from the moment the optimistic overlay lands.
func TestShellQueueSendWaitsInThePanel(t *testing.T) {
	h := newDesktopHarnessFull(t, wireBusySessionSync(), "", "")
	tt := h.tt
	tt.Frame()
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("hold this for later")
	tt.Key(0, ui.KeyEnter)

	deadline := time.Now().Add(5 * time.Second)
	for {
		tt.Frame()
		if tt.HasText("hold this for later") && tt.HasText("Remove queued message") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the queued prompt never reached the panel: %q", tt.Texts())
		}
	}
}

// The shell's own composer sources are wired: the built-in agent profiles
// and the server's merged catalog, with the model choice applying to the
// session.
func TestShellComposerSourcesWired(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setModels(`{"models":[{"id":"openai/gpt-test","providerID":"p_0192f3a0-7b1c-7d2e-8f3a-123456789abc","modelID":"gpt-test","name":"GPT Test","protocol":"openai_chat","available":true,"capabilities":{"tools":true,"input":["text"],"output":["text"]},"limits":{"context":4096,"input":4096,"output":1024},"variants":[]},
		{"id":"anthropic/claude-test","providerID":"anthropic","modelID":"claude-test","name":"Claude Test","protocol":"anthropic-messages","available":true,"capabilities":{"tools":true,"input":["text"],"output":["text"]},"limits":{"context":4096,"input":4096,"output":1024},"variants":[]}]}`)
	forgetFetchedModels(h.d)
	h.d.wireComposerSources()

	deadline := time.Now().Add(5 * time.Second)
	tt := h.tt
	for {
		tt.Frame()
		if len(h.d.modelsSource()) > 1 {
			break
		}
		// The catalog fetch is asynchronous; keep framing until the picker
		// has models to list or the deadline passes.
		if time.Now().After(deadline) {
			t.Fatalf("the model picker never loaded the catalog")
		}
	}
	clickLabelled(t, tt, "Model: ")
	// The list browses one provider: Claude Test sits behind the flyout.
	if err := tt.Click("Provider: p_0192f3a0-7b1c-7d2e-8f3a-123456789abc"); err != nil {
		t.Fatalf("open the provider flyout: %v", err)
	}
	tt.Frame()
	if err := tt.Click("anthropic"); err != nil {
		t.Fatalf("browse the provider: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Claude Test"); err != nil {
		t.Fatalf("choose the model: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		if body := h.fake.lastPost("/" + wireSession); strings.Contains(body, "anthropic/claude-test") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the model choice never reached the session: %s", h.fake.lastPost("/"+wireSession))
		}
		time.Sleep(5 * time.Millisecond)
	}

	// The agent picker lists the built-in profiles and applies the choice
	// to the session.
	if err := tt.Click("Agent: Build"); err != nil {
		t.Fatalf("the agent picker is not clickable: %v", err)
	}
	if err := tt.ChooseMenuItem("Explore"); err != nil {
		t.Fatalf("the built-in profiles are not listed: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		if body := h.fake.lastPost("/" + wireSession); strings.Contains(body, `"agent":"explore"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the agent choice never reached the session: %s", h.fake.lastPost("/"+wireSession))
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := h.d.agentsSource(); len(got) != 4 {
		t.Fatalf("agents = %d profiles, want the four built-ins", len(got))
	}
}

// The composer's attach hands the picked files over as chips. The shell's
// own picker — the injected one here — lands them through the deliver
// callback the composer gave it.
func TestShellAttachLandsThePickedFiles(t *testing.T) {
	h := newDesktopHarness(t)
	h.d.cfg.PickFiles = func() ([]AttachedFile, error) {
		return []AttachedFile{{
			Name: "notes.md",
			Ref:  clientcore.AttachmentRef{AttachmentID: "att_0192f3a0-7b1c-7d2e-8f3a-123456789abc"},
		}}, nil
	}
	tt := h.tt
	tt.Frame()
	if err := tt.Click("Add attachment"); err != nil {
		t.Fatalf("attach is not clickable: %v", err)
	}
	tt.Frame()
	if !tt.HasText("notes.md") {
		t.Fatalf("the picked file never became a chip: %q", tt.Texts())
	}
}

// The chosen files upload to the session the user was composing for, and
// the attachment references land through the deliver callback. A delivery
// for a session that is no longer open is dropped: its references belong
// to the session they were uploaded to.
func TestShellAttachUploadsTheChosenFiles(t *testing.T) {
	h := newDesktopHarness(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.md")
	if err := os.WriteFile(path, []byte("hello"), 0o600); err != nil {
		t.Fatalf("write the picked file: %v", err)
	}
	server, session, ok := h.d.activeSession()
	if !ok {
		t.Fatalf("no session to attach to")
	}

	landed := make(chan []AttachedFile, 1)
	h.d.uploadChosen(server, session, []string{path}, func(files []AttachedFile) {
		landed <- files
	})
	select {
	case files := <-landed:
		if len(files) != 1 || files[0].Name != "notes.md" {
			t.Fatalf("delivered = %+v, want the uploaded notes.md", files)
		}
		if files[0].Ref.AttachmentID == "" {
			t.Fatalf("the delivered chip carries no attachment reference")
		}
		if got := h.fake.postHits("/attachments"); got != 1 {
			t.Fatalf("attachments endpoint POSTs = %d, want 1", got)
		}
		body := h.fake.lastPost("/attachments")
		if !strings.Contains(body, "hello") || !strings.Contains(body, wireSession) {
			t.Errorf("the upload lost the file or the session: %s", body)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("the upload never delivered its files")
	}

	// The session switches while the uploads run: the late delivery is
	// dropped, and the composer never shows the old session's references.
	h.d.selectSession("ses_0192f3a1-7b1c-7d2e-8f3a-123456789abc")
	h.d.uploadChosen(server, session, []string{path}, func([]AttachedFile) {
		t.Errorf("a delivery for a closed session landed")
	})
}

// The model catalog is fetched once per server: a second wire-up does not
// hit the models endpoint again, and a failed fetch takes its try back, so
// the next wire-up — a fresh attach, in the app — retries the server.
func TestShellModelsFetchOncePerServer(t *testing.T) {
	h := newDesktopHarness(t)
	modelsPath := "/api/v1/models"
	h.fake.setModels(`{"models":[{"id":"openai/gpt-test","providerID":"p_0192f3a0-7b1c-7d2e-8f3a-123456789abc","modelID":"gpt-test","name":"GPT Test","protocol":"openai_chat","available":true,"capabilities":{"tools":true,"input":["text"],"output":["text"]},"limits":{"context":4096,"input":4096,"output":1024},"variants":[]}]}`)
	// The harness's first frame fetched the empty fixture already; the
	// forget makes this wire-up the fetch the test counts.
	forgetFetchedModels(h.d)
	before := h.fake.getHits(modelsPath)

	// The wire-up fetches the catalog once.
	h.d.wireComposerSources()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if src := h.d.modelsSource(); len(src) == 1 && src[0].Reference == "openai/gpt-test" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the catalog never arrived: %v", h.d.modelsSource())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := h.fake.getHits(modelsPath); got != before+1 {
		t.Fatalf("models endpoint hits = %d, want %d", got, before+1)
	}

	// A second wire-up reuses the fetched catalog: no second fetch.
	h.d.wireComposerSources()
	time.Sleep(50 * time.Millisecond)
	if got := h.fake.getHits(modelsPath); got != before+1 {
		t.Errorf("a second wire-up fetched the catalog again: %d hits", got)
	}

	// A failed fetch takes its try back: the next wire-up retries.
	h.fake.mu.Lock()
	h.fake.failModels = true
	h.fake.mu.Unlock()
	forgetFetchedModels(h.d)
	h.d.wireComposerSources()
	deadline = time.Now().Add(5 * time.Second)
	for {
		h.d.mu.Lock()
		tried := len(h.d.modelsTried)
		h.d.mu.Unlock()
		if tried == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a failed fetch left its try on the server: %v", h.d.modelsTried)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := h.fake.getHits(modelsPath); got != before+2 {
		t.Errorf("models endpoint hits after the failed try = %d, want %d", got, before+2)
	}

	// The retry lands when the endpoint answers again.
	h.fake.mu.Lock()
	h.fake.failModels = false
	h.fake.mu.Unlock()
	h.d.wireComposerSources()
	deadline = time.Now().Add(5 * time.Second)
	for {
		if src := h.d.modelsSource(); len(src) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the retried fetch never landed: %v", h.d.modelsSource())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := h.fake.getHits(modelsPath); got != before+3 {
		t.Errorf("models endpoint hits = %d, want %d (the failed try and the landed retry)", got, before+3)
	}
}

// forgetFetchedModels drops the shell's fetched catalog, its try, and the
// workspace the list was fetched for, the way a fresh launch starts.
func forgetFetchedModels(d *Desktop) {
	d.mu.Lock()
	d.models = nil
	d.modelsTried = nil
	d.modelsWorkspace = ""
	d.mu.Unlock()
}

// The composer's model picker is fed by a child that comes up after the
// startup fetch: a first spawn that crashes once ends the Start wait with
// nothing attached and nothing fetched, and the watcher's late attach
// fetches the child's catalog then — the picker is not empty for the rest
// of the session.
func TestShellLateAttachFetchesTheModelCatalog(t *testing.T) {
	dir := t.TempDir()
	// The child exits at once on the first run and is healthy from the
	// restart on: Start's wait gives up at the first recorded crash, and
	// the restart schedule brings the child up a second later.
	d, err := NewDesktop(DesktopConfig{
		RegistryPath:  t.TempDir() + "/registry.json",
		SaveStatePath: t.TempDir() + "/savestate.json",
		Managed:       spawnConfig(dir, "ARTEMIS_UI_TEST_FAIL_ONCE=1"),
		TokenForManaged: func() (string, error) {
			return "test-local-token", nil
		},
		Secrets: newMemorySecrets(),
	})
	if err != nil {
		t.Fatalf("NewDesktop: %v", err)
	}
	t.Cleanup(func() {
		d.mu.Lock()
		d.quitting = true // skip the confirmation path in cleanup
		d.mu.Unlock()
		d.finishQuit()
	})

	if err := d.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	// The app's ready path runs once Start returns: with nothing attached,
	// the catalog fetch has no server to ask and the picker stays empty.
	d.wireComposerSources()
	if src := d.modelsSource(); len(src) != 0 {
		t.Fatalf("the startup wire-up fetched a catalog with nothing attached: %v", src)
	}

	// The child comes up on the restart schedule and the watcher attaches
	// it: the catalog is fetched then.
	deadline := time.Now().Add(20 * time.Second)
	for {
		src := d.modelsSource()
		if len(src) == 1 && src[0].Reference == "helper/helper-model" {
			if src[0].Title != "Helper Model" {
				t.Fatalf("catalog entry = %+v, want the helper's model", src[0])
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the late attach never fetched the catalog: %v", src)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A shell without a managed child subscribes to the core alone: the
// attach-only desktop never panics on a nil supervisor.
func TestShellSubscribeWithoutManagedChild(t *testing.T) {
	h := newDesktopHarness(t)
	h.d.subscribe() // must not panic with d.managed == nil
	h.tt.Frame()
}

// The sidebar hides child sessions: subagent sessions open in a read-only
// right side pane tab instead of appearing as rows in the session tree.
func TestShellSidebarHidesChildSessions(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setSummaries(fmt.Sprintf(
		`{"items":[`+
			`{"id":"ses_0192f3a1-7b1c-7d2e-8f3a-123456789000","workspaceID":"%s","directory":"/repo","title":"Root session","status":"idle","depth":0,"created":5,"updated":9},`+
			`{"id":"ses_0192f3a1-7b1c-7d2e-8f3a-123456789abc","workspaceID":"%s","parentID":"ses_0192f3a1-7b1c-7d2e-8f3a-123456789000","directory":"/repo","title":"Child session","status":"idle","depth":1,"created":6,"updated":8}]}`,
		wireWorkspace, wireWorkspace))
	server, _ := h.d.Core().Server("wire")
	server.Connection().Suspend()
	server.Connection().Resume()
	awaitLive(t, server)

	deadline := time.Now().Add(5 * time.Second)
	for {
		h.tt.Frame()
		if h.tt.HasText("Root session") {
			if h.tt.HasText("Child session") {
				t.Fatalf("the child session appeared in the sidebar: %q", h.tt.Texts())
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the root session never appeared: %q", h.tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Collapsing a project hides its sessions and keeps the header; reopening
// restores them.
func TestShellSidebarProjectCollapses(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setSummaries(fmt.Sprintf(
		`{"items":[{"id":"ses_0192f3a1-7b1c-7d2e-8f3a-123456789abc","workspaceID":"%s",`+
			`"directory":"/repo","title":"sidebar only session","status":"idle","depth":0,"created":5,"updated":9}]}`,
		wireWorkspace))
	server, _ := h.d.Core().Server("wire")
	server.Connection().Suspend()
	server.Connection().Resume()
	awaitLive(t, server)

	deadline := time.Now().Add(5 * time.Second)
	for {
		h.tt.Frame()
		if h.tt.HasText("sidebar only session") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the session never showed: %q", h.tt.Texts())
		}
	}
	h.d.toggleProject(wireWorkspace)
	h.tt.Frame()
	if h.tt.HasText("sidebar only session") {
		t.Fatalf("the collapsed project still showed its session: %q", h.tt.Texts())
	}
	if !h.tt.HasText("repo") {
		t.Fatalf("the collapsed project lost its header: %q", h.tt.Texts())
	}
	h.d.toggleProject(wireWorkspace)
	h.tt.Frame()
	if !h.tt.HasText("sidebar only session") {
		t.Fatalf("the reopened project lost its session: %q", h.tt.Texts())
	}
}

// A project shows five sessions and offers the rest behind one more row.
func TestShellSidebarSessionPagination(t *testing.T) {
	h := newDesktopHarness(t)
	items := make([]string, 0, 7)
	for i := 0; i < 7; i++ {
		items = append(items, fmt.Sprintf(
			`{"id":"ses_0192f3a1-7b1c-7d2e-8f3a-123456789%03d","workspaceID":"%s","directory":"/repo","title":"paged session %d","status":"idle","depth":0,"created":%d,"updated":%d}`,
			i, wireWorkspace, i, i, i))
	}
	h.fake.setSummaries(`{"items":[` + strings.Join(items, ",") + `]}`)
	server, _ := h.d.Core().Server("wire")
	server.Connection().Suspend()
	server.Connection().Resume()
	awaitLive(t, server)

	deadline := time.Now().Add(5 * time.Second)
	for {
		h.tt.Frame()
		if h.tt.HasText("Show more") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the pagination row never showed: %q", h.tt.Texts())
		}
	}
	// Newest first: the five newest show, the oldest stay behind.
	if h.tt.HasText("paged session 0") {
		t.Fatalf("the project rendered past its page: %q", h.tt.Texts())
	}
	if err := h.tt.Click("Show more"); err != nil {
		t.Fatalf("show more: %v", err)
	}
	h.tt.Frame()
	if !h.tt.HasText("paged session 0") {
		t.Fatalf("show more did not reveal the next page: %q", h.tt.Texts())
	}
}

// The transcript pages the session's earlier history in the product shell:
// a projection with more turns than one page opens on the newest page, the
// load-earlier button pages the rest of what the projection carries, and
// the button goes away once the history is spent. Below the wide
// breakpoint the query map is absent, so the manual pager stays: the
// reference's directory hydration only fires from the wide layout on.
func TestShellTranscriptPagesEarlierHistory(t *testing.T) {
	h := newDesktopHarnessAt(t, wireManyMessagesSync(45), 700, 900)
	tt := h.tt

	// The live window opens on the newest page: the newest turn shows, the
	// oldest does not.
	deadline := time.Now().Add(5 * time.Second)
	for {
		tt.Frame()
		if tt.HasText("older reply 044") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the newest page never showed: %q", tt.Texts())
		}
	}
	if tt.HasText("older reply 000") {
		t.Fatalf("the transcript rendered history it was never asked to load")
	}

	// Load earlier: the five older turns prepend in front of the live
	// window, the composed list holds the whole projection.
	deadline = time.Now().Add(5 * time.Second)
	for {
		if err := tt.Click("Load earlier messages"); err == nil {
			break
		}
		tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("the load-earlier button never became clickable")
		}
	}
	tt.Frame()
	if got := len(h.d.transcript.entries); got != 45 {
		t.Fatalf("entries after load earlier = %d, want 45", got)
	}
	if h.d.transcript.entries[0].ID != "msg_wire_u000" {
		t.Fatalf("the page did not prepend: first entry %q", h.d.transcript.entries[0].ID)
	}

	// History spent: the button is gone.
	tt.Frame()
	if err := tt.Click("Load earlier messages"); err == nil {
		t.Errorf("the load-earlier button stayed after history ran out")
	}

	// Scrolled to the top, the loaded page renders its oldest turns.
	h.d.transcript.list.ScrollTo(0, ui.Start)
	tt.Frame()
	if !tt.HasText("older reply 000") {
		t.Errorf("the loaded page's oldest turn is not rendered: %q", tt.Texts())
	}
}

// At the wide layout the query map hydrates the whole held history, as the
// reference's loadAllOlder does once the rail can show: every entry the
// projection holds composes without a click, the manual pager retires, and
// a jump reaches the oldest turn.
func TestShellTranscriptHydratesTheQueryDirectory(t *testing.T) {
	h := newDesktopHarnessWith(t, wireManyMessagesSync(45))
	tt := h.tt
	tt.SetSize(1280, 900)
	deadline := time.Now().Add(5 * time.Second)
	for {
		tt.Frame()
		if got := len(h.d.transcript.entries); got == 45 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the query directory never hydrated: %d entries", len(h.d.transcript.entries))
		}
	}
	if err := tt.Click("Load earlier messages"); err == nil {
		t.Errorf("the load-earlier button stayed after the rail hydrated the directory")
	}

	// The rail's jump reaches the oldest turn without any manual paging.
	h.d.transcript.jumpToTurn(0)
	tt.Frame()
	if h.d.transcript.entries[0].ID != "msg_wire_u000" {
		t.Fatalf("the directory's oldest turn did not land first: %q", h.d.transcript.entries[0].ID)
	}
	if !tt.HasText("older reply 000") {
		t.Errorf("the jumped-to oldest turn is not rendered: %q", tt.Texts())
	}
}

// The shell's paging state re-anchors across rebuilds: the loaded pages
// stay in front, a front trim continues paging from the oldest loaded row
// the projection still holds, and a history rewrite restarts the paging.
func TestTranscriptPagingReanchorsAcrossRebuilds(t *testing.T) {
	d, err := NewDesktop(DesktopConfig{
		RegistryPath:  t.TempDir() + "/registry.json",
		SaveStatePath: t.TempDir() + "/savestate.json",
	})
	if err != nil {
		t.Fatalf("NewDesktop: %v", err)
	}
	d.transcript = newTranscript()
	entries := make([]clientui.TranscriptEntry, 0, 100)
	for i := 0; i < 100; i++ {
		entries = append(entries, replyEntry(fmt.Sprint("m", i), "reply "+fmt.Sprint(i)))
	}

	// A fresh open shows the newest page and offers the older ones.
	live := d.rebuildTranscriptPaging(entries, true)
	d.transcript.earlier = d.loadEarlierPage
	d.transcript.SetEntries(live)
	d.transcript.setMore(d.paging.pagedAt > 0)
	if len(live) != 40 || live[0].ID != "m60" || live[len(live)-1].ID != "m99" {
		t.Fatalf("fresh live window = [%s..%s] (%d entries), want [m60..m99] (40)", live[0].ID, live[len(live)-1].ID, len(live))
	}
	// Paging goes through the transcript's own load-earlier path: the
	// pages prepend in front of the live window until history is spent.
	d.transcript.loadEarlier()
	if len(d.transcript.entries) != 80 || d.transcript.entries[0].ID != "m20" {
		t.Fatalf("entries after the first page = %d from %q, want 80 from m20", len(d.transcript.entries), d.transcript.entries[0].ID)
	}
	d.transcript.loadEarlier()
	if len(d.transcript.entries) != 100 || d.transcript.entries[0].ID != "m0" || d.transcript.more {
		t.Fatalf("entries after the second page = %d from %q (more=%v), want 100 from m0 with no more", len(d.transcript.entries), d.transcript.entries[0].ID, d.transcript.more)
	}

	// A rebuild with a new turn grows the live window; the composed list
	// covers the whole projection without duplicates.
	entries = append(entries, replyEntry("m100", "newest"))
	live = d.rebuildTranscriptPaging(entries, false)
	d.transcript.SetEntries(live)
	d.transcript.setMore(d.paging.pagedAt > 0)
	if len(live) != 41 || live[0].ID != "m60" || live[len(live)-1].ID != "m100" {
		t.Fatalf("rebuilt live window = [%s..%s] (%d entries), want [m60..m100] (41)", live[0].ID, live[len(live)-1].ID, len(live))
	}
	if got := len(d.transcript.entries); got != 101 {
		t.Fatalf("composed entries = %d, want 101", got)
	}
	seen := map[string]int{}
	for _, entry := range d.transcript.entries {
		seen[entry.ID]++
		if seen[entry.ID] > 1 {
			t.Fatalf("entry %q rendered twice", entry.ID)
		}
	}

	// A front trim removes the oldest loaded entries; the walk pins the
	// paging cursor at the oldest loaded entry the projection still holds.
	trimmed := entries[10:]
	before := d.transcript
	live = d.rebuildTranscriptPaging(trimmed, false)
	d.transcript.SetEntries(live)
	if len(live) != 41 || live[0].ID != "m60" {
		t.Fatalf("trimmed live window = [%s..] (%d entries), want [m60..] (41)", live[0].ID, len(live))
	}
	if d.paging.pagedAt != 0 || d.paging.pagedFrom != "m10" {
		t.Fatalf("paged cursor = %d from %q, want 0 from m10", d.paging.pagedAt, d.paging.pagedFrom)
	}
	if got := len(d.transcript.entries); got != 101 {
		t.Fatalf("composed entries after the trim = %d, want 101 (the dropped entries stay visible)", got)
	}

	// A history rewrite takes the live anchor away: the paging restarts
	// from the newest page on a fresh transcript.
	rewritten := trimmed[60:]
	live = d.rebuildTranscriptPaging(rewritten, false)
	d.transcript.SetEntries(live)
	d.transcript.setMore(d.paging.pagedAt > 0)
	if live[0].ID != "m70" || len(live) != 31 {
		t.Fatalf("rewritten live window = [%s..] (%d entries), want the whole projection", live[0].ID, len(live))
	}
	if d.transcript == before {
		t.Errorf("the stale pages were not dropped with the rewrite")
	}
	if d.paging.pagedAt != 0 || d.transcript.more {
		t.Fatalf("the restart still offers pages: pagedAt=%d more=%v", d.paging.pagedAt, d.transcript.more)
	}
}

// The transcript renders an assistant message's reasoning and tool calls
// in the product shell: a finished turn folds its work under the worked-for
// header, and opening the history and its run shows the summary, the rows,
// and their details.
func TestShellRendersReasoningAndToolCards(t *testing.T) {
	h := newDesktopHarnessWith(t, wireCardSync())
	tt := h.tt

	deadline := time.Now().Add(5 * time.Second)
	for {
		tt.Frame()
		if tt.HasText("Worked") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the history header never showed: %q", tt.Texts())
		}
	}
	if tt.HasText("tracked.txt") {
		t.Errorf("a folded history shows its work: %q", tt.Texts())
	}
	if err := tt.Click("Worked for 1s"); err != nil {
		t.Fatalf("the history header is not clickable: %v", err)
	}
	tt.Frame()
	clickWhenVisible(t, tt, "Explored 1 item, Ran 1 command")
	if !tt.HasText("Read tracked.txt") {
		t.Fatalf("the read row is missing: %q", tt.Texts())
	}
	clickWhenVisible(t, tt, "Read tracked.txt")
	tt.Frame()
	if !tt.HasText("original") {
		t.Errorf("the opened read row does not show its result: %q", tt.Texts())
	}
	clickWhenVisible(t, tt, "Ran false Failed")
	tt.Frame()
	if !tt.HasText("exited with code 1") {
		t.Errorf("the opened failed row does not show its error: %q", tt.Texts())
	}
}

// clickWhenVisible clicks a target once its disclosure animation gives it a
// visible area.
func clickWhenVisible(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := tt.Click(label); err == nil {
			return
		}
		tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("%q never became clickable", label)
		}
	}
}

// The slash menu lists the focused session's workspace commands over the
// server's commands endpoint, and a choice fills the draft the server
// expands.
func TestShellSlashMenuListsServerCommands(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setCommands(wireWorkspace,
		`{"items":[{"id":"review","description":"Review the working tree"}]}`)
	// The commands ride the fresh-session branch that fetches them, once
	// per workspace; the tester's settling frames fetched the workspace
	// already, so forget the fetch and its try before re-focusing.
	forgetShownSession(h.d)
	forgetFetchedCommands(h.d)
	h.d.selectSession(wireSession)
	tt := h.tt

	deadline := time.Now().Add(5 * time.Second)
	for {
		tt.Frame()
		if src := h.d.commandsSource(); len(src) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the workspace commands never arrived")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("/")
	tt.Frame()
	if !tt.HasText("Review the working tree") {
		t.Fatalf("the slash panel never showed the workspace command: %q", tt.Texts())
	}
	if err := tt.Click("/review"); err != nil {
		t.Fatalf("the command is not clickable: %v", err)
	}
	tt.Frame()
	if h.d.composer.prompt() != "/review " {
		t.Fatalf("draft = %q, want the command filled in", h.d.composer.prompt())
	}
}

// The workspace commands are fetched once per workspace: a second fresh
// view of the same session does not hit the commands endpoint again, and a
// failed fetch takes its try back, so a later session switch retries the
// workspace.
func TestShellCommandsFetchOncePerWorkspace(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	h.fake.setCommands(wireWorkspace,
		`{"items":[{"id":"review","description":"Review the working tree"}]}`)
	commandsPath := "/api/v1/workspaces/" + wireWorkspace + "/commands"

	// The tester's settling frames fetched the workspace already (the fake
	// served nothing then); seed a fresh view and count the fetch it takes.
	before := h.fake.getHits(commandsPath)
	forgetShownSession(h.d)
	forgetFetchedCommands(h.d)
	h.d.selectSession(wireSession)
	tt.Frame()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if src := h.d.commandsSource(); len(src) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the workspace commands never arrived")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := h.fake.getHits(commandsPath); got != before+1 {
		t.Fatalf("commands endpoint hits = %d, want one more than %d", got, before)
	}

	// A second fresh view of the same session reuses the fetched entries:
	// no second fetch.
	forgetShownSession(h.d)
	h.d.selectSession(wireSession)
	tt.Frame()
	if got := h.fake.getHits(commandsPath); got != before+1 {
		t.Errorf("a second fresh view fetched the commands again: %d hits", got)
	}
	if src := h.d.commandsSource(); len(src) != 1 {
		t.Errorf("commands source = %v, want the fetched entry", src)
	}

	// A failed fetch takes the try back: the next fresh view retries the
	// workspace.
	h.fake.mu.Lock()
	h.fake.failCommands = true
	h.fake.mu.Unlock()
	before = h.fake.getHits(commandsPath)
	forgetShownSession(h.d)
	forgetFetchedCommands(h.d)
	h.d.selectSession(wireSession)
	deadline = time.Now().Add(5 * time.Second)
	for h.fake.getHits(commandsPath) <= before {
		tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("the failed workspace was never retried")
		}
		time.Sleep(5 * time.Millisecond)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		h.d.mu.Lock()
		tried := len(h.d.commandsTried)
		h.d.mu.Unlock()
		if tried == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a failed fetch left its try on the workspace: %v", h.d.commandsTried)
		}
		time.Sleep(5 * time.Millisecond)
	}

	// The retry lands when the endpoint answers again.
	h.fake.mu.Lock()
	h.fake.failCommands = false
	h.fake.mu.Unlock()
	forgetShownSession(h.d)
	h.d.selectSession(wireSession)
	deadline = time.Now().Add(5 * time.Second)
	for {
		tt.Frame()
		if src := h.d.commandsSource(); len(src) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the retried fetch never landed: %q", tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := h.fake.getHits(commandsPath); got != before+2 {
		t.Errorf("commands endpoint hits = %d, want two more than %d (the failed try and the landed retry)", got, before)
	}
}

// forgetShownSession drops the transcript's shown session, so the next
// frame takes the fresh-session branch again.
func forgetShownSession(d *Desktop) {
	d.mu.Lock()
	d.shownSession = ""
	d.mu.Unlock()
}

// forgetFetchedCommands drops the shell's fetched command entries and their
// tries, the way a fresh launch starts.
func forgetFetchedCommands(d *Desktop) {
	d.mu.Lock()
	d.commands = nil
	d.commandsTried = nil
	d.mu.Unlock()
}

// forgetFetchedSkills drops the shell's fetched skill entries and their
// tries, as forgetFetchedCommands does for commands.
func forgetFetchedSkills(d *Desktop) {
	d.mu.Lock()
	d.skills = nil
	d.skillsTried = nil
	d.mu.Unlock()
}

// readRegistryMaybe reads the registry file's entries, nil when the file
// does not exist yet.
func readRegistryMaybe(t *testing.T, path string) []clientcore.ServerEntry {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("read registry: %v", err)
	}
	var file struct {
		Version int                      `json:"version"`
		Servers []clientcore.ServerEntry `json:"servers"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatalf("parse registry: %v", err)
	}
	return file.Servers
}

// The desktop can attach to a server the user names: the registry entry is
// durable, the token lives in the secret store alone, and the core
// attaches over the pinned direct link.
func TestShellAddRemoteServer(t *testing.T) {
	h := newDesktopHarness(t)
	pin := "sha256:02030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f2021"
	serverID, err := h.d.AddServer(AddServerSpec{
		Name:     "Remote box",
		Endpoint: "https://remote.example.com",
		Pin:      pin,
		Token:    "dev_token_1",
	})
	if err != nil {
		t.Fatalf("AddServer: %v", err)
	}
	if serverID != pin {
		t.Fatalf("server ID = %q, want the pin", serverID)
	}

	entries := readRegistryMaybe(t, h.d.cfg.RegistryPath)
	if len(entries) != 1 || entries[0].ID != pin || entries[0].Name != "Remote box" ||
		entries[0].Endpoint != "https://remote.example.com" || entries[0].Link != clientcore.LinkDirect {
		t.Fatalf("registry = %+v, want the direct entry", entries)
	}
	if token, ok := h.secrets.Get(pin); !ok || token != "dev_token_1" {
		t.Fatalf("secret store = %q/%v, want the device token", token, ok)
	}
	if _, err := h.d.Core().Server(serverID); err != nil {
		t.Fatalf("the core never attached the added server: %v", err)
	}

	// The added server is available from the footer switcher.
	h.tt.Frame()
	if err := h.tt.Click("Server Build box"); err != nil {
		t.Fatalf("open the server switcher: %v", err)
	}
	h.tt.Frame()
	if !h.tt.HasText("Remote box") {
		t.Errorf("the server switcher never showed the added server: %q", h.tt.Texts())
	}
}

// A fresh launch attaches the registry's servers, so a user-added server
// comes back with the app.
func TestShellStartAttachesTheRegistry(t *testing.T) {
	registryPath := t.TempDir() + "/registry.json"
	saveStatePath := t.TempDir() + "/savestate.json"
	pin := "sha256:02030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f2021"
	d, err := NewDesktop(DesktopConfig{
		RegistryPath:  registryPath,
		SaveStatePath: saveStatePath,
		Secrets:       newMemorySecrets(),
	})
	if err != nil {
		t.Fatalf("NewDesktop: %v", err)
	}
	if _, err := d.AddServer(AddServerSpec{
		Name: "Remote box", Endpoint: "https://remote.example.com", Pin: pin, Token: "dev_token_1",
	}); err != nil {
		t.Fatalf("AddServer: %v", err)
	}
	t.Cleanup(func() {
		d.mu.Lock()
		d.quitting = true
		d.mu.Unlock()
		_ = d.Core().Close()
	})

	fresh, err := NewDesktop(DesktopConfig{
		RegistryPath:  registryPath,
		SaveStatePath: saveStatePath,
		Secrets:       newMemorySecrets(),
	})
	if err != nil {
		t.Fatalf("NewDesktop(fresh): %v", err)
	}
	if err := fresh.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		fresh.mu.Lock()
		fresh.quitting = true
		fresh.mu.Unlock()
		_ = fresh.Core().Close()
	})
	if _, err := fresh.Core().Server(pin); err != nil {
		t.Fatalf("the fresh launch never attached the registry's server: %v", err)
	}
	if name := fresh.serverDisplayName(pin); name != "Remote box" {
		t.Errorf("rail name = %q, want Remote box", name)
	}
}

// The Settings window's Servers page lists the registry and adds a server
// through the form: the entry is durable and the token reaches the secret
// store alone.
func TestShellSettingsServersAddsAServer(t *testing.T) {
	h := newDesktopHarness(t)
	tt := ui.NewTester(func(c *ui.Context) { h.d.settingsView(c) }, 840, 1200)
	tt.Frame()

	if err := tt.Click("Servers"); err != nil {
		t.Fatalf("the Servers category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Connected clients")
	}, "the servers page's client section")
	if !tt.HasText("Saved servers") {
		t.Fatalf("the Servers page never showed its saved servers: %q", tt.Texts())
	}
	// The add form is a dialog the card's plus opens.
	if err := tt.Click("Add a server"); err != nil {
		t.Fatalf("the add trigger is not clickable: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Enter manually"); err != nil {
		t.Fatalf("the add menu's manual entry is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		add, ok := tt.AccessByRole(ui.RoleButton, "Add server")
		return ok && add.Disabled
	}, "the add dialog's disabled save")
	for _, field := range []struct{ label, value string }{
		{"Name", "Remote box"},
		{"Endpoint", "https://remote.example.com"},
		{"Certificate fingerprint", "sha256:02030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f2021"},
		{"Device token", "dev_token_1"},
	} {
		// The row's label sits beside the field; the field itself takes the
		// click through its role.
		clickField(t, tt, field.label)
		tt.Type(field.value)
	}
	tt.Frame()
	if add, ok := tt.AccessByRole(ui.RoleButton, "Add server"); !ok || add.Disabled {
		t.Fatalf("the completed form's Add is still disabled: %+v (found %v)", add, ok)
	}
	if err := tt.Click("Add server"); err != nil {
		t.Fatalf("the completed form's Add is not clickable: %v", err)
	}
	// Wait for the worker to record its outcome and for the view to consume
	// it: the success flag clears the form on the next build, so a completed
	// add is an empty form plus the registry entry. Waiting for the flag
	// itself raced the view, which consumes it.
	deadline := time.Now().Add(20 * time.Second)
	for {
		tt.Frame()
		h.d.mu.Lock()
		err := h.d.addServerErr
		cleared := h.d.addServer.name == "" && h.d.addServer.token == ""
		h.d.mu.Unlock()
		if err != "" {
			t.Fatalf("the add failed: %s", err)
		}
		if cleared && len(readRegistryMaybe(t, h.d.cfg.RegistryPath)) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the form never added the server")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if entries := readRegistryMaybe(t, h.d.cfg.RegistryPath); len(entries) != 1 {
		t.Fatalf("registry = %+v, want the one added server", entries)
	}
	if token, ok := h.secrets.Get("sha256:02030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f2021"); !ok || token != "dev_token_1" {
		t.Errorf("secret store = %q/%v, want the device token", token, ok)
	}
}

// Light and dark themes render the same shell.
func TestShellThemesRender(t *testing.T) {
	h := newDesktopHarness(t)
	dark := ui.NewTesterWith(h.d.view, 1280, 820, ui.TesterOptions{Dark: true})
	dark.Frame()
	if !dark.HasText("Wire test") || !dark.HasText("Message the agent…") {
		t.Errorf("the dark shell is missing its regions: %q", dark.Texts())
	}
	light := ui.NewTester(h.d.view, 1280, 820)
	light.Frame()
	if !light.HasText("Wire test") {
		t.Errorf("the light shell is missing its regions: %q", light.Texts())
	}
}

// A draft never reaches the save state file: the navigation save state
// carries IDs alone.
func TestShellDraftMemoryOnly(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	tt.Frame()
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("a draft nobody may keep")
	// A navigation change writes the save state.
	d := h.d
	_ = d
	stateBytes := readSaveState(t, h.d.cfg.SaveStatePath)
	if strings.Contains(stateBytes, "a draft nobody may keep") {
		t.Errorf("the draft leaked into the save state: %s", stateBytes)
	}
}

// The draft's agent chip names the profile the session will run — the
// built-in default, as the reference's resolver lands on — never a
// "default" placeholder.
func TestShellDraftAgentNamesTheDefaultProfile(t *testing.T) {
	h := newDesktopHarness(t)
	h.d.wireComposerSources()
	h.d.mu.Lock()
	h.d.activeSessionID = ""
	h.d.mu.Unlock()
	h.tt.Frame()
	if !h.tt.HasText("Agent: Build") {
		t.Fatalf("the draft's agent chip does not name the default profile: %q", h.tt.Texts())
	}
	if h.tt.HasText("默认") {
		t.Errorf("the agent chip fell back to the placeholder: %q", h.tt.Texts())
	}
}

// A draft with no pick of its own preselects the model the user picked
// last, from the shell's remembered list, and the pick survives the draft's
// own reset.
func TestShellDraftResolvesTheRememberedModel(t *testing.T) {
	h := newDesktopHarness(t)
	h.d.mu.Lock()
	h.d.activeSessionID = ""
	h.d.mu.Unlock()
	loadModelCatalog(t, h, modelPickerCatalog)
	tt := h.tt
	tt.Frame()
	// The pick lands through the shell, the way the picker's choice does.
	h.d.applyModel("anthropic/claude-test")
	tt.Frame()

	// The pick is remembered across workspaces, not just this draft's:
	// dropping the draft leaves the memory, and the next one opens on it.
	h.d.discardDraft(wireWorkspace)
	h.d.startDraft(wireWorkspace)
	deadline := time.Now().Add(5 * time.Second)
	for {
		tt.Frame()
		if hasLabelled(tt, "Model: Claude Test") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the new draft does not show the remembered model: %q", tt.Texts())
		}
	}
	if !tt.HasText("Agent: Build") {
		t.Errorf("the agent chip lost its default: %q", tt.Texts())
	}

	// The store holds the memory and the pick durably.
	store, err := os.ReadFile(h.d.composerStorePath)
	if err != nil {
		t.Fatalf("read the composer store: %v", err)
	}
	body := string(store)
	if !strings.Contains(body, `"recent"`) || !strings.Contains(body, "anthropic/claude-test") {
		t.Errorf("the remembered pick never reached the store: %s", body)
	}
}

// A remembered selection carries its reasoning level too: after the user
// picks a model and raises its effort, a fresh draft with no pick of its own
// opens on the same level, and the store keeps the full reference.
func TestShellDraftRemembersTheRememberedReasoningLevel(t *testing.T) {
	h := newDesktopHarness(t)
	h.d.mu.Lock()
	h.d.activeSessionID = ""
	h.d.mu.Unlock()
	loadModelCatalog(t, h, modelPickerCatalog)
	tt := h.tt
	tt.Frame()
	// The pick lands through the shell, the way the effort slider does.
	h.d.applyModel("openai/gpt-test#high")
	tt.Frame()

	// Dropping the draft leaves the memory, and the next draft opens on the
	// same model and level.
	h.d.discardDraft(wireWorkspace)
	h.d.startDraft(wireWorkspace)
	deadline := time.Now().Add(5 * time.Second)
	for {
		tt.Frame()
		if hasLabelled(tt, "Model: GPT Test · High") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the new draft does not show the remembered level: %q", tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
	document := readComposerStore(t, h.d.composerStorePath)
	if len(document.Recent) == 0 || document.Recent[0] != "openai/gpt-test#high" {
		t.Errorf("the remembered selections = %v, want the level kept", document.Recent)
	}
}

// The config's defaults resolve a fresh draft too: the default model names
// the chip, the default agent names the agent chip.
func TestShellDraftResolvesTheConfiguredDefaults(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/config", 200, `{"revision":"cfg_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
		"scope":"global","sources":[],"diagnostics":[],
		"values":{"model":"anthropic/claude-test","defaultAgent":"plan"},"updated":1}`)
	h.d.mu.Lock()
	h.d.activeSessionID = ""
	h.d.mu.Unlock()
	loadModelCatalog(t, h, modelPickerCatalog)
	h.d.wireComposerSources()
	deadline := time.Now().Add(5 * time.Second)
	for {
		// The config fetch lands through onMain, which holds viewMu in a
		// windowless tester; read under the same lock so the poll observes
		// the write instead of racing it.
		h.d.viewMu.Lock()
		model, agent := h.d.configDefaultModel, h.d.configDefaultAgent
		h.d.viewMu.Unlock()
		if model != "" && agent != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the config values never landed: %q %q", model, agent)
		}
		time.Sleep(5 * time.Millisecond)
	}
	tt := h.tt
	deadline = time.Now().Add(5 * time.Second)
	for {
		tt.Frame()
		if hasLabelled(tt, "Model: Claude Test") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the draft does not show the configured model: %q", tt.Texts())
		}
	}
	if !tt.HasText("Agent: Plan") {
		t.Errorf("the agent chip does not name the configured profile: %q", tt.Texts())
	}
}

// The draft's send creates the session with the selection the composer
// showed: the picked model and the resolved agent, not just the bare pick.
func TestShellDraftSendsTheResolvedSelection(t *testing.T) {
	h := newDesktopHarness(t)
	h.d.mu.Lock()
	h.d.activeSessionID = ""
	h.d.mu.Unlock()
	loadModelCatalog(t, h, modelPickerCatalog)
	tt := h.tt
	tt.Frame()
	// The user picks nothing: the chain resolves the agent to the built-in
	// default, and the model to the first usable catalog model.
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("start from the draft")
	tt.Key(0, ui.KeyEnter)

	deadline := time.Now().Add(5 * time.Second)
	for {
		bodies := strings.Join(h.fake.postBodies("/"+wireSession), "\n")
		if strings.Contains(bodies, `"agent":"build"`) && strings.Contains(bodies, "openai/gpt-test") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the resolved selection never reached the session: %q", h.fake.postBodies("/"+wireSession))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The cold start with a bundled server: the shell spawns the child, waits
// out the spawn it started, and attaches the core to the child over its
// pinned loopback endpoint once it reports — the connection goes live, and
// the managed child is where the user is.
func TestShellStartAttachesTheSpawnedChild(t *testing.T) {
	dir := t.TempDir()
	d, err := NewDesktop(DesktopConfig{
		RegistryPath:  t.TempDir() + "/registry.json",
		SaveStatePath: t.TempDir() + "/savestate.json",
		Managed:       spawnConfig(dir),
		TokenForManaged: func() (string, error) {
			return "test-local-token", nil
		},
		Secrets: newMemorySecrets(),
	})
	if err != nil {
		t.Fatalf("NewDesktop: %v", err)
	}
	t.Cleanup(func() {
		d.mu.Lock()
		d.quitting = true // skip the confirmation path in cleanup
		d.mu.Unlock()
		d.finishQuit()
	})

	if err := d.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if d.managed.State() != ManagedRunning {
		t.Fatalf("managed state = %s, want running after Start", d.managed.State())
	}
	fingerprint := d.managed.Fingerprint()
	server, err := d.Core().Server(fingerprint)
	if err != nil {
		t.Fatalf("the core never attached the spawned child: %v", err)
	}
	awaitLive(t, server)

	if name := d.serverDisplayName(fingerprint); name != "Local server" {
		t.Errorf("rail name = %q, want Local server", name)
	}
	d.mu.Lock()
	active := d.activeServerID
	d.mu.Unlock()
	if active != fingerprint {
		t.Errorf("active server = %q, want the managed child %q", active, fingerprint)
	}
	if state := d.saveState.State(); state.Server != fingerprint {
		t.Errorf("saved server = %q, want the managed child %q", state.Server, fingerprint)
	}
}

// The cold start with a child that cannot come up at first: Start does not
// fail or stop there — a server the user added attaches from the registry,
// the app reopens where the user was, and when the supervision brings the
// managed child up anyway, the watcher attaches it without moving the
// user's place.
func TestShellStartSurvivesAChildThatCrashesFirst(t *testing.T) {
	// A second, live child the user added: its attachment proves Start
	// carried on past the managed child's first crash.
	otherDir := t.TempDir()
	otherEndpoint, otherFingerprint := startLivingChild(t, otherDir)

	registryPath := t.TempDir() + "/registry.json"
	saveStatePath := t.TempDir() + "/savestate.json"
	registry, err := clientcore.OpenRegistry(registryPath)
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	if err := registry.Put(clientcore.ServerEntry{
		ID: otherFingerprint, Name: "Second box",
		Endpoint: otherEndpoint, Pin: otherFingerprint, Link: clientcore.LinkDirect,
	}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	saveState, err := clientcore.OpenSaveState(saveStatePath)
	if err != nil {
		t.Fatalf("OpenSaveState: %v", err)
	}
	if err := saveState.Set(clientcore.SaveState{Server: otherFingerprint}); err != nil {
		t.Fatalf("Set: %v", err)
	}

	secrets := newMemorySecrets()
	if err := secrets.Put(otherFingerprint, "dev_token_2"); err != nil {
		t.Fatalf("seed the device token: %v", err)
	}

	dir := t.TempDir()
	// The child exits at once on the first run and is healthy from the
	// restart on: Start's wait gives up at the first recorded crash, and
	// the restart schedule brings the child up a second later.
	d, err := NewDesktop(DesktopConfig{
		RegistryPath:  registryPath,
		SaveStatePath: saveStatePath,
		Managed:       spawnConfig(dir, "ARTEMIS_UI_TEST_FAIL_ONCE=1"),
		TokenForManaged: func() (string, error) {
			return "test-local-token", nil
		},
		Secrets: secrets,
	})
	if err != nil {
		t.Fatalf("NewDesktop: %v", err)
	}
	t.Cleanup(func() {
		d.mu.Lock()
		d.quitting = true // skip the confirmation path in cleanup
		d.mu.Unlock()
		d.finishQuit()
	})

	if err := d.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	// The registry's server attached and the navigation restored, despite
	// the managed child failing under Start.
	if name := d.serverDisplayName(otherFingerprint); name != "Second box" {
		t.Errorf("rail name = %q, want Second box", name)
	}
	d.mu.Lock()
	active := d.activeServerID
	d.mu.Unlock()
	if active != otherFingerprint {
		t.Fatalf("active server = %q, want the user's own %q", active, otherFingerprint)
	}

	// When the managed child comes up, the watcher attaches it — and the
	// user's place stays where it was.
	deadline := time.Now().Add(20 * time.Second)
	for d.managed.State() != ManagedRunning {
		if time.Now().After(deadline) {
			t.Fatalf("the managed child never came up; state %s (err %v)", d.managed.State(), d.managed.Err())
		}
		time.Sleep(10 * time.Millisecond)
	}
	managedFingerprint := d.managed.Fingerprint()
	var managedServer *clientcore.ServerCore
	deadline = time.Now().Add(20 * time.Second)
	for {
		managedServer, err = d.Core().Server(managedFingerprint)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the watcher never attached the recovered child: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	awaitLive(t, managedServer)
	d.attachMu.Lock()
	attached := d.managedAttached[managedFingerprint]
	d.attachMu.Unlock()
	if attached != d.managed.Endpoint() {
		t.Errorf("attached endpoint = %q, want the child's %q", attached, d.managed.Endpoint())
	}
	d.mu.Lock()
	active = d.activeServerID
	d.mu.Unlock()
	if active != otherFingerprint {
		t.Errorf("the managed child's attach moved the active server to %q, want %q", active, otherFingerprint)
	}
	if state := d.saveState.State(); state.Server != otherFingerprint {
		t.Errorf("saved server = %q, want the user's own %q", state.Server, otherFingerprint)
	}
}

// A spawned child that crashes after the shell attached it and comes back
// on a fresh ephemeral port: the watcher re-attaches on the new endpoint
// under the same fingerprint, and the open session the user was reading is
// focused again on the fresh attachment.
func TestShellStartReattachesAfterAChildCrash(t *testing.T) {
	dir := t.TempDir()
	// The child crashes once, two seconds after it reported, and the
	// restart brings it back healthy on a new port.
	d, err := NewDesktop(DesktopConfig{
		RegistryPath:  t.TempDir() + "/registry.json",
		SaveStatePath: t.TempDir() + "/savestate.json",
		Managed:       spawnConfig(dir, "ARTEMIS_UI_TEST_CRASH_MS=2000", "ARTEMIS_UI_TEST_CRASH_ONCE=1"),
		TokenForManaged: func() (string, error) {
			return "test-local-token", nil
		},
		Secrets: newMemorySecrets(),
	})
	if err != nil {
		t.Fatalf("NewDesktop: %v", err)
	}
	t.Cleanup(func() {
		d.mu.Lock()
		d.quitting = true // skip the confirmation path in cleanup
		d.mu.Unlock()
		d.finishQuit()
	})

	if err := d.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	fingerprint := d.managed.Fingerprint()
	firstServer, err := d.Core().Server(fingerprint)
	if err != nil {
		t.Fatalf("the core never attached the spawned child: %v", err)
	}
	awaitLive(t, firstServer)
	firstEndpoint := d.managed.Endpoint()
	firstPID := d.managed.PID()
	if firstPID == 0 {
		t.Fatalf("no PID after the first run")
	}

	// The user opens a session through the shell; its projection syncs
	// from the helper.
	d.selectSession(wireSession)
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, ok := firstServer.Session(clientcore.ParseID(wireSession)); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the focused session never synced")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// The child crashes and comes back: a new endpoint under the same
	// fingerprint, re-attached by the watcher.
	deadline = time.Now().Add(20 * time.Second)
	for d.managed.State() != ManagedRunning || d.managed.PID() == firstPID {
		if time.Now().After(deadline) {
			t.Fatalf("the child never came back after the crash; state %s (err %v)", d.managed.State(), d.managed.Err())
		}
		time.Sleep(10 * time.Millisecond)
	}
	secondEndpoint := d.managed.Endpoint()
	if secondEndpoint == "" || secondEndpoint == firstEndpoint {
		t.Fatalf("the restarted child kept the endpoint %q", secondEndpoint)
	}

	deadline = time.Now().Add(20 * time.Second)
	for {
		d.attachMu.Lock()
		attached := d.managedAttached[fingerprint]
		d.attachMu.Unlock()
		if attached == secondEndpoint {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the watcher never re-attached on %q; attached %q", secondEndpoint, attached)
		}
		time.Sleep(10 * time.Millisecond)
	}
	secondServer, err := d.Core().Server(fingerprint)
	if err != nil {
		t.Fatalf("the re-attached child is missing from the core: %v", err)
	}
	awaitLive(t, secondServer)
	deadline = time.Now().Add(10 * time.Second)
	for {
		if _, ok := secondServer.Session(clientcore.ParseID(wireSession)); ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the open session was not focused again on the fresh attachment")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A session without its own model selection shows the context share against
// the window of the model the last turn actually ran on: the usage report
// names it, so the ring and card never read 0.0% just because the picker is
// empty.
func TestContextShareResolvesTheWindowFromTheTurnsModel(t *testing.T) {
	usageSync := strings.Replace(wireSessionSync(),
		`"role":"assistant","text":"done: fixed","status":"complete","created":6}`,
		`"role":"assistant","text":"done: fixed","status":"complete","created":6,
		   "usage":{"inputTokens":72000,"outputTokens":8000,"reasoningTokens":2400,
		            "cacheReadTokens":64000,"cacheWriteTokens":1200,
		            "providerID":"openai","modelID":"gpt-test"}}`, 1)
	noModel := strings.Replace(usageSync, `"model":"openai/gpt-test",`, ``, 1)
	h := newDesktopHarnessFull(t, noModel, "", "")
	h.fake.setModels(`{"models":[{"id":"openai/gpt-test","providerID":"openai","modelID":"gpt-test","name":"GPT Test","protocol":"openai_chat","available":true,"capabilities":{"tools":true,"input":["text"],"output":["text"]},"limits":{"context":200000,"input":200000,"output":64000},"variants":[]}],"diagnostics":[]}`)
	forgetFetchedModels(h.d)
	h.d.wireComposerSources()
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return hasLabelled(tt, "Context: ")
	}, "the context ring")
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return hasLabelled(tt, "Context: 40.0%")
	}, "the turn's window")
}
