// The feed-driven freshness tests: an MCP status event refetches the open
// page, an external config change refetches the config page, and a server
// restart clears the shell's volatile flags and toasts its notice.

package ui

import (
	"net/http"
	"testing"
	"time"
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

// TestConfigPageRefetchesOnExternalChange proves an external config change —
// another client's edit — refetches the open page: the revision row names
// the new revision without a manual refresh. The page fetched against an
// older revision is what the comparison keys off.
func TestConfigPageRefetchesOnExternalChange(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/config", http.StatusOK,
		`{"revision":"cfg_0192f3a0-7b1c-7d2e-8f3a-123456789abc","scope":"global","sources":[],"diagnostics":[],"values":{},"updated":1}`)
	tt := settingsTester(t, h)
	tt.Frame()
	if err := tt.Click("Config"); err != nil {
		t.Fatalf("the config category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "cfg_0192f3a0")
	}, "the config listing")
	before := h.fake.getHits("/api/v1/config")

	h.fake.setRoute("GET", "/api/v1/config", http.StatusOK,
		`{"revision":"cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","scope":"global","sources":[],"diagnostics":[],"values":{},"updated":2}`)
	h.fake.publish(wireEnvelope("config.updated", "", `{"revision":"cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","scope":"global"}`))
	awaitSettings(t, tt, func() bool {
		return h.fake.getHits("/api/v1/config") > before && textsContain(tt.Texts(), "cfg_bbbb")
	}, "the open page to refetch on the external change")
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
