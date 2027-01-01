package clientkit_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// GetWorkspaceFileMedia forwards path, root, and sessionID query parameters
// and returns the server's raw bytes rather than JSON text.
func TestConnectionGetWorkspaceFileMediaReturnsRawBytes(t *testing.T) {
	t.Parallel()

	raw := []byte{0x89, 'P', 'N', 'G', 0x00, 0xff, 0x80, 1}
	fake := newCmdServer()
	fake.answer("/media", http.StatusOK, string(raw))
	conn := newCmdConn(t, fake)
	ws := protocol.ID("ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc")

	got, err := conn.GetWorkspaceFileMedia(context.Background(), ws, "shots/pic.png",
		clientkit.FileScope{Root: "/repo/worktree", SessionID: "ses_1"})
	if err != nil {
		t.Fatalf("GetWorkspaceFileMedia: %v", err)
	}
	if !bytes.Equal(got.Data, raw) {
		t.Fatalf("bytes = %v, want %v", got.Data, raw)
	}
	query := fake.lastQuery("/media")
	for _, want := range []string{"path=shots%2Fpic.png", "root=%2Frepo%2Fworktree", "sessionID=ses_1"} {
		if !contains(query, want) {
			t.Errorf("query %q missing %q", query, want)
		}
	}

	fake.answer("/media", http.StatusNotFound,
		errorBody(http.StatusNotFound, "not_found", "file_not_found", "file not found"))
	_, err = conn.GetWorkspaceFileMedia(context.Background(), ws, "missing.png")
	var apiErr *clientkit.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound || apiErr.Code != "file_not_found" {
		t.Fatalf("missing image error = %v, want 404 file_not_found APIError", err)
	}
}
