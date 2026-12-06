package state_test

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/state"
)

// TestWorkspaceAttachmentStoresSweepsAndStaysOutOfSessions covers the
// session-less attachment: its bytes round-trip, sessions never list it, and
// the retention sweep prunes it like any other unreferenced upload.
func TestWorkspaceAttachmentStoresSweepsAndStaysOutOfSessions(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "session")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	upload(t, store, session.ID, "session-file.txt", []byte("session attachment"))

	// A payload that is neither valid UTF-8 nor a text file proves the bytes
	// survive as stored.
	payload := []byte{0x00, 0x01, 0xFF, 0x02, 0x03}
	stored, err := store.CreateWorkspaceAttachment(ctx, workspace.ID, "mcp-docs-payload.bin",
		bytes.NewReader(payload), 0)
	if err != nil {
		t.Fatalf("CreateWorkspaceAttachment: %v", err)
	}
	if !strings.HasPrefix(stored.ID, "att_") {
		t.Errorf("id = %q, want an att_ attachment ID", stored.ID)
	}
	if stored.SessionID != "" {
		t.Errorf("sessionId = %q, want empty", stored.SessionID)
	}
	if stored.WorkspaceID != workspace.ID {
		t.Errorf("workspaceId = %q, want the workspace", stored.WorkspaceID)
	}
	if stored.Size != int64(len(payload)) {
		t.Errorf("size = %d, want %d", stored.Size, len(payload))
	}

	file, opened, err := store.OpenAttachment(ctx, stored.ID)
	if err != nil {
		t.Fatalf("OpenAttachment: %v", err)
	}
	body, err := io.ReadAll(file)
	_ = file.Close()
	if err != nil {
		t.Fatalf("read attachment: %v", err)
	}
	if !bytes.Equal(body, payload) {
		t.Errorf("body = %x, want %x", body, payload)
	}
	if opened.SessionID != "" {
		t.Errorf("opened sessionId = %q, want empty", opened.SessionID)
	}

	// A session's listing never names a workspace attachment.
	list, err := store.ListAttachments(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListAttachments: %v", err)
	}
	if len(list) != 1 || list[0].ID == stored.ID {
		t.Errorf("session attachments = %+v, want only the session's own", list)
	}

	// The sweep prunes it like any other unreferenced upload; the session's
	// upload is equally unreferenced, so it goes too.
	deleted, err := store.DeleteUnreferencedAttachments(ctx, time.Now().Add(time.Hour).UnixMilli())
	if err != nil {
		t.Fatalf("DeleteUnreferencedAttachments: %v", err)
	}
	found := false
	for _, id := range deleted {
		if id == stored.ID {
			found = true
		}
	}
	if !found {
		t.Errorf("deleted = %v, want the workspace attachment", deleted)
	}
	if _, _, err := store.OpenAttachment(ctx, stored.ID); err == nil {
		t.Error("the swept attachment still opens")
	}
}
