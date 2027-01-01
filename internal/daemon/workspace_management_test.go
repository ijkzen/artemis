package daemon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/protocol"
)

func TestWorkspaceUpdateAndDirectoryBrowse(t *testing.T) {
	t.Parallel()

	ts := newTestServer(t, testMeta())
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}

	status, body := workspaceRequest(t, http.MethodPost, ts.URL+"/api/v1/workspaces", &protocol.CreateWorkspaceRequest{Root: protocol.NewOptString(root)})
	if status != http.StatusCreated {
		t.Fatalf("create status = %d, body %s", status, body)
	}
	var workspace protocol.Workspace
	if err := json.Unmarshal(body, &workspace); err != nil {
		t.Fatal(err)
	}
	if workspace.Revision != 1 {
		t.Fatalf("revision = %d, want 1", workspace.Revision)
	}

	alias := "Renamed"
	status, body = workspaceRequest(t, http.MethodPatch, ts.URL+"/api/v1/workspaces/"+url.PathEscape(string(workspace.ID)),
		&protocol.UpdateWorkspaceRequest{BaseRevision: 1, Name: protocol.NewOptString(alias)})
	if status != http.StatusOK {
		t.Fatalf("update status = %d, body %s", status, body)
	}
	if err := json.Unmarshal(body, &workspace); err != nil {
		t.Fatal(err)
	}
	if workspace.Name != alias || workspace.Revision != 2 {
		t.Errorf("updated workspace = %+v", workspace)
	}
	status, _ = workspaceRequest(t, http.MethodPatch, ts.URL+"/api/v1/workspaces/"+url.PathEscape(string(workspace.ID)),
		&protocol.UpdateWorkspaceRequest{BaseRevision: 1, Name: protocol.NewOptString("stale")})
	if status != http.StatusConflict {
		t.Errorf("stale update status = %d, want 409", status)
	}

	resp, err := http.Get(ts.URL + "/api/v1/server/directories?path=" + url.QueryEscape(root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("browse status = %d", resp.StatusCode)
	}
	var listing protocol.ServerDirectoryList
	if err := json.NewDecoder(resp.Body).Decode(&listing); err != nil {
		t.Fatal(err)
	}
	if len(listing.Items) != 1 || listing.Items[0].Name != "child" {
		t.Errorf("directory items = %+v, want only child", listing.Items)
	}

	overviewResp, err := http.Get(ts.URL + "/api/v1/workspaces/" + url.PathEscape(string(workspace.ID)) + "/overview")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = overviewResp.Body.Close() }()
	var overview protocol.WorkspaceOverview
	if err := json.NewDecoder(overviewResp.Body).Decode(&overview); err != nil {
		t.Fatal(err)
	}
	if overview.Workspace.ID != workspace.ID || overview.Sessions != 0 {
		t.Errorf("overview = %+v", overview)
	}
}

func workspaceRequest(t *testing.T, method, endpoint string, body any) (int, []byte) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, endpoint, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out bytes.Buffer
	if _, err := out.ReadFrom(resp.Body); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, out.Bytes()
}
