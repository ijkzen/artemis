package daemon_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/protocol"
)

// TestLooseTaskWorkspaceStartsDedicatedAndHidden protects the server side of
// loose tasks: startup prepares their dedicated directory, sessions can be
// created in it, it never shows up as a project, and the client cannot edit
// or delete it.
func TestLooseTaskWorkspaceStartsDedicatedAndHidden(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	srv := startTestServer(t, daemon.Options{StateDir: stateDir, Listen: "127.0.0.1:0"})
	client := testClient(t)

	tasksDir := filepath.Join(stateDir, "tasks")
	info, err := os.Stat(tasksDir)
	if err != nil || !info.IsDir() {
		t.Fatalf("tasks directory = %v, %v; want an existing directory", info, err)
	}
	canonicalTasks, err := filepath.EvalSymlinks(tasksDir)
	if err != nil {
		t.Fatal(err)
	}

	resp, raw := doJSON(t, client, http.MethodGet, srv.Endpoint()+"/api/v1/workspaces", srv.LocalToken())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list workspaces status = %d (%s)", resp.StatusCode, raw)
	}
	var list protocol.WorkspaceList
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("decode workspaces: %v (%s)", err, raw)
	}
	for _, item := range list.Items {
		if item.ID == protocol.LooseWorkspaceID {
			t.Fatalf("ListWorkspaces exposed the loose-task workspace: %+v", list.Items)
		}
	}

	resp, raw = doJSONBody(t, client, http.MethodPost, srv.Endpoint()+"/api/v1/sessions",
		srv.LocalToken(), map[string]any{"workspaceID": protocol.LooseWorkspaceID, "title": "Loose task"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create loose session status = %d (%s)", resp.StatusCode, raw)
	}
	var session protocol.Session
	if err := json.Unmarshal(raw, &session); err != nil {
		t.Fatalf("decode session: %v (%s)", err, raw)
	}
	if string(session.WorkspaceID) != protocol.LooseWorkspaceID {
		t.Errorf("session workspace = %q, want %q", session.WorkspaceID, protocol.LooseWorkspaceID)
	}
	if session.Directory != canonicalTasks {
		t.Errorf("session directory = %q, want %q", session.Directory, canonicalTasks)
	}

	resp, raw = doJSON(t, client, http.MethodGet,
		srv.Endpoint()+"/api/v1/sessions?workspaceID="+protocol.LooseWorkspaceID, srv.LocalToken())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list loose sessions status = %d (%s)", resp.StatusCode, raw)
	}
	var sessions protocol.SessionList
	if err := json.Unmarshal(raw, &sessions); err != nil {
		t.Fatalf("decode sessions: %v (%s)", err, raw)
	}
	if len(sessions.Items) != 1 || sessions.Items[0].ID != session.ID {
		t.Errorf("loose session list = %+v, want the created session", sessions.Items)
	}

	resp, raw = doJSONBody(t, client, http.MethodPatch,
		srv.Endpoint()+"/api/v1/workspaces/"+protocol.LooseWorkspaceID, srv.LocalToken(),
		map[string]any{"baseRevision": 1, "name": "Hijacked"})
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("patch loose workspace status = %d (%s), want 409", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, client, http.MethodDelete,
		srv.Endpoint()+"/api/v1/workspaces/"+protocol.LooseWorkspaceID, srv.LocalToken())
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("delete loose workspace status = %d (%s), want 409", resp.StatusCode, raw)
	}
}
