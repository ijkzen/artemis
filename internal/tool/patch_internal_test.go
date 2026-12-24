package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/pathjail"
)

// TestApplyPatchItemsReportsPartialApplication protects the non-atomic apply
// contract: when an item fails mid-application, earlier applied writes stay
// and both the failure message and metadata name them.
func TestApplyPatchItemsReportsPartialApplication(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	jail, err := pathjail.New(pathjail.Options{SessionDir: root, WorkspaceRoot: root})
	if err != nil {
		t.Fatalf("jail: %v", err)
	}
	firstPath := filepath.Join(root, "first.txt")
	secondPath := filepath.Join(root, "second.txt")
	if err := os.WriteFile(firstPath, []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secondPath, []byte("two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	firstTarget, err := jail.Resolve("first.txt")
	if err != nil {
		t.Fatal(err)
	}
	secondTarget, err := jail.Resolve("second.txt")
	if err != nil {
		t.Fatal(err)
	}
	firstInfo, _ := os.Stat(firstPath)
	secondInfo, _ := os.Stat(secondPath)

	tracker := NewTracker()
	tracker.Record("ses_1", firstTarget.Canonical, firstInfo)
	tracker.Record("ses_1", secondTarget.Canonical, secondInfo)
	env := &Env{SessionID: "ses_1", Jail: jail, Tracker: tracker, Locks: NewPathLocks()}

	items := []preparedPatchItem{
		{
			kind: "update", target: firstTarget, resource: "first.txt",
			targetExistedBefore: true, targetBeforeBytes: []byte("one\n"),
			content: []byte("patched one\n"), mode: 0o600,
			diff: buildFileDiff("first.txt", "one\n", "patched one\n", "modified"),
		},
		{
			// Wrong expected pre-image forces this item to fail after the
			// first item has already been written.
			kind: "update", target: secondTarget, resource: "second.txt",
			targetExistedBefore: true, targetBeforeBytes: []byte("stale bytes\n"),
			content: []byte("patched two\n"), mode: 0o600,
			diff: buildFileDiff("second.txt", "two\n", "patched two\n", "modified"),
		},
	}

	_, err = applyPatchItems(context.Background(), env, items)
	if err == nil {
		t.Fatal("expected partial failure")
	}
	var toolErr *Error
	if !errors.As(err, &toolErr) || toolErr.Type != "patch_partial_failure" {
		t.Fatalf("error = %v, want patch_partial_failure", err)
	}
	if !strings.Contains(toolErr.Message, "Completed before failure: first.txt") {
		t.Errorf("message = %q, want completed file list", toolErr.Message)
	}
	var meta struct {
		Applied []patchAppliedItem `json:"applied"`
		Files   []FileDiff         `json:"files"`
	}
	if unmarshalErr := json.Unmarshal(toolErr.Metadata, &meta); unmarshalErr != nil {
		t.Fatalf("metadata: %v", unmarshalErr)
	}
	if len(meta.Applied) != 1 || meta.Applied[0].Resource != "first.txt" || len(meta.Files) != 1 {
		t.Errorf("metadata = %+v", meta)
	}
	gotFirst, _ := os.ReadFile(firstPath)
	gotSecond, _ := os.ReadFile(secondPath)
	if !bytes.Equal(gotFirst, []byte("patched one\n")) || !bytes.Equal(gotSecond, []byte("two\n")) {
		t.Errorf("disk after partial failure: first=%q second=%q", gotFirst, gotSecond)
	}
}
