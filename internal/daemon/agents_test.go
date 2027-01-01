package daemon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// agentsTestServer serves the API with a manager rooted in a temp home and
// the agent endpoints writing into a temp agents directory.
func agentsTestServer(t *testing.T) (*httptest.Server, *config.Manager, string, string) {
	t.Helper()

	base := t.TempDir()
	home := filepath.Join(base, "home")
	configHome := filepath.Join(base, "config")
	agentsDir := filepath.Join(configHome, "agents")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}

	manager := newTestConfigManager(t, config.Options{
		Home:         home,
		ConfigHome:   configHome,
		ScanInterval: 20 * time.Millisecond,
		Debounce:     40 * time.Millisecond,
	})

	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	handler := daemon.NewHandler(store, protocol.Meta{}, logger, agent.New(store, agent.Options{}), nil, false,
		daemon.WithConfig(manager), daemon.WithAgentFiles(agentsDir))
	generated, err := protocol.NewServer(handler)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(generated)
	t.Cleanup(ts.Close)
	return ts, manager, agentsDir, configHome
}

// agentsWorkspace registers one workspace and returns its ID.
func agentsWorkspace(t *testing.T, ts *httptest.Server) string {
	t.Helper()
	root := t.TempDir()
	body, err := json.Marshal(map[string]any{"root": root})
	if err != nil {
		t.Fatalf("marshal workspace: %v", err)
	}
	status, body := configRequest(t, http.MethodPost, ts.URL+"/api/v1/workspaces", string(body))
	if status != http.StatusCreated {
		t.Fatalf("create workspace status = %d (%s)", status, body)
	}
	var workspace protocol.Workspace
	if err := json.Unmarshal([]byte(body), &workspace); err != nil {
		t.Fatalf("decode workspace: %v (%s)", err, body)
	}
	return string(workspace.ID)
}

// agentsList reads a workspace's agent listing.
func agentsList(t *testing.T, ts *httptest.Server, workspace string) []protocol.AgentDefinition {
	t.Helper()
	status, body := configRequest(t, http.MethodGet,
		ts.URL+"/api/v1/workspaces/"+workspace+"/agents", "")
	if status != http.StatusOK {
		t.Fatalf("GET agents status = %d (%s)", status, body)
	}
	var list protocol.AgentDefinitionList
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("decode AgentDefinitionList: %v (%s)", err, body)
	}
	return list.Items
}

// agentItem finds one listing entry by ID.
func agentItem(t *testing.T, items []protocol.AgentDefinition, id string) protocol.AgentDefinition {
	t.Helper()
	for _, item := range items {
		if item.ID == id {
			return item
		}
	}
	t.Fatalf("the listing has no %q entry: %v", id, agentIDs(items))
	return protocol.AgentDefinition{}
}

func agentIDs(items []protocol.AgentDefinition) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, item.ID)
	}
	return out
}

// writeAgentFile writes one definition file into the agents directory.
func writeAgentFile(t *testing.T, dir, name, markdown string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir agents dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(markdown), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

// writeFile writes one config document into the config directory.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// readJSONFile parses one JSON document from the config directory.
func readJSONFile(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var tree map[string]any
	if err := json.Unmarshal(data, &tree); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return tree
}

// The listing is the merged set: the built-ins (the hidden maintenance ones
// excepted), the definition files by scope, and the inline configuration.
func TestListAgentDefinitionsShowsTheMergedSet(t *testing.T) {
	t.Parallel()

	ts, _, agentsDir, configHome := agentsTestServer(t)
	writeFile(t, filepath.Join(configHome, "artemis.jsonc"),
		`{"agents": {"solo": {"description": "Works alone", "prompt": "Work alone."}}}`)
	writeAgentFile(t, agentsDir, "reviewer.md",
		"---\nname: reviewer\ndescription: Reviews changes\n---\n\nInspect first.\n")
	root := t.TempDir()
	writeAgentFile(t, filepath.Join(root, ".artemis", "agents"), "projected.md",
		"---\nname: projected\ndescription: A project agent\n---\n\nHelp the repo.\n")
	body, err := json.Marshal(map[string]any{"root": root})
	if err != nil {
		t.Fatalf("marshal workspace: %v", err)
	}
	status, body := configRequest(t, http.MethodPost, ts.URL+"/api/v1/workspaces", string(body))
	if status != http.StatusCreated {
		t.Fatalf("create workspace status = %d (%s)", status, body)
	}
	var workspace protocol.Workspace
	if err := json.Unmarshal([]byte(body), &workspace); err != nil {
		t.Fatalf("decode workspace: %v", err)
	}

	items := agentsList(t, ts, string(workspace.ID))
	if item := agentItem(t, items, "build"); !item.Builtin || !item.Enabled ||
		string(item.Source) != "builtin" || string(item.Scope) != "global" {
		// The scope is what lets the settings page attach the override
		// controls to a built-in row; an empty scope hides them.
		t.Errorf("build = %+v, want an enabled global built-in", item)
	}
	if item := agentItem(t, items, "reviewer"); string(item.Source) != "file" ||
		string(item.Scope) != "global" || item.Path.Or("") == "" {
		t.Errorf("reviewer = %+v, want a global file profile", item)
	}
	if item := agentItem(t, items, "projected"); string(item.Scope) != "project" {
		t.Errorf("projected scope = %q, want project", item.Scope)
	}
	if item := agentItem(t, items, "solo"); string(item.Source) != "config" {
		t.Errorf("solo source = %q, want config", item.Source)
	}
	for _, item := range items {
		if item.ID == "compaction" {
			t.Errorf("the hidden maintenance agent %q is listed", item.ID)
		}
	}
}

// A disabled file profile stays listed with enabled false, so the page can
// offer to re-enable it.
func TestListAgentDefinitionsShowsDisabledFileAgents(t *testing.T) {
	t.Parallel()

	ts, _, agentsDir, configHome := agentsTestServer(t)
	writeFile(t, filepath.Join(configHome, "artemis.jsonc"), `{"disabled": ["reviewer"]}`)
	writeAgentFile(t, agentsDir, "reviewer.md",
		"---\nname: reviewer\ndescription: Reviews changes\n---\n\nInspect first.\n")
	workspace := agentsWorkspace(t, ts)

	item := agentItem(t, agentsList(t, ts, workspace), "reviewer")
	if item.Enabled {
		t.Errorf("reviewer = %+v, want enabled false while the disabled list carries it", item)
	}
	if item.Description != "Reviews changes" {
		t.Errorf("reviewer description = %q, want the file's own", item.Description)
	}
}

// A create renders, parses back, and writes the file; the name rules refuse
// the reserved IDs and the malformed ones, and an existing name conflicts.
func TestCreateAgentDefinition(t *testing.T) {
	t.Parallel()

	ts, _, agentsDir, _ := agentsTestServer(t)
	workspace := agentsWorkspace(t, ts)
	path := ts.URL + "/api/v1/workspaces/" + workspace + "/agents"

	status, body := configRequest(t, http.MethodPost, path,
		`{"name":"reviewer","description":"Reviews changes","prompt":"Inspect first.","tools":["read","edit"]}`)
	if status != http.StatusCreated {
		t.Fatalf("create status = %d (%s)", status, body)
	}
	var created protocol.AgentDefinition
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatalf("decode: %v (%s)", err, body)
	}
	if created.ID != "reviewer" || !created.Enabled {
		t.Errorf("created = %+v, want reviewer enabled", created)
	}
	data, err := os.ReadFile(filepath.Join(agentsDir, "reviewer.md"))
	if err != nil {
		t.Fatalf("read written file: %v", err)
	}
	markdown := string(data)
	if !strings.Contains(markdown, "name: reviewer") ||
		!strings.Contains(markdown, "Inspect first.") {
		t.Errorf("the file does not carry the frontmatter and prompt:\n%s", markdown)
	}
	if strings.Contains(markdown, "read, edit") {
		t.Errorf("the tools list is not the block form:\n%s", markdown)
	}

	status, body = configRequest(t, http.MethodPost, path,
		`{"name":"reviewer","description":"Again","prompt":"Again."}`)
	if status != http.StatusConflict {
		t.Errorf("duplicate create = %d, want 409 (%s)", status, body)
	}
	status, body = configRequest(t, http.MethodPost, path,
		`{"name":"build","description":"Built","prompt":"Built."}`)
	if status != http.StatusConflict {
		t.Errorf("reserved name = %d, want 409 (%s)", status, body)
	}
	status, body = configRequest(t, http.MethodPost, path,
		`{"name":"ab","description":"Short","prompt":"Short."}`)
	if status != http.StatusBadRequest {
		t.Errorf("short name = %d, want 400 (%s)", status, body)
	}
	status, body = configRequest(t, http.MethodPost, path,
		`{"name":"ok-name","description":"","prompt":"Body."}`)
	if status != http.StatusBadRequest {
		t.Errorf("empty description = %d, want 400 (%s)", status, body)
	}
}

// An update rewrites the file, carries the fields the request does not edit,
// and a rename moves the file and migrates the disabled entry.
func TestUpdateAgentDefinition(t *testing.T) {
	t.Parallel()

	ts, _, agentsDir, configHome := agentsTestServer(t)
	workspace := agentsWorkspace(t, ts)
	base := ts.URL + "/api/v1/workspaces/" + workspace + "/agents"
	writeFile(t, filepath.Join(configHome, "artemis.jsonc"), `{"disabled": ["editor"]}`)
	writeAgentFile(t, agentsDir, "editor.md",
		"---\nname: editor\ndescription: Edits files\nsteps: 7\npermission:\n  edit: deny\n---\n\nEdit carefully.\n")

	status, body := configRequest(t, http.MethodPut, base+"/editor",
		`{"name":"critic","description":"Edits files, renamed","prompt":"Edit carefully."}`)
	if status != http.StatusOK {
		t.Fatalf("update status = %d (%s)", status, body)
	}
	if _, err := os.Stat(filepath.Join(agentsDir, "editor.md")); !os.IsNotExist(err) {
		t.Errorf("the old file survived the rename: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(agentsDir, "critic.md"))
	if err != nil {
		t.Fatalf("read renamed file: %v", err)
	}
	markdown := string(data)
	if strings.Contains(markdown, "steps:") || !strings.Contains(markdown, "edit: deny") {
		t.Errorf("the rename kept legacy steps or dropped carried fields:\n%s", markdown)
	}
	status, body = configRequest(t, http.MethodGet, ts.URL+"/api/v1/config?workspaceID="+workspace, "")
	if status != http.StatusOK {
		t.Fatalf("GET config status = %d (%s)", status, body)
	}
	var cfg protocol.ConfigRevision
	if err := json.Unmarshal([]byte(body), &cfg); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	var disabled []string
	configValue(t, cfg.Values, "disabled", &disabled)
	if len(disabled) != 1 || disabled[0] != "critic" {
		t.Errorf("disabled = %v, want the entry migrated to critic", disabled)
	}

	item := agentItem(t, agentsList(t, ts, workspace), "critic")
	if item.Enabled {
		t.Errorf("critic = %+v, want it still disabled after the rename", item)
	}

	// An unknown ID is not found; a built-in is refused.
	status, _ = configRequest(t, http.MethodPut, base+"/nowhere",
		`{"name":"someone","description":"D","prompt":"P."}`)
	if status != http.StatusNotFound {
		t.Errorf("update of an unknown ID = %d, want 404", status)
	}
	status, _ = configRequest(t, http.MethodPut, base+"/build",
		`{"name":"build","description":"D","prompt":"P."}`)
	if status != http.StatusConflict {
		t.Errorf("update of a built-in = %d, want 409", status)
	}
}

// The enable switch splices the disabled list; a built-in, an inline agent,
// and a project file refuse it.
func TestPatchAgentDefinitionToggles(t *testing.T) {
	t.Parallel()

	ts, _, agentsDir, configHome := agentsTestServer(t)
	root := t.TempDir()
	writeAgentFile(t, filepath.Join(root, ".artemis", "agents"), "projected.md",
		"---\nname: projected\ndescription: A project agent\n---\n\nHelp the repo.\n")
	body, err := json.Marshal(map[string]any{"root": root})
	if err != nil {
		t.Fatalf("marshal workspace: %v", err)
	}
	status, body := configRequest(t, http.MethodPost, ts.URL+"/api/v1/workspaces", string(body))
	if status != http.StatusCreated {
		t.Fatalf("create workspace status = %d (%s)", status, body)
	}
	var workspace protocol.Workspace
	if err := json.Unmarshal([]byte(body), &workspace); err != nil {
		t.Fatalf("decode workspace: %v", err)
	}
	writeAgentFile(t, agentsDir, "reviewer.md",
		"---\nname: reviewer\ndescription: Reviews changes\n---\n\nInspect first.\n")
	writeFile(t, filepath.Join(configHome, "artemis.jsonc"),
		`{"agents": {"solo": {"description": "Works alone", "prompt": "Work alone."}}}`)

	base := ts.URL + "/api/v1/workspaces/" + string(workspace.ID) + "/agents"
	status, body = configRequest(t, http.MethodPatch, base+"/reviewer", `{"enabled": false}`)
	if status != http.StatusOK {
		t.Fatalf("disable status = %d (%s)", status, body)
	}
	var patched protocol.AgentDefinition
	if err := json.Unmarshal([]byte(body), &patched); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if patched.Enabled {
		t.Errorf("patched = %+v, want enabled false", patched)
	}
	tree := readJSONFile(t, filepath.Join(configHome, "artemis.jsonc"))
	disabled, _ := tree["disabled"].([]any)
	if len(disabled) != 1 || disabled[0] != "reviewer" {
		t.Errorf("disabled = %v, want [reviewer]", disabled)
	}

	status, _ = configRequest(t, http.MethodPatch, base+"/build", `{"enabled": false}`)
	if status != http.StatusConflict {
		t.Errorf("toggle of built-in = %d, want 409", status)
	}
	// A project definition file in the selected root now toggles like a global
	// file via the global disabled list; an outside `root` param is refused.
	status, body = configRequest(t, http.MethodPatch, base+"/projected", `{"enabled": false}`)
	if status != http.StatusOK {
		t.Fatalf("toggle of project file in root = %d (%s), want 200", status, body)
	}
	outsideRoot := t.TempDir()
	status, _ = configRequest(t, http.MethodPatch, base+"/reviewer?root="+url.QueryEscape(outsideRoot), `{"enabled": true}`)
	if status != http.StatusBadRequest {
		t.Errorf("patch with a root outside the project's roots = %d, want 400", status)
	}
	// An inline configuration agent toggles like a file: the disabled list
	// removes it from the resolution.
	status, body = configRequest(t, http.MethodPatch, base+"/solo", `{"enabled": false}`)
	if status != http.StatusOK {
		t.Fatalf("inline toggle status = %d (%s)", status, body)
	}
	if err := json.Unmarshal([]byte(body), &patched); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if patched.Enabled {
		t.Errorf("inline patched = %+v, want enabled false", patched)
	}
	tree = readJSONFile(t, filepath.Join(configHome, "artemis.jsonc"))
	disabled, _ = tree["disabled"].([]any)
	disSet := map[string]bool{}
	for _, d := range disabled {
		if s, ok := d.(string); ok {
			disSet[s] = true
		}
	}
	if len(disSet) != 3 || !disSet["reviewer"] || !disSet["projected"] || !disSet["solo"] {
		t.Errorf("disabled = %v, want reviewer, projected, and solo disabled", disabled)
	}
	status, _ = configRequest(t, http.MethodPatch, base+"/nowhere", `{"enabled": false}`)
	if status != http.StatusNotFound {
		t.Errorf("toggle of an unknown ID = %d, want 404", status)
	}
}

// A model or thought-level override splices the global configuration's
// inline agents map for a built-in or inline profile, merges over a
// hand-written entry, and clears with an empty value.
func TestPatchAgentDefinitionOverrides(t *testing.T) {
	t.Parallel()

	ts, _, agentsDir, configHome := agentsTestServer(t)
	workspace := agentsWorkspace(t, ts)
	base := ts.URL + "/api/v1/workspaces/" + workspace + "/agents"
	writeFile(t, filepath.Join(configHome, "artemis.jsonc"),
		`{"agents": {"solo": {"description": "Works alone", "prompt": "Work alone."}}}`)

	// A built-in's override creates its inline entry.
	status, body := configRequest(t, http.MethodPatch, base+"/build",
		`{"model":"local/main","thoughtLevel":"high"}`)
	if status != http.StatusOK {
		t.Fatalf("builtin override status = %d (%s)", status, body)
	}
	var patched protocol.AgentDefinition
	if err := json.Unmarshal([]byte(body), &patched); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if patched.Model.Or("") != "local/main" || patched.ThoughtLevel.Or("") != "high" {
		t.Errorf("patched = %+v, want the merged override", patched)
	}
	tree := readJSONFile(t, filepath.Join(configHome, "artemis.jsonc"))
	build, _ := tree["agents"].(map[string]any)["build"].(map[string]any)
	if build == nil || build["model"] != "local/main" || build["thoughtLevel"] != "high" {
		t.Errorf("the builtin override entry = %v, want model and thoughtLevel", build)
	}

	// An inline agent's override merges into its hand-written entry.
	status, _ = configRequest(t, http.MethodPatch, base+"/solo", `{"model":"local/small"}`)
	if status != http.StatusOK {
		t.Fatalf("inline override status = %d", status)
	}
	tree = readJSONFile(t, filepath.Join(configHome, "artemis.jsonc"))
	solo, _ := tree["agents"].(map[string]any)["solo"].(map[string]any)
	if solo == nil || solo["description"] != "Works alone" || solo["prompt"] != "Work alone." || solo["model"] != "local/small" {
		t.Errorf("the inline override merged = %v, want the fields kept and the model added", solo)
	}

	// An empty value clears the key; a cleared entry disappears.
	status, _ = configRequest(t, http.MethodPatch, base+"/solo", `{"model":""}`)
	if status != http.StatusOK {
		t.Fatalf("clear status = %d", status)
	}
	tree = readJSONFile(t, filepath.Join(configHome, "artemis.jsonc"))
	solo, _ = tree["agents"].(map[string]any)["solo"].(map[string]any)
	if solo == nil || solo["model"] != nil {
		t.Errorf("the cleared model key survived: %v", solo)
	}
	// A file agent refuses the override: its values ride the write request.
	writeAgentFile(t, agentsDir, "reviewer.md",
		"---\nname: reviewer\ndescription: Reviews changes\n---\n\nInspect first.\n")
	status, _ = configRequest(t, http.MethodPatch, base+"/reviewer", `{"model":"local/main"}`)
	if status != http.StatusConflict {
		t.Errorf("override of a file agent = %d, want 409", status)
	}
	status, _ = configRequest(t, http.MethodPatch, base+"/nowhere", `{"model":"local/main"}`)
	if status != http.StatusNotFound {
		t.Errorf("override of an unknown ID = %d, want 404", status)
	}
}

// A delete removes the file and cleans the disabled entry.
func TestDeleteAgentDefinition(t *testing.T) {
	t.Parallel()

	ts, _, agentsDir, configHome := agentsTestServer(t)
	workspace := agentsWorkspace(t, ts)
	base := ts.URL + "/api/v1/workspaces/" + workspace + "/agents"
	writeFile(t, filepath.Join(configHome, "artemis.jsonc"), `{"disabled": ["reviewer"]}`)
	writeAgentFile(t, agentsDir, "reviewer.md",
		"---\nname: reviewer\ndescription: Reviews changes\n---\n\nInspect first.\n")

	status, body := configRequest(t, http.MethodDelete, base+"/reviewer", "")
	if status != http.StatusNoContent {
		t.Fatalf("delete status = %d (%s)", status, body)
	}
	if _, err := os.Stat(filepath.Join(agentsDir, "reviewer.md")); !os.IsNotExist(err) {
		t.Errorf("the file survived the delete: %v", err)
	}
	tree := readJSONFile(t, filepath.Join(configHome, "artemis.jsonc"))
	if tree["disabled"] != nil {
		t.Errorf("disabled = %v, want the entry cleaned", tree["disabled"])
	}
	status, body = configRequest(t, http.MethodDelete, base+"/reviewer", "")
	if status != http.StatusNotFound {
		t.Errorf("second delete = %d, want 404 (%s)", status, body)
	}
	status, body = configRequest(t, http.MethodDelete, base+"/build", "")
	if status != http.StatusConflict {
		t.Errorf("delete of a built-in = %d, want 409 (%s)", status, body)
	}
}

// Without the agents directory the write endpoints report unavailable, and
// the listing is the resolution without file profiles.
func TestAgentEndpointsWithoutTheAgentsDirectory(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	configHome := filepath.Join(base, "config")
	if err := os.MkdirAll(configHome, 0o755); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}
	manager := newTestConfigManager(t, config.Options{Home: filepath.Join(base, "home"), ConfigHome: configHome})
	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	handler := daemon.NewHandler(store, protocol.Meta{}, logger, agent.New(store, agent.Options{}), nil, false,
		daemon.WithConfig(manager))
	generated, err := protocol.NewServer(handler)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(generated)
	t.Cleanup(ts.Close)

	workspace, err := store.RegisterWorkspace(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	status, _ := configRequest(t, http.MethodPost,
		ts.URL+"/api/v1/workspaces/"+string(workspace.ID)+"/agents",
		`{"name":"reviewer","description":"D","prompt":"P."}`)
	if status != http.StatusServiceUnavailable {
		t.Errorf("create without the directory = %d, want 503", status)
	}
}
