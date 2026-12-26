package mobileui

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// The Agents page's defaults card on the phone: the default agent and the
// default model a new session resolves through are picked, never typed; the
// select offers the agents a new session may start on; one pick is one PATCH;
// an external config change refetches the open card, and a read that predates
// a write never rolls the pick back.

const mobileDefaultsAutoModel = "Automatic (newest available model)"

// mobileDefaultsAgentsJSON lists Build and Plan as primary profiles, General
// as a subagent, and a disabled primary: only the first two may start a
// session.
func mobileDefaultsAgentsJSON() string {
	return `{"items":[
		{"id":"build","name":"Build","description":"Mobile defaults build","prompt":"You are Artemis.","mode":"primary",
		 "builtin":true,"scope":"global","source":"builtin","enabled":true,
		 "effectiveTools":["read"],"allTools":true,"toolAccess":{"read":"allow"}},
		{"id":"plan","name":"Plan","description":"Mobile defaults plan","prompt":"Plan first.","mode":"primary",
		 "builtin":true,"scope":"global","source":"builtin","enabled":true,
		 "effectiveTools":["read"],"allTools":true,"toolAccess":{"read":"allow"}},
		{"id":"general","name":"General","description":"Mobile defaults general","prompt":"Work.","mode":"subagent",
		 "builtin":true,"scope":"global","source":"builtin","enabled":true,
		 "effectiveTools":["read"],"allTools":false,"toolAccess":{"read":"allow"}},
		{"id":"broken","name":"broken","description":"A disabled primary","prompt":"Off.","mode":"primary",
		 "builtin":false,"scope":"global","source":"file","path":"/agents/broken.md","enabled":false,
		 "tools":[],"effectiveTools":[],"allTools":false,"toolAccess":{}}]}`
}

// mobileDefaultsConfigBody is the fake's redacted config for the card; an
// empty model is omitted, as the server's resolution omits an unset one.
func mobileDefaultsConfigBody(revision, model, defaultAgent string) string {
	values := `"defaultAgent":"` + defaultAgent + `"`
	if model != "" {
		values = `"model":"` + model + `",` + values
	}
	return `{"revision":"` + revision + `","scope":"global","sources":[],"diagnostics":[],"values":{` + values + `},"updated":1}`
}

func mobileAccessInfo(tt *ui.Tester, role ui.Role, name string) (ui.AccessInfo, bool) {
	for _, info := range tt.AccessAll() {
		if info.Role == role && info.Name == name {
			return info, true
		}
	}
	return ui.AccessInfo{}, false
}

func awaitMobileConfigPatches(t *testing.T, h *mobileHarness, tt *ui.Tester, count int) []string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got := h.fake.postHits("/config"); got >= count {
			h.fake.mu.Lock()
			bodies := append([]string(nil), h.fake.posts["/config"]...)
			h.fake.mu.Unlock()
			return bodies
		}
		tt.Frame()
		tt.Advance(20 * time.Millisecond)
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the defaults card sent %d PATCHes, want %d", h.fake.postHits("/config"), count)
	return nil
}

// Invariant: the default agent is a 44-DIP select over the enabled primary
// profiles — never a subagent or a disabled profile — with no text field to
// type an ID into; one pick is one PATCH carrying the picked ID, and the
// trigger shows the pick at once.
func TestMobileAgentsDefaultAgentIsPickedFromThePrimaryProfiles(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setRoute(http.MethodGet, "/api/v1/workspaces/"+wireWorkspace+"/agents", http.StatusOK, mobileDefaultsAgentsJSON())
	h.m.mu.Lock()
	h.m.models = mobilePairModels()
	h.m.mu.Unlock()
	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK,
		mobileDefaultsConfigBody("cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "", "build"))
	h.fake.setRoute(http.MethodPatch, "/api/v1/config", http.StatusOK,
		mobileDefaultsConfigBody("cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "", "plan"))
	loadMobileConfigDefaults(t, h)

	tt := openSettingsList(t, h)
	if err := tt.Click("Agents"); err != nil {
		t.Fatalf("open mobile Agents settings: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		_, ok := mobileAccessInfo(tt, ui.RoleMenuButton, "Default agent: Build")
		return ok
	}, "the defaults card showing the server's default agent")

	for _, name := range []string{"Default agent", "Default model"} {
		if _, ok := tt.AccessByRole(ui.RoleTextField, name); ok {
			t.Errorf("the defaults card still takes %q as typed text: %q", name, tt.Texts())
		}
	}
	trigger, _ := mobileAccessInfo(tt, ui.RoleMenuButton, "Default agent: Build")
	if trigger.Bounds.H < 44 {
		t.Errorf("the default agent trigger is %.1f high, want the 44-DIP touch target", trigger.Bounds.H)
	}

	mobilePairClickAccess(t, tt, "Default agent: Build")
	for i := 0; i < 6; i++ {
		tt.Advance(100 * time.Millisecond)
		tt.Frame()
	}
	for _, offered := range []string{"Build", "Plan"} {
		if _, ok := tt.AccessByRole(ui.RoleMenuItem, offered); !ok {
			t.Errorf("the default agent select does not offer the primary profile %q: %q", offered, tt.Texts())
		}
	}
	for _, withheld := range []string{"General", "broken"} {
		if _, ok := tt.AccessByRole(ui.RoleMenuItem, withheld); ok {
			t.Errorf("the default agent select offers %q, which a new session cannot start on", withheld)
		}
	}
	if got := h.fake.postHits("/config"); got != 0 {
		t.Fatalf("opening the select wrote config: %d PATCHes", got)
	}

	// The fake's GET answers statically and the completed write refetches at
	// once, so the server's new answer is in place before the pick.
	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK,
		mobileDefaultsConfigBody("cfg_cccccccccccccccccccccccccccccccc", "", "plan"))
	mobilePairClickAccess(t, tt, "Plan")
	bodies := awaitMobileConfigPatches(t, h, tt, 1)
	if len(bodies) != 1 || !strings.Contains(bodies[0], `"defaultAgent":"plan"`) {
		t.Errorf("default agent PATCHes = %q, want one carrying plan", bodies)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		_, ok := mobileAccessInfo(tt, ui.RoleMenuButton, "Default agent: Plan")
		return ok
	}, "the trigger showing the pick")
}

// Invariant: the default model is the shared touch picker — its trigger
// opens the model sheet with a 44-DIP clear row, and choosing the clear row
// patches an empty model.
func TestMobileAgentsDefaultModelPicksThroughTheSheetAndClears(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setRoute(http.MethodGet, "/api/v1/workspaces/"+wireWorkspace+"/agents", http.StatusOK, mobileDefaultsAgentsJSON())
	h.m.mu.Lock()
	h.m.models = mobilePairModels()
	h.m.mu.Unlock()
	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK,
		mobileDefaultsConfigBody("cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "openai/m-alpha", "build"))
	h.fake.setRoute(http.MethodPatch, "/api/v1/config", http.StatusOK,
		mobileDefaultsConfigBody("cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "", "build"))
	loadMobileConfigDefaults(t, h)

	tt := openSettingsList(t, h)
	if err := tt.Click("Agents"); err != nil {
		t.Fatalf("open mobile Agents settings: %v", err)
	}
	// The model picker's trigger is a button, unlike the select's menu button.
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		_, ok := mobileAccessInfo(tt, ui.RoleButton, "Default model: Alpha Model")
		return ok
	}, "the defaults card showing the server's default model")

	mobilePairClickAccess(t, tt, "Default model: Alpha Model")
	settleMobileSheet(tt)
	if _, ok := tt.AccessByRole(ui.RoleDialog, "Default model picker"); !ok {
		t.Fatalf("the default model sheet did not open: %q", tt.Texts())
	}
	clear, ok := mobileAccessInfo(tt, ui.RoleButton, mobileDefaultsAutoModel)
	if !ok {
		clear, ok = tt.Access(mobileDefaultsAutoModel)
	}
	if !ok || clear.Bounds.H < 44 {
		t.Fatalf("the default model sheet's clear row is missing or under 44 DIP: found=%v %+v %q", ok, clear.Bounds, tt.Texts())
	}

	// The fake's GET answers statically and the completed write refetches at
	// once, so the server's new answer is in place before the choice.
	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK,
		mobileDefaultsConfigBody("cfg_cccccccccccccccccccccccccccccccc", "", "build"))
	mobilePairClickAccess(t, tt, mobileDefaultsAutoModel)
	bodies := awaitMobileConfigPatches(t, h, tt, 1)
	if len(bodies) != 1 || !strings.Contains(bodies[0], `"model":""`) {
		t.Errorf("default model PATCHes = %q, want one clearing the model", bodies)
	}
}

// openMobileAgentsDefaults serves the agents listing and a config whose
// default agent is defaultAgent (defaultAgentName its display name), opens
// the Agents page, and waits for its defaults card to show that agent.
func openMobileAgentsDefaults(t *testing.T, h *mobileHarness, defaultAgent, defaultAgentName string) *ui.Tester {
	t.Helper()
	h.fake.setRoute(http.MethodGet, "/api/v1/workspaces/"+wireWorkspace+"/agents", http.StatusOK, mobileDefaultsAgentsJSON())
	h.m.mu.Lock()
	h.m.models = mobilePairModels()
	h.m.mu.Unlock()
	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK,
		mobileDefaultsConfigBody("cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "", defaultAgent))
	loadMobileConfigDefaults(t, h)
	tt := openSettingsList(t, h)
	if err := tt.Click("Agents"); err != nil {
		t.Fatalf("open mobile Agents settings: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		_, ok := mobileAccessInfo(tt, ui.RoleMenuButton, "Default agent: "+defaultAgentName)
		return ok
	}, "the defaults card showing the server's default agent")
	return tt
}

// loadMobileConfigDefaults reads the scripted config into the shell's
// defaults and waits for the read to land. The attach read ran against the
// fake before the test scripted its answer, and a finished read — a failed
// one included — is not repeated on its own.
func loadMobileConfigDefaults(t *testing.T, h *mobileHarness) {
	t.Helper()
	before := h.fake.getHits("/api/v1/config")
	h.m.refreshConfigValues()
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.m.mu.Lock()
		fetching := h.m.configValuesFetching
		h.m.mu.Unlock()
		if h.fake.getHits("/api/v1/config") > before && !fetching {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the scripted config was never read: %d reads before, %d after, fetching=%v",
				before, h.fake.getHits("/api/v1/config"), fetching)
		}
		h.tt.Frame()
		time.Sleep(2 * time.Millisecond)
	}
}

// awaitMobileSignal renders frames until sig fires: the card reads during a
// build, so the shell keeps building while the test waits on the fake.
func awaitMobileSignal(t *testing.T, tt *ui.Tester, sig <-chan struct{}, what string) {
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
		tt.Advance(10 * time.Millisecond)
		tt.Frame()
		time.Sleep(2 * time.Millisecond)
	}
}

// Invariant: an external config change — another client's edit, reported by
// the feed — refetches the open Agents page's defaults card, and the read it
// starts settles: the card then shows the feed's revision, so no further
// read leaves over the frames that follow.
func TestMobileAgentsDefaultsRefetchOnExternalChange(t *testing.T) {
	h := newMobileHarness(t)
	tt := openMobileAgentsDefaults(t, h, "build", "Build")

	before := h.fake.getHits("/api/v1/config")
	h.fake.setRoute(http.MethodGet, "/api/v1/config", http.StatusOK,
		mobileDefaultsConfigBody("cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "", "plan"))
	h.fake.publish(wireTransientEnvelope("config.updated", "",
		`{"revision":"cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","scope":"global"}`))
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		_, ok := mobileAccessInfo(tt, ui.RoleMenuButton, "Default agent: Plan")
		return h.fake.getHits("/api/v1/config") > before && ok
	}, "the open card to refetch on the external change")

	settled := h.fake.getHits("/api/v1/config")
	for i := 0; i < 30; i++ {
		tt.Advance(10 * time.Millisecond)
		tt.Frame()
	}
	if got := h.fake.getHits("/api/v1/config"); got != settled {
		t.Errorf("the card kept reading a revision it already shows: %d reads became %d", settled, got)
	}
}

// Invariant: a config read that left before a defaults write settled never
// rolls the shown choice back — its answer only stamps the revision — and
// the read the write's completion orders is the one that applies.
func TestMobileAgentsDefaultsALateReadNeverRollsAPickBack(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setRoute(http.MethodPatch, "/api/v1/config", http.StatusOK,
		mobileDefaultsConfigBody("cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "", "plan"))
	tt := openMobileAgentsDefaults(t, h, "build", "Build")

	// From here a read parks: the first until firstRelease and then answers
	// the stale Build — what the server held before the write — the next
	// until nextRelease. Any later read answers Plan at once.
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
			writeRawJSON(w, http.StatusOK, mobileDefaultsConfigBody("cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "", "build"))
			return
		case 2:
			nextArrived <- struct{}{}
			<-nextRelease
		}
		writeRawJSON(w, http.StatusOK, mobileDefaultsConfigBody("cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "", "plan"))
	})

	// The feed moves the revision, so the card reads — and that read hangs.
	h.fake.publish(wireTransientEnvelope("config.updated", "",
		`{"revision":"cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","scope":"global"}`))
	awaitMobileSignal(t, tt, firstArrived, "the card to read the new revision")

	// The pick lands while that read is out: the trigger names Plan at once,
	// and the write returns — owing one follow-up read.
	mobilePairClickAccess(t, tt, "Default agent: Build")
	for i := 0; i < 6; i++ {
		tt.Advance(100 * time.Millisecond)
		tt.Frame()
	}
	mobilePairClickAccess(t, tt, "Plan")
	awaitMobile(t, tt, func(tt *ui.Tester) bool { return tt.HasText("Defaults saved") }, "the write to return")

	// The stale answer lands: it must not apply. The follow-up read hangs in
	// turn, so nothing else can correct the trigger while this is checked.
	close(firstRelease)
	awaitMobileSignal(t, tt, nextArrived, "the settled write to order its follow-up read")
	for i := 0; i < 5; i++ {
		tt.Advance(10 * time.Millisecond)
		tt.Frame()
		_, plan := mobileAccessInfo(tt, ui.RoleMenuButton, "Default agent: Plan")
		_, build := mobileAccessInfo(tt, ui.RoleMenuButton, "Default agent: Build")
		if !plan || build {
			t.Fatalf("the read that left before the write rolled the pick back: %q", tt.Texts())
		}
	}

	// The read that postdates the write applies, and the card settles.
	close(nextRelease)
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		h.m.mu.Lock()
		fetching := h.m.configValuesFetching
		h.m.mu.Unlock()
		_, ok := mobileAccessInfo(tt, ui.RoleMenuButton, "Default agent: Plan")
		return !fetching && ok
	}, "the follow-up read to land")
	mu.Lock()
	got := reads
	mu.Unlock()
	if got != 2 {
		t.Errorf("the card read the config %d times, want the parked read and its follow-up", got)
	}
}
