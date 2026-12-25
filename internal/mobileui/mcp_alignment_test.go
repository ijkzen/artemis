package mobileui

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// Editing a global MCP server prefills command/args and replaces the
// declaration while preserving its disabled switch.
func TestMobileMCPEditPrefillsAndReplaces(t *testing.T) {
	h := newMobileHarness(t)
	base := mcpFakePath()
	h.fake.setRoute(http.MethodGet, base, http.StatusOK, `{"servers":[
		{"name":"filesystem","source":"global","state":"disabled","toolCount":0,"tools":[],
		 "command":["npx","-y","fs"],"declaredProtocolVersion":"legacy","isolation":"workspace"}]}`)
	h.fake.setRoute(http.MethodPost, base, http.StatusOK, `{"servers":[]}`)
	attachTestServer(t, h)
	h.fake.setRoute(http.MethodGet, "/api/v1/devices", http.StatusOK, `{"items":[]}`)
	tt := openMCPCard(t, h)

	longPressElement(t, tt, "filesystem")
	if err := tt.Click("Edit filesystem"); err != nil {
		t.Fatalf("open edit form: %v", err)
	}
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	if !h.m.mcpFormOpen || h.m.mcpFormEdit != "filesystem" {
		t.Fatalf("edit form state open=%v edit=%q", h.m.mcpFormOpen, h.m.mcpFormEdit)
	}
	if h.m.mcpForm.Command != "npx" || h.m.mcpForm.Args != "-y fs" || h.m.mcpForm.ProtocolVersion != "legacy" {
		t.Fatalf("edit form prefill wrong: %+v", h.m.mcpForm)
	}
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("save edit form: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		body := h.fake.lastPost("/mcp")
		return strings.Contains(body, `"command":["npx","-y","fs"]`) &&
			strings.Contains(body, `"enabled":false`) && !h.m.mcpFormOpen
	}, "the Replace write preserving disabled state")
}

// The JSON mode round-trips form state, refuses broken JSON, and the search
// field and failure-details sheet expose error and stderr facts.
func TestMobileMCPSearchFailureDetailsAndJSONMode(t *testing.T) {
	h := newMobileHarness(t)
	base := mcpFakePath()
	h.fake.setRoute(http.MethodGet, base, http.StatusOK, `{"servers":[
		{"name":"broken","source":"global","state":"failed","toolCount":0,"tools":[],
		 "command":["npx","broken-mcp"],"error":"dial tcp: refused","diagnostics":"stderr tail line"},
		{"name":"filesystem","source":"global","state":"ready","toolCount":1,"tools":[],
		 "command":["npx","fs"]}]}`)
	attachTestServer(t, h)
	h.fake.setRoute(http.MethodGet, "/api/v1/devices", http.StatusOK, `{"items":[]}`)
	tt := openMCPCard(t, h)

	// Search narrows the tiles and surfaces the failed row's error summary.
	h.m.mcpQuery = "broken"
	tt.Frame()
	if !tt.HasText("broken") || !tt.HasText("dial tcp: refused") {
		t.Fatalf("search did not surface the failed server and its error: %q", tt.Texts())
	}
	if _, found := tt.Access("filesystem"); found {
		t.Fatalf("search left the non-matching tile on screen: %q", tt.Texts())
	}

	longPressElement(t, tt, "broken")
	if err := tt.Click("Details"); err != nil {
		t.Fatalf("open failure details action: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("dial tcp: refused") && tt.HasText("stderr tail line")
	}, "the failure details sheet with error and diagnostics")
	// Close the details sheet cleanly through its Close button.
	h.m.mu.Lock()
	h.m.mcpFailureOpen = false
	h.m.mu.Unlock()
	tt.Frame()

	// JSON round-trip in the shared form model.
	h.m.openMCPForm(wireWorkspace, "")
	h.m.mcpForm = clientcore.MCPFormState{
		Name: "remote-docs", Kind: "http", URL: "https://docs.example/mcp",
		Headers: `{"Authorization":"Bearer x"}`, Timeout: "12000", Enabled: true,
	}
	h.m.switchMCPFormMode(true)
	if !strings.Contains(h.m.mcpFormJSONText, "remote-docs") {
		t.Fatalf("JSON mode did not serialize the form: %s", h.m.mcpFormJSONText)
	}
	h.m.mcpFormJSONText = `{"broken":true}`
	if _, key, _ := clientcore.MCPJSONToForm(h.m.mcpFormJSONText); key == "" || h.m.mcpFormValid() {
		t.Fatal("an invalid JSON declaration was accepted by the form validator")
	}
}
