package mobileui

import (
	"net/http"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
)

// The touch settings' MCP card mirrors the desktop's page: the tiles carry
// the state and the exact target, the menus enable and delete, the add
// sheet writes a declaration, and the removal asks first.

// mcpFakePath is the fake's MCP route for the harness's workspace.
func mcpFakePath() string {
	return "/api/v1/workspaces/" + wireWorkspace + "/mcp"
}

// attachTestServer registers and attaches the harness's server, the same
// fixture the servers card's tests use.
func attachTestServer(t *testing.T, h *mobileHarness) {
	t.Helper()
	const device = "dev_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	const finger = "sha256:0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"
	entry := clientcore.ServerEntry{
		ID: finger, Name: "Build box", Endpoint: "https://build.example.test",
		Pin: finger, DeviceID: device, Link: clientcore.LinkDirect,
	}
	if err := h.m.registry.Put(entry); err != nil {
		t.Fatalf("registry.Put: %v", err)
	}
	if err := h.m.secrets().Put(finger, "device-token"); err != nil {
		t.Fatalf("secrets.Put: %v", err)
	}
	connection := clientkit.ConnectionConfig{
		Endpoint:      "http://artemis.invalid",
		Pin:           [32]byte{0x02},
		Tokens:        clientkit.StaticToken("test-token"),
		Transport:     clientkit.NewHandlerTransport(h.fake),
		ClientVersion: "0.1.0",
	}
	server, err := h.m.core.AttachDevice(finger, connection, deviceIdentityFor(entry, clientkit.KindMobile))
	if err != nil {
		t.Fatalf("AttachDevice: %v", err)
	}
	if err := server.Connection().Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	awaitLive(t, server)
	h.m.setServerName(finger, entry.Name)
}

// openMCPCard switches to the Settings tab, pushes the MCP category, and
// waits for the page's content.
func openMCPCard(t *testing.T, h *mobileHarness) *ui.Tester {
	t.Helper()
	tt := h.tt
	tt.Frame()
	// The Settings tab lives on the bottom bar, a root destination: a
	// pushed page hides it, so the switch starts from the workspace list.
	h.openWorkspacesPage()
	if err := tt.Click("Settings"); err != nil {
		t.Fatalf("switch to settings: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("MCP servers")
	}, "the settings list")
	if err := tt.Click("MCP servers"); err != nil {
		t.Fatalf("open the MCP category: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("The MCP servers this workspace's agent can call.")
	}, "the MCP page")
	return tt
}

// The card lists the workspace's servers; a pending tile shows the exact
// command it would run; the menu approves it with the listing's hash.
func TestMobileMCPApprovesAPendingServer(t *testing.T) {
	h := newMobileHarness(t)
	base := mcpFakePath()
	h.fake.setRoute("GET", base, http.StatusOK, `{"servers":[
		{"name":"context7","source":"project","state":"needs_approval","toolCount":0,"tools":[],
		 "targetHash":"hash-1","command":["npx","-y","context7-mcp"]},
		{"name":"filesystem","source":"global","state":"ready","toolCount":1,"tools":[],
		 "command":["npx","-y","fs"]}]}`)
	h.fake.setRoute("POST", base+"/context7/connect", http.StatusOK, `{"servers":[]}`)
	attachTestServer(t, h)
	h.fake.setRoute("GET", "/api/v1/devices", http.StatusOK, `{"items":[]}`)
	tt := openMCPCard(t, h)

	if !tt.HasText("npx -y context7-mcp") || !tt.HasText("Needs approval") {
		t.Errorf("the pending tile lost its exact target: %q", tt.Texts())
	}
	if !tt.HasText("stdio · npx -y fs") {
		t.Errorf("the ready tile lost its description: %q", tt.Texts())
	}
	longPressElement(t, tt, "context7")
	if err := tt.Click("Enable"); err != nil {
		t.Fatalf("the sheet's Enable is not clickable: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return strings.Contains(h.fake.lastPost("/connect"), `"targetHash":"hash-1"`)
	}, "the approval")
}

// A feed-driven mcp.status event refetches the open card: a background
// reconnect's state change lands without a manual refresh.
func TestMobileMCPRefetchesOnStatusEvent(t *testing.T) {
	h := newMobileHarness(t)
	base := mcpFakePath()
	h.fake.setRoute("GET", base, http.StatusOK, `{"servers":[
		{"name":"filesystem","source":"global","state":"ready","toolCount":1,"tools":[],
		 "command":["npx","-y","fs"]}]}`)
	attachTestServer(t, h)
	h.fake.setRoute("GET", "/api/v1/devices", http.StatusOK, `{"items":[]}`)
	tt := openMCPCard(t, h)
	before := h.fake.getHits(base)

	h.fake.setRoute("GET", base, http.StatusOK, `{"servers":[
		{"name":"filesystem","source":"global","state":"failed","toolCount":0,"tools":[],
		 "command":["npx","-y","fs"],"error":"dial tcp: connection refused"},
		{"name":"docs","source":"global","state":"ready","toolCount":1,"tools":[],
		 "url":"https://docs.example.test/mcp"}]}`)
	h.fake.publish(wireTransientEnvelope("mcp.status", "",
		`{"server":"filesystem","workspaceID":"`+wireWorkspace+`","state":"failed","toolCount":0}`))
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return h.fake.getHits(base) > before && tt.HasText("docs") && tt.HasText("http · https://docs.example.test/mcp")
	}, "the open card to refetch on the status event")
}

// The tile menu's Resources dialog lists the server's resources, and a read
// renders the text inline.
func TestMobileMCPResourcesDialog(t *testing.T) {
	h := newMobileHarness(t)
	base := mcpFakePath()
	h.fake.setRoute("GET", base, http.StatusOK, `{"servers":[
		{"name":"filesystem","source":"global","state":"ready","toolCount":1,"tools":[],
		 "command":["npx","-y","fs"]}]}`)
	h.fake.setRoute("GET", base+"/filesystem/resources", http.StatusOK, `{"items":[
		{"uri":"file:///docs","name":"docs","description":"Project docs","mimeType":"text/markdown"}]}`)
	h.fake.setRoute("POST", base+"/filesystem/resources/read", http.StatusOK,
		`{"contents":[{"uri":"file:///docs","mimeType":"text/markdown","text":"# docs body"}]}`)
	attachTestServer(t, h)
	h.fake.setRoute("GET", "/api/v1/devices", http.StatusOK, `{"items":[]}`)
	tt := openMCPCard(t, h)

	longPressElement(t, tt, "filesystem")
	if err := tt.Click("Resources"); err != nil {
		t.Fatalf("the sheet's Resources item is not clickable: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("file:///docs")
	}, "the resources listing")
	if err := tt.Click("Read"); err != nil {
		t.Fatalf("the read action is not clickable: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("# docs body")
	}, "the read")
}

// A global tile's menu deletes through the confirmation sheet.
func TestMobileMCPDeletesWithConfirmation(t *testing.T) {
	h := newMobileHarness(t)
	base := mcpFakePath()
	h.fake.setRoute("GET", base, http.StatusOK, `{"servers":[
		{"name":"filesystem","source":"global","state":"ready","toolCount":1,"tools":[],
		 "command":["npx","-y","fs"]}]}`)
	h.fake.setRoute("DELETE", base+"/filesystem", http.StatusNoContent, "")
	attachTestServer(t, h)
	h.fake.setRoute("GET", "/api/v1/devices", http.StatusOK, `{"items":[]}`)
	tt := openMCPCard(t, h)

	longPressElement(t, tt, "filesystem")
	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("the sheet's Delete is not clickable: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText(`Delete MCP server "filesystem"?`)
	}, "the removal sheet")
	if h.fake.postHits("/filesystem") != 0 {
		t.Fatalf("the menu's delete fired before the confirmation")
	}
	if err := tt.Click("Delete server"); err != nil {
		t.Fatalf("confirm delete: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return h.fake.postHits("/filesystem") > 0
	}, "the delete")
}

// The add sheet writes a global declaration from its fields.
func TestMobileMCPAddsAServer(t *testing.T) {
	h := newMobileHarness(t)
	base := mcpFakePath()
	h.fake.setRoute("GET", base, http.StatusOK, `{"servers":[]}`)
	h.fake.setRoute("POST", base, http.StatusOK, `{"servers":[]}`)
	attachTestServer(t, h)
	h.fake.setRoute("GET", "/api/v1/devices", http.StatusOK, `{"items":[]}`)
	tt := openMCPCard(t, h)

	if !tt.HasText("No MCP servers yet") {
		t.Errorf("the empty card lost its state: %q", tt.Texts())
	}
	if err := tt.Click("New MCP server"); err != nil {
		t.Fatalf("the card's menu is not clickable: %v", err)
	}
	tt.Frame()
	if err := tt.Click("New"); err != nil {
		t.Fatalf("New is not clickable: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("Name") && tt.HasText("HTTP")
	}, "the add sheet")
	overlaySettle(tt)
	clickMobileField(t, tt, "Name")
	tt.Type("memory")
	clickMobileField(t, tt, "Command")
	tt.Type("npx")
	clickMobileField(t, tt, "Arguments (space separated)")
	tt.Type("-y mem")
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("the sheet's save is not clickable: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return strings.Contains(h.fake.lastPost("/mcp"), `"command":["npx","-y","mem"]`)
	}, "the declaration")
}
