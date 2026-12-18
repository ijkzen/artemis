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

// skillsTestServer serves the API with a manager rooted in a temp home and
// the skill endpoints writing into a temp skills directory.
func skillsTestServer(t *testing.T) (*httptest.Server, *config.Manager, string, string) {
	t.Helper()

	base := t.TempDir()
	home := filepath.Join(base, "home")
	configHome := filepath.Join(base, "config")
	skillsDir := filepath.Join(configHome, "skills")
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
		daemon.WithConfig(manager), daemon.WithSkillFiles(skillsDir))
	generated, err := protocol.NewServer(handler)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(generated)
	t.Cleanup(ts.Close)
	return ts, manager, skillsDir, configHome
}

// skillsList reads a workspace's skill listing with its diagnostics.
func skillsList(t *testing.T, ts *httptest.Server, workspace string) *protocol.SkillDefinitionList {
	t.Helper()
	status, body := configRequest(t, http.MethodGet,
		ts.URL+"/api/v1/workspaces/"+workspace+"/skill-definitions", "")
	if status != http.StatusOK {
		t.Fatalf("GET skill-definitions status = %d (%s)", status, body)
	}
	var list protocol.SkillDefinitionList
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode SkillDefinitionList: %v (%s)", err, body)
	}
	return &list
}

// skillItem finds one listing entry by ID.
func skillItem(t *testing.T, items []protocol.SkillDefinition, id string) protocol.SkillDefinition {
	t.Helper()
	for _, item := range items {
		if item.ID == id {
			return item
		}
	}
	t.Fatalf("the listing has no %q entry: %v", id, skillIDs(items))
	return protocol.SkillDefinition{}
}

func skillIDs(items []protocol.SkillDefinition) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, item.ID)
	}
	return out
}

// writeSkillDir writes one SKILL.md directory skill.
func writeSkillDir(t *testing.T, root, name, frontmatter, body string) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	markdown := "---\n" + frontmatter + "\n---\n\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(markdown), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
}

// skillsPatch flips one skill's enabled state and returns the status.
func skillsPatch(t *testing.T, ts *httptest.Server, workspace, id string, enabled bool) (int, string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"enabled": enabled})
	if err != nil {
		t.Fatalf("marshal patch: %v", err)
	}
	status, raw := configRequest(t, http.MethodPatch,
		ts.URL+"/api/v1/workspaces/"+workspace+"/skill-definitions/"+id, string(body))
	return status, string(raw)
}

// skillsCreate posts one create request and returns the status and body.
func skillsCreate(t *testing.T, ts *httptest.Server, workspace string, payload map[string]any) (int, string) {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal create: %v", err)
	}
	status, raw := configRequest(t, http.MethodPost,
		ts.URL+"/api/v1/workspaces/"+workspace+"/skill-definitions", string(body))
	return status, string(raw)
}

// workspaceRoot reads one workspace's root path.
func workspaceRoot(t *testing.T, ts *httptest.Server, id string) string {
	t.Helper()
	status, body := configRequest(t, http.MethodGet, ts.URL+"/api/v1/workspaces/"+id, "")
	if status != http.StatusOK {
		t.Fatalf("GET workspace status = %d (%s)", status, body)
	}
	var workspace protocol.Workspace
	if err := json.Unmarshal(body, &workspace); err != nil {
		t.Fatalf("decode workspace: %v (%s)", err, body)
	}
	return workspace.Root
}

// waitForResolution polls until the check passes, bounded well past the
// config manager's scan cadence.
func waitForResolution(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the resolution never settled")
}

// TestSkillsListCarriesManagedAndForeignSkills protects the listing's
// contract: a user file skill is enabled and file-sourced, a project skill
// reports its scope, a compatibility skill reports its foreign source, and
// a broken file reports its diagnostic instead of disappearing silently.
func TestSkillsListCarriesManagedAndForeignSkills(t *testing.T) {
	t.Parallel()
	ts, _, skillsDir, configHome := skillsTestServer(t)
	workspace := agentsWorkspace(t, ts)

	writeSkillDir(t, skillsDir, "deploy",
		"name: deploy\ndescription: Ship it",
		"Run the deploy checklist.")
	// A project skill the workspace's .artemis directory carries.
	projectSkills := filepath.Join(workspaceRoot(t, ts, workspace), ".artemis", "skills")
	writeSkillDir(t, projectSkills, "review-checks",
		"name: review-checks\ndescription: Project review rules",
		"Check the review rules.")
	// A compatibility skill read in place.
	writeSkillDir(t, filepath.Join(configHome, "..", "home", ".claude", "skills"), "claude-skill",
		"name: claude-skill\ndescription: From Claude",
		"The compatibility body.")
	// A broken file the loader drops with a diagnostic: an empty body is no
	// skill at all.
	brokenDir := filepath.Join(skillsDir, "broken")
	if err := os.MkdirAll(brokenDir, 0o700); err != nil {
		t.Fatalf("mkdir broken: %v", err)
	}
	if err := os.WriteFile(filepath.Join(brokenDir, "SKILL.md"), []byte("---\nname: broken\ndescription: Broken\n---\n\n\n"), 0o600); err != nil {
		t.Fatalf("write broken: %v", err)
	}

	waitForResolution(t, func() bool {
		return len(skillsList(t, ts, workspace).Items) == 3
	})
	list := skillsList(t, ts, workspace)

	deploy := skillItem(t, list.Items, "deploy")
	if deploy.Source != protocol.SkillDefinitionSourceFile || !deploy.Enabled ||
		deploy.Scope != protocol.SkillDefinitionScopeGlobal {
		t.Fatalf("deploy entry = %+v, want file/global/enabled", deploy)
	}
	if !deploy.Path.Set || !strings.HasSuffix(deploy.Path.Value, filepath.Join("skills", "deploy", "SKILL.md")) {
		t.Fatalf("deploy path = %v, want the SKILL.md file", deploy.Path)
	}
	project := skillItem(t, list.Items, "review-checks")
	if project.Scope != protocol.SkillDefinitionScopeProject || project.Source != protocol.SkillDefinitionSourceFile {
		t.Fatalf("project entry = %+v, want project/file", project)
	}
	compat := skillItem(t, list.Items, "claude-skill")
	if compat.Source != protocol.SkillDefinitionSourceCompat {
		t.Fatalf("compat entry source = %q, want compat", compat.Source)
	}
	found := false
	for _, diagnostic := range list.Diagnostics {
		if strings.Contains(diagnostic.Path.Value, "skills.broken") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no skills.broken diagnostic in %v", list.Diagnostics)
	}
}

// TestSkillsListKeepsDisabledEntries protects the disabled listing's
// contract: a skill the global disabled array removes stays listed with
// enabled false, so the page can offer the re-enable.
func TestSkillsListKeepsDisabledEntries(t *testing.T) {
	t.Parallel()
	ts, _, skillsDir, _ := skillsTestServer(t)
	workspace := agentsWorkspace(t, ts)
	writeSkillDir(t, skillsDir, "gated",
		"name: gated\ndescription: Gated skill",
		"The gated body.")
	waitForResolution(t, func() bool {
		return len(skillsList(t, ts, workspace).Items) == 1
	})

	if status, body := skillsPatch(t, ts, workspace, "gated", false); status != http.StatusOK {
		t.Fatalf("PATCH off status = %d (%s)", status, body)
	}
	item := skillItem(t, skillsList(t, ts, workspace).Items, "gated")
	if item.Enabled {
		t.Fatalf("the disabled skill is listed as enabled")
	}
}

// TestSkillsPatchTogglesTheDisabledList protects the toggle's contract: a
// managed skill flips through the global disabled array, and a foreign or
// unknown skill is refused.
func TestSkillsPatchTogglesTheDisabledList(t *testing.T) {
	t.Parallel()
	ts, manager, skillsDir, configHome := skillsTestServer(t)
	workspace := agentsWorkspace(t, ts)
	writeSkillDir(t, skillsDir, "toggle",
		"name: toggle\ndescription: Toggle me",
		"The toggle body.")
	writeSkillDir(t, filepath.Join(configHome, "..", "home", ".claude", "skills"), "foreign",
		"name: foreign\ndescription: Foreign skill",
		"The foreign body.")
	waitForResolution(t, func() bool {
		return len(skillsList(t, ts, workspace).Items) == 2
	})

	status, body := skillsPatch(t, ts, workspace, "toggle", false)
	if status != http.StatusOK {
		t.Fatalf("PATCH toggle off status = %d (%s)", status, body)
	}
	var item protocol.SkillDefinition
	if err := json.Unmarshal([]byte(body), &item); err != nil {
		t.Fatalf("decode patch: %v (%s)", err, body)
	}
	if item.Enabled {
		t.Fatalf("the patched entry reports enabled")
	}
	set := manager.Global()
	if len(set.Settings.Disabled) != 1 || set.Settings.Disabled[0] != "toggle" {
		t.Fatalf("disabled = %v, want [toggle]", set.Settings.Disabled)
	}

	if status, _ = skillsPatch(t, ts, workspace, "toggle", true); status != http.StatusOK {
		t.Fatalf("PATCH toggle on status = %d", status)
	}
	if !skillItem(t, skillsList(t, ts, workspace).Items, "toggle").Enabled {
		t.Fatalf("the re-enabled skill is not listed as enabled")
	}

	if status, _ = skillsPatch(t, ts, workspace, "foreign", false); status != http.StatusConflict {
		t.Fatalf("PATCH foreign status = %d, want 409", status)
	}
	if status, _ = skillsPatch(t, ts, workspace, "absent", false); status != http.StatusNotFound {
		t.Fatalf("PATCH absent status = %d, want 404", status)
	}
}

// TestSkillsDeleteRemovesTheDefinitionAndItsDisabledEntry protects the
// delete's contract: the SKILL.md directory goes away, a disabled entry
// clears with it, and a foreign skill is refused.
func TestSkillsDeleteRemovesTheDefinitionAndItsDisabledEntry(t *testing.T) {
	t.Parallel()
	ts, _, skillsDir, configHome := skillsTestServer(t)
	workspace := agentsWorkspace(t, ts)
	writeSkillDir(t, skillsDir, "removable",
		"name: removable\ndescription: Delete me",
		"The removable body.")
	writeSkillDir(t, filepath.Join(configHome, "..", "home", ".claude", "skills"), "foreign",
		"name: foreign\ndescription: Foreign skill",
		"The foreign body.")
	waitForResolution(t, func() bool {
		return len(skillsList(t, ts, workspace).Items) == 2
	})
	if status, _ := skillsPatch(t, ts, workspace, "removable", false); status != http.StatusOK {
		t.Fatalf("disable before delete failed")
	}

	status, body := configRequest(t, http.MethodDelete,
		ts.URL+"/api/v1/workspaces/"+workspace+"/skill-definitions/removable", "")
	if status != http.StatusNoContent {
		t.Fatalf("DELETE status = %d (%s)", status, body)
	}
	if _, err := os.Stat(filepath.Join(skillsDir, "removable")); !os.IsNotExist(err) {
		t.Fatalf("the skill directory survived: %v", err)
	}
	if status, _ := configRequest(t, http.MethodDelete,
		ts.URL+"/api/v1/workspaces/"+workspace+"/skill-definitions/foreign", ""); status != http.StatusConflict {
		t.Fatalf("DELETE foreign status = %d, want 409", status)
	}
	list := skillsList(t, ts, workspace)
	if len(list.Items) != 1 || list.Items[0].ID != "foreign" {
		t.Fatalf("the listing after delete = %v, want only foreign", skillIDs(list.Items))
	}
}

// TestSkillsCreateWritesAndParsesBack protects the create's contract: the
// request lands as <name>/SKILL.md with the frontmatter the loader reads, a
// collision is a conflict, and a malformed name is an invalid body.
func TestSkillsCreateWritesAndParsesBack(t *testing.T) {
	t.Parallel()
	ts, _, skillsDir, _ := skillsTestServer(t)
	workspace := agentsWorkspace(t, ts)

	status, body := skillsCreate(t, ts, workspace, map[string]any{
		"name":        "Release-Notes",
		"description": "Write release notes",
		"body":        "Follow the release checklist.",
	})
	if status != http.StatusCreated {
		t.Fatalf("POST status = %d (%s)", status, body)
	}
	var item protocol.SkillDefinition
	if err := json.Unmarshal([]byte(body), &item); err != nil {
		t.Fatalf("decode created: %v (%s)", err, body)
	}
	if item.ID != "release-notes" || item.Source != protocol.SkillDefinitionSourceFile || !item.Enabled {
		t.Fatalf("created entry = %+v, want release-notes/file/enabled", item)
	}
	data, err := os.ReadFile(filepath.Join(skillsDir, "release-notes", "SKILL.md"))
	if err != nil {
		t.Fatalf("read created file: %v", err)
	}
	text := string(data)
	if !strings.Contains(text, "name: Release-Notes") ||
		!strings.Contains(text, "description: Write release notes") ||
		!strings.Contains(text, "Follow the release checklist.") {
		t.Fatalf("created file = %q, want the frontmatter and body", text)
	}

	if status, _ = skillsCreate(t, ts, workspace, map[string]any{
		"name": "RELEASE-NOTES", "description": "d", "body": "b",
	}); status != http.StatusConflict {
		t.Fatalf("case-insensitive recreate status = %d, want 409", status)
	}
	if status, _ = skillsCreate(t, ts, workspace, map[string]any{
		"name": "ab", "description": "d", "body": "b",
	}); status != http.StatusBadRequest {
		t.Fatalf("short name status = %d, want 400", status)
	}
}
