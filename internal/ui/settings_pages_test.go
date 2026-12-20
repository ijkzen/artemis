package ui

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// The Settings window's pages: all twelve categories render, and the
// documented actions — devices and revocation, the pairing link, the
// provider editor's write and credential, the saved rule's deletion, the
// config allowlist — reach their endpoints.

// settingsTester starts the Settings page's view in a tester.
func settingsTester(t *testing.T, h *desktopHarness) *ui.Tester {
	// The tester runs at the page's measured 840 width and 1000 tall, so
	// the settings pages' lower controls are reachable without a scroll
	// helper.
	return ui.NewTester(func(c *ui.Context) { h.d.settingsView(c) }, 840, 1000)
}

// clickField focuses a text input by its accessible role, so a visible label
// above the control does not capture the click.
func clickField(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	if info, ok := tt.AccessByRole(ui.RoleTextField, name); ok {
		bounds := info.Bounds
		if bounds.W <= 0 || bounds.H <= 0 {
			t.Fatalf("the %s field has no visible area: %+v", name, bounds)
		}
		tt.ClickAt(bounds.X+bounds.W/2, bounds.Y+bounds.H/2)
		return
	}
	if err := tt.Click(name); err != nil {
		t.Fatalf("focus %s: %v", name, err)
	}
}

// awaitSettings waits for a condition across frames, bounded.
func awaitSettings(t *testing.T, tt *ui.Tester, until func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !until() {
		if time.Now().After(deadline) {
			t.Fatalf("%s never happened: %q", what, tt.Texts())
		}
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
}

// TestConfigRefreshSurvivesLeavingMidFetch pins the config page's late
// answer against a category change: leaving the page resets the tried
// marks while the fetch is still in flight, and the answer's error branch
// must rebuild the marks instead of writing into the nil map.
func TestConfigRefreshSurvivesLeavingMidFetch(t *testing.T) {
	h := newDesktopHarness(t)
	release := h.fake.holdRoute("GET", "/api/v1/config")
	tt := settingsTester(t, h)
	tt.Frame()

	if err := tt.Click("Config"); err != nil {
		t.Fatalf("the Config category is not clickable: %v", err)
	}
	tt.Frame()
	servers := h.d.Core().Servers()
	if len(servers) != 1 {
		t.Fatalf("servers = %d, want the harness's one server", len(servers))
	}
	serverID := servers[0]
	h.d.mu.Lock()
	started := h.d.configTried[serverID]
	h.d.mu.Unlock()
	if !started {
		t.Fatal("the config page did not start its redacted fetch")
	}

	// About resets the marks and reads no config of its own, so the map
	// stays nil while the held fetch is still in flight.
	if err := tt.Click("About & Updates"); err != nil {
		t.Fatalf("the About category is not clickable: %v", err)
	}
	tt.Frame()
	h.d.mu.Lock()
	reset := h.d.configTried == nil
	h.d.mu.Unlock()
	if !reset {
		t.Fatal("leaving the config page did not reset the tried marks")
	}

	release(http.StatusInternalServerError,
		`{"error":{"code":"internal_error","message":"no"}}`)
	awaitSettings(t, tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		return h.d.configErr != "" && !h.d.configTried[serverID]
	}, "the late config answer's error")
}

// awaitEnabled waits for a button to leave its disabled state, as the
// provider add form does after its revision read lands.
func awaitEnabled(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	awaitSettings(t, tt, func() bool {
		info, ok := tt.AccessByRole(ui.RoleButton, label)
		return ok && !info.Disabled
	}, "the "+label+" button to enable")
}

// The Settings page is the shell's second level, not a window: opening it
// replaces the session view the way the reference's settings tab does, and
// the back row returns to where the shell was.
func TestShellSettingsOpensAsAPage(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	tt.Frame()
	if err := tt.Click("Settings"); err != nil {
		t.Fatalf("open the Settings page: %v", err)
	}
	tt.Frame()
	for _, gone := range []string{"New session", "Session list", "Message the agent…"} {
		if tt.HasText(gone) {
			t.Errorf("the shell's %q is still up under the Settings page: %q", gone, tt.Texts())
		}
	}
	for _, want := range []string{"Close settings", "General", "Appearance"} {
		if !tt.HasText(want) {
			t.Errorf("the Settings page is missing %q: %q", want, tt.Texts())
		}
	}
	if err := tt.Click("Close settings"); err != nil {
		t.Fatalf("close the Settings page: %v", err)
	}
	tt.Frame()
	for _, back := range []string{"New session", "Session list"} {
		if !tt.HasText(back) {
			t.Errorf("the session view is missing %q after closing: %q", back, tt.Texts())
		}
	}
	if tt.HasText("Close settings") {
		t.Errorf("the Settings page stayed up after the back row: %q", tt.Texts())
	}
}

// A hidden title bar leaves the traffic lights over the Settings page's
// navigation, so the band that keeps the sidebar's first row clear of them
// keeps the page's rows clear too; full screen hides both.
func TestShellSettingsNavClearsTheTrafficLights(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	tt.SetTitleBar(macTrafficLights())
	tt.Frame()
	if err := tt.Click("Settings"); err != nil {
		t.Fatalf("open the Settings page: %v", err)
	}
	tt.Frame()
	back := layoutRect(t, tt, ui.RoleButton, "Close settings")
	if back.Y < macTrafficLights().Bottom {
		t.Errorf("the back row starts at %v, inside the traffic lights' %v band", back.Y, macTrafficLights().Bottom)
	}
	// Full screen reports no controls, and the band goes.
	tt.SetTitleBar(ui.TitleBar{})
	tt.Frame()
	bare := layoutRect(t, tt, ui.RoleButton, "Close settings")
	if bare.Y >= back.Y {
		t.Errorf("the band stayed without the lights: %v, was %v", bare.Y, back.Y)
	}
}

// The documented entries land on their page: the server menu's add action
// opens the Settings page on Servers, as it opened the window there before.
func TestShellSettingsEntryLandsOnServers(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	tt.Frame()
	if err := tt.Click("Server Build box"); err != nil {
		t.Fatalf("open the server switcher: %v", err)
	}
	tt.Frame()
	// The switcher's popover is a drawn panel, not a platform context
	// menu: its rows answer ordinary clicks.
	if err := tt.Click("Add server"); err != nil {
		t.Fatalf("choose the add-server action: %v", err)
	}
	tt.Frame()
	if tt.HasText("New session") {
		t.Errorf("the add-server action left the session view up: %q", tt.Texts())
	}
	if _, ok := tt.AccessByRole(ui.RoleHeading, "Servers"); !ok {
		t.Errorf("the add-server action did not land on the Servers page: %q", tt.Texts())
	}
}

// The twelve categories all render, and the read-only ones say so.
func TestShellSettingsRendersEveryCategory(t *testing.T) {
	h := newDesktopHarness(t)
	tt := settingsTester(t, h)
	tt.Frame()

	for _, category := range settingsCategories {
		label := msgAt(category)
		if err := tt.Click(label); err != nil {
			t.Fatalf("the %s category is not clickable: %v", category, err)
		}
		tt.Frame()
		if !textsContain(tt.Texts(), label) {
			t.Fatalf("the %s page never opened: %q", category, tt.Texts())
		}
	}
	// Skills is the read-only page left; Commands lists its definitions with
	// an empty state, and Agents is the editable full-set page, whose listing
	// carries the count and the groups.
	if err := tt.Click(msgAt("commands")); err != nil {
		t.Fatalf("the commands category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "No commands installed")
	}, "the commands page's empty state")
	if err := tt.Click(msgAt("skills")); err != nil {
		t.Fatalf("the skills category is not clickable: %v", err)
	}
	tt.Frame()
	if !textsContain(tt.Texts(), "read-only") {
		t.Errorf("the skills page does not say it is read-only: %q", tt.Texts())
	}
	h.fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/agents", http.StatusOK,
		`{"items":[{"id":"build","name":"Build","description":"The default coding agent with every tool.","prompt":"You are Artemis.","builtin":true,"scope":"global","source":"builtin","enabled":true}]}`)
	if err := tt.Click(msgAt("agents")); err != nil {
		t.Fatalf("the agents category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Built-in")
	}, "the agents page to show its groups")
}

// msgAt names one settings category in the default locale.
func msgAt(category string) string {
	switch category {
	case "general":
		return "General"
	case "servers":
		return "Servers"
	case "workspaces":
		return "Projects"
	case "providers":
		return "Providers & Models"
	case "agents":
		return "Agents"
	case "commands":
		return "Commands"
	case "skills":
		return "Skills"
	case "permissions":
		return "Permissions"
	case "config":
		return "Config"
	case "mcp":
		return "MCP servers"
	case "about":
		return "About & Updates"
	}
	return category
}

// textsContain reports whether one of the texts carries the needle.
func textsContain(texts []string, needle string) bool {
	for _, text := range texts {
		if strings.Contains(text, needle) {
			return true
		}
	}
	return false
}

func TestShellSettingsCommandsPageDoesNotDeadlock(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/command-definitions", 200, `{"items":[]}`)
	tt := settingsTester(t, h)
	tt.Frame()

	if err := tt.Click("Commands"); err != nil {
		t.Fatalf("the Commands category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "No commands installed")
	}, "the commands page's empty state")
}

func TestWorkspaceRegistrationUsesTheServerDirectoryBrowser(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/server/directories", 200,
		`{"path":"/home/server","home":"/home/server","items":[{"name":"repo","path":"/home/server/repo","symlink":false}],"truncated":false}`)
	tt := settingsTester(t, h)
	tt.Frame()
	if err := tt.Click("Projects"); err != nil {
		t.Fatalf("open Workspaces: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Browse folders"); err != nil {
		t.Fatalf("open the server directory browser: %v", err)
	}
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "repo") }, "the server directory list")
}

func TestShellSettingsRegistersAWorkspace(t *testing.T) {
	h := newDesktopHarness(t)
	created := `{"id":"ws_0192f3a1-7b1c-7d2e-8f3a-123456789abc","root":"/new-repo","name":"new-repo","revision":1,"created":6}`
	h.fake.setRoute("POST", "/api/v1/workspaces", 201, created)
	h.fake.setRoute("GET", "/api/v1/workspaces/ws_0192f3a1-7b1c-7d2e-8f3a-123456789abc/overview", 200,
		`{"workspace":`+created+`,"sessions":0,"activeExecutions":0,"jobs":0,"ptys":0,"worktrees":0}`)
	tt := settingsTester(t, h)
	tt.Frame()
	if err := tt.Click("Projects"); err != nil {
		t.Fatalf("open Workspaces: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Project folder"); err != nil {
		t.Fatalf("focus the workspace root: %v", err)
	}
	tt.Type("/new-repo")
	if err := tt.Click("Add project"); err != nil {
		t.Fatalf("register the workspace: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return strings.Contains(h.fake.lastPost("/workspaces"), `"root":"/new-repo"`) &&
			textsContain(tt.Texts(), "Project added")
	}, "the workspace registration")
}

// The Servers page pairs a new device through the invite's direct flavor,
// lists the active server's paired devices with their reported facts, and
// revokes one through its tile menu's confirmation.
func TestShellSettingsServersPairsAndRevokes(t *testing.T) {
	h := newDesktopHarness(t)
	fake := h.fake
	fake.setRoute("GET", "/api/v1/devices", 200, `{"items":[
		{"id":"dev_0192f3a0-7b1c-7d2e-8f3a-123456789abc","name":"Phone","createdAt":5,
		 "metadata":{"os":"darwin","osVersion":"15.2","hostname":"phone.local","appVersion":"1.0","clientKind":"desktop"}}]}`)
	fake.setRoute("POST", "/api/v1/pair", 200, `{"code":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"expiresAt":10,"server":{"endpoint":"https://artemis.example.test","protocolVersion":"1.0.0",
		"serverVersion":"1","fingerprint":"sha256:0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"},
		"link":{"kind":"direct","endpoint":"https://artemis.example.test"},
		"pairLink":"artemis://pair?version=1&endpoint=https%3A%2F%2Fartemis.example.test%3A443&code=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA&fingerprint=sha256%3A0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20&protocol=1"}`)
	// The Servers page is taller than the 600-high window; the tester needs
	// the extra height to reach the device tiles without a scroll helper.
	tt := ui.NewTester(func(c *ui.Context) { h.d.settingsView(c) }, 840, 1200)
	tt.Frame()

	if err := tt.Click("Servers"); err != nil {
		t.Fatalf("the Servers category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Phone")
	}, "the device list")

	// The device's tile carries the facts it reported.
	if !textsContain(tt.Texts(), "macOS 15.2 · phone.local") {
		t.Errorf("the device tile lost the reported platform: %q", tt.Texts())
	}
	if !textsContain(tt.Texts(), "Desktop · artemis 1.0") {
		t.Errorf("the device tile lost the reported client: %q", tt.Texts())
	}

	// The invite mints the pairing through its menu: the card's plus opens
	// it, the direct flavor mints, and the dialog shows the link and code.
	if err := tt.Click("Invite a device"); err != nil {
		t.Fatalf("the invite trigger is not clickable: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Direct"); err != nil {
		t.Fatalf("the invite menu's direct flavor is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return fake.postHits("/pair") > 0
	}, "the pairing mint")
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Pairing code")
	}, "the minted pairing code")
	tt.Frame()
	if err := tt.Click("Close"); err != nil {
		t.Fatalf("the invite dialog's close is not clickable: %v", err)
	}

	// The device tile's menu revokes through its confirmation, and the
	// revoke reaches the endpoint.
	tt.Frame()
	if err := tt.Click("Manage Phone"); err != nil {
		t.Fatalf("the device tile's menu is not clickable: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Revoke"); err != nil {
		t.Fatalf("the device menu's revoke is not clickable: %v", err)
	}
	tt.Frame()
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Revokes Phone")
	}, "the revoke confirmation")
	if err := tt.Click("Revoke"); err != nil {
		t.Fatalf("the confirmation's revoke is not clickable: %v", err)
	}
	tt.Frame()
	awaitSettings(t, tt, func() bool {
		return fake.deleteHits("/dev_0192f3a0-7b1c-7d2e-8f3a-123456789abc") > 0
	}, "the revoke")
}

// The provider editor saves itself: leaving a text field writes the document
// with the revision it read, a protocol choice writes at once, and the
// credential goes through its own write-only endpoint.
func TestShellSettingsProvidersEditorWrites(t *testing.T) {
	h := newDesktopHarness(t)
	fake := h.fake
	revision := "cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	saved := "cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	fake.setRoute("GET", "/api/v1/providers", 200, `{"providers":[
		{"id":"openai","name":"OpenAI","protocol":"openai-chat","baseURL":"https://api.example.test/v1",
		 "available":true,"auth":{"type":"store","configured":true,"source":"store"}}]}`)
	fake.setRoute("GET", "/api/v1/providers/openai", 200, fmt.Sprintf(
		`{"id":"openai","revision":%q,"source":"configured","provider":{"name":"OpenAI",
		 "protocol":"openai-chat","baseURL":"https://api.example.test/v1","auth":{"type":"store"},
		 "disabled":false}}`, revision))
	fake.setRoute("PUT", "/api/v1/providers/openai", 200, `{"id":"openai","revision":"`+saved+`","source":"configured",
		 "provider":{"name":"OpenAI","protocol":"openai-responses","baseURL":"https://api.example.test/v1",
		 "auth":{"type":"store"},"disabled":false}}`)
	fake.setRoute("PUT", "/api/v1/credentials/providers/openai", 204, "")
	tt := settingsTester(t, h)
	tt.Frame()

	if err := tt.Click("Providers & Models"); err != nil {
		t.Fatalf("the Providers category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Base URL")
	}, "the selected provider's editor")

	// Leaving the name field writes the document: no save button is involved.
	clickField(t, tt, "Name")
	tt.Type(" OpenAI Gateway")
	tt.Frame()
	clickField(t, tt, "Base URL")
	tt.Frame()
	awaitSettings(t, tt, func() bool {
		for _, body := range fake.postBodies("/openai") {
			if strings.Contains(body, `"baseRevision":"`+revision+`"`) &&
				strings.Contains(body, `"name":"OpenAI OpenAI Gateway"`) {
				return true
			}
		}
		return false
	}, "the name write on blur")

	// The credential goes through the write-only endpoint on Enter, and its
	// value never appears in a provider document.
	clickField(t, tt, "API key")
	tt.Type("sk-credential-canary")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	awaitSettings(t, tt, func() bool {
		for _, body := range fake.postBodies("/openai") {
			if strings.Contains(body, `"value":"sk-credential-canary"`) {
				return true
			}
		}
		return false
	}, "the credential store")

	// Choosing the protocol writes at once.
	if err := tt.Click("OpenAI Chat"); err != nil {
		t.Fatalf("the protocol select is not clickable: %v", err)
	}
	tt.Frame()
	if err := tt.Click("OpenAI Responses"); err != nil {
		t.Fatalf("choose the protocol: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		for _, body := range fake.postBodies("/openai") {
			if strings.Contains(body, `"baseRevision":"`+saved+`"`) &&
				strings.Contains(body, `"protocol":"openai-responses"`) {
				return true
			}
		}
		return false
	}, "the protocol write")
}

// Adding a custom provider and then a model exercises the split page, the
// smart match, and the model write.
func TestShellSettingsAddsAProviderAndModel(t *testing.T) {
	h := newDesktopHarness(t)
	fake := h.fake
	revision := "cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	createdRevision := "cfg_cccccccccccccccccccccccccccccccc"
	fake.setRoute("GET", "/api/v1/config", 200, `{"revision":"`+revision+`","scope":"global","sources":[],"diagnostics":[],"values":{},"updated":1}`)
	fake.setRoute("GET", "/api/v1/providers", 200, `{"providers":[
		{"id":"gateway","name":"Gateway","protocol":"openai-chat","baseURL":"https://api.example.test/v1",
		 "available":true,"source":"configured","auth":{"type":"store","configured":true,"source":"store"}}]}`)
	fake.setRoute("GET", "/api/v1/providers/gateway", 200, `{"id":"gateway","revision":"`+revision+`",
		"source":"configured","provider":{"name":"Gateway","protocol":"openai-chat",
		"baseURL":"https://api.example.test/v1","auth":{"type":"store"},"disabled":false}}`)
	fake.setRoute("GET", "/api/v1/providers/gateway/models", 200, `{"providerID":"gateway","revision":"`+revision+`","models":[
		{"id":"claude-sonnet-4-5","name":"Claude Sonnet 4.5","source":"catalog","configured":false,
		 "available":true,"context":200000,"maxOutput":64000,"tools":true,"input":["text","image"],
		 "reasoning":true,"variants":[{"id":"low"},{"id":"high"}]}],"diagnostics":[]}`)
	fake.setRoute("POST", "/api/v1/providers", 200, `{"id":"my-gateway","revision":"`+createdRevision+`",
		"source":"configured","provider":{"name":"My gateway","protocol":"openai-chat",
		"baseURL":"https://api.example.test/v1","auth":{"type":"store"},"disabled":false}}`)
	fake.setRoute("GET", "/api/v1/providers/my-gateway", 200, `{"id":"my-gateway","revision":"`+createdRevision+`",
		"source":"configured","provider":{"name":"My gateway","protocol":"openai-chat",
		"baseURL":"https://api.example.test/v1","auth":{"type":"store"},"disabled":false}}`)
	fake.setRoute("GET", "/api/v1/providers/my-gateway/models", 200,
		`{"providerID":"my-gateway","revision":"`+createdRevision+`","models":[],"diagnostics":[]}`)
	fake.setRoute("GET", "/api/v1/models/recommendation", 200, `{"matched":true,"match":"catalog",
		"sourceProviderID":"anthropic","sourceModelID":"claude-sonnet-4-5","name":"Claude Sonnet 4.5",
		"context":123456,"maxOutput":65432,"tools":true,"input":["text","image"],"reasoning":true,
		"variants":[{"id":"low","settings":{"reasoningEffort":"low"}},
		            {"id":"high","settings":{"reasoningEffort":"high"}}]}`)
	fake.setRoute("PUT", "/api/v1/providers/my-gateway/models", 200,
		`{"providerID":"my-gateway","revision":"`+createdRevision+`","models":[],"diagnostics":[]}`)
	tt := ui.NewTester(func(c *ui.Context) { h.d.settingsView(c) }, 840, 1000)
	tt.Frame()

	if err := tt.Click("Providers & Models"); err != nil {
		t.Fatalf("the Providers category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Gateway") && textsContain(tt.Texts(), "Add model")
	}, "the provider detail")

	if err := tt.Click("Add provider"); err != nil {
		t.Fatalf("Add provider is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "New provider")
	}, "the add-provider form")
	for _, field := range []struct{ label, value string }{
		{"Name", "My gateway"},
		{"Base URL", "https://api.example.test/v1"},
	} {
		clickField(t, tt, field.label)
		tt.Type(field.value)
	}
	tt.Frame()
	awaitEnabled(t, tt, "Create provider")
	if err := tt.Click("Create provider"); err != nil {
		t.Fatalf("Create provider is not clickable: %v", err)
	}
	// The form asks for no ID: the name seeds it, and a blank API key means
	// the provider needs no authentication.
	awaitSettings(t, tt, func() bool {
		body := fake.lastPost("/providers")
		return strings.Contains(body, `"id":"my-gateway"`) &&
			strings.Contains(body, `"type":"none"`) &&
			textsContain(tt.Texts(), "My gateway")
	}, "the provider create")
	if hits := fake.postHits("/my-gateway"); hits != 0 {
		t.Fatalf("a keyless provider wrote %d credentials", hits)
	}

	if err := tt.Click("Add model"); err != nil {
		t.Fatalf("Add model is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Model ID")
	}, "the model dialog")
	clickField(t, tt, "Model ID")
	tt.Type("claude-sonnet-4-5")
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Matched anthropic/claude-sonnet-4-5")
	}, "the smart match")
	if err := tt.Click("Save model"); err != nil {
		t.Fatalf("Save model is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		body := fake.lastPost("/models")
		return strings.Contains(body, `"modelID":"claude-sonnet-4-5"`) &&
			strings.Contains(body, `"context":123456`) &&
			strings.Contains(body, `"maxOutput":65432`) &&
			strings.Contains(body, `"reasoningEffort":"high"`)
	}, "the model write")
}

// The add form never asks for an ID: a name whose slug is taken moves to the
// next numeric suffix instead of failing the create.
func TestShellSettingsProviderCreateSuffixesATakenID(t *testing.T) {
	h := newDesktopHarness(t)
	fake := h.fake
	revision := "cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	created := "cfg_dddddddddddddddddddddddddddddddd"
	fake.setRoute("GET", "/api/v1/config", 200,
		`{"revision":"`+revision+`","scope":"global","sources":[],"diagnostics":[],"values":{},"updated":1}`)
	fake.setRoute("GET", "/api/v1/providers", 200, `{"providers":[
		{"id":"openai","name":"OpenAI","protocol":"openai-chat","baseURL":"https://api.example.test/v1",
		 "available":true,"source":"configured","auth":{"type":"store","configured":true,"source":"store"}}]}`)
	fake.setRoute("GET", "/api/v1/providers/openai", 200, `{"id":"openai","revision":"`+revision+`",
		"source":"configured","provider":{"name":"OpenAI","protocol":"openai-chat",
		"baseURL":"https://api.example.test/v1","auth":{"type":"store"},"disabled":false}}`)
	fake.setRoute("GET", "/api/v1/providers/openai/models", 200,
		`{"providerID":"openai","revision":"`+revision+`","models":[],"diagnostics":[]}`)
	fake.setRoute("POST", "/api/v1/providers", 200, `{"id":"openai-2","revision":"`+created+`",
		"source":"configured","provider":{"name":"OpenAI","protocol":"openai-chat",
		"baseURL":"https://api2.example.test/v1","auth":{"type":"none"},"disabled":false}}`)
	fake.setRoute("GET", "/api/v1/providers/openai-2", 200, `{"id":"openai-2","revision":"`+created+`",
		"source":"configured","provider":{"name":"OpenAI","protocol":"openai-chat",
		"baseURL":"https://api2.example.test/v1","auth":{"type":"none"},"disabled":false}}`)
	fake.setRoute("GET", "/api/v1/providers/openai-2/models", 200,
		`{"providerID":"openai-2","revision":"`+created+`","models":[],"diagnostics":[]}`)
	tt := settingsTester(t, h)
	tt.Frame()

	if err := tt.Click("Providers & Models"); err != nil {
		t.Fatalf("the Providers category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Add model")
	}, "the provider detail")
	if err := tt.Click("Add provider"); err != nil {
		t.Fatalf("Add provider is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "New provider")
	}, "the add-provider form")
	clickField(t, tt, "Name")
	tt.Type("OpenAI")
	clickField(t, tt, "Base URL")
	tt.Type("https://api2.example.test/v1")
	tt.Frame()
	awaitEnabled(t, tt, "Create provider")
	if err := tt.Click("Create provider"); err != nil {
		t.Fatalf("Create provider is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return strings.Contains(fake.lastPost("/providers"), `"id":"openai-2"`)
	}, "the suffixed provider create")
}

// A key typed into the add form makes the provider a credential-store one,
// and the value travels through the write-only endpoint.
func TestShellSettingsProviderCreateStoresTheKey(t *testing.T) {
	h := newDesktopHarness(t)
	fake := h.fake
	revision := "cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	created := "cfg_eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	fake.setRoute("GET", "/api/v1/config", 200,
		`{"revision":"`+revision+`","scope":"global","sources":[],"diagnostics":[],"values":{},"updated":1}`)
	fake.setRoute("GET", "/api/v1/providers", 200, `{"providers":[]}`)
	fake.setRoute("POST", "/api/v1/providers", 200, `{"id":"local-gateway","revision":"`+created+`",
		"source":"configured","provider":{"name":"Local Gateway","protocol":"openai-chat",
		"baseURL":"https://api.example.test/v1","auth":{"type":"store"},"disabled":false}}`)
	fake.setRoute("GET", "/api/v1/providers/local-gateway", 200, `{"id":"local-gateway","revision":"`+created+`",
		"source":"configured","provider":{"name":"Local Gateway","protocol":"openai-chat",
		"baseURL":"https://api.example.test/v1","auth":{"type":"store"},"disabled":false}}`)
	fake.setRoute("GET", "/api/v1/providers/local-gateway/models", 200,
		`{"providerID":"local-gateway","revision":"`+created+`","models":[],"diagnostics":[]}`)
	fake.setRoute("PUT", "/api/v1/credentials/providers/local-gateway", 204, "")
	tt := settingsTester(t, h)
	tt.Frame()

	if err := tt.Click("Providers & Models"); err != nil {
		t.Fatalf("the Providers category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "No providers yet")
	}, "the empty provider page")
	if err := tt.Click("Add provider"); err != nil {
		t.Fatalf("Add provider is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "New provider")
	}, "the add-provider form")
	clickField(t, tt, "Name")
	tt.Type("Local Gateway")
	clickField(t, tt, "Base URL")
	tt.Type("https://api.example.test/v1")
	clickField(t, tt, "API key")
	tt.Type("sk-provider-canary")
	tt.Frame()
	awaitEnabled(t, tt, "Create provider")
	if err := tt.Click("Create provider"); err != nil {
		t.Fatalf("Create provider is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return strings.Contains(fake.lastPost("/providers"), `"type":"store"`) &&
			strings.Contains(fake.lastPost("/local-gateway"), `"value":"sk-provider-canary"`)
	}, "the provider create and its credential")
}

// Saving a key for a no-auth provider switches it to the credential store:
// the stored value would otherwise never be read. The key saves on Enter, as
// the reference's field does.
func TestShellSettingsProviderCredentialSwitchesAKeylessProviderToStore(t *testing.T) {
	h := newDesktopHarness(t)
	fake := h.fake
	revision := "cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	saved := "cfg_ffffffffffffffffffffffffffffffff"
	fake.setRoute("GET", "/api/v1/providers", 200, `{"providers":[
		{"id":"local","name":"Local","protocol":"openai-chat","baseURL":"http://127.0.0.1:11434/v1",
		 "available":true,"source":"configured","auth":{"type":"none","configured":true,"source":"none"}}]}`)
	fake.setRoute("GET", "/api/v1/providers/local", 200, `{"id":"local","revision":"`+revision+`",
		"source":"configured","provider":{"name":"Local","protocol":"openai-chat",
		"baseURL":"http://127.0.0.1:11434/v1","auth":{"type":"none"},"disabled":false}}`)
	fake.setRoute("GET", "/api/v1/providers/local/models", 200,
		`{"providerID":"local","revision":"`+revision+`","models":[],"diagnostics":[]}`)
	fake.setRoute("PUT", "/api/v1/providers/local", 200, `{"id":"local","revision":"`+saved+`",
		"source":"configured","provider":{"name":"Local","protocol":"openai-chat",
		"baseURL":"http://127.0.0.1:11434/v1","auth":{"type":"store"},"disabled":false}}`)
	fake.setRoute("PUT", "/api/v1/credentials/providers/local", 204, "")
	tt := settingsTester(t, h)
	tt.Frame()

	if err := tt.Click("Providers & Models"); err != nil {
		t.Fatalf("the Providers category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "uses no authentication")
	}, "the no-auth credential section")
	clickField(t, tt, "API key")
	tt.Type("sk-local-canary")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	awaitSettings(t, tt, func() bool {
		switched, stored := false, false
		for _, body := range fake.postBodies("/local") {
			if strings.Contains(body, `"baseRevision":"`+revision+`"`) && strings.Contains(body, `"type":"store"`) {
				switched = true
			}
			if strings.Contains(body, `"value":"sk-local-canary"`) {
				stored = true
			}
		}
		return switched && stored
	}, "the no-auth switch and the credential write")
	// The key lands first; the provider then reads it by switching its
	// source to the store.
	if switchAt, storeAt := fake.requestOrder("PUT /api/v1/providers/local"),
		fake.requestOrder("PUT /api/v1/credentials/providers/local"); switchAt < 0 || storeAt < 0 || storeAt > switchAt {
		t.Fatalf("the provider switched before the credential was stored: switch=%d store=%d", switchAt, storeAt)
	}
}

// The header switch writes at once: no save button stands between the user
// and the provider's enabled state.
func TestShellSettingsProviderSwitchSavesAtOnce(t *testing.T) {
	h := newDesktopHarness(t)
	fake := h.fake
	revision := "cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	saved := "cfg_99999999999999999999999999999999"
	fake.setRoute("GET", "/api/v1/providers", 200, `{"providers":[
		{"id":"gateway","name":"Gateway","protocol":"openai-chat","baseURL":"https://api.example.test/v1",
		 "available":true,"source":"configured","auth":{"type":"store","configured":true,"source":"store"}}]}`)
	fake.setRoute("GET", "/api/v1/providers/gateway", 200, `{"id":"gateway","revision":"`+revision+`",
		"source":"configured","provider":{"name":"Gateway","protocol":"openai-chat",
		"baseURL":"https://api.example.test/v1","auth":{"type":"store"},"disabled":false}}`)
	fake.setRoute("GET", "/api/v1/providers/gateway/models", 200,
		`{"providerID":"gateway","revision":"`+revision+`","models":[],"diagnostics":[]}`)
	fake.setRoute("PUT", "/api/v1/providers/gateway", 200, `{"id":"gateway","revision":"`+saved+`",
		"source":"configured","provider":{"name":"Gateway","protocol":"openai-chat",
		"baseURL":"https://api.example.test/v1","auth":{"type":"store"},"disabled":true}}`)
	tt := settingsTester(t, h)
	tt.Frame()

	if err := tt.Click("Providers & Models"); err != nil {
		t.Fatalf("the Providers category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "Disable provider") },
		"the enabled switch")
	if err := tt.Click("Disable provider"); err != nil {
		t.Fatalf("the enabled switch is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		for _, body := range fake.postBodies("/gateway") {
			if strings.Contains(body, `"baseRevision":"`+revision+`"`) &&
				strings.Contains(body, `"disabled":true`) {
				return true
			}
		}
		return false
	}, "the switch write")
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Gateway saved")
	}, "the save feedback")
}

// Clearing the stored credential reaches its write-only endpoint from the
// field's trailing action.
func TestShellSettingsProviderClearsTheCredential(t *testing.T) {
	h := newDesktopHarness(t)
	fake := h.fake
	revision := "cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	fake.setRoute("GET", "/api/v1/providers", 200, `{"providers":[
		{"id":"gateway","name":"Gateway","protocol":"openai-chat","baseURL":"https://api.example.test/v1",
		 "available":true,"source":"configured","auth":{"type":"store","configured":true,"source":"store"}}]}`)
	fake.setRoute("GET", "/api/v1/providers/gateway", 200, `{"id":"gateway","revision":"`+revision+`",
		"source":"configured","provider":{"name":"Gateway","protocol":"openai-chat",
		"baseURL":"https://api.example.test/v1","auth":{"type":"store"},"disabled":false}}`)
	fake.setRoute("GET", "/api/v1/providers/gateway/models", 200,
		`{"providerID":"gateway","revision":"`+revision+`","models":[],"diagnostics":[]}`)
	fake.setRoute("DELETE", "/api/v1/credentials/providers/gateway", 204, "")
	tt := settingsTester(t, h)
	tt.Frame()

	if err := tt.Click("Providers & Models"); err != nil {
		t.Fatalf("the Providers category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "Clear credential") },
		"the stored credential's clear action")
	if err := tt.Click("Clear credential"); err != nil {
		t.Fatalf("Clear credential is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return fake.deleteHits("/gateway") > 0 && textsContain(tt.Texts(), "Gateway saved")
	}, "the credential delete")
}

// Switching providers flushes text the user typed but did not leave: the
// editor saves itself instead of asking to discard.
func TestShellSettingsProviderSwitchFlushesTypedText(t *testing.T) {
	h := newDesktopHarness(t)
	fake := h.fake
	revision := "cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	fake.setRoute("GET", "/api/v1/providers", 200, `{"providers":[
		{"id":"gateway","name":"Gateway","protocol":"openai-chat","baseURL":"https://api.example.test/v1",
		 "available":true,"source":"configured","auth":{"type":"store","configured":true,"source":"store"}},
		{"id":"openai","name":"OpenAI","protocol":"openai-chat","baseURL":"https://api2.example.test/v1",
		 "available":true,"source":"configured","auth":{"type":"store","configured":true,"source":"store"}}]}`)
	fake.setRoute("GET", "/api/v1/providers/gateway", 200, `{"id":"gateway","revision":"`+revision+`",
		"source":"configured","provider":{"name":"Gateway","protocol":"openai-chat",
		"baseURL":"https://api.example.test/v1","auth":{"type":"store"},"disabled":false}}`)
	fake.setRoute("GET", "/api/v1/providers/gateway/models", 200,
		`{"providerID":"gateway","revision":"`+revision+`","models":[],"diagnostics":[]}`)
	fake.setRoute("PUT", "/api/v1/providers/gateway", 200, `{"id":"gateway","revision":"cfg_88888888888888888888888888888888",
		"source":"configured","provider":{"name":"Gateway typed","protocol":"openai-chat",
		"baseURL":"https://api.example.test/v1","auth":{"type":"store"},"disabled":false}}`)
	fake.setRoute("GET", "/api/v1/providers/openai", 200, `{"id":"openai","revision":"`+revision+`",
		"source":"configured","provider":{"name":"OpenAI","protocol":"openai-chat",
		"baseURL":"https://api2.example.test/v1","auth":{"type":"store"},"disabled":false}}`)
	fake.setRoute("GET", "/api/v1/providers/openai/models", 200,
		`{"providerID":"openai","revision":"`+revision+`","models":[],"diagnostics":[]}`)
	tt := settingsTester(t, h)
	tt.Frame()

	if err := tt.Click("Providers & Models"); err != nil {
		t.Fatalf("the Providers category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "Base URL") },
		"the selected provider's editor")
	clickField(t, tt, "Name")
	tt.Type(" typed")
	tt.Frame()
	row, ok := tt.AccessByRole(ui.RoleButton, "OpenAI Available")
	if !ok {
		t.Fatal("the OpenAI row is missing")
	}
	tt.ClickAt(row.Bounds.X+row.Bounds.W/2, row.Bounds.Y+row.Bounds.H/2)
	awaitSettings(t, tt, func() bool {
		for _, body := range fake.postBodies("/gateway") {
			if strings.Contains(body, `"name":"Gateway typed"`) {
				return true
			}
		}
		return false
	}, "the pending name write on switch")
	awaitSettings(t, tt, func() bool {
		baseURL, ok := tt.AccessByRole(ui.RoleTextField, "Base URL")
		return ok && baseURL.Value == "https://api2.example.test/v1"
	}, "the next provider's editor")
}

// Text that never leaves the field still saves once typing stops: the idle
// save covers a closed window or another app taking the focus.
func TestShellSettingsProviderIdleSaveWrites(t *testing.T) {
	h := newDesktopHarness(t)
	fake := h.fake
	revision := "cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	fake.setRoute("GET", "/api/v1/providers", 200, `{"providers":[
		{"id":"gateway","name":"Gateway","protocol":"openai-chat","baseURL":"https://api.example.test/v1",
		 "available":true,"source":"configured","auth":{"type":"store","configured":true,"source":"store"}}]}`)
	fake.setRoute("GET", "/api/v1/providers/gateway", 200, `{"id":"gateway","revision":"`+revision+`",
		"source":"configured","provider":{"name":"Gateway","protocol":"openai-chat",
		"baseURL":"https://api.example.test/v1","auth":{"type":"store"},"disabled":false}}`)
	fake.setRoute("GET", "/api/v1/providers/gateway/models", 200,
		`{"providerID":"gateway","revision":"`+revision+`","models":[],"diagnostics":[]}`)
	fake.setRoute("PUT", "/api/v1/providers/gateway", 200, `{"id":"gateway","revision":"cfg_77777777777777777777777777777777",
		"source":"configured","provider":{"name":"Gateway idle","protocol":"openai-chat",
		"baseURL":"https://api.example.test/v1","auth":{"type":"store"},"disabled":false}}`)
	tt := settingsTester(t, h)
	tt.Frame()

	if err := tt.Click("Providers & Models"); err != nil {
		t.Fatalf("the Providers category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		baseURL, ok := tt.AccessByRole(ui.RoleTextField, "Base URL")
		return ok && baseURL.Value != ""
	}, "the selected provider's editor")
	clickField(t, tt, "Name")
	tt.Type(" idle")
	tt.Frame()
	// No blur and no Enter: the idle delay writes it.
	awaitSettings(t, tt, func() bool {
		for _, body := range fake.postBodies("/gateway") {
			if strings.Contains(body, `"name":"Gateway idle"`) {
				return true
			}
		}
		return false
	}, "the idle write")
}

// The Permissions page lists the workspace's saved rules and deletes one.
func TestShellSettingsPermissionsDeletesARule(t *testing.T) {
	h := newDesktopHarness(t)
	fake := h.fake
	fake.setRoute("GET", "/api/v1/permissions/saved", 200, `{"items":[
		{"id":"sr_0192f3a0-7b1c-7d2e-8f3a-123456789abc","workspaceID":"`+wireWorkspace+`",
		 "action":"shell","resource":"git status","effect":"allow","created":5}]}`)
	fake.setRoute("DELETE", "/api/v1/permissions/saved/sr_0192f3a0-7b1c-7d2e-8f3a-123456789abc", 204, "")
	tt := settingsTester(t, h)
	tt.Frame()

	if err := tt.Click("Permissions"); err != nil {
		t.Fatalf("the Permissions category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "git status")
	}, "the saved rules")

	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("Delete is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return fake.postHits("/sr_0192f3a0-7b1c-7d2e-8f3a-123456789abc") > 0
	}, "the rule deletion")
}

// The Config page shows the redacted resolution and applies the allowlist
// patch.
func TestShellSettingsConfigAppliesTheAllowlist(t *testing.T) {
	h := newDesktopHarness(t)
	fake := h.fake
	fake.setRoute("GET", "/api/v1/config", 200, `{"revision":"cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"scope":"global","sources":[{"path":"/repo/artemis.json","scope":"project","kind":"config"}],
		"diagnostics":[{"severity":"warning","code":"config_unknown_key","message":"dropped"}],
		"values":{"model":"openai/gpt-5","defaultAgent":"build","updateChannel":"stable",
		"shell":{"defaultTimeoutMs":120000,"maxTimeoutMs":600000},
		"agents":{"build":{"model":"openai/gpt-5"}},"skills":["review"]},
		"updated":5}`)
	fake.setRoute("PATCH", "/api/v1/config", 200, `{"revision":"cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"scope":"global","sources":[],"diagnostics":[],"values":{},"updated":9}`)
	tt := settingsTester(t, h)
	tt.Frame()

	if err := tt.Click("Config"); err != nil {
		t.Fatalf("the Config category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	}, "the config revision")
	if !textsContain(tt.Texts(), "config_unknown_key") {
		t.Errorf("the diagnostics are missing: %q", tt.Texts())
	}

	// The Agents page reads its own resolved listing, not the config values.
	fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/agents", 200,
		`{"items":[{"id":"build","name":"Build","description":"The default coding agent with every tool.","prompt":"You are Artemis.","builtin":true,"scope":"global","source":"builtin","enabled":true}]}`)
	if err := tt.Click("Agents"); err != nil {
		t.Fatalf("the Agents category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "The default coding agent with every tool.")
	}, "the agents page")
	// The Skills page reads its own listing, not the config values.
	fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/skill-definitions", 200,
		`{"items":[{"id":"review","name":"review","description":"Review the tree",
		 "scope":"global","source":"file","path":"/skills/review/SKILL.md","enabled":true}]}`)
	if err := tt.Click("Skills"); err != nil {
		t.Fatalf("the Skills category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Review the tree")
	}, "the skills page")

	// The allowlist applies: leaving the model field writes the PATCH, the
	// commit gesture the reference gives its draft rows — no Apply button
	// stands between.
	if err := tt.Click("Config"); err != nil {
		t.Fatalf("the Config category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Default model")
	}, "the config form")
	clickField(t, tt, "Default model")
	// The field carries the current model: clear it, then type the new one.
	// The click leaves the caret wherever the pointer hit the value, and that
	// spot moves with the platform's font metrics; End pins it to the tail so
	// the backspaces below always take the whole field.
	tt.Key(0, ui.KeyEnd)
	for i := 0; i < len("openai/gpt-5"); i++ {
		tt.Key(0, ui.KeyBackspace)
	}
	tt.Type("openai/gpt-6")
	clickField(t, tt, "Default agent")
	awaitSettings(t, tt, func() bool {
		return strings.Contains(fake.lastPost("/config"), `"model":"openai/gpt-6"`)
	}, "the config patch")
}

// The MCP page's tests live in settings_mcp_test.go.

// The Workspaces page imports a session archive into one workspace: the
// picker seam names the export zip, the upload carries the workspace field
// beside the archive, and the note reports the created and skipped counts.
func TestWorkspacesSettingsImportsASessionArchive(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("POST", "/api/v1/sessions/import", http.StatusCreated,
		`{"rootSessionID":"ses_0192f3a1-7b1c-7d2e-8f3a-123456789abc","sessionIDs":["ses_0192f3a1-7b1c-7d2e-8f3a-123456789abc"],"created":2,"skipped":1}`)
	archive := t.TempDir() + "/export.zip"
	if err := os.WriteFile(archive, []byte("PK\x03\x04 fixture archive"), 0o600); err != nil {
		t.Fatalf("write the fixture archive: %v", err)
	}
	h.d.cfg.PickArchive = func() (string, bool) { return archive, true }
	tt := settingsTester(t, h)
	tt.Frame()
	if err := tt.Click("Projects"); err != nil {
		t.Fatalf("open Workspaces: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Import sessions")
	}, "the workspace rows")
	if err := tt.Click("Import sessions"); err != nil {
		t.Fatalf("the import action is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Imported 2 sessions (1 already present).")
	}, "the import note")
	body := h.fake.lastPost("/import")
	if !strings.Contains(body, `name="workspaceID"`) || !strings.Contains(body, wireWorkspace) {
		t.Errorf("the upload lost the workspace field: %.200s", body)
	}
	if !strings.Contains(body, "PK\x03\x04 fixture archive") {
		t.Errorf("the upload lost the archive bytes: %.200s", body)
	}
}

// The Permissions page edits one saved rule's resource: the inline field
// prefills the current one, the save patches it, and the listing refetches.
func TestShellSettingsPermissionsEditsARule(t *testing.T) {
	h := newDesktopHarness(t)
	fake := h.fake
	fake.setRoute("GET", "/api/v1/permissions/saved", 200, `{"items":[
		{"id":"sr_0192f3a0-7b1c-7d2e-8f3a-123456789abc","workspaceID":"`+wireWorkspace+`",
		 "action":"shell","resource":"git status","effect":"allow","created":5}]}`)
	fake.setRoute("PATCH", "/api/v1/permissions/saved/sr_0192f3a0-7b1c-7d2e-8f3a-123456789abc", 200,
		`{"id":"sr_0192f3a0-7b1c-7d2e-8f3a-123456789abc","workspaceID":"`+wireWorkspace+`",
		 "action":"shell","resource":"git status --porcelain","effect":"allow","created":5}`)
	tt := settingsTester(t, h)
	tt.Frame()

	if err := tt.Click("Permissions"); err != nil {
		t.Fatalf("the Permissions category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "git status")
	}, "the saved rules")
	if err := tt.Click("Edit"); err != nil {
		t.Fatalf("Edit is not clickable: %v", err)
	}
	tt.Frame()
	field, ok := tt.AccessByRole(ui.RoleTextField, "")
	if !ok {
		t.Fatalf("the resource edit field is missing: %q", tt.Texts())
	}
	tt.ClickAt(field.Bounds.X+field.Bounds.W/2, field.Bounds.Y+field.Bounds.H/2)
	tt.Key(0, ui.KeyEnd)
	tt.Key(0, ui.KeyEnd)
	tt.Type(" --porcelain")
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("Save is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		body := fake.lastPost("/sr_0192f3a0-7b1c-7d2e-8f3a-123456789abc")
		return strings.Contains(body, `"resource":"git status --porcelain"`) &&
			fake.getHits("/api/v1/permissions/saved") >= 2 &&
			!textsContain(tt.Texts(), "Save")
	}, "the rule patch, its refetch, and the closed edit")
}
