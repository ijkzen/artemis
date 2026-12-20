package mobileui

import (
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// The MCP card's review shots: the settings tab with the card's tiles, the
// add sheet, and the removal confirmation, in both themes.
func TestSnapshotMobileMCPReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	h := newMobileHarness(t)
	base := mcpFakePath()
	h.fake.setRoute("GET", base, http.StatusOK, `{"servers":[
		{"name":"broken","source":"global","state":"failed","toolCount":0,"tools":[],
		 "url":"https://broken.example.test/mcp","error":"dial tcp: connection refused"},
		{"name":"context7","source":"project","state":"needs_approval","toolCount":0,"tools":[],
		 "targetHash":"hash-1","command":["npx","-y","context7-mcp"]},
		{"name":"filesystem","source":"global","state":"ready","toolCount":1,"tools":[],
		 "command":["npx","-y","fs"]}]}`)
	h.fake.setRoute("POST", base, http.StatusOK, `{"servers":[]}`)
	h.fake.setRoute("DELETE", base+"/broken", http.StatusNoContent, "")
	attachTestServer(t, h)
	h.fake.setRoute("GET", "/api/v1/devices", http.StatusOK, `{"items":[]}`)
	tt := openMCPCard(t, h)

	tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-mcp-card-light.png", tt)
	tt.SetDark(true)
	tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-mcp-card-dark.png", tt)
	tt.SetDark(false)
	tt.Frame()

	// The add sheet over the card.
	if err := tt.Click("New MCP server"); err != nil {
		t.Fatalf("the card's menu is not clickable: %v", err)
	}
	tt.Frame()
	if err := tt.Click("New"); err != nil {
		t.Fatalf("New is not clickable: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool { return tt.HasText("Name") }, "the add sheet")
	overlaySettle(tt)
	tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-mcp-add-light.png", tt)
	tt.SetDark(true)
	tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-mcp-add-dark.png", tt)
	tt.SetDark(false)
	tt.Frame()

	// The removal confirmation: the failed tile sorts first, so its menu
	// stays inside the window.
	if err := tt.Click("Cancel"); err != nil {
		t.Fatalf("close the add sheet: %v", err)
	}
	// The closed sheet exits on a spring that keeps its panel over the
	// card for about two seconds.
	tt.Advance(2 * time.Second)
	tt.Frame()
	if err := tt.Click("Edit broken"); err != nil {
		t.Fatalf("the tile's menu is not clickable: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("Delete is not clickable: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText(`Delete MCP server "broken"?`)
	}, "the removal sheet")
	overlaySettle(tt)
	tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-mcp-remove-light.png", tt)
}
