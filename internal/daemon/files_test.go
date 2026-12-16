package daemon_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
)

// filesEnv is an attachment-style env with a workspace rooted at dir.
func filesEnv(t *testing.T) (*attachmentEnv, *protocol.Session, string) {
	t.Helper()
	env := newAttachmentEnv(t, fake.New())
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "cmd", "lib"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "cmd", "lib", "lib.go"), []byte("package lib\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	session := env.workspaceAndSession(t, root)
	return env, session, root
}

// The workspace files API lists one directory at a time, paged, inside the
// workspace root, and the client walks the tree lazily with it.
func TestWorkspaceFilesListPagesDirectories(t *testing.T) {
	t.Parallel()

	env, session, root := filesEnv(t)
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.Symlink(filepath.Join(root, "main.go"), filepath.Join(root, "main-link.go")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	ctx := context.Background()

	list, err := env.api.ListWorkspaceFiles(ctx, protocol.ListWorkspaceFilesParams{
		ID: session.WorkspaceID,
	})
	if err != nil {
		t.Fatalf("ListWorkspaceFiles: %v", err)
	}
	var names []string
	for _, entry := range list.Items {
		names = append(names, entry.Name+"("+string(entry.Kind)+")")
	}
	// Directories first, then files, each name-sorted; symlinks list
	// without following.
	want := "cmd(directory) main-link.go(link) main.go(file) notes.txt(file)"
	if got := strings.Join(names, " "); got != want {
		t.Fatalf("entries = %q, want %q", got, want)
	}
	if list.NextCursor.Set {
		t.Errorf("a short listing carries no cursor: %v", list.NextCursor)
	}

	// An explicit empty path is the root too: a client that still sends
	// path= asks for the root and must not be refused.
	empty, err := env.api.ListWorkspaceFiles(ctx, protocol.ListWorkspaceFilesParams{
		ID:   session.WorkspaceID,
		Path: protocol.NewOptString(""),
	})
	if err != nil {
		t.Fatalf("ListWorkspaceFiles empty path: %v", err)
	}
	var emptyNames []string
	for _, entry := range empty.Items {
		emptyNames = append(emptyNames, entry.Name+"("+string(entry.Kind)+")")
	}
	if got := strings.Join(emptyNames, " "); got != want {
		t.Fatalf("empty path entries = %q, want %q", got, want)
	}

	// The directory entries are paged with the cursor convention.
	page1, err := env.api.ListWorkspaceFiles(ctx, protocol.ListWorkspaceFilesParams{
		ID:    session.WorkspaceID,
		Limit: protocol.NewOptInt(2),
	})
	if err != nil {
		t.Fatalf("ListWorkspaceFiles page 1: %v", err)
	}
	if len(page1.Items) != 2 || !page1.NextCursor.Set {
		t.Fatalf("page 1 = %d entries (cursor %v), want 2 and a cursor", len(page1.Items), page1.NextCursor)
	}
	page2, err := env.api.ListWorkspaceFiles(ctx, protocol.ListWorkspaceFilesParams{
		ID:     session.WorkspaceID,
		Cursor: page1.NextCursor,
		Limit:  protocol.NewOptInt(2),
	})
	if err != nil {
		t.Fatalf("ListWorkspaceFiles page 2: %v", err)
	}
	if len(page2.Items) != 2 || page2.NextCursor.Set {
		t.Fatalf("page 2 = %d entries (cursor %v), want the last 2 without a cursor",
			len(page2.Items), page2.NextCursor)
	}
	if page2.Items[0].Name == page1.Items[0].Name {
		t.Errorf("page 2 repeats page 1")
	}

	// A subdirectory lists by its path inside the root.
	sub, err := env.api.ListWorkspaceFiles(ctx, protocol.ListWorkspaceFilesParams{
		ID:   session.WorkspaceID,
		Path: protocol.NewOptString("cmd/lib"),
	})
	if err != nil {
		t.Fatalf("ListWorkspaceFiles cmd/lib: %v", err)
	}
	if len(sub.Items) != 1 || sub.Items[0].Name != "lib.go" || sub.Items[0].Kind != "file" {
		t.Fatalf("cmd/lib entries = %+v, want lib.go(file)", sub.Items)
	}

	// Paths that leave the root, and paths that are not directories, are
	// refused.
	for _, bad := range []string{"..", "../elsewhere", "/etc", "main.go"} {
		_, err := env.api.ListWorkspaceFiles(ctx, protocol.ListWorkspaceFilesParams{
			ID:   session.WorkspaceID,
			Path: protocol.NewOptString(bad),
		})
		if err == nil {
			t.Fatalf("listing %q was accepted", bad)
		}
		var status *protocol.ErrorStatusCode
		if !errors.As(err, &status) {
			t.Fatalf("listing %q: want an ErrorStatusCode, got %v", bad, err)
		}
		if status.StatusCode != 400 || status.Response.Error.Code != "invalid_path" {
			t.Fatalf("listing %q: want 400 invalid_path, got %d %s", bad,
				status.StatusCode, status.Response.Error.Code)
		}
	}

	// An unknown workspace is not found.
	_, err = env.api.ListWorkspaceFiles(ctx, protocol.ListWorkspaceFilesParams{
		ID: protocol.ID("ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc"),
	})
	if err == nil {
		t.Fatal("an unknown workspace was accepted")
	}
}

// The files content API reads file text in pages: the first page, the next
// pages by cursor, and the end of the file. The pages join to the file.
func TestWorkspaceFilesContentPagesFiles(t *testing.T) {
	t.Parallel()

	env, session, root := filesEnv(t)
	big := strings.Repeat("abcdefghij", 1<<14) // 160 KiB, above the 64 KiB page
	if err := os.WriteFile(filepath.Join(root, "big.txt"), []byte(big), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	ctx := context.Background()

	first, err := env.api.GetWorkspaceFileContent(ctx, protocol.GetWorkspaceFileContentParams{
		ID:   session.WorkspaceID,
		Path: "main.go",
	})
	if err != nil {
		t.Fatalf("GetWorkspaceFileContent: %v", err)
	}
	if first.Text != "package main\n\nfunc main() {}\n" {
		t.Errorf("main.go text = %q", first.Text)
	}
	if first.NextCursor.Set {
		t.Errorf("a short file carries no cursor: %v", first.NextCursor)
	}
	if first.Size != int64(len("package main\n\nfunc main() {}\n")) {
		t.Errorf("size = %d", first.Size)
	}

	// The big file pages.
	page, err := env.api.GetWorkspaceFileContent(ctx, protocol.GetWorkspaceFileContentParams{
		ID:   session.WorkspaceID,
		Path: "big.txt",
	})
	if err != nil {
		t.Fatalf("GetWorkspaceFileContent big: %v", err)
	}
	if int64(len(page.Text)) >= int64(len(big)) {
		t.Fatalf("the first page read the whole file")
	}
	if !page.NextCursor.Set {
		t.Fatalf("the first page carries no cursor")
	}
	var joined strings.Builder
	joined.WriteString(page.Text)
	cursor := page.NextCursor
	pages := 1
	for cursor.Set {
		next, err := env.api.GetWorkspaceFileContent(ctx, protocol.GetWorkspaceFileContentParams{
			ID:     session.WorkspaceID,
			Path:   "big.txt",
			Cursor: cursor,
		})
		if err != nil {
			t.Fatalf("GetWorkspaceFileContent page %d: %v", pages+1, err)
		}
		joined.WriteString(next.Text)
		cursor = next.NextCursor
		pages++
	}
	if joined.String() != big {
		t.Fatalf("the pages joined to %d bytes, want the whole %d", joined.Len(), len(big))
	}
	if pages < 3 {
		t.Errorf("the file needed %d pages, want at least 3", pages)
	}

	// A directory has no content, and a missing file is not found.
	_, err = env.api.GetWorkspaceFileContent(ctx, protocol.GetWorkspaceFileContentParams{
		ID:   session.WorkspaceID,
		Path: "cmd",
	})
	if err == nil {
		t.Fatal("a directory's content was served")
	}
	_, err = env.api.GetWorkspaceFileContent(ctx, protocol.GetWorkspaceFileContentParams{
		ID:   session.WorkspaceID,
		Path: "nope.txt",
	})
	if err == nil {
		t.Fatal("a missing file's content was served")
	}
}
