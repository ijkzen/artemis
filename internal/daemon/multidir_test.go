package daemon_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/protocol"
)

func writeMD(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func decodeWorkspace(t *testing.T, body []byte) protocol.Workspace {
	t.Helper()
	var ws protocol.Workspace
	if err := json.Unmarshal(body, &ws); err != nil {
		t.Fatalf("decode workspace: %v (%s)", err, body)
	}
	return ws
}

func fullServerAPI(t *testing.T) func(method, ep string, body any) (int, []byte) {
	t.Helper()
	srv := startTestServer(t, daemon.Options{StateDir: t.TempDir(), Listen: "127.0.0.1:0"})
	client := testClient(t)
	base := srv.Endpoint()
	return func(method, ep string, body any) (int, []byte) {
		resp, raw := automationRequest(t, client, method, base+ep, srv.LocalToken(), body)
		return resp.StatusCode, raw
	}
}

// TestMultiDirectoryLifecyclePrepareAndPrimaryStatus exercises the full HTTP
// contract: multi-root create with primary selection, shared roots across
// projects, roots edits that never rebase session directories, missing primary
// root gating, and lazy 0-root primary initialization.
func TestMultiDirectoryLifecyclePrepareAndPrimaryStatus(t *testing.T) {
	t.Parallel()

	req := fullServerAPI(t)
	base := t.TempDir()
	dirA := filepath.Join(base, "alpha")
	dirB := filepath.Join(base, "beta")
	for _, d := range []string{dirA, dirB} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	canonA, _ := filepath.EvalSymlinks(dirA)
	canonB, _ := filepath.EvalSymlinks(dirB)

	status, body := req(http.MethodPost, "/api/v1/workspaces", &protocol.CreateWorkspaceRequest{
		Roots:       []string{dirA, dirB},
		PrimaryRoot: protocol.NewOptString(dirB),
	})
	if status != http.StatusCreated {
		t.Fatalf("create multi-root workspace = %d, %s", status, body)
	}
	ws := decodeWorkspace(t, body)
	if ws.Root != canonB {
		t.Errorf("primary Root = %q, want %q", ws.Root, canonB)
	}
	if len(ws.Roots) != 2 || ws.Roots[0].Root != canonA || ws.Roots[1].Root != canonB || !ws.Roots[1].IsPrimary {
		t.Errorf("wire Roots = %+v, want [A(non-primary), B(primary)]", ws.Roots)
	}
	if ws.PrimaryRootStatus.Or("") != protocol.WorkspacePrimaryRootStatusAvailable {
		t.Errorf("primaryRootStatus = %q, want available", ws.PrimaryRootStatus.Or(""))
	}
	if ws.Name != filepath.Base(canonA) || ws.NameOverridden.Or(true) {
		t.Errorf("auto name = %q (overridden=%v), want basename of first root A without override", ws.Name, ws.NameOverridden.Or(false))
	}

	// A second project may share A as its single root and gets a distinct ID and non-colliding name.
	status, body2 := req(http.MethodPost, "/api/v1/workspaces", &protocol.CreateWorkspaceRequest{
		Roots: []string{dirA},
	})
	if status != http.StatusCreated {
		t.Fatalf("create second project on shared root = %d, %s", status, body2)
	}
	ws2 := decodeWorkspace(t, body2)
	if ws2.ID == ws.ID || ws2.Name == ws.Name {
		t.Errorf("second project = %+v, want distinct ID and non-colliding name from %s", ws2, ws.Name)
	}

	// Create a session in first project -> cwd is primary root B, not roots[0] A.
	status, sbody := req(http.MethodPost, "/api/v1/sessions", &protocol.CreateSessionRequest{WorkspaceID: ws.ID})
	if status != http.StatusCreated {
		t.Fatalf("create session = %d, %s", status, sbody)
	}
	var sess protocol.Session
	if err := json.Unmarshal(sbody, &sess); err != nil {
		t.Fatal(err)
	}
	if sess.Directory != canonB {
		t.Fatalf("new session directory = %q, want primary root %q", sess.Directory, canonB)
	}

	// Remove primary B from roots (leaving only A): session cwd stays B.
	status, ubody := req(http.MethodPatch, "/api/v1/workspaces/"+string(ws.ID), &protocol.UpdateWorkspaceRequest{
		BaseRevision: ws.Revision, Roots: []string{dirA},
	})
	if status != http.StatusOK {
		t.Fatalf("PATCH roots = %d, %s", status, ubody)
	}
	updated := decodeWorkspace(t, ubody)
	if updated.Root != canonA || len(updated.Roots) != 1 || updated.Name != filepath.Base(canonA) {
		t.Errorf("updated workspace = %+v, want sole root A and auto name", updated)
	}
	code, sbodyAfter := req(http.MethodGet, "/api/v1/sessions/"+string(sess.ID), nil)
	if code != http.StatusOK {
		t.Fatalf("get session = %d, %s", code, sbodyAfter)
	}
	var afterSess protocol.Session
	_ = json.Unmarshal(sbodyAfter, &afterSess)
	if afterSess.Directory != canonB || afterSess.WorkspaceID != ws.ID {
		t.Errorf("session after root removal = dir %q ws %s, want unchanged cwd %s in same project", afterSess.Directory, afterSess.WorkspaceID, canonB)
	}

	// Missing configured primary root: status missing, prepare & create refused, never recreated.
	missRoot := filepath.Join(base, "will-be-deleted")
	if err := os.MkdirAll(missRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	status, mbody := req(http.MethodPost, "/api/v1/workspaces", &protocol.CreateWorkspaceRequest{Roots: []string{missRoot}})
	if status != http.StatusCreated {
		t.Fatal(status, string(mbody))
	}
	missWS := decodeWorkspace(t, mbody)
	if err := os.RemoveAll(missRoot); err != nil {
		t.Fatal(err)
	}
	_, gbody := req(http.MethodGet, "/api/v1/workspaces/"+string(missWS.ID), nil)
	missWS = decodeWorkspace(t, gbody)
	if missWS.PrimaryRootStatus.Or("") != protocol.WorkspacePrimaryRootStatusMissing {
		t.Errorf("deleted primary status = %q, want missing", missWS.PrimaryRootStatus.Or(""))
	}
	code, _ = req(http.MethodPost, "/api/v1/workspaces/"+string(missWS.ID)+"/prepare-session", nil)
	if code != http.StatusConflict {
		t.Errorf("prepare on missing primary = %d, want 409", code)
	}
	code, errBody := req(http.MethodPost, "/api/v1/sessions", &protocol.CreateSessionRequest{WorkspaceID: missWS.ID})
	if code != http.StatusConflict || !strings.Contains(string(errBody), "primary_root_missing") {
		t.Errorf("CreateSession on missing primary = %d %s, want 409 primary_root_missing", code, errBody)
	}
	if _, statErr := os.Stat(missRoot); !os.IsNotExist(statErr) {
		t.Errorf("server recreated a deleted primary root on disk (stat err = %v)", statErr)
	}

	// 0-root project: prepare initializes once idempotently.
	status, zbody := req(http.MethodPost, "/api/v1/workspaces", &protocol.CreateWorkspaceRequest{
		Roots:       []string{},
		DefaultName: protocol.NewOptString("新项目"),
	})
	if status != http.StatusCreated {
		t.Fatalf("create 0-root = %d, %s", status, zbody)
	}
	zeroWS := decodeWorkspace(t, zbody)
	if zeroWS.Root != "" || len(zeroWS.Roots) != 0 || zeroWS.Name != "新项目" || zeroWS.PrimaryRootStatus.Or("") != protocol.WorkspacePrimaryRootStatusAvailable {
		t.Errorf("0-root wire workspace = %+v", zeroWS)
	}
	code, pbody := req(http.MethodPost, "/api/v1/workspaces/"+string(zeroWS.ID)+"/prepare-session", nil)
	if code != http.StatusOK {
		t.Fatalf("prepare 0-root = %d, %s", code, pbody)
	}
	var prep protocol.PrepareWorkspaceSessionResponse
	if err := json.Unmarshal(pbody, &prep); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(prep.Directory); err != nil || !info.IsDir() {
		t.Fatalf("prepare returned non-existent directory %q (%v)", prep.Directory, err)
	}
	if prep.Workspace.Revision <= zeroWS.Revision || len(prep.Workspace.Roots) != 1 {
		t.Errorf("prepared workspace = %+v, want primary root recorded and revision bumped", prep.Workspace)
	}
	code, pbody2 := req(http.MethodPost, "/api/v1/workspaces/"+string(zeroWS.ID)+"/prepare-session", nil)
	var prep2 protocol.PrepareWorkspaceSessionResponse
	if code == http.StatusOK {
		_ = json.Unmarshal(pbody2, &prep2)
	}
	if prep2.Directory != prep.Directory || prep2.Workspace.Revision != prep.Workspace.Revision {
		t.Errorf("second prepare changed directory/revision: %+v vs %+v", prep, prep2)
	}
}

// TestMultiDirectoryFilesSearchAndDefinitionRoots proves root-scoped file
// browsing/search/preview and definition settings across all project roots,
// and refuses roots outside the project.
func TestMultiDirectoryFilesSearchAndDefinitionRoots(t *testing.T) {
	t.Parallel()

	req := fullServerAPI(t)
	base := t.TempDir()
	rootA := filepath.Join(base, "main-root")
	rootB := filepath.Join(base, "side-root")
	outside := t.TempDir()
	for _, d := range []string{rootA, rootB} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	canonB, _ := filepath.EvalSymlinks(rootB)
	writeMD(t, filepath.Join(rootB, "docs", "guide-unique.md"), "# Multi Root Guide\n\nHello from side root.\n")
	writeMD(t, filepath.Join(rootB, ".artemis", "skills", "bskill", "SKILL.md"),
		"---\nname: bskill\ndescription: Side skill\n---\n\nSide body.\n")
	writeMD(t, filepath.Join(rootB, ".artemis", "agents", "bagent.md"),
		"---\nname: bagent\ndescription: Side agent\n---\n\nSide prompt.\n")
	writeMD(t, filepath.Join(rootB, ".artemis", "commands", "bcmd.md"),
		"---\ndescription: Side command\n---\n\nSide template.\n")

	status, body := req(http.MethodPost, "/api/v1/workspaces", &protocol.CreateWorkspaceRequest{Roots: []string{rootA, rootB}})
	if status != http.StatusCreated {
		t.Fatalf("create = %d %s", status, body)
	}
	ws := decodeWorkspace(t, body)
	wsBase := "/api/v1/workspaces/" + string(ws.ID)
	rq := url.QueryEscape(canonB)

	// File listing and content with root=B.
	q := url.Values{"root": {canonB}, "path": {"docs"}}
	code, lbody := req(http.MethodGet, wsBase+"/files?"+q.Encode(), nil)
	if code != http.StatusOK || !strings.Contains(string(lbody), "guide-unique.md") {
		t.Errorf("list files in root B = %d %s, want guide-unique.md", code, lbody)
	}
	cq := url.Values{"root": {canonB}, "path": {"docs/guide-unique.md"}}
	code, cbody := req(http.MethodGet, wsBase+"/files/content?"+cq.Encode(), nil)
	if code != http.StatusOK || !strings.Contains(string(cbody), "Hello from side root") {
		t.Errorf("read file content in root B = %d %s", code, cbody)
	}
	oq := url.Values{"root": {outside}, "path": {"."}}
	code, _ = req(http.MethodGet, wsBase+"/files?"+oq.Encode(), nil)
	if code != http.StatusBadRequest {
		t.Errorf("files with foreign root = %d, want 400", code)
	}

	// Fuzzy file search inside root B.
	sq := url.Values{"root": {canonB}, "query": {"guide-uniq"}}
	code, sbody := req(http.MethodGet, wsBase+"/files/search?"+sq.Encode(), nil)
	if code != http.StatusOK {
		t.Fatalf("search files = %d %s", code, sbody)
	}
	var searchOut protocol.WorkspaceFileSearchList
	if err := json.Unmarshal(sbody, &searchOut); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range searchOut.Items {
		if item.RelativePath == "docs/guide-unique.md" && item.Path == filepath.Join(canonB, "docs", "guide-unique.md") {
			found = true
		}
	}
	if !found {
		t.Errorf("search results = %+v, want guide-unique.md in root B with absolute path and root-relative path", searchOut.Items)
	}
	sq.Set("root", outside)
	code, _ = req(http.MethodGet, wsBase+"/files/search?"+sq.Encode(), nil)
	if code != http.StatusBadRequest {
		t.Errorf("search with foreign root = %d, want 400", code)
	}

	// Definition settings for skills, agents, commands on root B.
	code, kbody := req(http.MethodGet, wsBase+"/skill-definitions?root="+rq, nil)
	if code != http.StatusOK || !strings.Contains(string(kbody), `"bskill"`) {
		t.Errorf("list skills for root B = %d %s", code, kbody)
	}
	code, skNew := req(http.MethodPost, wsBase+"/skill-definitions?root="+rq, map[string]any{
		"name": "createdb", "description": "Created in B", "body": "Do B things.", "scope": "project",
	})
	if code != http.StatusCreated {
		t.Fatalf("create project skill in root B = %d %s", code, skNew)
	}
	if _, err := os.Stat(filepath.Join(canonB, ".artemis", "skills", "createdb", "SKILL.md")); err != nil {
		t.Errorf("project skill file not written under root B: %v", err)
	}

	code, abody := req(http.MethodGet, wsBase+"/agents?root="+rq, nil)
	if code != http.StatusOK || !strings.Contains(string(abody), `"bagent"`) {
		t.Errorf("list agents for root B = %d %s", code, abody)
	}
	code, agNew := req(http.MethodPost, wsBase+"/agents?root="+rq, map[string]any{
		"name": "extraagent", "description": "Extra agent", "prompt": "Help in B.", "scope": "project", "mode": "subagent",
	})
	if code != http.StatusCreated {
		t.Fatalf("create project agent in root B = %d %s", code, agNew)
	}
	if _, err := os.Stat(filepath.Join(canonB, ".artemis", "agents", "extraagent.md")); err != nil {
		t.Errorf("project agent file not written under root B: %v", err)
	}

	code, cmlist := req(http.MethodGet, wsBase+"/command-definitions?root="+rq, nil)
	if code != http.StatusOK || !strings.Contains(string(cmlist), `"bcmd"`) {
		t.Errorf("list commands for root B = %d %s", code, cmlist)
	}
	code, cmNew := req(http.MethodPost, wsBase+"/command-definitions?root="+rq, map[string]any{
		"name": "cmdb2", "prompt": "Run B.", "scope": "project",
	})
	if code != http.StatusCreated {
		t.Fatalf("create project command in root B = %d %s", code, cmNew)
	}
	if _, err := os.Stat(filepath.Join(canonB, ".artemis", "commands", "cmdb2.md")); err != nil {
		t.Errorf("project command file not written under root B: %v", err)
	}

	// Slash catalog with sessionID includes namespaced commands from root B.
	_, cs := req(http.MethodPost, "/api/v1/sessions", &protocol.CreateSessionRequest{WorkspaceID: ws.ID})
	var csess protocol.Session
	_ = json.Unmarshal(cs, &csess)
	code, cmdsBody := req(http.MethodGet, wsBase+"/commands?sessionID="+url.QueryEscape(string(csess.ID)), nil)
	if code != http.StatusOK || !strings.Contains(string(cmdsBody), `"side-root/bcmd"`) {
		t.Errorf("session commands catalog missing namespaced additional command: %d %s", code, cmdsBody)
	}
}
