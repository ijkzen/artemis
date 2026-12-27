package clientkit_test

import (
	"context"
	"fmt"
	"net/http"
	"runtime"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// ReadWorkspaceFileText must assemble every page of a workspace text file (not
// the first 512 KB preview slice or a Read tool's truncated snippet), and must
// stop after the first page for a binary body so a large blob is not pulled into
// memory.
func TestReadWorkspaceFileTextPagesToEndAndStopsOnBinary(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var cursors []string
	var limits []string
	page1 := "package main\n// page one\n"
	page2 := "// page two\nFULL_FILE_TAIL_SENTINEL\n"
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		cursors = append(cursors, r.URL.Query().Get("cursor"))
		limits = append(limits, r.URL.Query().Get("limit"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("cursor") {
		case "":
			_, _ = fmt.Fprintf(w, `{"path":"main.go","size":100,"text":%q,"nextCursor":"p2"}`, page1)
		case "p2":
			_, _ = fmt.Fprintf(w, `{"path":"main.go","size":100,"text":%q}`, page2)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	conn, err := clientkit.NewConnection(clientkit.ConnectionConfig{
		Endpoint:  "http://artemis.invalid",
		Pin:       connPin,
		Tokens:    clientkit.StaticToken("test-token"),
		Transport: clientkit.NewHandlerTransport(handler),
	})
	if err != nil {
		t.Fatalf("NewConnection: %v", err)
	}
	defer func() { _ = conn.Close() }()

	got, err := clientkit.ReadWorkspaceFileText(context.Background(), conn, protocol.ID("ws_1"), "main.go")
	if err != nil {
		t.Fatalf("ReadWorkspaceFileText: %v", err)
	}
	if got.Text != page1+page2 || got.Binary || got.Partial {
		t.Fatalf("full text = %+v, want both pages joined and complete", got)
	}
	mu.Lock()
	if len(cursors) != 2 || cursors[0] != "" || cursors[1] != "p2" {
		t.Fatalf("cursors = %v, want first page then p2", cursors)
	}
	if len(limits) != 2 || limits[0] != "1048576" {
		t.Fatalf("limits = %v, want max page 1 MiB", limits)
	}
	mu.Unlock()

	// Binary files answer a NUL in the first page and must never fetch page 2.
	binaryCalls := 0
	binConn, err := clientkit.NewConnection(clientkit.ConnectionConfig{
		Endpoint: "http://artemis.invalid",
		Pin:      connPin,
		Tokens:   clientkit.StaticToken("test-token"),
		Transport: clientkit.NewHandlerTransport(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			binaryCalls++
			_, _ = fmt.Fprint(w, `{"path":"logo.bin","size":999999,"text":"\u0000PNG","nextCursor":"p2"}`)
		})),
	})
	if err != nil {
		t.Fatalf("NewConnection binary: %v", err)
	}
	defer func() { _ = binConn.Close() }()
	binGot, err := clientkit.ReadWorkspaceFileText(context.Background(), binConn, protocol.ID("ws_1"), "logo.bin")
	if err != nil {
		t.Fatalf("ReadWorkspaceFileText binary: %v", err)
	}
	if !binGot.Binary || binaryCalls != 1 {
		t.Fatalf("binary = %+v calls=%d, want binary=true after 1 page", binGot, binaryCalls)
	}
}

// Both absolute tool paths inside the workspace and relative tool paths must
// normalize to the same slash-separated relative path so tab dedupe works.
func TestWorkspaceRelativePathNormalizesAbsoluteAndRelative(t *testing.T) {
	t.Parallel()
	cases := []struct{ root, in, want string }{
		{"/repo", "src/./main.go", "src/main.go"},
		{"/repo", "/repo/src/main.go", "src/main.go"},
		{"/repo", "/repo/main.go", "main.go"},
		{"/repo", "/elsewhere/main.go", "/elsewhere/main.go"},
		{"", "a/b/c.go", "a/b/c.go"},
	}
	if runtime.GOOS == "windows" {
		// Drive-qualified absolute paths and drive-rooted workspace roots
		// normalize through the same relative/slash contract.
		cases = append(cases,
			struct{ root, in, want string }{`C:\repo`, `C:\repo\src\main.go`, "src/main.go"},
			struct{ root, in, want string }{`C:\repo`, `C:\repo\main.go`, "main.go"},
			struct{ root, in, want string }{`C:\repo`, `C:\elsewhere\main.go`, "C:/elsewhere/main.go"},
			struct{ root, in, want string }{`C:\repo`, `\repo\src\main.go`, "src/main.go"},
		)
	}
	for _, tc := range cases {
		if got := clientkit.WorkspaceRelativePath(tc.root, tc.in); got != tc.want {
			t.Errorf("WorkspaceRelativePath(%q, %q) = %q, want %q", tc.root, tc.in, got, tc.want)
		}
	}
}
