package daemon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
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

// commandsTestServer serves the API with a manager rooted in a temp home and
// the command endpoints writing into a temp commands directory.
func commandsTestServer(t *testing.T) (*httptest.Server, *config.Manager, string, string) {
	t.Helper()

	base := t.TempDir()
	home := filepath.Join(base, "home")
	configHome := filepath.Join(base, "config")
	commandsDir := filepath.Join(configHome, "commands")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}

	manager := config.New(config.Options{
		Home:         home,
		ConfigHome:   configHome,
		ScanInterval: 20 * time.Millisecond,
		Debounce:     40 * time.Millisecond,
	})
	t.Cleanup(manager.Close)

	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	handler := daemon.NewHandler(store, protocol.Meta{}, logger, agent.New(store, agent.Options{}), nil, false,
		daemon.WithConfig(manager), daemon.WithCommandFiles(commandsDir))
	generated, err := protocol.NewServer(handler)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(generated)
	t.Cleanup(ts.Close)
	return ts, manager, commandsDir, configHome
}

// commandsWorkspace registers one workspace and returns its ID and root.
func commandsWorkspace(t *testing.T, ts *httptest.Server) (string, string) {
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
	return string(workspace.ID), root
}

// commandDefinitionsList reads a workspace's command definition listing.
func commandDefinitionsList(t *testing.T, ts *httptest.Server, workspace string) []protocol.CommandDefinition {
	t.Helper()
	status, body := configRequest(t, http.MethodGet,
		ts.URL+"/api/v1/workspaces/"+workspace+"/command-definitions", "")
	if status != http.StatusOK {
		t.Fatalf("GET command-definitions status = %d (%s)", status, body)
	}
	var list protocol.CommandDefinitionList
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("decode CommandDefinitionList: %v (%s)", err, body)
	}
	return list.Items
}

// commandDefinitionItem finds one listing entry by ID.
func commandDefinitionItem(t *testing.T, items []protocol.CommandDefinition, id string) protocol.CommandDefinition {
	t.Helper()
	for _, item := range items {
		if item.ID == id {
			return item
		}
	}
	t.Fatalf("the listing has no %q entry: %+v", id, items)
	return protocol.CommandDefinition{}
}

// The listing carries every scope and source, hides the built-ins, and shows
// a disabled file command with enabled false.
func TestListCommandDefinitionsShowsTheMergedSet(t *testing.T) {
	t.Parallel()

	ts, _, commandsDir, configHome := commandsTestServer(t)
	writeFile(t, filepath.Join(configHome, "artemis.jsonc"),
		`{"disabled": ["old"], "commands": {"note": {"description": "Take a note", "template": "Note: $ARGUMENTS"}}}`)
	writeAgentFile(t, commandsDir, "review.md",
		"---\ndescription: Review the diff\nargument-hint: \"[scope]\"\nagent: plan\n---\n\nReview the working tree.\n")
	writeAgentFile(t, commandsDir, "old.md",
		"---\ndescription: Retired\n---\n\nGone.\n")
	workspace, root := commandsWorkspace(t, ts)
	writeAgentFile(t, filepath.Join(root, ".artemis", "commands"), "deploy.md",
		"---\ndescription: Deploy the service\n---\n\nDeploy now.\n")

	items := commandDefinitionsList(t, ts, workspace)
	for _, item := range items {
		if item.ID == "init" {
			t.Errorf("the built-in init command is listed: %+v", item)
		}
	}
	review := commandDefinitionItem(t, items, "review")
	if review.Description.Or("") != "Review the diff" || review.ArgumentHint.Or("") != "[scope]" ||
		review.Prompt != "Review the working tree." {
		t.Errorf("review = %+v, want the file's own fields", review)
	}
	if string(review.Scope) != "global" || string(review.Source) != "file" || !review.Enabled ||
		review.Path.Or("") == "" {
		t.Errorf("review = %+v, want an enabled global file command", review)
	}
	deploy := commandDefinitionItem(t, items, "deploy")
	if string(deploy.Scope) != "project" {
		t.Errorf("deploy scope = %q, want project", deploy.Scope)
	}
	note := commandDefinitionItem(t, items, "note")
	if string(note.Source) != "config" || note.Path.Set {
		t.Errorf("note = %+v, want a pathless inline command", note)
	}
	old := commandDefinitionItem(t, items, "old")
	if old.Enabled {
		t.Errorf("old = %+v, want enabled false while the disabled list carries it", old)
	}
}

// A create renders, parses back, and writes the file into the scope the
// request picks; the name rules refuse the reserved IDs and the malformed
// ones, and an existing name conflicts.
func TestCreateCommandDefinition(t *testing.T) {
	t.Parallel()

	ts, _, commandsDir, _ := commandsTestServer(t)
	workspace, root := commandsWorkspace(t, ts)
	path := ts.URL + "/api/v1/workspaces/" + workspace + "/command-definitions"

	status, body := configRequest(t, http.MethodPost, path,
		`{"name":"review","description":"Review changes","argumentHint":"[scope]","prompt":"Inspect first.","scope":"global"}`)
	if status != http.StatusCreated {
		t.Fatalf("create status = %d (%s)", status, body)
	}
	var created protocol.CommandDefinition
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatalf("decode: %v (%s)", err, body)
	}
	if created.ID != "review" || !created.Enabled || string(created.Scope) != "global" {
		t.Errorf("created = %+v, want the enabled global command", created)
	}
	data, err := os.ReadFile(filepath.Join(commandsDir, "review.md"))
	if err != nil {
		t.Fatalf("read written file: %v", err)
	}
	markdown := string(data)
	for _, want := range []string{
		"description: Review changes", "argument-hint: \"[scope]\"", "Inspect first.",
	} {
		if !strings.Contains(markdown, want) {
			t.Errorf("the file lost %q:\n%s", want, markdown)
		}
	}

	status, body = configRequest(t, http.MethodPost, path,
		`{"name":"deploy","prompt":"Deploy now.","scope":"project"}`)
	if status != http.StatusCreated {
		t.Fatalf("project create status = %d (%s)", status, body)
	}
	if _, err := os.ReadFile(filepath.Join(root, ".artemis", "commands", "deploy.md")); err != nil {
		t.Errorf("the project file was not written: %v", err)
	}

	status, body = configRequest(t, http.MethodPost, path,
		`{"name":"review","description":"Again","prompt":"Again.","scope":"global"}`)
	if status != http.StatusConflict {
		t.Errorf("duplicate create = %d, want 409 (%s)", status, body)
	}
	status, body = configRequest(t, http.MethodPost, path,
		`{"name":"init","description":"Built","prompt":"Built.","scope":"global"}`)
	if status != http.StatusConflict {
		t.Errorf("reserved name = %d, want 409 (%s)", status, body)
	}
	status, body = configRequest(t, http.MethodPost, path,
		`{"name":"has/slash","description":"Nested","prompt":"Nested.","scope":"global"}`)
	if status != http.StatusBadRequest {
		t.Errorf("nested name = %d, want 400 (%s)", status, body)
	}
	status, body = configRequest(t, http.MethodPost, path,
		`{"name":"ok-name","description":"","prompt":"","scope":"global"}`)
	if status != http.StatusBadRequest {
		t.Errorf("empty prompt = %d, want 400 (%s)", status, body)
	}
}

// An update rewrites the file in place, carries the agent and model
// frontmatter over, and refuses a rename or a non-Markdown file.
func TestUpdateCommandDefinition(t *testing.T) {
	t.Parallel()

	ts, _, commandsDir, _ := commandsTestServer(t)
	workspace, _ := commandsWorkspace(t, ts)
	writeAgentFile(t, commandsDir, "review.md",
		"---\ndescription: Review changes\nagent: plan\nmodel: local/main\n---\n\nInspect first.\n")
	path := ts.URL + "/api/v1/workspaces/" + workspace + "/command-definitions/review"

	status, body := configRequest(t, http.MethodPut, path,
		`{"name":"review","description":"Reviews the diff","argumentHint":"[path]","prompt":"Review it.","scope":"global"}`)
	if status != http.StatusOK {
		t.Fatalf("update status = %d (%s)", status, body)
	}
	var updated protocol.CommandDefinition
	if err := json.Unmarshal([]byte(body), &updated); err != nil {
		t.Fatalf("decode: %v (%s)", err, body)
	}
	if updated.Description.Or("") != "Reviews the diff" || updated.ArgumentHint.Or("") != "[path]" {
		t.Errorf("updated = %+v, want the request's fields", updated)
	}
	data, err := os.ReadFile(filepath.Join(commandsDir, "review.md"))
	if err != nil {
		t.Fatalf("read rewritten file: %v", err)
	}
	markdown := string(data)
	if !strings.Contains(markdown, "agent: plan") || !strings.Contains(markdown, "model: local/main") {
		t.Errorf("the rewrite dropped the carried frontmatter:\n%s", markdown)
	}
	if strings.Contains(markdown, "Inspect first.") {
		t.Errorf("the rewrite kept the old prompt:\n%s", markdown)
	}

	status, body = configRequest(t, http.MethodPut, path,
		`{"name":"renamed","description":"D","prompt":"P.","scope":"global"}`)
	if status != http.StatusConflict {
		t.Errorf("rename = %d, want 409 (%s)", status, body)
	}

	jsonPath := ts.URL + "/api/v1/workspaces/" + workspace + "/command-definitions/notes"
	writeAgentFile(t, commandsDir, "notes.json", `{"description":"D","template":"T"}`)
	status, body = configRequest(t, http.MethodPut, jsonPath,
		`{"name":"notes","description":"D","prompt":"P.","scope":"global"}`)
	if status != http.StatusConflict {
		t.Errorf("JSONC rewrite = %d, want 409 (%s)", status, body)
	}
}

// A command file is created through the endpoint so the disabled entry's ID
// is known; the toggle splices the global disabled list, including a nested
// ID, and the delete removes the file and the entry.
func TestPatchAndDeleteCommandDefinition(t *testing.T) {
	t.Parallel()

	ts, _, commandsDir, configHome := commandsTestServer(t)
	workspace, _ := commandsWorkspace(t, ts)
	nestedDir := filepath.Join(commandsDir, "ops")
	writeAgentFile(t, nestedDir, "deploy.md",
		"---\ndescription: Deploy the service\n---\n\nDeploy now.\n")

	// A nested ID routes through its escaped form: the composer names the
	// command by its file path, "ops/deploy".
	itemPath := ts.URL + "/api/v1/workspaces/" + workspace + "/command-definitions/ops%2Fdeploy"
	status, body := configRequest(t, http.MethodPatch, itemPath, `{"enabled":false}`)
	if status != http.StatusOK {
		t.Fatalf("disable status = %d (%s)", status, body)
	}
	var patched protocol.CommandDefinition
	if err := json.Unmarshal([]byte(body), &patched); err != nil {
		t.Fatalf("decode: %v (%s)", err, body)
	}
	if patched.Enabled {
		t.Errorf("patched = %+v, want it disabled", patched)
	}
	tree := readJSONFile(t, filepath.Join(configHome, "artemis.jsonc"))
	entries, ok := tree["disabled"].([]any)
	if !ok || len(entries) != 1 || entries[0] != "ops/deploy" {
		t.Errorf("disabled = %v, want [ops/deploy]", tree["disabled"])
	}

	status, body = configRequest(t, http.MethodDelete, itemPath, "")
	if status != http.StatusNoContent {
		t.Fatalf("delete status = %d (%s)", status, body)
	}
	if _, err := os.Stat(filepath.Join(nestedDir, "deploy.md")); !os.IsNotExist(err) {
		t.Errorf("the nested file survived the delete: %v", err)
	}
	tree = readJSONFile(t, filepath.Join(configHome, "artemis.jsonc"))
	if entries, ok := tree["disabled"].([]any); ok && len(entries) != 0 {
		t.Errorf("disabled = %v, want the entry cleared", entries)
	}
	if items := commandDefinitionsList(t, ts, workspace); len(items) != 0 {
		t.Errorf("items = %+v, want the listing empty", items)
	}
}

// An inline configuration command toggles but never deletes while it lists;
// once disabled it leaves the resolved set, so the delete is not found — the
// same vanish the disabled inline agents live under. A built-in command is
// refused, and an unknown ID is not found.
func TestCommandDefinitionWriteRefusals(t *testing.T) {
	t.Parallel()

	ts, _, _, configHome := commandsTestServer(t)
	workspace, _ := commandsWorkspace(t, ts)
	writeFile(t, filepath.Join(configHome, "artemis.jsonc"),
		`{"commands": {"note": {"description": "Take a note", "template": "Note: $ARGUMENTS"},
		  "todo": {"description": "List the plan", "template": "Plan: $ARGUMENTS"}}}`)

	status, body := configRequest(t, http.MethodPatch,
		ts.URL+"/api/v1/workspaces/"+workspace+"/command-definitions/note", `{"enabled":false}`)
	if status != http.StatusOK {
		t.Fatalf("inline disable status = %d (%s)", status, body)
	}
	// The disabled inline command left the resolved set, and the disabled
	// list has nothing to delete for it.
	status, body = configRequest(t, http.MethodDelete,
		ts.URL+"/api/v1/workspaces/"+workspace+"/command-definitions/note", "")
	if status != http.StatusNotFound {
		t.Errorf("disabled inline delete = %d, want 404 (%s)", status, body)
	}
	status, body = configRequest(t, http.MethodDelete,
		ts.URL+"/api/v1/workspaces/"+workspace+"/command-definitions/todo", "")
	if status != http.StatusConflict {
		t.Errorf("inline delete = %d, want 409 (%s)", status, body)
	}
	status, body = configRequest(t, http.MethodDelete,
		ts.URL+"/api/v1/workspaces/"+workspace+"/command-definitions/init", "")
	if status != http.StatusConflict {
		t.Errorf("built-in delete = %d, want 409 (%s)", status, body)
	}
	status, body = configRequest(t, http.MethodDelete,
		ts.URL+"/api/v1/workspaces/"+workspace+"/command-definitions/nothing", "")
	if status != http.StatusNotFound {
		t.Errorf("unknown delete = %d, want 404 (%s)", status, body)
	}
}
