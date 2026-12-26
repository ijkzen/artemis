package ui

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

const wireCompaction = `{"id":"cmp_0192f3a0-7b1c-7d2e-8f3a-123456789abc","agent":"compaction","trigger":"manual",` +
	`"summary":"Objective: test","firstKeptMessageID":"msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc",` +
	`"summarizedThroughMessageID":"msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc",` +
	`"beforeTokens":100,"afterTokens":20,"created":5}`

const wireConfigRevision = `{"revision":"cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","scope":"project",` +
	`"workspaceID":"ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc","sources":[],"diagnostics":[],"values":{},"updated":7}`

// The slash panel's /compact row is a client action on an idle session: it
// posts the compact endpoint and leaves the draft empty without a prompt.
func TestShellSlashCompactPostsAndClearsDraft(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions/"+wireSession+"/compact", http.StatusOK, wireCompaction)
	tt := h.tt
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("/compact")
	tt.Frame()
	if !tt.HasText("/compact") {
		t.Fatalf("the compact action is missing: %q", tt.Texts())
	}
	if err := tt.Click("/compact"); err != nil {
		t.Fatalf("the compact row is not clickable: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for h.fake.postHits("/compact") == 0 {
		tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("the compact endpoint was never called")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := h.d.composer.prompt(); got != "" {
		t.Errorf("draft = %q, want the trigger word cleared", got)
	}
	if got := h.fake.postHits("/prompt"); got != 0 {
		t.Errorf("prompt posts = %d, want none from a local action", got)
	}
}

// The slash panel's /reload row reloads the focused workspace's configuration
// through the server endpoint.
func TestShellSlashReloadPostsWorkspaceReload(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute(http.MethodPost, "/api/v1/config/reload", http.StatusOK, wireConfigRevision)
	tt := h.tt
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("/reload")
	tt.Frame()
	if !tt.HasText("/reload") {
		t.Fatalf("the reload action is missing: %q", tt.Texts())
	}
	if err := tt.Click("/reload"); err != nil {
		t.Fatalf("the reload row is not clickable: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for h.fake.postHits("/reload") == 0 {
		tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("the config reload endpoint was never called")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := h.d.composer.prompt(); got != "" {
		t.Errorf("draft = %q, want the trigger word cleared", got)
	}
}

// A running session hides /compact while keeping /reload available.
func TestShellSlashHidesCompactWhileRunning(t *testing.T) {
	h := newDesktopHarnessFull(t, wireBusySessionSync(), "", "")
	if err := h.tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	h.tt.Type("/")
	h.tt.Frame()
	if h.tt.HasText("/compact") {
		t.Errorf("the compact action showed on a running session: %q", h.tt.Texts())
	}
	if !h.tt.HasText("/reload") {
		t.Errorf("the reload action vanished on a running session: %q", h.tt.Texts())
	}
}

// A second /compact request while the first is still in flight is refused
// locally with the in-progress notice, so it never reaches the server as a
// misleading busy error.
func TestShellSlashCompactRejectsASecondInFlightRequest(t *testing.T) {
	h := newDesktopHarness(t)
	h.d.mu.Lock()
	h.d.compacting = map[string]bool{wireSession: true}
	h.d.mu.Unlock()
	h.d.compactActiveSession()
	if got := h.fake.postHits("/compact"); got != 0 {
		t.Errorf("compact posts = %d, want none for a duplicate request", got)
	}
	if got := h.d.composer.notice; got != "composer.slash.compacting" {
		t.Errorf("notice = %q, want composer.slash.compacting", got)
	}
}

// The session area shows the running compaction divider while the server
// reports session.compacting and removes it when the transient status clears.
func TestShellShowsCompactingMarkerDuringLiveCompaction(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	tt.Frame()
	if tt.HasText("Compressing context") {
		t.Fatalf("the compacting marker showed before compaction started: %q", tt.Texts())
	}
	h.fake.publish(`{"id":"evt_0192f3a0-7b1c-7d2e-8f3a-123456789abc","created":9,` +
		`"type":"session.compacting","data":{"active":true,"trigger":"manual"},"sessionID":"` + wireSession + `"}`)
	deadline := time.Now().Add(5 * time.Second)
	for !tt.HasText("Compressing context") {
		tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("the compacting marker never appeared: %q", tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.fake.publish(`{"id":"evt_0192f3a1-7b1c-7d2e-8f3a-123456789abc","created":10,` +
		`"type":"session.compacting","data":{"active":false},"sessionID":"` + wireSession + `"}`)
	deadline = time.Now().Add(5 * time.Second)
	for tt.HasText("Compressing context") {
		tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("the compacting marker never cleared: %q", tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A manual compaction finishing after the latest turn renders the completed
// divider below that turn, where the running marker was — not up at the
// summary boundary of the earlier turn.
func TestShellSlashCompactRendersCompletedMarkerAtTriggerPoint(t *testing.T) {
	h := newDesktopHarnessWith(t, wireManyMessagesSync(2))
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions/"+wireSession+"/compact", http.StatusOK, wireCompaction)
	tt := h.tt
	tt.Frame()
	if !tt.HasText("prompt 001") {
		t.Fatalf("the second turn is missing: %q", tt.Texts())
	}
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("/compact")
	tt.Frame()
	if err := tt.Click("/compact"); err != nil {
		t.Fatalf("the compact row is not clickable: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for h.fake.postHits("/compact") == 0 {
		tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("the compact endpoint was never called")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// The durable completion event lands after both turns; its marker must
	// render below the latest prompt, not between the two turns.
	h.fake.publish(`{"id":"evt_0192f3a0-7b1c-7d2e-8f3a-123456789abc","created":10,` +
		`"type":"session.compacted","sessionID":"` + wireSession + `","data":{` +
		`"compactionID":"cmp_0192f3a0-7b1c-7d2e-8f3a-123456789abc","agent":"compaction",` +
		`"trigger":"manual","summary":"summary","firstKeptMessageID":"msg_wire_u001",` +
		`"summarizedThroughMessageID":"msg_wire_000","beforeTokens":100,"afterTokens":20},` +
		`"durable":{"aggregateID":"` + wireSession + `","seq":101,"version":1}}`)
	deadline = time.Now().Add(5 * time.Second)
	for !tt.HasText("Context compressed") {
		tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("the completed compaction marker never appeared: %q", tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
	notice, ok := tt.Find("Context compressed")
	if !ok {
		t.Fatal("the completed compaction marker has no bounds")
	}
	latest, ok := tt.Find("prompt 001")
	if !ok {
		t.Fatal("the latest prompt has no bounds")
	}
	if notice.Y <= latest.Y {
		t.Errorf("compaction marker y = %.1f, want below the latest prompt y = %.1f", notice.Y, latest.Y)
	}
}

// Switching agent via /plan and back via /build PATCHes the open session's
// agent (sticky server-side, as in OpenCode), clears only the draft word,
// never posts a prompt by itself, and shows no current-agent chip.
func TestShellSlashPlanAndBuildSwitchSessionAgentWithoutSending(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("/plan")
	tt.Frame()
	if !tt.HasText("/plan") {
		t.Fatalf("the /plan command row is missing: %q", tt.Texts())
	}
	if err := tt.Click("/plan"); err != nil {
		t.Fatalf("the /plan command row is not clickable: %v", err)
	}
	tt.Frame()
	awaitSettings(t, tt, func() bool {
		for _, body := range h.fake.postBodies("/" + wireSession) {
			if strings.Contains(body, `"agent":"plan"`) {
				return true
			}
		}
		return false
	}, "the /plan session agent PATCH")

	if got := h.fake.postHits("/prompt"); got != 0 {
		t.Fatalf("/plan posted a prompt: %d", got)
	}
	if got := h.d.composer.prompt(); got != "" {
		t.Errorf("draft after /plan = %q, want cleared", got)
	}

	tt.Type("/build")
	tt.Frame()
	if err := tt.Click("/build"); err != nil {
		t.Fatalf("the /build command row is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		for _, body := range h.fake.postBodies("/" + wireSession) {
			if strings.Contains(body, `"agent":"build"`) {
				return true
			}
		}
		return false
	}, "the /build session agent PATCH")
	if h.fake.postHits("/prompt") != 0 {
		t.Errorf("/build posted a prompt")
	}
	for _, info := range tt.AccessAll() {
		if strings.HasPrefix(info.Name, "Agent:") {
			t.Errorf("composer shows a current-agent label after switching: %q", info.Name)
		}
	}
}

// A fresh draft defaults to Build even when defaultAgent=plan is configured;
// /plan on a draft sets its agent for the first prompt without sending.
func TestShellDraftSlashPlanOverridesDefaultBuildOnlyOnPick(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK,
		`{"revision":"cfg_0192f3a0-7b1c-7d2e-8f3a-123456789abc","scope":"global","sources":[],"diagnostics":[],
		"values":{"defaultAgent":"plan"},"updated":1}`)
	h.d.mu.Lock()
	h.d.activeSessionID = ""
	h.d.mu.Unlock()
	h.d.wireComposerSources()
	h.d.startDraft(wireWorkspace)
	tt := h.tt
	tt.Frame()
	awaitSettings(t, tt, func() bool { return h.d.draftWorkspace == wireWorkspace }, "draft to open")
	if got := h.d.liveAgent(); got != "build" {
		t.Fatalf("fresh draft liveAgent = %q, want build ignoring defaultAgent=plan", got)
	}
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the draft composer: %v", err)
	}
	tt.Type("/pl")
	tt.Frame()
	if tt.HasText("AGENTS") {
		t.Fatalf("slash panel still shows AGENTS section: %q", tt.Texts())
	}
	if err := tt.Click("/plan"); err != nil {
		t.Fatalf("/plan command row is not clickable: %v", err)
	}
	tt.Frame()
	if got := h.d.liveAgent(); got != "plan" {
		t.Errorf("after /plan draft liveAgent = %q, want plan", got)
	}
	if got := h.d.composer.prompt(); got != "" {
		t.Errorf("draft text after /plan = %q, want cleared", got)
	}
	if h.fake.postHits("/prompt") != 0 {
		t.Errorf("draft /plan posted a prompt")
	}
	// Opening a new draft again returns to Build — Plan is not a workspace
	// default and is never remembered across new drafts.
	h.d.discardDraft(wireWorkspace)
	h.d.startDraft(wireWorkspace)
	tt.Frame()
	if got := h.d.liveAgent(); got != "build" {
		t.Errorf("next fresh draft liveAgent = %q, want build", got)
	}
}
