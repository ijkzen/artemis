package clientkit_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// The settings endpoints the desktop's Settings window drives: the provider
// editor's documents, the devices and pairing routes, the saved rules, the
// config API, the MCP management routes, and the write-only provider
// credential endpoint. Each method posts to its documented path and decodes
// its documented shape.

func TestConnectionProviderDocumentReadsTheEditorDocument(t *testing.T) {
	fake := newCmdServer()
	fake.answer("/openai", http.StatusOK, `{"id":"openai","revision":"cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"source":"configured","provider":{"name":"OpenAI","protocol":"openai-chat","baseURL":"https://api.example.test/v1",
		"auth":{"type":"store"},"disabled":false}}`)
	conn := newCmdConn(t, fake)

	doc, err := conn.ProviderDocument(context.Background(), "openai")
	if err != nil {
		t.Fatalf("ProviderDocument: %v", err)
	}
	if doc.ID != "openai" || doc.Source != protocol.ProviderDocumentSourceConfigured {
		t.Errorf("document = %+v, want the openai configured document", doc)
	}
	if doc.Provider.BaseURL != "https://api.example.test/v1" {
		t.Errorf("base URL = %q, want the configured endpoint", doc.Provider.BaseURL)
	}
}

func TestConnectionPutProviderDocumentWritesTheStructuredBody(t *testing.T) {
	fake := newCmdServer()
	fake.answer("/openai", http.StatusOK, `{"id":"openai","revision":"cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"source":"configured","provider":{"protocol":"openai-responses","baseURL":"https://api.example.test/v1",
		"auth":{"type":"store"},"disabled":false}}`)
	conn := newCmdConn(t, fake)

	doc, err := conn.PutProviderDocument(context.Background(), "openai", &protocol.ProviderWrite{
		BaseRevision: "cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Provider: protocol.ProviderDetail{
			Name:     protocol.NewOptString("OpenAI"),
			Protocol: "openai-responses",
			BaseURL:  "https://api.example.test/v1",
			Auth: protocol.ProviderDetailAuth{
				Type: "store",
				Env:  []string{},
			},
		},
	})
	if err != nil {
		t.Fatalf("PutProviderDocument: %v", err)
	}
	if doc.Revision != "cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" {
		t.Errorf("revision = %q, want the written revision", doc.Revision)
	}
	body := fake.lastPost("/openai")
	if !strings.Contains(body, `"baseRevision":"cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`) {
		t.Errorf("the write body lost the base revision: %s", body)
	}
	if !strings.Contains(body, `"type":"store"`) {
		t.Errorf("the write body lost the auth: %s", body)
	}
}

func TestConnectionDeleteProviderDocumentCarriesTheRevision(t *testing.T) {
	fake := newCmdServer()
	fake.answer("/openai", http.StatusNoContent, "")
	conn := newCmdConn(t, fake)

	if err := conn.DeleteProviderDocument(context.Background(), "openai",
		"cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"); err != nil {
		t.Fatalf("DeleteProviderDocument: %v", err)
	}
	for deadline := 0; deadline < 100; deadline++ {
		if queries := fake.queriesOf("/openai"); len(queries) > 0 {
			if !strings.Contains(queries[len(queries)-1], "baseRevision=cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa") {
				t.Fatalf("the delete query lost the revision: %s", queries[len(queries)-1])
			}
			return
		}
	}
	t.Fatalf("the delete never reached the endpoint")
}

func TestConnectionDevicesListsAndRevokes(t *testing.T) {
	fake := newCmdServer()
	fake.answer("/devices", http.StatusOK, `{"items":[{"id":"dev_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
		"name":"Phone","createdAt":5}]}`)
	fake.answer("/dev_0192f3a0-7b1c-7d2e-8f3a-123456789abc", http.StatusNoContent, "")
	conn := newCmdConn(t, fake)

	list, err := conn.Devices(context.Background())
	if err != nil {
		t.Fatalf("Devices: %v", err)
	}
	if len(list.Items) != 1 || list.Items[0].Name != "Phone" {
		t.Fatalf("devices = %+v, want the one phone", list.Items)
	}
	if err := conn.RevokeDevice(context.Background(), string(list.Items[0].ID)); err != nil {
		t.Fatalf("RevokeDevice: %v", err)
	}
}

func TestConnectionPairMintsTheCode(t *testing.T) {
	fake := newCmdServer()
	fake.answer("/pair", http.StatusOK, `{"code":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"expiresAt":10,"server":{"endpoint":"https://artemis.example.test","protocolVersion":"1.0.0",
		"serverVersion":"1","fingerprint":"sha256:0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"},
		"link":{"kind":"direct","endpoint":"https://artemis.example.test"}}`)
	conn := newCmdConn(t, fake)

	grant, err := conn.Pair(context.Background())
	if err != nil {
		t.Fatalf("Pair: %v", err)
	}
	if grant.Code == "" || grant.Server.Fingerprint == "" {
		t.Errorf("grant = %+v, want a code and a fingerprint", grant)
	}
}

func TestConnectionSavedRulesListAndDelete(t *testing.T) {
	fake := newCmdServer()
	fake.answer("/saved", http.StatusOK, `{"items":[{"id":"sr_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
		"workspaceID":"ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc","action":"shell","resource":"git status",
		"effect":"allow","created":5}]}`)
	fake.answer("/sr_0192f3a0-7b1c-7d2e-8f3a-123456789abc", http.StatusNoContent, "")
	conn := newCmdConn(t, fake)

	list, err := conn.SavedRules(context.Background(), "ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc")
	if err != nil {
		t.Fatalf("SavedRules: %v", err)
	}
	if len(list.Items) != 1 {
		t.Fatalf("rules = %+v, want the one rule", list.Items)
	}
	if err := conn.DeleteSavedRule(context.Background(), string(list.Items[0].ID),
		"ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc"); err != nil {
		t.Fatalf("DeleteSavedRule: %v", err)
	}
}

func TestConnectionConfigReadsAndPatches(t *testing.T) {
	fake := newCmdServer()
	fake.answer("/config", http.StatusOK, `{"revision":"cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","scope":"global",
		"sources":[],"diagnostics":[],"values":{},"updated":1}`)
	conn := newCmdConn(t, fake)

	revision, err := conn.Config(context.Background())
	if err != nil {
		t.Fatalf("Config: %v", err)
	}
	if revision.Revision != "cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Errorf("revision = %q, want the config revision", revision.Revision)
	}
	fake.answer("/config", http.StatusOK, `{"revision":"cfg_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","scope":"global",
		"sources":[],"diagnostics":[],"values":{},"updated":2}`)
	if _, err := conn.PatchConfig(context.Background(), &protocol.ConfigPatch{
		Model: protocol.NewOptString("openai/gpt-5"),
	}); err != nil {
		t.Fatalf("PatchConfig: %v", err)
	}
	if body := fake.lastPost("/config"); !strings.Contains(body, `"model":"openai/gpt-5"`) {
		t.Errorf("the patch body lost the model: %s", body)
	}
}

func TestConnectionMCPServersListEnableDisableDeleteCreate(t *testing.T) {
	fake := newCmdServer()
	fake.answer("/mcp", http.StatusOK, `{"servers":[{"name":"context7","source":"global","state":"connected",
		"toolCount":2,"tools":[]}]}`)
	fake.answer("/connect", http.StatusOK, `{"servers":[]}`)
	fake.answer("/disconnect", http.StatusOK, `{"servers":[]}`)
	fake.answer("/context7", http.StatusNoContent, "")
	conn := newCmdConn(t, fake)
	workspace := protocol.ID("ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc")

	list, err := conn.MCPServers(context.Background(), string(workspace))
	if err != nil {
		t.Fatalf("MCPServers: %v", err)
	}
	if len(list.Servers) != 1 || list.Servers[0].Name != "context7" {
		t.Fatalf("servers = %+v, want context7", list.Servers)
	}
	if err := conn.EnableMCPServer(context.Background(), string(workspace), "context7", "hash-1"); err != nil {
		t.Fatalf("EnableMCPServer: %v", err)
	}
	if body := fake.lastPost("/connect"); !strings.Contains(body, `"targetHash":"hash-1"`) {
		t.Errorf("the enable body lost the target hash: %s", body)
	}
	if err := conn.DisableMCPServer(context.Background(), string(workspace), "context7"); err != nil {
		t.Fatalf("DisableMCPServer: %v", err)
	}
	if err := conn.DeleteMCPServer(context.Background(), string(workspace), "context7"); err != nil {
		t.Fatalf("DeleteMCPServer: %v", err)
	}
}

func TestConnectionStoreProviderCredentialNeverReads(t *testing.T) {
	fake := newCmdServer()
	fake.answer("/openai", http.StatusNoContent, "")
	conn := newCmdConn(t, fake)

	if err := conn.StoreProviderCredential(context.Background(), "openai", "sk-value"); err != nil {
		t.Fatalf("StoreProviderCredential: %v", err)
	}
	if body := fake.lastPost("/openai"); !strings.Contains(body, `"value":"sk-value"`) {
		t.Errorf("the credential body lost the value: %s", body)
	}
	if err := conn.DeleteProviderCredential(context.Background(), "openai"); err != nil {
		t.Fatalf("DeleteProviderCredential: %v", err)
	}
}

// queriesOf returns the raw query strings recorded for a path suffix.
func (f *cmdServer) queriesOf(suffix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.queries[suffix]...)
}

func TestConnectionSkillDefinitionsReadTheCatalog(t *testing.T) {
	fake := newCmdServer()
	fake.answer("/skill-definitions", http.StatusOK, `{"items":[
		{"id":"deploy","name":"deploy","description":"Ship it","scope":"global","source":"file",
		 "path":"/home/user/.artemis/skills/deploy/SKILL.md","enabled":true},
		{"id":"foreign","name":"foreign","description":"Foreign","scope":"global","source":"compat",
		 "path":"/home/user/.claude/skills/foreign/SKILL.md","enabled":false}],
		"diagnostics":[{"severity":"error","code":"config_skill_unavailable",
		 "path":"skills.broken","source":"/x","message":"skill definition could not be read"}]}`)
	conn := newCmdConn(t, fake)

	list, err := conn.SkillDefinitions(context.Background(), "ws-1")
	if err != nil {
		t.Fatalf("SkillDefinitions: %v", err)
	}
	if len(list.Items) != 2 || list.Items[0].ID != "deploy" || !list.Items[0].Enabled {
		t.Errorf("items = %+v, want deploy and foreign", list.Items)
	}
	if list.Items[1].Source != protocol.SkillDefinitionSourceCompat {
		t.Errorf("foreign source = %q, want compat", list.Items[1].Source)
	}
	if len(list.Diagnostics) != 1 || list.Diagnostics[0].Code != "config_skill_unavailable" {
		t.Errorf("diagnostics = %+v, want the unavailable finding", list.Diagnostics)
	}
}

func TestConnectionCreateSkillDefinitionPostsTheBody(t *testing.T) {
	fake := newCmdServer()
	fake.answer("/skill-definitions", http.StatusCreated, `{"id":"release-notes","name":"release-notes",
		"description":"Write release notes","scope":"global","source":"file",
		"path":"/home/user/.artemis/skills/release-notes/SKILL.md","enabled":true}`)
	conn := newCmdConn(t, fake)

	item, err := conn.CreateSkillDefinition(context.Background(), "ws-1", clientkit.SkillInput{
		Name: "Release-Notes", Description: "Write release notes", Body: "Follow the checklist.",
	})
	if err != nil {
		t.Fatalf("CreateSkillDefinition: %v", err)
	}
	if item.ID != "release-notes" || item.Source != protocol.SkillDefinitionSourceFile {
		t.Errorf("created = %+v, want the release-notes file skill", item)
	}
	body := fake.lastPost("/skill-definitions")
	if !strings.Contains(body, `"name":"Release-Notes"`) ||
		!strings.Contains(body, `"body":"Follow the checklist."`) {
		t.Errorf("the create body lost fields: %s", body)
	}
}

func TestConnectionSetSkillEnabledPatchesAndDeletesTheSkill(t *testing.T) {
	fake := newCmdServer()
	fake.answer("/deploy", http.StatusOK, `{"id":"deploy","name":"deploy",
		"description":"Ship it","scope":"global","source":"file",
		"path":"/home/user/.artemis/skills/deploy/SKILL.md","enabled":false}`)
	conn := newCmdConn(t, fake)

	item, err := conn.SetSkillEnabled(context.Background(), "ws-1", "deploy", false)
	if err != nil {
		t.Fatalf("SetSkillEnabled: %v", err)
	}
	if item.Enabled {
		t.Errorf("the patched skill reports enabled")
	}
	if body := fake.lastPost("/deploy"); !strings.Contains(body, `"enabled":false`) {
		t.Errorf("the patch body lost the flag: %s", body)
	}
	if err := conn.DeleteSkillDefinition(context.Background(), "ws-1", "deploy"); err != nil {
		t.Fatalf("DeleteSkillDefinition: %v", err)
	}
}

func TestConnectionCreateMCPServerWritesTheWholeDeclaration(t *testing.T) {
	fake := newCmdServer()
	fake.answer("/mcp", http.StatusOK, `{"servers":[]}`)
	conn := newCmdConn(t, fake)
	workspace := protocol.ID("ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc")

	// A create sends no replace query and leaves the enabled field unset.
	if err := conn.CreateMCPServer(context.Background(), string(workspace), clientkit.MCPServerInput{
		Name: "memory", Kind: "stdio", Command: []string{"npx", "-y", "mem"},
	}); err != nil {
		t.Fatalf("CreateMCPServer: %v", err)
	}
	body := fake.lastPost("/mcp")
	for _, want := range []string{`"name":"memory"`, `"type":"stdio"`, `"command":["npx","-y","mem"]`} {
		if !strings.Contains(body, want) {
			t.Errorf("the create body lost %q: %s", want, body)
		}
	}
	if strings.Contains(body, `"enabled"`) {
		t.Errorf("a create wrote the enabled field: %s", body)
	}
	if strings.Contains(body, `"protocolVersion"`) || strings.Contains(body, `"isolation"`) {
		t.Errorf("a create wrote unset settings: %s", body)
	}
	for _, query := range fake.queriesOf("/mcp") {
		if strings.Contains(query, "replace") {
			t.Errorf("a create carried a replace query: %q", query)
		}
	}

	// An edit carries replace=true, the off switch, the timeout, the env and
	// headers objects, and the protocol and isolation choices.
	if err := conn.CreateMCPServer(context.Background(), string(workspace), clientkit.MCPServerInput{
		Name: "memory", Kind: "http", URL: "https://mcp.example.test/mcp",
		TimeoutMs:       30000,
		Env:             map[string]string{"KEY": "value"},
		Headers:         map[string]string{"Authorization": "Bearer x"},
		ProtocolVersion: "legacy", Isolation: "workspace",
		Replace: true, Disabled: true,
	}); err != nil {
		t.Fatalf("CreateMCPServer: %v", err)
	}
	body = fake.lastPost("/mcp")
	for _, want := range []string{
		`"type":"http"`, `"url":"https://mcp.example.test/mcp"`, `"timeoutMs":30000`,
		`"env":{"KEY":"value"}`, `"headers":{"Authorization":"Bearer x"}`, `"enabled":false`,
		`"protocolVersion":"legacy"`, `"isolation":"workspace"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the replace body lost %q: %s", want, body)
		}
	}
	replaced := false
	for _, query := range fake.queriesOf("/mcp") {
		if strings.Contains(query, "replace=true") {
			replaced = true
		}
	}
	if !replaced {
		t.Errorf("the edit carried no replace query: %q", fake.queriesOf("/mcp"))
	}
}
