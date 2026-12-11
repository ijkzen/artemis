package ui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// The Settings window's pages: all twelve categories render, and the
// documented actions — devices and revocation, the pairing link, the
// provider editor's write and credential, the saved rule's deletion, the
// config allowlist — reach their endpoints.

// settingsTester starts the Settings window's view in a tester.
func settingsTester(t *testing.T, h *desktopHarness) *ui.Tester {
	// The tester is taller than the 600-high window so the settings pages'
	// lower controls are reachable without a scroll helper.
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
	deadline := time.Now().Add(10 * time.Second)
	for !until() {
		if time.Now().After(deadline) {
			t.Fatalf("%s never happened: %q", what, tt.Texts())
		}
		tt.Frame()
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
	// Agents, Commands, and Skills are read-only.
	for _, category := range []string{"agents", "commands", "skills"} {
		if err := tt.Click(msgAt(category)); err != nil {
			t.Fatalf("the %s category is not clickable: %v", category, err)
		}
		tt.Frame()
		if !textsContain(tt.Texts(), "read-only") {
			t.Errorf("the %s page does not say it is read-only: %q", category, tt.Texts())
		}
	}
}

// msgAt names one settings category in the default locale.
func msgAt(category string) string {
	switch category {
	case "general":
		return "General"
	case "notifications":
		return "Notifications"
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
		return "MCP"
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
	h.fake.setRoute("GET", "/api/v1/config", 200, `{"revision":"cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"scope":"global","sources":[],"diagnostics":[],"values":{},"updated":5}`)
	tt := settingsTester(t, h)
	tt.Frame()

	if err := tt.Click("Commands"); err != nil {
		t.Fatalf("the Commands category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "No commands in this workspace")
	}, "the commands page")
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

// The Servers page shows the registry, pairs through the minted link, lists
// the paired devices, and revokes one.
func TestShellSettingsServersPairsAndRevokes(t *testing.T) {
	h := newDesktopHarness(t)
	fake := h.fake
	fake.setRoute("GET", "/api/v1/devices", 200, `{"items":[
		{"id":"dev_0192f3a0-7b1c-7d2e-8f3a-123456789abc","name":"Phone","createdAt":5}]}`)
	fake.setRoute("POST", "/api/v1/pair", 200, `{"code":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"expiresAt":10,"server":{"endpoint":"https://artemis.example.test","protocolVersion":"1.0.0",
		"serverVersion":"1","fingerprint":"sha256:0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"},
		"link":{"kind":"direct","endpoint":"https://artemis.example.test"},
		"pairLink":"artemis://pair?version=1&endpoint=https%3A%2F%2Fartemis.example.test%3A443&code=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA&fingerprint=sha256%3A0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20&protocol=1"}`)
	// The Servers page is taller than the 600-high window; the tester needs
	// the extra height to reach the device row without a scroll helper.
	tt := ui.NewTester(func(c *ui.Context) { h.d.settingsView(c) }, 840, 1200)
	tt.Frame()

	if err := tt.Click("Servers"); err != nil {
		t.Fatalf("the Servers category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Phone")
	}, "the device list")

	// Pairing mints the link the page shows.
	if err := tt.Click("Mint a pairing link"); err != nil {
		t.Fatalf("Mint a pairing link is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return fake.postHits("/pair") > 0
	}, "the pairing mint")
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Pairing link")
	}, "the pairing link")

	// The devices row carries its revoke, and revoking reaches the endpoint.
	if err := tt.Click("Revoke"); err != nil {
		t.Fatalf("Revoke is not clickable: %v", err)
	}
	tt.Frame()
	awaitSettings(t, tt, func() bool {
		return fake.deleteHits("/dev_0192f3a0-7b1c-7d2e-8f3a-123456789abc") > 0
	}, "the revoke")
}

// The Providers page opens the editor, and a save writes the structured PUT
// with the revision it read; the credential goes through its own endpoint.
func TestShellSettingsProvidersEditorWrites(t *testing.T) {
	h := newDesktopHarness(t)
	fake := h.fake
	revision := "cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	fake.setRoute("GET", "/api/v1/providers", 200, `{"providers":[
		{"id":"openai","name":"OpenAI","protocol":"openai-chat","baseURL":"https://api.example.test/v1",
		 "available":true,"auth":{"type":"store","configured":true,"source":"store"}}]}`)
	fake.setRoute("GET", "/api/v1/providers/openai", 200, fmt.Sprintf(
		`{"id":"openai","revision":%q,"source":"configured","provider":{"name":"OpenAI",
		 "protocol":"openai-chat","baseURL":"https://api.example.test/v1","auth":{"type":"store"},
		 "disabled":false}}`, revision))
	fake.setRoute("PUT", "/api/v1/providers/openai", 200, `{"id":"openai","revision":"cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","source":"configured",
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

	// The credential goes through the write-only endpoint, and its value is
	// never in the provider document.
	clickField(t, tt, "Credential value")
	tt.Type("sk-credential-canary")
	tt.Frame()
	if err := tt.Click("Store credential"); err != nil {
		t.Fatalf("Store credential is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		body := fake.lastPost("/openai")
		return strings.Contains(body, `"value":"sk-credential-canary"`) &&
			textsContain(tt.Texts(), "Credential stored")
	}, "the credential store")

	// Save writes the structured PUT carrying the base revision. The form is
	// dirty only after a field changes.
	if err := tt.Click("OpenAI Chat"); err != nil {
		t.Fatalf("the protocol select is not clickable: %v", err)
	}
	if err := tt.ChooseMenuItem("OpenAI Responses"); err != nil {
		t.Fatalf("choose the protocol: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("Save is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		body := fake.lastPost("/openai")
		return strings.Contains(body, `"baseRevision":"`+revision+`"`)
	}, "the provider write")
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
		 "available":true,"source":"configured","auth":{"type":"store","configured":true,"source":"store"}},
		{"id":"openai","name":"OpenAI","protocol":"openai-chat","baseURL":"https://api.example.test/v1",
		 "available":false,"source":"catalog","auth":{"type":"store","configured":false}}]}`)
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
		{"Provider ID", "my-gateway"},
		{"Name", "My gateway"},
		{"Base URL", "https://api.example.test/v1"},
	} {
		clickField(t, tt, field.label)
		tt.Type(field.value)
	}
	tt.Frame()
	if err := tt.Click("Create provider"); err != nil {
		t.Fatalf("Create provider is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return strings.Contains(fake.lastPost("/providers"), `"id":"my-gateway"`) &&
			textsContain(tt.Texts(), "My gateway")
	}, "the provider create")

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

	// The Agents and Skills read-only pages read the same resolution.
	if err := tt.Click("Agents"); err != nil {
		t.Fatalf("the Agents category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "build")
	}, "the agents page")
	if err := tt.Click("Skills"); err != nil {
		t.Fatalf("the Skills category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "review")
	}, "the skills page")

	// The allowlist applies: the model changes through the PATCH endpoint.
	if err := tt.Click("Config"); err != nil {
		t.Fatalf("the Config category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Default model")
	}, "the config form")
	if err := tt.Click("Default model"); err != nil {
		t.Fatalf("focus the model field: %v", err)
	}
	// The field carries the current model: clear it, then type the new one.
	for i := 0; i < len("openai/gpt-5"); i++ {
		tt.Key(0, ui.KeyBackspace)
	}
	tt.Type("openai/gpt-6")
	if err := tt.Click("Apply"); err != nil {
		t.Fatalf("Apply is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return strings.Contains(fake.lastPost("/config"), `"model":"openai/gpt-6"`)
	}, "the config patch")
}

// The MCP page lists the workspace's servers and manages them.
func TestShellSettingsMCPManagesServers(t *testing.T) {
	h := newDesktopHarness(t)
	fake := h.fake
	fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/mcp", 200, `{"servers":[
		{"name":"context7","source":"project","state":"needs_approval","toolCount":0,"tools":[],
		 "targetHash":"hash-1","command":["npx","-y","context7-mcp"]},
		{"name":"docs-http","source":"project","state":"needs_approval","toolCount":0,"tools":[],
		 "targetHash":"hash-2","url":"https://mcp.example.test/sse"},
		{"name":"filesystem","source":"global","state":"connected","toolCount":2,"tools":[]}]}`)
	fake.setRoute("POST", "/api/v1/workspaces/"+wireWorkspace+"/mcp/context7/connect", 200, `{"servers":[]}`)
	fake.setRoute("DELETE", "/api/v1/workspaces/"+wireWorkspace+"/mcp/filesystem", 204, "")
	tt := settingsTester(t, h)
	tt.Frame()

	if err := tt.Click("MCP"); err != nil {
		t.Fatalf("the MCP category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "context7") && textsContain(tt.Texts(), "filesystem")
	}, "the MCP servers")

	// The exact command and URL the user is approving show, element by
	// element, before any enable.
	if !textsContain(tt.Texts(), "npx") || !textsContain(tt.Texts(), "context7-mcp") {
		t.Errorf("the stdio argv is missing: %q", tt.Texts())
	}
	if !textsContain(tt.Texts(), "https://mcp.example.test/sse") {
		t.Errorf("the HTTP endpoint is missing: %q", tt.Texts())
	}

	// The project server enables with its target hash; the global one
	// deletes.
	if err := tt.Click("Enable"); err != nil {
		t.Fatalf("Enable is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return strings.Contains(fake.lastPost("/connect"), `"targetHash":"hash-1"`)
	}, "the enable")
	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("Delete is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return fake.postHits("/filesystem") > 0
	}, "the MCP delete")
}
