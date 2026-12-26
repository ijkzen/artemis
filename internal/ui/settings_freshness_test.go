// The feed-driven freshness tests: an MCP status event refetches the open
// page, an external config change refetches the Agents page's defaults
// card, and a server restart clears the shell's volatile flags and toasts
// its notice.

package ui

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// TestMCPSettingsRefetchesOnStatusEvent proves a background MCP status
// change — a crash, a reconnect — refetches the open page: the listing
// drops the failed row without a manual refresh, and the page keeps its
// place.
func TestMCPSettingsRefetchesOnStatusEvent(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openMCPSettings(t, h)
	if !tt.HasText("Connection failed") {
		t.Fatalf("the failed row never showed: %q", tt.Texts())
	}
	before := h.fake.getHits(mcpPath())

	// The page refetches on the next feed event and renders the recovered
	// server.
	h.fake.setRoute("GET", mcpPath(), http.StatusOK, `{"servers":[
		{"name":"filesystem","source":"global","state":"ready","toolCount":2,"tools":[],
		 "command":["npx","-y","filesystem-mcp"]}]}`)
	h.fake.publish(wireEnvelope("mcp.status", "", `{"server":"broken","workspaceID":"`+wireWorkspace+`","state":"ready","toolCount":2}`))
	awaitSettings(t, tt, func() bool {
		return h.fake.getHits(mcpPath()) > before && !tt.HasText("Connection failed")
	}, "the open page to refetch on the status event")
}

// TestAgentsDefaultsRefetchOnExternalChange proves an external config change
// — another client's edit — refetches the open Agents page's defaults card:
// the default model picker names the new default without a manual refresh.
// The card fetched against an older revision is what the comparison keys
// off, and the refetch it starts settles instead of looping.
func TestAgentsDefaultsRefetchOnExternalChange(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openAgentsDefaults(t, h, agentsWireList(),
		"The default agent. Executes tools based on configured permissions.", "", "Build")

	// The feed reports a revision newer than the one the card shows.
	before := h.fake.getHits("/api/v1/config")
	h.fake.setRoute("GET", "/api/v1/config", http.StatusOK,
		defaultsConfigBody("cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "openai/m-alpha", "plan"))
	h.fake.publish(wireEnvelope("config.updated", "", `{"revision":"cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","scope":"global"}`))
	awaitSettings(t, tt, func() bool {
		return h.fake.getHits("/api/v1/config") > before && hasAccessNamePair(tt, "Default model: Alpha Model")
	}, "the open card to refetch on the external change")

	// The refetch settles: the card now shows the feed's revision, so no
	// further fetch leaves over the frames that follow.
	settled := h.fake.getHits("/api/v1/config")
	for i := 0; i < 30; i++ {
		tt.Frame()
	}
	if got := h.fake.getHits("/api/v1/config"); got != settled {
		t.Errorf("the card kept refetching a revision it already shows: %d fetches became %d", settled, got)
	}
}

// TestAgentsDefaultsALateReadNeverRollsAPickBack proves a config read that
// left before a defaults write settled never rolls the shown choice back:
// its answer is held until the write has returned, and once it lands the
// trigger still names the pick — not the stale answer — while the read that
// postdates the write is itself held, and that read's landing applies.
func TestAgentsDefaultsALateReadNeverRollsAPickBack(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute(http.MethodPatch, "/api/v1/config", http.StatusOK,
		defaultsConfigBody("cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "openai/m-beta", "plan"))
	tt := openAgentsDefaults(t, h, pairSettingsAgentsJSON("", ""), "Build pair row description",
		"openai/m-alpha", "plan")

	// From here a read parks: the first until firstRelease and then answers
	// the stale Alpha Model — what the server held before the write — the
	// next until nextRelease. Any later read answers Beta Model at once.
	firstArrived, nextArrived := make(chan struct{}, 1), make(chan struct{}, 1)
	firstRelease, nextRelease := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	reads := 0
	h.fake.setRouteFunc(http.MethodGet, "/api/v1/config", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		reads++
		n := reads
		mu.Unlock()
		switch n {
		case 1:
			firstArrived <- struct{}{}
			<-firstRelease
			writeRawJSON(w, http.StatusOK, defaultsConfigBody("cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "openai/m-alpha", "plan"))
			return
		case 2:
			nextArrived <- struct{}{}
			<-nextRelease
		}
		writeRawJSON(w, http.StatusOK, defaultsConfigBody("cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "openai/m-beta", "plan"))
	})

	// The feed moves the revision, so the card reads — and that read hangs.
	// Frames keep coming while it is awaited: the card reads during a build.
	h.fake.publish(wireEnvelope("config.updated", "", `{"revision":"cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","scope":"global"}`))
	awaitSignal(t, tt, firstArrived, "the card to read the new revision")

	// The pick lands while that read is out: the trigger names Beta Model at
	// once, and the write returns — owing one follow-up read.
	clickAccessNamePair(t, tt, "Default model: Alpha Model")
	overlaySettle(tt)
	overlaySettle(tt)
	clickAccessNamePair(t, tt, "Beta Model")
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	awaitSettings(t, tt, func() bool { return tt.HasText("Defaults saved") }, "the write to return")

	// The stale answer lands: it must not apply. The follow-up read hangs
	// in turn, so nothing else can correct the trigger while this is checked.
	close(firstRelease)
	awaitSignal(t, tt, nextArrived, "the settled write to order its follow-up read")
	for i := 0; i < 5; i++ {
		tt.Frame()
		_, beta := accessInfoNamed(tt, "Default model: Beta Model")
		_, alpha := accessInfoNamed(tt, "Default model: Alpha Model")
		if !beta || alpha {
			t.Fatalf("the read that left before the write rolled the pick back: %q", tt.Texts())
		}
	}

	// The read that postdates the write applies, and the card settles.
	close(nextRelease)
	awaitSettings(t, tt, func() bool {
		fetching := true
		h.d.onMain(func() {
			h.d.mu.Lock()
			defer h.d.mu.Unlock()
			fetching = h.d.configDefaultsFetching
		})
		_, beta := accessInfoNamed(tt, "Default model: Beta Model")
		return !fetching && beta
	}, "the follow-up read to land")
	mu.Lock()
	got := reads
	mu.Unlock()
	if got != 2 {
		t.Errorf("the card read the config %d times, want the parked read and its follow-up", got)
	}
}

// awaitSignal renders frames until sig fires, so the shell keeps building —
// and so keeps issuing requests — while the test waits on the fake.
func awaitSignal(t *testing.T, tt *ui.Tester, sig <-chan struct{}, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case <-sig:
			return
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s: %q", what, tt.Texts())
		}
		tt.Frame()
	}
}

// TestShellRestartNotice proves a server restart the feed reports toasts
// its notice once for the server the user is on, and clears the volatile
// flags the restart killed — an in-flight compaction request dies with the
// process.
func TestShellRestartNotice(t *testing.T) {
	h := newDesktopHarness(t)
	h.d.mu.Lock()
	h.d.compacting = map[string]bool{"ses_dead": true}
	h.d.mu.Unlock()

	h.fake.publish(wireEnvelope("server.restarted", "", `{}`))
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.tt.Frame()
		if h.tt.HasText("The server restarted") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the restart notice never showed: %q", h.tt.Texts())
		}
	}
	h.d.mu.Lock()
	dead := len(h.d.compacting) != 0
	h.d.mu.Unlock()
	if dead {
		t.Errorf("the restart left the dead compaction's flag behind")
	}
}
