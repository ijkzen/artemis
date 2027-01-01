package server_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
	"github.com/ijkzen/artemis/sdk/server"
)

// embedded starts an in-process server in a temporary state directory and
// returns it with a connected client.
func embedded(t *testing.T) (*server.Server, *sdk.Client) {
	t.Helper()
	return embeddedAt(t, t.TempDir())
}

// embeddedAt starts an in-process server at dir. Starting a second server at
// the same dir after shutting the first one down models a server restart.
func embeddedAt(t *testing.T, dir string) (*server.Server, *sdk.Client) {
	t.Helper()
	srv, err := server.Start(context.Background(), server.Options{StateDir: dir, ConfigHome: t.TempDir(), Logger: quietLogger()})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	client, err := srv.Client()
	if err != nil {
		t.Fatalf("Client: %v", err)
	}
	return srv, client
}

// wantAPIError fails the test unless err is an *sdk.APIError with the status and code.
func wantAPIError(t *testing.T, err error, status int, code string) {
	t.Helper()
	var api *sdk.APIError
	if !errors.As(err, &api) {
		t.Fatalf("error = %v, want *sdk.APIError", err)
	}
	if api.Status != status || api.Code != code {
		t.Errorf("APIError = %d %q, want %d %q", api.Status, api.Code, status, code)
	}
}

func TestWorkspaceRegistrationSharesCanonicalRootAcrossProjects(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	_, client := embedded(t)
	root := t.TempDir()

	workspace, err := client.CreateWorkspace(ctx, root)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	if workspace.Root != canonical {
		t.Errorf("Root = %q, want the canonical root %q", workspace.Root, canonical)
	}
	if workspace.Name != filepath.Base(canonical) {
		t.Errorf("Name = %q, want the base name %q", workspace.Name, filepath.Base(canonical))
	}
	if !protocol.ValidID(string(workspace.ID)) || !strings.HasPrefix(string(workspace.ID), protocol.PrefixWorkspace) {
		t.Errorf("ID = %q, want a ws_ prefixed UUIDv7", workspace.ID)
	}

	// A symlink to the same directory resolves to the same canonical root.
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Skipf("cannot create symlinks here: %v", err)
	}
	// Multi-directory projects may share a canonical directory root while
	// keeping distinct stable workspace IDs.
	second, err := client.CreateWorkspace(ctx, alias)
	if err != nil {
		t.Fatalf("CreateWorkspace on a shared root = %v, want a second project", err)
	}
	if second.ID == workspace.ID || second.Root != canonical {
		t.Errorf("second project = %+v, want distinct ID sharing %q", second, canonical)
	}

	stored, err := client.GetWorkspace(ctx, workspace.ID)
	if err != nil {
		t.Fatalf("GetWorkspace: %v", err)
	}
	if !reflect.DeepEqual(*stored, *workspace) {
		t.Errorf("stored = %+v, want %+v", *stored, *workspace)
	}
	list, err := client.ListWorkspaces(ctx, sdk.ListWorkspacesRequest{})
	if err != nil || len(list.Items) != 2 {
		t.Fatalf("ListWorkspaces = %+v, %v; want the two registered projects", list, err)
	}
	ids := map[protocol.ID]bool{list.Items[0].ID: true, list.Items[1].ID: true}
	if !ids[workspace.ID] || !ids[second.ID] {
		t.Errorf("ListWorkspaces IDs = %v, want both %s and %s", ids, workspace.ID, second.ID)
	}
}

func TestWorkspaceUpdateOverviewAndServerDirectoryBrowse(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	_, client := embedded(t)
	workspace, err := client.CreateWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	alias := "Project"
	workspace, err = client.UpdateWorkspace(ctx, workspace.ID, sdk.UpdateWorkspaceRequest{BaseRevision: 1, Name: &alias})
	if err != nil || workspace.Name != alias || workspace.Revision != 2 {
		t.Fatalf("UpdateWorkspace = %+v, %v", workspace, err)
	}
	newRoot := t.TempDir()
	if err := os.Mkdir(filepath.Join(newRoot, "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newRoot, "file.txt"), []byte("not listed"), 0o600); err != nil {
		t.Fatal(err)
	}
	workspace, err = client.UpdateWorkspace(ctx, workspace.ID, sdk.UpdateWorkspaceRequest{BaseRevision: 2, Root: &newRoot})
	if err != nil || workspace.Revision != 3 || workspace.Name != alias {
		t.Fatalf("relocate = %+v, %v", workspace, err)
	}
	overview, err := client.WorkspaceOverview(ctx, workspace.ID)
	if err != nil || overview.Workspace.ID != workspace.ID || overview.Sessions != 0 {
		t.Errorf("overview = %+v, %v", overview, err)
	}
	listing, err := client.ServerDirectories(ctx, workspace.Root)
	if err != nil || len(listing.Items) != 1 || listing.Items[0].Name != "child" {
		t.Errorf("ServerDirectories = %+v, %v", listing, err)
	}
	stale := "stale"
	_, err = client.UpdateWorkspace(ctx, workspace.ID, sdk.UpdateWorkspaceRequest{BaseRevision: 1, Name: &stale})
	wantAPIError(t, err, http.StatusConflict, "workspace_conflict")
}

func TestWorkspaceRegistrationRejectsAMissingDirectory(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	_, client := embedded(t)

	_, err := client.CreateWorkspace(ctx, filepath.Join(t.TempDir(), "missing"))
	wantAPIError(t, err, http.StatusBadRequest, "invalid_root")

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	_, err = client.CreateWorkspace(ctx, file)
	wantAPIError(t, err, http.StatusBadRequest, "invalid_root")

	if list, err := client.ListWorkspaces(ctx, sdk.ListWorkspacesRequest{}); err != nil || len(list.Items) != 0 {
		t.Errorf("ListWorkspaces = %+v, %v; want none", list, err)
	}
}

func TestDeletingAWorkspaceKeepsTheRootAndRepositoryFiles(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	_, client := embedded(t)
	root := t.TempDir()
	repositoryFile := filepath.Join(root, "README.md")
	if err := os.WriteFile(repositoryFile, []byte("# user data\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	workspace, err := client.CreateWorkspace(ctx, root)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	if err := client.DeleteWorkspace(ctx, workspace.ID); err != nil {
		t.Fatalf("DeleteWorkspace: %v", err)
	}

	// Deletion cascades over Artemis's data only.
	if _, err := client.GetWorkspace(ctx, workspace.ID); err != nil {
		wantAPIError(t, err, http.StatusNotFound, "workspace_not_found")
	} else {
		t.Error("GetWorkspace succeeded after DeleteWorkspace")
	}
	if list, err := client.ListWorkspaces(ctx, sdk.ListWorkspacesRequest{}); err != nil || len(list.Items) != 0 {
		t.Errorf("ListWorkspaces = %+v, %v; want none", list, err)
	}
	if data, err := os.ReadFile(repositoryFile); err != nil || string(data) != "# user data\n" {
		t.Errorf("repository file after workspace delete = %q, %v; want it untouched", data, err)
	}
	if _, err := os.Stat(root); err != nil {
		t.Errorf("root after workspace delete: %v, want the directory untouched", err)
	}
	if err := client.DeleteWorkspace(ctx, workspace.ID); err != nil {
		wantAPIError(t, err, http.StatusNotFound, "workspace_not_found")
	} else {
		t.Error("second DeleteWorkspace succeeded")
	}
}

func TestUnknownWorkspaceIsNotFound(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	_, client := embedded(t)
	id := protocol.ID(protocol.NewID(protocol.PrefixWorkspace))

	_, err := client.GetWorkspace(ctx, id)
	wantAPIError(t, err, http.StatusNotFound, "workspace_not_found")
	err = client.DeleteWorkspace(ctx, id)
	wantAPIError(t, err, http.StatusNotFound, "workspace_not_found")
}
