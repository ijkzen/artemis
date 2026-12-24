package retention_test

import (
	"context"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/retention"
	"github.com/ijkzen/artemis/internal/snapshot"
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

// Following OpenCode V2, Artemis never prunes snapshot rows or snapshot trees:
// retention sweeps remove expired non-snapshot data and stale snapshot staging
// files only, never create refs/snapshots refs, and leave trees older than the
// former 7-day window and beyond the former 50-step window restorable.
func TestSweepNeverPrunesSnapshotRowsOrObjects(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	repo := t.TempDir()
	gitRun(t, repo, "init", "--quiet")
	writeRepoFile(t, repo, "note.txt", "version-zero\n")
	gitRun(t, repo, "add", "note.txt")
	gitRun(t, repo, "-c", "user.name=test", "-c", "user.email=test@example.com", "commit", "--quiet", "-m", "init")

	store := openStore(t, dir)
	workspace, err := store.RegisterWorkspace(ctx, repo)
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	manager, err := snapshot.New(snapshot.Options{Dir: filepath.Join(dir, "snapshots")})
	if err != nil {
		t.Fatalf("snapshot.New: %v", err)
	}

	// Two distinct trees with distinct file bodies so Restore proves the
	// correct snapshot survived, not merely some tree object with that SHA.
	writeRepoFile(t, repo, "note.txt", "version-one\n")
	oldArt, err := manager.Capture(ctx, workspace.ID, repo)
	if err != nil {
		t.Fatalf("Capture old: %v", err)
	}
	writeRepoFile(t, repo, "note.txt", "version-two\n")
	newArt, err := manager.Capture(ctx, workspace.ID, repo)
	if err != nil {
		t.Fatalf("Capture new: %v", err)
	}
	if oldArt.TreeID == newArt.TreeID {
		t.Fatalf("expected distinct trees for distinct contents, both %s", oldArt.TreeID)
	}

	// Age the first snapshot well past the former 7-day cutoff and record 120
	// more rows to exceed the former 50-step window twice over.
	oldCreated := time.Now().Add(-30 * 24 * time.Hour).UnixMilli()
	ids := []string{protocol.NewID(protocol.PrefixSnapshot)}
	if err := store.RecordSnapshot(ctx, state.Snapshot{
		ID: ids[0], SessionID: session.ID, Step: 1, Kind: state.SnapshotKindStepStart,
		TreeID: oldArt.TreeID, CreatedMs: oldCreated,
	}); err != nil {
		t.Fatalf("RecordSnapshot old: %v", err)
	}
	for step := int64(2); step <= 121; step++ {
		id := protocol.NewID(protocol.PrefixSnapshot)
		ids = append(ids, id)
		if err := store.RecordSnapshot(ctx, state.Snapshot{
			ID: id, SessionID: session.ID, Step: step, Kind: state.SnapshotKindStepStart,
			TreeID: newArt.TreeID, CreatedMs: time.Now().UnixMilli(),
		}); err != nil {
			t.Fatalf("RecordSnapshot step %d: %v", step, err)
		}
	}

	// Give the sweep real non-snapshot work: an expired tool-output file and a
	// stale snapshot staging index file must still be cleaned up.
	staleOutput := filepath.Join(dir, "tool-output", "call_expired")
	writeAged(t, staleOutput, "expired tool output", 8*24*time.Hour)
	staleIndex := filepath.Join(dir, "snapshots", "ws_stale", "index-stale")
	writeAged(t, staleIndex, "temporary index", 2*time.Hour)

	sweeper, err := retention.New(retention.Options{Dir: dir, Store: store})
	if err != nil {
		t.Fatalf("retention.New: %v", err)
	}
	report, err := sweeper.Sweep(ctx)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if _, err := os.Stat(staleOutput); !os.IsNotExist(err) {
		t.Fatalf("sweep did not remove expired tool output (%v) — test would pass trivially", err)
	}
	if _, err := os.Stat(staleIndex); !os.IsNotExist(err) {
		t.Errorf("sweep left stale snapshot staging index (%v)", err)
	}
	if report.ToolOutputRemoved < 1 {
		t.Errorf("ToolOutputRemoved = %d, want >= 1", report.ToolOutputRemoved)
	}

	listed, err := store.ListSnapshots(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListSnapshots: %v", err)
	}
	if len(listed) != len(ids) {
		t.Fatalf("snapshots after sweep = %d, want all %d retained", len(listed), len(ids))
	}
	for _, id := range ids {
		if _, err := store.GetSnapshot(ctx, id); err != nil {
			t.Fatalf("snapshot %s deleted by sweep: %v", id, err)
		}
	}

	// Neither Capture nor Sweep may pin snapshot refs in the shadow repo.
	shadow := findShadowGitDir(t, filepath.Join(dir, "snapshots"))
	if refs := gitOut(t, shadow, "for-each-ref"); strings.TrimSpace(refs) != "" {
		t.Errorf("snapshot shadow repo gained refs: %q, want none", refs)
	}

	// Restore the 30-day-old tree and verify its exact blob content returns.
	writeRepoFile(t, repo, "note.txt", "version-two\n")
	if err := manager.Restore(ctx, workspace.ID, repo, newArt.TreeID, oldArt.TreeID); err != nil {
		t.Fatalf("Restore old tree: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(repo, "note.txt"))
	if err != nil {
		t.Fatalf("read restored note.txt: %v", err)
	}
	if string(body) != "version-one\n" {
		t.Errorf("restored note.txt = %q, want %q", string(body), "version-one\n")
	}
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	_ = gitOut(t, dir, args...)
}

func gitOut(t *testing.T, gitDirOrWork string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = gitDirOrWork
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func writeRepoFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func findShadowGitDir(t *testing.T, root string) string {
	t.Helper()
	var found string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || found != "" {
			return err
		}
		if d.IsDir() && d.Name() == "objects" {
			found = filepath.Dir(path)
		}
		return nil
	})
	if err != nil || found == "" {
		t.Fatalf("shadow git dir not found under %s (err=%v)", root, err)
	}
	return found
}
