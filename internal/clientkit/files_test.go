package clientkit_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// filesServer is a cmdServer pre-scripted with the workspace files
// endpoints.
func filesServer() *cmdServer {
	fake := newCmdServer()
	fake.answer("/files", 200, `{"items":[`+
		`{"name":"cmd","kind":"directory","size":128},`+
		`{"name":"main.go","kind":"file","size":28}],"nextCursor":"aGk"}`)
	fake.answer("/content", 200, `{"path":"main.go","size":28,"text":"package main\n","nextCursor":"NDA5Ng"}`)
	fake.answer("/filesBad", 400, errorBody(400, "invalid_request", "invalid_path", "path is not inside the workspace root"))
	return fake
}

// The files listing queries one directory with the paging parameters and
// decodes the typed entries.
func TestConnectionListWorkspaceFilesQueriesAndDecodes(t *testing.T) {
	t.Parallel()

	fake := filesServer()
	conn := newCmdConn(t, fake)
	list, err := conn.ListWorkspaceFiles(context.Background(),
		protocol.ID("ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc"), "cmd/lib", "aGk", 50)
	if err != nil {
		t.Fatalf("ListWorkspaceFiles: %v", err)
	}
	if len(list.Items) != 2 || list.Items[0].Name != "cmd" || list.Items[0].Kind != protocol.WorkspaceFileEntryKindDirectory {
		t.Fatalf("entries = %+v", list.Items)
	}
	if !list.NextCursor.Set || list.NextCursor.Value != "aGk" {
		t.Fatalf("nextCursor = %+v", list.NextCursor)
	}
	query := fake.lastQuery("/files")
	if query == "" {
		t.Fatalf("no query recorded")
	}
	for _, want := range []string{"path=cmd%2Flib", "cursor=aGk", "limit=50"} {
		if !contains(query, want) {
			t.Errorf("query %q lost %q", query, want)
		}
	}

	// An empty path and no cursor send no query at all: the server lists
	// the root for an absent path, and an explicit empty path was refused.
	if _, err := conn.ListWorkspaceFiles(context.Background(),
		protocol.ID("ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc"), "", "", 0); err != nil {
		t.Fatalf("ListWorkspaceFiles root: %v", err)
	}
	if query := fake.lastQuery("/files"); query != "" {
		t.Errorf("the root query carries parameters: %q", query)
	}
}

// The file content reads byte pages by cursor and decodes the typed page.
func TestConnectionWorkspaceFileContentPagesByCursor(t *testing.T) {
	t.Parallel()

	fake := filesServer()
	conn := newCmdConn(t, fake)
	page, err := conn.WorkspaceFileContent(context.Background(),
		protocol.ID("ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc"), "main.go", "NDA5Ng", 0)
	if err != nil {
		t.Fatalf("WorkspaceFileContent: %v", err)
	}
	if page.Text != "package main\n" || page.Size != 28 {
		t.Fatalf("page = %+v", page)
	}
	if !page.NextCursor.Set || page.NextCursor.Value != "NDA5Ng" {
		t.Fatalf("nextCursor = %+v", page.NextCursor)
	}
	if query := fake.lastQuery("/content"); !contains(query, "cursor=NDA5Ng") {
		t.Errorf("query %q lost the cursor", query)
	}

	// A refused path is the server's API error with its code.
	fake.answer("/content", 400, `{"error":{"type":"invalid_request","code":"invalid_path",`+
		`"message":"path is not inside the workspace root","status":400}}`)
	_, err = conn.WorkspaceFileContent(context.Background(),
		protocol.ID("ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc"), "..", "", 0)
	if err == nil {
		t.Fatal("a bad path was accepted")
	}
	var api *clientkit.APIError
	if !asAPI(err, &api) || api.Code != "invalid_path" {
		t.Fatalf("error = %v, want the invalid_path APIError", err)
	}
}

// contains reports whether s contains substr.
func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || strings.Contains(s, substr))
}

// lastQuery returns the newest recorded query for a path suffix.
func (f *cmdServer) lastQuery(suffix string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	queries := f.queries[suffix]
	if len(queries) == 0 {
		return ""
	}
	return queries[len(queries)-1]
}

// asAPI reports whether err is the client's typed APIError.
func asAPI(err error, into **clientkit.APIError) bool {
	return errors.As(err, into)
}
