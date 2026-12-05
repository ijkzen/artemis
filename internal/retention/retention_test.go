package retention_test

import (
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/retention"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

func openStore(t *testing.T, dir string) *state.Store {
	t.Helper()
	store, err := state.Open(context.Background(), dir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func writeAged(t *testing.T, path string, content string, age time.Duration) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create directory: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatalf("set mtime: %v", err)
	}
}

func TestSweepRemovesStaleTempToolOutputAndBackups(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store := openStore(t, dir)

	oldTemp := filepath.Join(dir, ".attachment-old")
	newTemp := filepath.Join(dir, ".attachment-new")
	writeAged(t, oldTemp, "old", 2*time.Hour)
	writeAged(t, newTemp, "new", time.Minute)

	blobTmp := filepath.Join(dir, "blobs", "tmp", "blob-old")
	newBlobTmp := filepath.Join(dir, "blobs", "tmp", "blob-new")
	writeAged(t, blobTmp, "old", 2*time.Hour)
	writeAged(t, newBlobTmp, "new", time.Minute)

	oldOutput := filepath.Join(dir, "tool-output", "call_old")
	newOutput := filepath.Join(dir, "tool-output", "call_new")
	writeAged(t, oldOutput, "old output", 8*24*time.Hour)
	writeAged(t, newOutput, "new output", time.Hour)

	backupDir := state.BackupDir(dir)
	for i := 0; i < 5; i++ {
		writeAged(t, filepath.Join(backupDir, "pre-migrate-1-"+string(rune('a'+i))+".db"),
			"backup", time.Duration(10-i)*time.Minute)
	}
	snapshotTemp := filepath.Join(dir, "snapshots", "ws", "repo", "shadow", "index-old")
	writeAged(t, snapshotTemp, "index", 2*time.Hour)

	sweeper, err := retention.New(retention.Options{Dir: dir, Store: store})
	if err != nil {
		t.Fatalf("retention.New: %v", err)
	}
	report, err := sweeper.Sweep(ctx)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if report.TempFilesRemoved != 3 {
		t.Errorf("TempFilesRemoved = %d, want 3 (state temp, blob temp, snapshot index)", report.TempFilesRemoved)
	}
	if report.ToolOutputRemoved != 1 {
		t.Errorf("ToolOutputRemoved = %d, want 1", report.ToolOutputRemoved)
	}
	if report.BackupsDeleted != 2 {
		t.Errorf("BackupsDeleted = %d, want 2", report.BackupsDeleted)
	}
	for _, path := range []string{oldTemp, blobTmp, oldOutput, snapshotTemp} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s survived the sweep", path)
		}
	}
	for _, path := range []string{newTemp, newBlobTmp, newOutput} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("recent file %s was removed: %v", path, err)
		}
	}
	backups, err := state.ListBackups(backupDir)
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	if len(backups) != 3 {
		t.Errorf("backups = %d, want 3", len(backups))
	}
	if len(report.Errors) != 0 {
		t.Errorf("sweep errors = %v", report.Errors)
	}
}

func TestSweepDeletesOnlyOldUnreferencedAttachmentsAndOrphanBlobs(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store := openStore(t, dir)
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	referenced, err := store.CreateAttachment(ctx, state.NewAttachment{
		SessionID: session.ID, Filename: "sent.txt", Reader: strings.NewReader("sent"),
	})
	if err != nil {
		t.Fatalf("CreateAttachment referenced: %v", err)
	}
	if _, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text: "sent", Delivery: protocol.InboxDeliveryQueue, AttachmentIDs: []string{referenced.ID},
	}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	unsent, err := store.CreateAttachment(ctx, state.NewAttachment{
		SessionID: session.ID, Filename: "unsent.txt", Reader: strings.NewReader("unsent"),
	})
	if err != nil {
		t.Fatalf("CreateAttachment unsent: %v", err)
	}
	cutoff := time.Now().Add(-25 * time.Hour).UnixMilli()
	for _, id := range []string{referenced.ID, unsent.ID} {
		if _, err := store.DB.ExecContext(ctx,
			`UPDATE attachments SET created_ms = ? WHERE id = ?`, cutoff, id); err != nil {
			t.Fatalf("age attachment: %v", err)
		}
	}
	// Backdate every blob so the age floor does not protect the orphan. The
	// unreferenced attachment's blob becomes an orphan only after its row is
	// deleted in this sweep.
	ageBlobs(t, store, 48*time.Hour)

	sweeper, err := retention.New(retention.Options{Dir: dir, Store: store})
	if err != nil {
		t.Fatalf("retention.New: %v", err)
	}
	report, err := sweeper.Sweep(ctx)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if report.AttachmentsDeleted != 1 || report.BlobsDeleted != 1 {
		t.Errorf("attachments/blobs deleted = %d/%d, want 1/1: %+v",
			report.AttachmentsDeleted, report.BlobsDeleted, report)
	}
	if _, err := store.GetAttachment(ctx, unsent.ID); err == nil {
		t.Error("old unreferenced attachment survived")
	}
	if _, err := store.GetAttachment(ctx, referenced.ID); err != nil {
		t.Errorf("referenced attachment was deleted: %v", err)
	}
	if _, err := os.Stat(blobPath(t, store, referenced.SHA256)); err != nil {
		t.Errorf("referenced blob was deleted: %v", err)
	}
}

func TestSweepCallsSnapshotCollector(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	store := openStore(t, dir)
	collector := &fakeCollector{}
	sweeper, err := retention.New(retention.Options{Dir: dir, Store: store, Snapshots: collector})
	if err != nil {
		t.Fatalf("retention.New: %v", err)
	}
	if _, err := sweeper.Sweep(ctx); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if collector.calls != 1 || collector.store != store {
		t.Errorf("snapshot collector calls/store = %d/%p, want 1/%p", collector.calls, collector.store, store)
	}
}

type fakeCollector struct {
	calls int
	store *state.Store
}

func (f *fakeCollector) GC(_ context.Context, store *state.Store) error {
	f.calls++
	f.store = store
	return nil
}

func ageBlobs(t *testing.T, store *state.Store, age time.Duration) {
	t.Helper()
	when := time.Now().Add(-age)
	err := filepath.WalkDir(filepath.Join(store.Blobs.Root(), "sha256"),
		func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			return os.Chtimes(path, when, when)
		})
	if err != nil {
		t.Fatalf("age blobs: %v", err)
	}
}

func blobPath(t *testing.T, store *state.Store, digest string) string {
	t.Helper()
	decoded, err := hex.DecodeString(digest)
	if err != nil || len(decoded) != 32 {
		t.Fatalf("malformed digest %q", digest)
	}
	var hash state.Hash
	copy(hash[:], decoded)
	return store.Blobs.Path(hash)
}
