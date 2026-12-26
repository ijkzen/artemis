package mobileui

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/ijkzen/artemis/internal/clientkit"
)

const (
	pulledWorkspace = "ws_0192f3a2-7b1c-7d2e-8f3a-123456789abc"
	pulledSessionID = "ses_0192f3a2-7b1c-7d2e-8f3a-123456789abc"
)

// pullTestDriver simulates MyGo's PullToRefresh trigger contract on the UI
// thread without touching MyGo's package-global refreshPainter. A test queues
// a pull with requests[key]++; the next view build sets s.Refreshing = true and
// returns true once, exactly as MyGo's finger release does (ui/touch.go).
type pullTestDriver struct {
	requests   map[string]int
	bound      map[string]int
	refreshing map[string]bool
}

func installTestPullBinder(m *Mobile) *pullTestDriver {
	d := &pullTestDriver{
		requests:   map[string]int{},
		bound:      map[string]int{},
		refreshing: map[string]bool{},
	}
	m.bindPullRefresh = d.bind
	return d
}

func (d *pullTestDriver) bind(key string, _ ui.Element, s *ui.RefreshState) bool {
	d.bound[key]++
	d.refreshing[key] = s.Refreshing
	if d.requests[key] > 0 && !s.Refreshing {
		d.requests[key]--
		s.Refreshing = true
		d.refreshing[key] = true
		return true
	}
	return false
}

func (d *pullTestDriver) isRefreshing(m *Mobile, key string) bool {
	m.viewMu.Lock()
	defer m.viewMu.Unlock()
	return d.refreshing[key]
}

// pullAndSettle drives a full pull through the rendered view and waits until
// the async refresh has cleared s.Refreshing in a rebuilt frame.
func pullAndSettle(t *testing.T, m *Mobile, d *pullTestDriver, key string, tt *ui.Tester) {
	t.Helper()
	d.requests[key]++
	tt.Frame()
	deadline := time.Now().Add(10 * time.Second)
	for d.isRefreshing(m, key) {
		if time.Now().After(deadline) {
			t.Fatalf("pull-to-refresh %q never retracted its indicator", key)
		}
		time.Sleep(5 * time.Millisecond)
		tt.Frame()
	}
	tt.Frame()
}

// TestMobileSessionListPullRefreshLoadsAndAppliesSummaries protects pull-to-
// refresh on a project's session list: pulling fires the session refresh only,
// holds the indicator while the fetch is still in flight without blocking
// frames, and retracts it once the new summary rows are applied and painted.
func TestMobileSessionListPullRefreshLoadsAndAppliesSummaries(t *testing.T) {
	h := newMobileHarness(t)
	openProjectSessionList(t, h)

	const refreshed = `{"items":[
	  {"id":"` + pulledSessionID + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	   "title":"Pulled session","status":"idle","depth":0,"created":5,"updated":1000},
	  {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	   "title":"Wire test","status":"busy","depth":0,"created":5,"updated":900}
	]}`
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var gateMu sync.Mutex
	gate := true
	h.fake.setRouteFunc(http.MethodGet, "/api/v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		gateMu.Lock()
		hold := gate
		gateMu.Unlock()
		if hold {
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		writeRawJSON(w, http.StatusOK, refreshed)
	})

	m, d := h.m, h.pull
	d.requests[pullTargetSessions]++
	h.tt.Frame()

	m.viewMu.Lock()
	sessionRefreshing := m.sessionsRefresh.Refreshing
	workspaceRefreshing := m.workspacesRefresh.Refreshing
	m.viewMu.Unlock()
	if !sessionRefreshing {
		t.Fatal("pull on the session list did not raise its refresh indicator")
	}
	if workspaceRefreshing {
		t.Fatal("pull on the session list also raised the project list's indicator")
	}

	// The fetch runs off the UI thread and keeps the indicator spinning while
	// the server has not answered yet.
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("session list pull never requested /api/v1/sessions")
	}
	h.tt.Frame()
	if !d.isRefreshing(m, pullTargetSessions) || h.tt.HasText("Pulled session") {
		t.Fatal("session list finished refreshing before the server responded")
	}

	gateMu.Lock()
	gate = false
	gateMu.Unlock()
	close(release)

	deadline := time.Now().Add(10 * time.Second)
	for d.isRefreshing(m, pullTargetSessions) {
		if time.Now().After(deadline) {
			t.Fatal("session indicator never retracted after the fetch landed")
		}
		time.Sleep(5 * time.Millisecond)
		h.tt.Frame()
	}
	h.tt.Frame()
	if !h.tt.HasText("Pulled session") {
		t.Fatalf("refreshed session row never painted: %q", h.tt.Texts())
	}
}

// TestMobileWorkspacesPullRefreshLoadsAndAppliesProjects protects the same
// contract on the Sessions tab's project list: the server workspace list is
// re-read and the new project row renders when the indicator retracts.
func TestMobileWorkspacesPullRefreshLoadsAndAppliesProjects(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()

	h.fake.setRoute("GET", "/api/v1/workspaces", 200, `{"items":[
	  {"id":"`+wireWorkspace+`","root":"/repo","name":"repo","revision":1,"created":5},
	  {"id":"`+pulledWorkspace+`","root":"/pulled","name":"Pulled project","revision":1,"created":6}
	]}`)

	pullAndSettle(t, h.m, h.pull, pullTargetWorkspaces, h.tt)
	if h.m.workspacesRefresh.Refreshing {
		t.Fatal("project pull-to-refresh indicator never retracted")
	}
	if !h.tt.HasText("Pulled project") {
		t.Fatalf("refreshed project row never painted: %q", h.tt.Texts())
	}
}

// TestMobilePullRefreshOfflineReconnectsAndSyncs protects the offline branch
// of pull-to-refresh: pulling a suspended list immediately resumes the
// connection, waits for its full sync, renders the newly arrived data, and
// clears the indicator without manual reconnection steps.
func TestMobilePullRefreshOfflineReconnectsAndSyncs(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()

	h.server.Connection().Suspend()
	deadline := time.Now().Add(5 * time.Second)
	for h.server.State() != clientkit.StateSuspended {
		if time.Now().After(deadline) {
			t.Fatalf("connection never parked in suspended state: %s", h.server.State())
		}
		time.Sleep(5 * time.Millisecond)
	}

	h.fake.setRoute("GET", "/api/v1/workspaces", 200, `{"items":[
	  {"id":"`+wireWorkspace+`","root":"/repo","name":"repo","revision":1,"created":5},
	  {"id":"`+pulledWorkspace+`","root":"/pulled","name":"Reconnected project","revision":1,"created":6}
	]}`)

	pullAndSettle(t, h.m, h.pull, pullTargetWorkspaces, h.tt)
	if h.server.State() != clientkit.StateLive {
		t.Fatalf("server did not return to live after pull reconnect: %s", h.server.State())
	}
	if !h.tt.HasText("Reconnected project") {
		t.Fatalf("project synced by the reconnect never painted: %q", h.tt.Texts())
	}
}

// TestMobilePullRefreshCancelledContextStillRetractsIndicator protects
// cleanup on every exit path: a cancelled refresh always retracts the
// indicator instead of leaving it stuck on screen.
func TestMobilePullRefreshCancelledContextStillRetractsIndicator(t *testing.T) {
	h := newMobileHarness(t)
	h.server.Connection().Suspend()
	deadline := time.Now().Add(5 * time.Second)
	for h.server.State() != clientkit.StateSuspended {
		if time.Now().After(deadline) {
			t.Fatalf("connection never parked in suspended state: %s", h.server.State())
		}
		time.Sleep(5 * time.Millisecond)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	st := ui.RefreshState{Refreshing: true}
	h.m.runPullRefresh(ctx, h.server, &st)
	if st.Refreshing {
		t.Fatal("cancelled pull-to-refresh left the indicator spinning")
	}
}

// TestMobileDefaultPullBinderUsesMyGoNativePullToRefresh guards the production
// branch (nil bindPullRefresh): it delegates to MyGo's Element.PullToRefresh
// and honors the RefreshState hold contract. Deliberately NOT parallel: MyGo
// v0.11.1 writes its package-global refreshPainter on every PullToRefresh call,
// so linking it here while all t.Parallel tests are paused leaves only safe
// reads once the parallel tests run (those inject their per-instance binder).
func TestMobileDefaultPullBinderUsesMyGoNativePullToRefresh(t *testing.T) {
	m := &Mobile{} // nil bindPullRefresh = production default
	var st ui.RefreshState
	tt := ui.NewTester(func(c *ui.Context) {
		scroll := ui.Scroll(c).Fill()
		if m.pullToRefresh(pullTargetSessions, scroll, &st) {
			st.Refreshing = true
		}
		scroll.Children(func() { ui.Text(c, "row") })
	}, 200, 200)
	tt.Frame()
	st.Refreshing = true
	tt.Frame()
	if !st.Refreshing {
		t.Fatal("MyGo native pull-to-refresh did not hold the refreshing state")
	}
	st.Refreshing = false
	tt.Frame()
}
