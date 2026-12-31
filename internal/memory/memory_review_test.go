package memory_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/memory"
)

// Invariant: History `- [retired]` lines with only whitespace after the tag are
// invalid (an empty old rule), and non-string originSessionId scalars (int, bool)
// are treated as missing and replaced by the real session ID.
func TestHistoryBlankRetiredAndNonStringOriginAreFixed(t *testing.T) {
	t.Parallel()
	roots := memory.RootsFor(t.TempDir(), "ws_1")
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

	blankHist := "---\nname: a\ndescription: A rule\nmetadata:\n  type: project\n---\n[Current Memory]\nrule body\n\n[Memory History]\n- [retired]   \n"
	if _, rej := memory.PrepareFact(roots.Project, filepath.Join(roots.Project, "a.md"), blankHist, nil, "ses_ok", now); rej == nil || rej.Code != "memory_write_rejected" {
		t.Fatalf("whitespace-only retired line was not rejected: rej=%+v", rej)
	}

	for _, rawOrigin := range []string{"123", "true", `""`} {
		content := "---\nname: a\ndescription: A rule\nmetadata:\n  type: project\n  originSessionId: " + rawOrigin + "\n---\n[Current Memory]\nrule body\n\n[Memory History]\n- [retired] previous rule\n"
		p, rej := memory.PrepareFact(roots.Project, filepath.Join(roots.Project, "a.md"), content, nil, "ses_real", now)
		if rej != nil {
			t.Fatalf("origin %s rejected: %v", rawOrigin, rej)
		}
		if !strings.Contains(p.Content, "originSessionId: ses_real") {
			t.Fatalf("origin %s was not replaced by session ID:\n%s", rawOrigin, p.Content)
		}
	}
}

// Invariant: links pointing outside the memory roots (/abs.md, ../x.md) are
// never silently dropped by reconcile; they move verbatim into index-notes.
// Existing MEMORY.md file modes are preserved, relocated notes written via
// AfterWriteLocked stamp originSessionId, and an index with zero entries is
// rewritten to the empty string.
func TestReconcileExternalLinksModesOriginAndEmptyIndex(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "mem", "memory")
	writeFactFile(t, root, "alpha.md", "Alpha hook")
	seedIndex := "- [External abs](/abs/external.md) — external hook\n- [Parent rel](../external.md) — parent hook\n"
	idxPath := filepath.Join(root, "MEMORY.md")
	if err := os.WriteFile(idxPath, []byte(seedIndex), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(idxPath, 0o640); err != nil {
		t.Fatal(err)
	}

	store := memory.NewStore()
	res, err := store.Reconcile(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if res.Relocated == nil {
		t.Fatalf("expected external links to relocate into notes, got %+v", res)
	}
	noteBytes, err := os.ReadFile(res.Relocated.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"- [External abs](/abs/external.md) — external hook", "- [Parent rel](../external.md) — parent hook"} {
		if !strings.Contains(string(noteBytes), line) {
			t.Fatalf("external link line %q lost from relocated notes:\n%s", line, noteBytes)
		}
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(idxPath)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o640 {
			t.Fatalf("existing MEMORY.md mode = %v, want preserved 0640", info.Mode().Perm())
		}
	}

	// AfterWriteLocked passes its sessionID to relocation metadata stamping.
	root2 := filepath.Join(t.TempDir(), "mem2", "memory")
	if err := os.MkdirAll(root2, 0o700); err != nil {
		t.Fatal(err)
	}
	idx2 := filepath.Join(root2, "MEMORY.md")
	if err := os.WriteFile(idx2, []byte("Some loose operator note that needs a home\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, rej := memory.PrepareFact(root2, filepath.Join(root2, "fact-x.md"),
		"---\nname: fact-x\ndescription: X hook\nmetadata:\n  type: project\n---\n[Current Memory]\nX rule\n\n[Memory History]\n", nil, "ses_reloc", time.Now())
	if rej != nil {
		t.Fatal(rej)
	}
	var note string
	err = store.WithRootLock(root2, func() error {
		note = store.AfterWriteLocked(context.Background(), root2, filepath.Join(root2, "fact-x.md"), "", false, p.Content, "ses_reloc")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(note, "moved, unchanged, into the memory file") {
		t.Fatalf("expected relocation notice from AfterWriteLocked, got %q", note)
	}
	entries, _ := os.ReadDir(root2)
	foundOrigin := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "index-notes-") {
			b, rerr := os.ReadFile(filepath.Join(root2, e.Name()))
			if rerr == nil && strings.Contains(string(b), "originSessionId: ses_reloc") {
				foundOrigin = true
			}
		}
	}
	if !foundOrigin {
		t.Fatal("AfterWriteLocked-relocated index-notes file missing originSessionId")
	}

	// Zero remaining entries: MEMORY.md becomes empty (ZCode N1t lineCount==0).
	root3 := filepath.Join(t.TempDir(), "mem3", "memory")
	if err := os.MkdirAll(root3, 0o700); err != nil {
		t.Fatal(err)
	}
	idx3 := filepath.Join(root3, "MEMORY.md")
	if err := os.WriteFile(idx3, []byte("- [Gone](gone.md) — deleted\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	emptyRes, err := store.Reconcile(context.Background(), root3)
	if err != nil {
		t.Fatal(err)
	}
	b3, _ := os.ReadFile(idx3)
	if string(b3) != "" || string(emptyRes.Content) != "" {
		t.Fatalf("empty index = %q (res %q), want empty string", b3, emptyRes.Content)
	}
}

// Invariant: sort is allowed in read-only background bash only when it cannot
// write an output file via -o/--output (including bundled short flags).
func TestIsAllowedMemoryBashSortFlags(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	roots := []string{root}
	for _, ok := range []string{"sort x.md", "sort -u x.md", "sort -rn x.md"} {
		if !memory.IsAllowedMemoryBash(ok, true, root, roots) {
			t.Fatalf("read-only sort command denied: %q", ok)
		}
	}
	for _, bad := range []string{"sort -o out.md in.md", "sort -uo out.md in.md", "sort --output=out.md in.md", "sort --output out.md in.md"} {
		if memory.IsAllowedMemoryBash(bad, true, root, roots) {
			t.Fatalf("output-writing sort command allowed: %q", bad)
		}
	}
}
