package state_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

func TestDeleteUnreferencedAttachmentsOnlyDeletesOldUnsentUploads(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")

	unsent, err := store.CreateAttachment(ctx, state.NewAttachment{
		SessionID: session.ID, Filename: "unsent.txt", Reader: strings.NewReader("unsent"),
	})
	if err != nil {
		t.Fatalf("CreateAttachment unsent: %v", err)
	}
	referenced, err := store.CreateAttachment(ctx, state.NewAttachment{
		SessionID: session.ID, Filename: "sent.txt", Reader: strings.NewReader("sent"),
	})
	if err != nil {
		t.Fatalf("CreateAttachment referenced: %v", err)
	}
	if _, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text:          "with file",
		Delivery:      protocol.InboxDeliveryQueue,
		AttachmentIDs: []string{referenced.ID},
	}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	recent, err := store.CreateAttachment(ctx, state.NewAttachment{
		SessionID: session.ID, Filename: "recent.txt", Reader: strings.NewReader("recent"),
	})
	if err != nil {
		t.Fatalf("CreateAttachment recent: %v", err)
	}

	cutoff := time.Now().Add(-24 * time.Hour).UnixMilli()
	for _, id := range []string{unsent.ID, referenced.ID} {
		if _, err := store.DB.ExecContext(ctx,
			`UPDATE attachments SET created_ms = ? WHERE id = ?`, cutoff-1000, id); err != nil {
			t.Fatalf("age attachment: %v", err)
		}
	}

	deleted, err := store.DeleteUnreferencedAttachments(ctx, cutoff)
	if err != nil {
		t.Fatalf("DeleteUnreferencedAttachments: %v", err)
	}
	if len(deleted) != 1 || deleted[0] != unsent.ID {
		t.Errorf("deleted = %v, want only %s", deleted, unsent.ID)
	}
	for _, id := range []string{referenced.ID, recent.ID} {
		var count int
		if err := store.Read.QueryRowContext(ctx,
			`SELECT count(*) FROM attachments WHERE id = ?`, id).Scan(&count); err != nil {
			t.Fatalf("count attachment: %v", err)
		}
		if count != 1 {
			t.Errorf("attachment %s was deleted", id)
		}
	}
	if _, err := store.GetAttachment(ctx, unsent.ID); err == nil {
		t.Error("unsent attachment row survived the sweep")
	}
}

func TestReclaimBlobsOnlyDeletesOldOrphans(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newStore(t)
	workspace := registerDir(t, store)
	session := createSession(t, store, workspace.ID, "")

	referenced, err := store.CreateAttachment(ctx, state.NewAttachment{
		SessionID: session.ID, Filename: "used.txt", Reader: strings.NewReader("used"),
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	if _, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text:          "used",
		Delivery:      protocol.InboxDeliveryQueue,
		AttachmentIDs: []string{referenced.ID},
	}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}

	orphanOld := writeOrphanBlob(t, store, "orphan-old", time.Now().Add(-48*time.Hour))
	orphanNew := writeOrphanBlob(t, store, "orphan-new", time.Now())

	cutoff := time.Now().Add(-24 * time.Hour)
	deleted, err := store.ReclaimBlobs(ctx, cutoff)
	if err != nil {
		t.Fatalf("ReclaimBlobs: %v", err)
	}
	if len(deleted) != 1 || deleted[0] != orphanOld {
		t.Errorf("deleted = %v, want only %s", deleted, orphanOld)
	}
	if _, err := os.Stat(orphanOld); !os.IsNotExist(err) {
		t.Errorf("old orphan blob still exists: %v", err)
	}
	if _, err := os.Stat(orphanNew); err != nil {
		t.Errorf("young orphan blob was deleted: %v", err)
	}
	for _, attachment := range []*state.Attachment{referenced} {
		var hash state.Hash
		decoded, err := hex.DecodeString(attachment.SHA256)
		if err != nil || len(decoded) != len(hash) {
			t.Fatalf("malformed digest %q", attachment.SHA256)
		}
		copy(hash[:], decoded)
		if info, err := os.Stat(store.Blobs.Path(hash)); err != nil {
			t.Errorf("referenced blob was deleted: %v", err)
		} else if info.Size() == 0 {
			t.Error("referenced blob is empty")
		}
	}
}

// writeOrphanBlob creates a blob-shaped file that has no attachment row and
// returns its path.
func writeOrphanBlob(t *testing.T, store *state.Store, content string, modTime time.Time) string {
	t.Helper()
	digest := sha256.Sum256([]byte(content))
	hexDigest := hex.EncodeToString(digest[:])
	path := filepath.Join(store.Blobs.Root(), "sha256", hexDigest[:2], hexDigest[2:4], hexDigest)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create orphan directory: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write orphan blob: %v", err)
	}
	if err := os.Chtimes(path, modTime, modTime); err != nil {
		t.Fatalf("set orphan mtime: %v", err)
	}
	return path
}
