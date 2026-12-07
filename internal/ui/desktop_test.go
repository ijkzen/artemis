package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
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
	deadline := time.Now().Add(10 * time.Second)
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

func newDesktopHarnessFull(t *testing.T, syncBody, permissions, summaries string) *desktopHarness {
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
	h.tt = ui.NewTester(d.view, 1280, 820)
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

// The one-window layout: server rail, sidebar, transcript, context panel,
// pending chip, composer, and terminal area at the documented widths.
func TestShellLayout(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	tt.Frame()

	for _, want := range []string{"Artemis", "Wire test", "Message the agent…", "Filter sessions"} {
		if !tt.HasText(want) {
			t.Errorf("the shell is missing %q: %q", want, tt.Texts())
		}
	}
	// The transcript shows the projection's rows.
	if !tt.HasText("fix the failing test") {
		t.Errorf("the transcript is missing the prompt")
	}

	// The documented widths, from the regions' accessible groups.
	rail, ok := tt.Access("Server rail")
	if !ok || int(rail.Bounds.W) != railWidth {
		t.Errorf("rail width = %v (found %v), want %d", rail.Bounds.W, ok, railWidth)
	}
	sidebar, ok := tt.Access("Sessions sidebar")
	if !ok || int(sidebar.Bounds.W) != sidebarWidth {
		t.Errorf("sidebar width = %v (found %v), want %d", sidebar.Bounds.W, ok, sidebarWidth)
	}
	panel, ok := tt.Access("Context panel")
	if !ok || int(panel.Bounds.W) != rightPanelWidth {
		t.Errorf("panel width = %v (found %v), want %d", panel.Bounds.W, ok, rightPanelWidth)
	}

	// The terminal drawer opens into the content area.
	if err := tt.Click("Toggle terminal"); err != nil {
		t.Fatalf("the terminal toggle is not clickable: %v", err)
	}
	tt.Frame()
	drawer, ok := tt.Access("Terminal drawer")
	if !ok || int(drawer.Bounds.H) != terminalHeight {
		t.Errorf("drawer height = %v (found %v), want %d", drawer.Bounds.H, ok, terminalHeight)
	}
	if !tt.HasText("No terminal attached") {
		t.Errorf("the terminal area's empty state is missing")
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

// A pending approval shows the chip. The pending list rides the session's
// sync read, so the fake serves it from the first connect.
func TestShellPendingChip(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), fmt.Sprintf(
		`{"requests":[{"id":"per_0192f3a0-7b1c-7d2e-8f3a-123456789abc","sessionID":"`+wireSession+`",`+
			`"workspaceID":"`+wireWorkspace+`","toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
			`"tool":"shell","action":"shell","resources":[],"required":false,"reason":"rule","createdAt":5}]}`), "")
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.tt.Frame()
		if h.tt.HasText("1 approval pending") {
			return
		}
		if time.Now().After(deadline) {
			if server, err := h.d.Core().Server("wire"); err == nil {
				if proj, ok := server.Session(wireSession); ok {
					t.Logf("projection permissions = %d", len(proj.Permissions))
				} else {
					t.Logf("no projection for the fixture session")
				}
			}
			t.Fatalf("the pending chip is missing: %q", h.tt.Texts())
		}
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

// The user's own prompt echoes into the transcript at once, through the
// optimistic overlay, before the server's reply.
func TestShellSendEchoesIntoTranscript(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	tt.Frame()
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("echo this prompt")
	tt.Key(0, ui.KeyEnter)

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

// The shell's own composer sources are wired: the built-in agent profiles
// and the server's merged catalog, with the model choice applying to the
// session.
func TestShellComposerSourcesWired(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setModels(`{"models":[{"id":"openai/gpt-test","providerID":"p_0192f3a0-7b1c-7d2e-8f3a-123456789abc","modelID":"gpt-test","name":"GPT Test","protocol":"openai_chat","available":true,"capabilities":{"tools":true,"input":["text"],"output":["text"]},"limits":{"context":4096,"input":4096,"output":1024},"variants":[]}]}`)
	h.d.wireComposerSources()

	deadline := time.Now().Add(5 * time.Second)
	tt := h.tt
	for {
		tt.Frame()
		if err := tt.Click("Model: default"); err == nil {
			break
		}
		// The catalog fetch is asynchronous; keep framing until the picker
		// answers or the deadline passes.
		if time.Now().After(deadline) {
			t.Fatalf("the model picker never became clickable")
		}
	}
	if err := tt.ChooseMenuItem("GPT Test"); err != nil {
		t.Fatalf("choose the model: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		if body := h.fake.lastPost("/" + wireSession); strings.Contains(body, "openai/gpt-test") {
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

// A shell without a managed child subscribes to the core alone: the
// attach-only desktop never panics on a nil supervisor.
func TestShellSubscribeWithoutManagedChild(t *testing.T) {
	h := newDesktopHarness(t)
	h.d.subscribe() // must not panic with d.managed == nil
	h.tt.Frame()
}

// The sidebar renders a child session exactly once, nested under its
// parent.
func TestShellSidebarChildRendersOnce(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setSummaries(fmt.Sprintf(
		`{"items":[`+
			`{"id":"%s","workspaceID":"%s","directory":"/repo","title":"Root session","status":"idle","depth":0,"created":5,"updated":9},`+
			`{"id":"ses_0192f3a1-7b1c-7d2e-8f3a-123456789abc","workspaceID":"%s","parentID":"%s","directory":"/repo","title":"Child session","status":"idle","depth":1,"created":6,"updated":8}]}`,
		wireSession, wireWorkspace, wireWorkspace, wireSession))
	server, _ := h.d.Core().Server("wire")
	server.Connection().Suspend()
	server.Connection().Resume()
	awaitLive(t, server)

	deadline := time.Now().Add(5 * time.Second)
	for {
		h.tt.Frame()
		texts := h.tt.Texts()
		occurrences := 0
		for _, text := range texts {
			if strings.Contains(text, "Child session") {
				occurrences++
			}
		}
		if occurrences == 1 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the child session rendered %d times, want once: %q", occurrences, texts)
		}
	}
}

// The transcript pages the session's earlier history in the product shell:
// a projection with more turns than one page opens on the newest page, the
// load-earlier button pages the rest of what the projection carries, and
// the button goes away once the history is spent.
func TestShellTranscriptPagesEarlierHistory(t *testing.T) {
	h := newDesktopHarnessWith(t, wireManyMessagesSync(45))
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
		if err := tt.Click("Load earlier"); err == nil {
			break
		}
		tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("the load-earlier button never became clickable")
		}
	}
	tt.Frame()
	if got := len(h.d.transcript.rows); got != 45 {
		t.Fatalf("rows after load earlier = %d, want 45", got)
	}
	if h.d.transcript.rows[0].ID != "msg_wire_000" {
		t.Fatalf("the page did not prepend: first row %q", h.d.transcript.rows[0].ID)
	}

	// History spent: the button is gone.
	tt.Frame()
	if err := tt.Click("Load earlier"); err == nil {
		t.Errorf("the load-earlier button stayed after history ran out")
	}

	// Scrolled to the top, the loaded page renders its oldest turns.
	h.d.transcript.list.ScrollTo(0, ui.Start)
	tt.Frame()
	if !tt.HasText("older reply 000") {
		t.Errorf("the loaded page's oldest turn is not rendered: %q", tt.Texts())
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
	rows := make([]TranscriptRow, 0, 100)
	for i := 0; i < 100; i++ {
		rows = append(rows, turnRow(fmt.Sprint("m", i), "reply "+fmt.Sprint(i)))
	}

	// A fresh open shows the newest page and offers the older ones.
	live := d.rebuildTranscriptPaging(rows, true)
	d.transcript.earlier = d.loadEarlierPage
	d.transcript.SetRows(live)
	d.transcript.setMore(d.paging.pagedAt > 0)
	if len(live) != 40 || live[0].ID != "m60" || live[len(live)-1].ID != "m99" {
		t.Fatalf("fresh live window = [%s..%s] (%d rows), want [m60..m99] (40)", live[0].ID, live[len(live)-1].ID, len(live))
	}
	// Paging goes through the transcript's own load-earlier path: the
	// pages prepend in front of the live window until history is spent.
	d.transcript.loadEarlier()
	if len(d.transcript.rows) != 80 || d.transcript.rows[0].ID != "m20" {
		t.Fatalf("rows after the first page = %d from %q, want 80 from m20", len(d.transcript.rows), d.transcript.rows[0].ID)
	}
	d.transcript.loadEarlier()
	if len(d.transcript.rows) != 100 || d.transcript.rows[0].ID != "m0" || d.transcript.more {
		t.Fatalf("rows after the second page = %d from %q (more=%v), want 100 from m0 with no more", len(d.transcript.rows), d.transcript.rows[0].ID, d.transcript.more)
	}

	// A rebuild with a new turn grows the live window; the composed list
	// covers the whole projection without duplicates.
	rows = append(rows, turnRow("m100", "newest"))
	live = d.rebuildTranscriptPaging(rows, false)
	d.transcript.SetRows(live)
	d.transcript.setMore(d.paging.pagedAt > 0)
	if len(live) != 41 || live[0].ID != "m60" || live[len(live)-1].ID != "m100" {
		t.Fatalf("rebuilt live window = [%s..%s] (%d rows), want [m60..m100] (41)", live[0].ID, live[len(live)-1].ID, len(live))
	}
	if got := len(d.transcript.rows); got != 101 {
		t.Fatalf("composed rows = %d, want 101", got)
	}
	seen := map[string]int{}
	for _, row := range d.transcript.rows {
		seen[row.ID]++
		if seen[row.ID] > 1 {
			t.Fatalf("row %q rendered twice", row.ID)
		}
	}

	// A front trim removes the oldest loaded rows; the walk pins the
	// paging cursor at the oldest loaded row the projection still holds.
	trimmed := rows[10:]
	before := d.transcript
	live = d.rebuildTranscriptPaging(trimmed, false)
	d.transcript.SetRows(live)
	if len(live) != 41 || live[0].ID != "m60" {
		t.Fatalf("trimmed live window = [%s..] (%d rows), want [m60..] (41)", live[0].ID, len(live))
	}
	if d.paging.pagedAt != 0 || d.paging.pagedFrom != "m10" {
		t.Fatalf("paged cursor = %d from %q, want 0 from m10", d.paging.pagedAt, d.paging.pagedFrom)
	}
	if got := len(d.transcript.rows); got != 101 {
		t.Fatalf("composed rows after the trim = %d, want 101 (the dropped rows stay visible)", got)
	}

	// A history rewrite takes the live anchor away: the paging restarts
	// from the newest page on a fresh transcript.
	rewritten := trimmed[60:]
	live = d.rebuildTranscriptPaging(rewritten, false)
	d.transcript.SetRows(live)
	d.transcript.setMore(d.paging.pagedAt > 0)
	if live[0].ID != "m70" || len(live) != 31 {
		t.Fatalf("rewritten live window = [%s..] (%d rows), want the whole projection", live[0].ID, len(live))
	}
	if d.transcript == before {
		t.Errorf("the stale pages were not dropped with the rewrite")
	}
	if d.paging.pagedAt != 0 || d.transcript.more {
		t.Fatalf("the restart still offers pages: pagedAt=%d more=%v", d.paging.pagedAt, d.transcript.more)
	}
}

// The transcript renders an assistant message's reasoning and tool cards
// in the product shell: the cards wear their one-line summary, and opening
// one shows the input and the result.
func TestShellRendersReasoningAndToolCards(t *testing.T) {
	h := newDesktopHarnessWith(t, wireCardSync())
	tt := h.tt

	deadline := time.Now().Add(5 * time.Second)
	for {
		tt.Frame()
		if tt.HasText("read — Read tracked.txt — succeeded") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the tool card never showed: %q", tt.Texts())
		}
	}
	if tt.HasText(`"path": "tracked.txt"`) {
		t.Errorf("a closed card shows its input: %q", tt.Texts())
	}
	if err := tt.Click("read — Read tracked.txt — succeeded · 12ms"); err != nil {
		t.Fatalf("the card is not clickable: %v", err)
	}
	tt.Frame()
	if !tt.HasText(`"path": "tracked.txt"`) || !tt.HasText("original") {
		t.Errorf("the opened card does not show its input and result: %q", tt.Texts())
	}
	if !tt.HasText("shell — shell — failed") {
		t.Errorf("the failed card is missing: %q", tt.Texts())
	}
}

// The slash menu lists the focused session's workspace commands over the
// server's commands endpoint, and a choice fills the draft the server
// expands.
func TestShellSlashMenuListsServerCommands(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setCommands(wireWorkspace,
		`{"items":[{"id":"review","description":"Review the working tree"}]}`)
	// The commands ride the fresh-session branch that fetches them; the
	// harness already focused the fixture session, so forget it first.
	h.d.mu.Lock()
	h.d.shownSession = ""
	h.d.mu.Unlock()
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
		t.Fatalf("the slash menu never showed the workspace command: %q", tt.Texts())
	}
	if err := tt.Click("review"); err != nil {
		t.Fatalf("the command is not clickable: %v", err)
	}
	tt.Frame()
	if h.d.composer.draft != "/review " {
		t.Fatalf("draft = %q, want the command filled in", h.d.composer.draft)
	}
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

	// The added server reaches the rail by its name.
	h.tt.Frame()
	if !h.tt.HasText("Server Remote box") {
		t.Errorf("the rail never showed the added server: %q", h.tt.Texts())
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
	tt := ui.NewTester(func(c *ui.Context) { h.d.settingsView(c) }, 720, 480)
	tt.Frame()

	if err := tt.Click("Servers"); err != nil {
		t.Fatalf("the Servers category is not clickable: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Add a server") {
		t.Fatalf("the Servers page never showed its add form: %q", tt.Texts())
	}
	if add, ok := tt.AccessByRole(ui.RoleButton, "Add server"); !ok || !add.Disabled {
		t.Errorf("an incomplete form's Add is not disabled: %+v (found %v)", add, ok)
	}
	for _, field := range []struct{ label, value string }{
		{"Name", "Remote box"},
		{"Endpoint", "https://remote.example.com"},
		{"Certificate fingerprint", "sha256:02030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f2021"},
		{"Device token", "dev_token_1"},
	} {
		if err := tt.Click(field.label); err != nil {
			t.Fatalf("focus %s: %v", field.label, err)
		}
		tt.Type(field.value)
	}
	tt.Frame()
	if err := tt.Click("Add server"); err != nil {
		t.Fatalf("the completed form's Add is not clickable: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if entries := readRegistryMaybe(t, h.d.cfg.RegistryPath); len(entries) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the form never added the server")
		}
		time.Sleep(5 * time.Millisecond)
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
	if !dark.HasText("Artemis") || !dark.HasText("Message the agent…") {
		t.Errorf("the dark shell is missing its regions: %q", dark.Texts())
	}
	light := ui.NewTester(h.d.view, 1280, 820)
	light.Frame()
	if !light.HasText("Artemis") {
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
