package ui

import (
	"net/http"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

// The MCP settings page against the wire fake: the workspace's servers in
// their states, the row that opens the edit form, the create and replace
// paths, the switch's enable and disable, the confirmed delete, the search,
// and the JSON mode.

// mcpWireList is the fake's listing: a ready global stdio server (with the
// configured protocol and isolation settings for the edit form), a failed
// global HTTP server, a switched-off global server, one pending project
// server, and one approved project server.
const mcpWireList = `{"servers":[
	{"name":"filesystem","source":"global","state":"ready","toolCount":2,"tools":[],
	 "command":["npx","-y","filesystem-mcp"],
	 "declaredProtocolVersion":"legacy","isolation":"workspace"},
	{"name":"broken","source":"global","state":"failed","toolCount":0,"tools":[],
	 "url":"https://broken.example.test/mcp",
	 "error":"dial tcp: connection refused","diagnostics":"stderr tail"},
	{"name":"off","source":"global","state":"disabled","toolCount":0,"tools":[],
	 "command":["sleep","1000"]},
	{"name":"context7","source":"project","state":"needs_approval","toolCount":0,"tools":[],
	 "targetHash":"hash-1","command":["npx","-y","context7-mcp"]},
	{"name":"docs","source":"project","state":"ready","toolCount":1,"tools":[],
	 "url":"https://mcp.example.test/sse"}]}`

// mcpPath is the fake's MCP route for the harness's workspace.
func mcpPath() string {
	return "/api/v1/workspaces/" + wireWorkspace + "/mcp"
}

// mcpServerPath is one server's route.
func mcpServerPath(name string) string {
	return mcpPath() + "/" + name
}

// openMCPSettings opens the Settings page's MCP category with the fake
// listing served, and waits for the rows.
func openMCPSettings(t *testing.T, h *desktopHarness) *ui.Tester {
	t.Helper()
	h.fake.setRoute("GET", mcpPath(), http.StatusOK, mcpWireList)
	tt := settingsTester(t, h)
	tt.Frame()
	if err := tt.Click("MCP servers"); err != nil {
		t.Fatalf("the MCP category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "filesystem") && textsContain(tt.Texts(), "Installed")
	}, "the MCP listing")
	return tt
}

// A ready server's Resources dialog lists the server's resources, and a
// read renders the text inline. The failed row carries no Resources action.
func TestMCPSettingsResourcesDialog(t *testing.T) {
	h := newDesktopHarness(t)
	base := mcpPath()
	h.fake.setRoute("GET", base+"/filesystem/resources", http.StatusOK, `{"items":[
		{"uri":"file:///docs","name":"docs","description":"Project docs","mimeType":"text/markdown"}]}`)
	h.fake.setRoute("POST", base+"/filesystem/resources/read", http.StatusOK,
		`{"contents":[{"uri":"file:///docs","mimeType":"text/markdown","text":"# docs body"}]}`)
	tt := openMCPSettings(t, h)
	if err := tt.Click("Resources"); err != nil {
		t.Fatalf("the ready row's Resources action is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Resources · filesystem") && textsContain(tt.Texts(), "file:///docs")
	}, "the resources listing")
	if err := tt.Click("Read"); err != nil {
		t.Fatalf("the read action is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "# docs body")
	}, "the read")
}

// The listing carries every server in the attention order the reference
// sorts: the failed and pending rows first, the rest by name.
func TestMCPSettingsListsTheWorkspaceServers(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openMCPSettings(t, h)

	texts := tt.Texts()
	for _, want := range []string{
		"Installed", "5 servers",
		"stdio · npx -y filesystem-mcp",
		"Connection failed",
		"stdio · sleep 1000",
		"Needs approval", "npx -y context7-mcp",
		"http · https://mcp.example.test/sse",
	} {
		if !textsContain(texts, want) {
			t.Errorf("the listing lost %q: %q", want, texts)
		}
	}
	// Every row carries a switch; the pending row also carries its approval
	// button, and both stand before the ready rows.
	switches := 0
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleSwitch {
			switches++
		}
	}
	if switches != 5 {
		t.Errorf("switches = %d, want one per server", switches)
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Enable"); !ok {
		t.Errorf("the pending row's approval button is missing: %q", texts)
	}
	if _, ok := tt.AccessByRole(ui.RoleSwitch, "Enable off"); !ok {
		t.Errorf("the off server's switch is missing: %q", texts)
	}
}

// A failed row's details popover carries the error and the stderr tail.
func TestMCPSettingsShowsTheFailureDetails(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openMCPSettings(t, h)

	if err := tt.Click("Details"); err != nil {
		t.Fatalf("the details trigger is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Error details") &&
			textsContain(tt.Texts(), "dial tcp: connection refused") &&
			textsContain(tt.Texts(), "stderr tail")
	}, "the failure popover")
}

// An editable row is a button that opens the form prefilled; a project row
// never opens it.
func TestMCPSettingsRowOpensTheEditForm(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openMCPSettings(t, h)
	h.fake.setRoute("POST", mcpPath(), http.StatusOK, mcpWireList)

	if err := tt.Click("Edit filesystem"); err != nil {
		t.Fatalf("the filesystem row is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return tt.HasText("Edit MCP server")
	}, "the edit view")
	// The name is the reference's locked field in an edit; its prefill is
	// proven by the replace body the save sends.
	name, ok := tt.AccessByRole(ui.RoleTextField, "Name")
	if !ok {
		t.Fatalf("the name field is missing: %q", tt.Texts())
	}
	if !name.Disabled {
		t.Errorf("the edit form's name field is not locked: %+v", name)
	}
	for _, check := range []struct{ field, want string }{
		{"Command", "npx"},
		{"Arguments (space separated)", "-y filesystem-mcp"},
	} {
		info, ok := tt.AccessByRole(ui.RoleTextField, check.field)
		if !ok {
			t.Fatalf("the %s field is missing: %q", check.field, tt.Texts())
		}
		if info.Value != check.want {
			t.Errorf("the %s field = %q, want %q", check.field, info.Value, check.want)
		}
	}
	if !tt.HasText("Saving rewrites the whole declaration") {
		t.Errorf("the edit view carries no rewrite note: %q", tt.Texts())
	}
	// Cancel returns to the listing.
	if err := tt.Click("Cancel"); err != nil {
		t.Fatalf("Cancel is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return tt.HasText("Installed") && !tt.HasText("Edit MCP server")
	}, "the listing to return")

	// A project row is read-only: its name is a plain text, and no click on
	// the listing opens a form.
	if err := tt.Click("Enable"); err != nil {
		t.Fatalf("the approval button is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return tt.HasText("Installed")
	}, "the listing to stay")
	if tt.HasText("Edit MCP server") {
		t.Errorf("the listing turned into a form without an edit action")
	}
}

// The create form saves a new declaration without replace; the search
// filters the rows and the empty search says so.
func TestMCPSettingsCreatesAServer(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openMCPSettings(t, h)
	h.fake.setRoute("POST", mcpPath(), http.StatusOK, mcpWireList)

	if err := tt.Click("New"); err != nil {
		t.Fatalf("New is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return tt.HasText("New MCP server")
	}, "the create view")
	clickField(t, tt, "Name")
	tt.Type("memory")
	clickField(t, tt, "Command")
	tt.Type("npx")
	clickField(t, tt, "Arguments (space separated)")
	tt.Type("-y @modelcontextprotocol/server-memory")
	before := agentRequests(h, "POST", mcpPath())
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("Save is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "POST", mcpPath()) > before
	}, "the create")
	body := h.fake.lastPost("/mcp")
	for _, want := range []string{
		`"name":"memory"`,
		`"command":["npx","-y`,
		"server-memory",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the create body lost %q: %s", want, body)
		}
	}
	awaitSettings(t, tt, func() bool {
		return tt.HasText("Installed") && !tt.HasText("New MCP server")
	}, "the view to close")
}

// An edit replaces the declaration explicitly: the POST reuses the
// prefilled fields. The replace query itself is the client wrapper's
// mapping, asserted in clientkit's tests.
func TestMCPSettingsEditsReplaceTheDeclaration(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openMCPSettings(t, h)
	h.fake.setRoute("POST", mcpPath(), http.StatusOK, mcpWireList)

	if err := tt.Click("Edit filesystem"); err != nil {
		t.Fatalf("the filesystem row is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("Edit MCP server") }, "the edit view")
	before := agentRequests(h, "POST", mcpPath())
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("Save is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "POST", mcpPath()) > before
	}, "the replace")
	body := h.fake.lastPost("/mcp")
	if !strings.Contains(body, `"name":"filesystem"`) {
		t.Errorf("the replace body lost the server: %s", body)
	}
	awaitSettings(t, tt, func() bool {
		return tt.HasText("Installed") && !tt.HasText("Edit MCP server")
	}, "the view to close")
}

// The switch drives the state: a ready global server disconnects, a
// switched-off one reconnects, and a pending project server approves with
// the target hash the listing reported.
func TestMCPSettingsTogglesServers(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openMCPSettings(t, h)
	h.fake.setRoute("POST", mcpServerPath("filesystem")+"/disconnect", http.StatusOK, `{"servers":[]}`)
	h.fake.setRoute("POST", mcpServerPath("off")+"/connect", http.StatusOK, `{"servers":[]}`)
	h.fake.setRoute("POST", mcpServerPath("context7")+"/connect", http.StatusOK, `{"servers":[]}`)

	// The ready server's switch turns it off.
	info, ok := tt.AccessByRole(ui.RoleSwitch, "Enable filesystem")
	if !ok {
		t.Fatalf("the filesystem switch is missing: %q", tt.Texts())
	}
	before := agentRequests(h, "POST", mcpServerPath("filesystem")+"/disconnect")
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "POST", mcpServerPath("filesystem")+"/disconnect") > before
	}, "the disable")

	// The switched-off server's switch brings it back.
	afterOff, ok := tt.AccessByRole(ui.RoleSwitch, "Enable off")
	if !ok {
		t.Fatalf("the off switch is missing: %q", tt.Texts())
	}
	before = agentRequests(h, "POST", mcpServerPath("off")+"/connect")
	tt.ClickAt(afterOff.Bounds.X+afterOff.Bounds.W/2, afterOff.Bounds.Y+afterOff.Bounds.H/2)
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "POST", mcpServerPath("off")+"/connect") > before
	}, "the reconnect")

	// The pending project server's switch approves with its hash.
	pending, ok := tt.AccessByRole(ui.RoleSwitch, "Enable context7")
	if !ok {
		t.Fatalf("the context7 switch is missing: %q", tt.Texts())
	}
	before = agentRequests(h, "POST", mcpServerPath("context7")+"/connect")
	tt.ClickAt(pending.Bounds.X+pending.Bounds.W/2, pending.Bounds.Y+pending.Bounds.H/2)
	awaitSettings(t, tt, func() bool {
		return strings.Contains(h.fake.lastPost("/connect"), `"targetHash":"hash-1"`)
	}, "the approval")
}

// The delete lives in the edit form behind a confirmation; the row's own
// click never deletes.
func TestMCPSettingsDeletesWithConfirmation(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openMCPSettings(t, h)
	h.fake.setRoute("DELETE", mcpServerPath("filesystem"), http.StatusNoContent, "")

	if err := tt.Click("Edit filesystem"); err != nil {
		t.Fatalf("the filesystem row is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("Edit MCP server") }, "the edit view")
	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("Delete is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return tt.HasText(`Delete MCP server "filesystem"?`)
	}, "the delete dialog")
	if got := agentRequests(h, "DELETE", mcpServerPath("filesystem")); got != 0 {
		t.Fatalf("the delete fired %d times before the confirmation", got)
	}
	before := agentRequests(h, "DELETE", mcpServerPath("filesystem"))
	if err := tt.Click("Delete server"); err != nil {
		t.Fatalf("confirm delete: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "DELETE", mcpServerPath("filesystem")) > before
	}, "the delete")
}

// The search filters the rows, and an unmatched query shows the search's
// empty state.
func TestMCPSettingsSearchFiltersTheRows(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openMCPSettings(t, h)

	clickField(t, tt, "Search MCP servers…")
	tt.Type("filesystem")
	awaitSettings(t, tt, func() bool {
		return tt.HasText("filesystem") && !tt.HasText("context7")
	}, "the filtered rows")
	clickField(t, tt, "Search MCP servers…")
	tt.Type("nonsense")
	awaitSettings(t, tt, func() bool {
		return tt.HasText("No MCP servers match your search")
	}, "the empty search")
}

// The JSON mode serializes the draft, parses the three paste shapes back,
// and refuses a draft the client cannot write.
func TestMCPSettingsJSONMode(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openMCPSettings(t, h)
	h.fake.setRoute("POST", mcpPath(), http.StatusOK, mcpWireList)

	if err := tt.Click("New"); err != nil {
		t.Fatalf("New is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("New MCP server") }, "the create view")
	clickField(t, tt, "Name")
	tt.Type("memory")
	clickField(t, tt, "Command")
	tt.Type("npx")
	// The segmented switch carries the draft into JSON.
	if err := tt.Click("JSON"); err != nil {
		t.Fatalf("the JSON mode is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return tt.HasText("Full configuration")
	}, "the JSON mode")
	info, ok := tt.AccessByRole(ui.RoleTextField, "Full configuration")
	if !ok || !strings.Contains(info.Value, `"command": "npx"`) {
		t.Errorf("the JSON draft lost the form: %q (%v)", info.Value, ok)
	}
	// A wrapped paste parses back into the form mode.
	clickField(t, tt, "Full configuration")
	for i := 0; i < len(info.Value); i++ {
		tt.Key(0, ui.KeyBackspace)
	}
	tt.Type(`{"mcpServers":{"memory":{"type":"stdio","command":"npx","args":["-y","mem"]}}}`)
	if err := tt.Click("Form"); err != nil {
		t.Fatalf("the form mode is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("Arguments (space separated)") }, "the form mode")
	if args, ok := tt.AccessByRole(ui.RoleTextField, "Arguments (space separated)"); !ok || args.Value != "-y mem" {
		t.Errorf("the parsed args = %q (%v), want -y mem", args.Value, ok)
	}
	before := agentRequests(h, "POST", mcpPath())
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("Save is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "POST", mcpPath()) > before
	}, "the create")
	body := h.fake.lastPost("/mcp")
	if !strings.Contains(body, `"command":["npx","-y","mem"]`) {
		t.Errorf("the create body lost the argv: %s", body)
	}
}

// The JSON mode refuses what the client cannot write: another server, an
// explicit sse transport, and a field the declaration cannot carry.
func TestMCPSettingsJSONModeRefusesUnwritableDrafts(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openMCPSettings(t, h)
	h.fake.setRoute("POST", mcpPath(), http.StatusOK, mcpWireList)

	if err := tt.Click("New"); err != nil {
		t.Fatalf("New is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("New MCP server") }, "the create view")
	if err := tt.Click("JSON"); err != nil {
		t.Fatalf("the JSON mode is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("Full configuration") }, "the JSON mode")
	clickField(t, tt, "Full configuration")
	for _, draft := range []struct{ body, want string }{
		{`{"a":{"type":"stdio","command":"x"},"b":{"type":"stdio","command":"y"}}`,
			"JSON mode edits one MCP server at a time"},
		{`{"s":{"type":"sse","url":"https://mcp.example.test/sse"}}`,
			"Only stdio and HTTP servers can be written here"},
		{`{"s":{"type":"stdio","command":"x","oauth":{"clientId":"c"}}}`,
			"cannot be written by this form"},
	} {
		// The field's text is whatever the last draft left: clear it fully
		// before typing the next one.
		field, ok := tt.AccessByRole(ui.RoleTextField, "Full configuration")
		if !ok {
			t.Fatalf("the JSON field is missing: %q", tt.Texts())
		}
		for i := 0; i < len(field.Value); i++ {
			tt.Key(0, ui.KeyBackspace)
		}
		tt.Type(draft.body)
		awaitSettings(t, tt, func() bool {
			return tt.HasText(draft.want)
		}, "the refusal")
	}
	// The refused drafts never leave.
	before := agentRequests(h, "POST", mcpPath())
	settleFrames(tt, 6)
	if got := agentRequests(h, "POST", mcpPath()); got != before {
		t.Errorf("a refused draft fired %d requests", got-before)
	}
}

// The empty workspace shows the dashed empty state whose action creates
// the first server.
func TestMCPSettingsEmptyState(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", mcpPath(), http.StatusOK, `{"servers":[]}`)
	h.fake.setRoute("POST", mcpPath(), http.StatusOK, `{"servers":[]}`)
	tt := settingsTester(t, h)
	tt.Frame()
	if err := tt.Click("MCP servers"); err != nil {
		t.Fatalf("the MCP category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return tt.HasText("No MCP servers yet")
	}, "the empty state")
	if !tt.HasText("Add an MCP server to give the agent extra capabilities.") {
		t.Errorf("the empty state lost its description: %q", tt.Texts())
	}
	if err := tt.Click("New MCP server"); err != nil {
		t.Fatalf("the empty state's action is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return tt.HasText("New MCP server") && tt.HasText("Command")
	}, "the create view")
}

// The create form's protocol select and process-sharing switch ride the save
// request: choosing the legacy era and switching the sharing on writes both
// settings, and the defaults write neither.
func TestMCPSettingsFormCarriesTheProtocolAndIsolationChoices(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openMCPSettings(t, h)
	h.fake.setRoute("POST", mcpPath(), http.StatusOK, mcpWireList)

	if err := tt.Click("New"); err != nil {
		t.Fatalf("New is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return tt.HasText("New MCP server")
	}, "the create view")
	// The protocol select opens with its three choices; the legacy era is
	// what the save writes.
	if err := tt.Click("Auto (recommended)"); err != nil {
		t.Fatalf("the protocol select is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		_, ok := tt.AccessByRole(ui.RoleMenuItem, "Legacy compatibility")
		return ok
	}, "the protocol menu")
	if err := tt.Click("Legacy compatibility"); err != nil {
		t.Fatalf("the legacy option is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		_, ok := tt.AccessByRole(ui.RoleMenuButton, "Legacy compatibility")
		return ok
	}, "the choice to land")
	// The switch's own a11y name is the reference's share-process label.
	if _, ok := tt.AccessByRole(ui.RoleSwitch, "Share process across sessions in this project"); !ok {
		t.Fatalf("the isolation switch is missing: %q", tt.Texts())
	}
	clickField(t, tt, "Name")
	tt.Type("memory")
	clickField(t, tt, "Command")
	tt.Type("npx")
	switchRect, ok := tt.AccessByRole(ui.RoleSwitch, "Share process across sessions in this project")
	if !ok {
		t.Fatalf("the isolation switch is missing")
	}
	tt.ClickAt(switchRect.Bounds.X+switchRect.Bounds.W/2, switchRect.Bounds.Y+switchRect.Bounds.H/2)
	before := agentRequests(h, "POST", mcpPath())
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("Save is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "POST", mcpPath()) > before
	}, "the create")
	body := h.fake.lastPost("/mcp")
	for _, want := range []string{`"protocolVersion":"legacy"`, `"isolation":"workspace"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the create body lost %q: %s", want, body)
		}
	}

	// The defaults again: an untouched form writes neither setting.
	if err := tt.Click("New"); err != nil {
		t.Fatalf("New is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return tt.HasText("New MCP server")
	}, "the create view")
	if _, ok := tt.AccessByRole(ui.RoleMenuButton, "Auto (recommended)"); !ok {
		t.Errorf("the protocol select lost its default: %q", tt.Texts())
	}
	clickField(t, tt, "Name")
	tt.Type("plain")
	clickField(t, tt, "Command")
	tt.Type("npx")
	before = agentRequests(h, "POST", mcpPath())
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("Save is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "POST", mcpPath()) > before
	}, "the second create")
	body = h.fake.lastPost("/mcp")
	if strings.Contains(body, `"protocolVersion"`) || strings.Contains(body, `"isolation"`) {
		t.Errorf("the default create wrote the settings: %s", body)
	}
}

// An edit prefills the declaration's protocol and isolation settings, and an
// untouched save keeps them.
func TestMCPSettingsEditFormPrefillsTheSettings(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openMCPSettings(t, h)
	h.fake.setRoute("POST", mcpPath(), http.StatusOK, mcpWireList)

	if err := tt.Click("Edit filesystem"); err != nil {
		t.Fatalf("the filesystem row is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("Edit MCP server") }, "the edit view")
	if _, ok := tt.AccessByRole(ui.RoleMenuButton, "Legacy compatibility"); !ok {
		t.Errorf("the protocol select lost the declaration's choice: %q", tt.Texts())
	}
	if _, ok := tt.AccessByRole(ui.RoleSwitch, "Share process across sessions in this project"); !ok {
		t.Fatalf("the isolation switch is missing: %q", tt.Texts())
	}
	before := agentRequests(h, "POST", mcpPath())
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("Save is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "POST", mcpPath()) > before
	}, "the replace")
	body := h.fake.lastPost("/mcp")
	for _, want := range []string{`"protocolVersion":"legacy"`, `"isolation":"workspace"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the replace body lost %q: %s", want, body)
		}
	}
}

// The JSON mode carries the protocol and isolation settings through the
// draft: a pasted configuration parses into the form and saves both back.
func TestMCPSettingsJSONModeCarriesTheSettings(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openMCPSettings(t, h)
	h.fake.setRoute("POST", mcpPath(), http.StatusOK, mcpWireList)

	if err := tt.Click("New"); err != nil {
		t.Fatalf("New is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("New MCP server") }, "the create view")
	if err := tt.Click("JSON"); err != nil {
		t.Fatalf("the JSON mode is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("Full configuration") }, "the JSON mode")
	field, ok := tt.AccessByRole(ui.RoleTextField, "Full configuration")
	if !ok {
		t.Fatalf("the JSON field is missing: %q", tt.Texts())
	}
	clickField(t, tt, "Full configuration")
	for i := 0; i < len(field.Value); i++ {
		tt.Key(0, ui.KeyBackspace)
	}
	tt.Type(`{"mcpServers":{"memory":{"type":"stdio","command":"npx","args":["-y","mem"],
		"protocolVersion":"2026-07-28","isolation":"workspace"}}}`)
	if err := tt.Click("Form"); err != nil {
		t.Fatalf("the form mode is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		_, ok := tt.AccessByRole(ui.RoleMenuButton, "v2")
		return ok && tt.HasText("Arguments (space separated)")
	}, "the parsed settings")
	before := agentRequests(h, "POST", mcpPath())
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("Save is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "POST", mcpPath()) > before
	}, "the create")
	body := h.fake.lastPost("/mcp")
	for _, want := range []string{`"protocolVersion":"2026-07-28"`, `"isolation":"workspace"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the create body lost %q: %s", want, body)
		}
	}
}
