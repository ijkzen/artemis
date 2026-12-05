package state

import (
	"context"
	"strings"
	"testing"
)

// TestExportHoldsTheBlobLeaseUntilClose proves retention cannot delete an
// attachment or blob while an export is streaming it.
func TestExportHoldsTheBlobLeaseUntilClose(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, _, err := store.AdmitPrompt(ctx, session.ID, Prompt{
		Text: "hello", Delivery: "queue",
	}, DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	attachment, err := store.CreateAttachment(ctx, NewAttachment{
		SessionID: session.ID, Filename: "note.txt", Reader: strings.NewReader("note"),
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	if _, _, err := store.AdmitPrompt(ctx, session.ID, Prompt{
		Text: "with file", Delivery: "queue", AttachmentIDs: []string{attachment.ID},
	}, DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt with attachment: %v", err)
	}

	plan, err := store.PrepareExport(ctx, session.ID, true)
	if err != nil {
		t.Fatalf("PrepareExport: %v", err)
	}
	if store.blobMu.TryLock() {
		store.blobMu.Unlock()
		t.Error("an open export does not hold the blob read lease")
	}
	if err := plan.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !store.blobMu.TryLock() {
		t.Error("closing the export did not release the blob read lease")
		return
	}
	store.blobMu.Unlock()
}
