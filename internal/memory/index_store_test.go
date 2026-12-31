package memory_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ijkzen/artemis/internal/memory"
)

func writeFactFile(t *testing.T, root, name, body string) string {
	t.Helper()
	p := filepath.Join(root, name)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	content := fmt.Sprintf("---\nname: %s\ndescription: %s\nmetadata:\n  type: project\n---\n[Current Memory]\n%s\n\n[Memory History]\n",
		strings.TrimSuffix(name, ".md"), body, body)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return content
}

// Invariant: reconcile projects from fact frontmatter, never destroys titles or
// comments, drops dead/duplicate lines, moves stray notes into a real fact file,
// and is byte-idempotent on a second run.
func TestReconcileProjectionRelocationAndIdempotence(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "mem", "memory")
	writeFactFile(t, root, "alpha.md", "Alpha hook")
	writeFactFile(t, root, "beta.md", "Beta hook")
	initialIndex := "# Index heading\n\n<!-- keep comment -->\n- [Custom Title](alpha.md) — Old hook\n- [Gone](gone.md) — removed file\n- [Alpha duplicate](alpha.md) — dup\n\nLoose freeform note one\n"
	if err := os.WriteFile(filepath.Join(root, "MEMORY.md"), []byte(initialIndex), 0o600); err != nil {
		t.Fatal(err)
	}
	store := memory.NewStore()
	res, err := store.Reconcile(context.Background(), root)
	if err != nil {
		t.Fatalf("reconcile error: %v", err)
	}
	if !res.Wrote || res.Relocated == nil || res.Relocated.LineCount != 1 {
		t.Fatalf("expected write with 1 relocated line, got %+v", res)
	}
	data, err := os.ReadFile(filepath.Join(root, "MEMORY.md"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, want := range []string{"# Index heading", "<!-- keep comment -->", "- [Custom Title](alpha.md) — Alpha hook"} {
		if !strings.Contains(got, want) {
			t.Fatalf("index missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "gone.md") || strings.Contains(got, "Alpha duplicate") || strings.Contains(got, "Loose freeform note one") {
		t.Fatalf("dead/duplicate/relocated lines leaked into index:\n%s", got)
	}
	if strings.Count(got, "(alpha.md)") != 1 {
		t.Fatalf("alpha.md indexed more than once:\n%s", got)
	}

	// The relocated note became a real reference fact file with the note verbatim in Current.
	relocName := filepath.Base(memory.RelativeSlashPath(root, res.Relocated.FilePath))
	noteData, err := os.ReadFile(filepath.Join(root, relocName))
	if err != nil {
		t.Fatalf("relocated file missing: %v", err)
	}
	if !strings.Contains(string(noteData), "type: reference") || !strings.Contains(string(noteData), "Loose freeform note one") || !strings.Contains(got, "("+relocName+")") {
		t.Fatalf("relocated fact not well formed:\n%s\nindex:\n%s", noteData, got)
	}
	info, _ := os.Stat(filepath.Join(root, "MEMORY.md"))
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("MEMORY.md mode = %v, want 0600", info.Mode().Perm())
	}

	// Second run is a pure no-op: Wrote=false and byte-identical content.
	second, err := store.Reconcile(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if second.Wrote || len(second.Changes) != 0 {
		t.Fatalf("second reconcile was not idempotent: %+v", second)
	}
	after2, _ := os.ReadFile(filepath.Join(root, "MEMORY.md"))
	if string(after2) != got {
		t.Fatal("second reconcile changed bytes")
	}
}

// Invariant: files missing description keep old index hooks (or stay unindexed
// when new); external file problems surface once after they change, never on
// process-start first scan and never twice for the same unchanged content.
func TestReconcileMissingDescriptionAndProblemDedupe(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "mem")
	writeFactFile(t, root, "ok.md", "Working rule")
	// Seed broken YAML and missing description BEFORE the store's first scan.
	if err := os.WriteFile(filepath.Join(root, "broken.md"), []byte("---\nname: b\ndescription: bad: [unclosed\n---\nold body\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "nodesc.md"), []byte("---\nname: nd\n---\n[Current Memory]\nrule here\n\n[Memory History]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	idx := "- [Broken kept](broken.md) — old broken hook\n- [NoDesc kept](nodesc.md) — old nodesc hook\n"
	_ = os.WriteFile(filepath.Join(root, "MEMORY.md"), []byte(idx), 0o600)

	store := memory.NewStore()
	first, err := store.Reconcile(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.ChangedProblems) != 0 {
		t.Fatalf("first startup scan must not nag about pre-existing problems: %+v", first.ChangedProblems)
	}
	got, _ := os.ReadFile(filepath.Join(root, "MEMORY.md"))
	if !strings.Contains(string(got), "old broken hook") || !strings.Contains(string(got), "old nodesc hook") {
		t.Fatalf("existing hooks for broken/desc-less files must be kept:\n%s", got)
	}

	// A brand-new file missing description is not given an index line.
	writeFactFile(t, root, "tmp.md", "temp rule")
	ndNew := filepath.Join(root, "newnodesc.md")
	_ = os.WriteFile(ndNew, []byte("---\nname: nd2\n---\n[Current Memory]\nrule two\n\n[Memory History]\n"), 0o600)
	_, err = store.Reconcile(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	got, _ = os.ReadFile(filepath.Join(root, "MEMORY.md"))
	if strings.Contains(string(got), "newnodesc.md") || !strings.Contains(string(got), "(tmp.md)") {
		t.Fatalf("new desc-less file indexing wrong:\n%s", got)
	}

	// Mutating the broken file after initial scan surfaces a YAML problem once.
	brokenPath := filepath.Join(root, "broken.md")
	b1, _ := os.ReadFile(brokenPath)
	_ = os.WriteFile(brokenPath, append(b1, []byte("changed\n")...), 0o600)
	r2, err := store.Reconcile(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	foundYAML := false
	for _, p := range r2.ChangedProblems {
		if p.File == "broken.md" && p.Kind == "yaml" {
			foundYAML = true
		}
	}
	if !foundYAML {
		t.Fatalf("expected changed YAML problem for broken.md, got %+v", r2.ChangedProblems)
	}
	r3, _ := store.Reconcile(context.Background(), root)
	if len(r3.ChangedProblems) != 0 {
		t.Fatalf("unchanged problem reported twice: %+v", r3.ChangedProblems)
	}
}

// Invariant: AfterWrite returns ZCode's exact memoryNote signals so the model
// learns whether description/index needs updating.
func TestAfterWriteLockedNotesAndModes(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "mem")
	store := memory.NewStore()
	file := filepath.Join(root, "new-one.md")
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)

	run := func(content string, oldContent *string) string {
		p, rej := memory.PrepareFact(root, file, content, oldContent, "ses_1", now)
		if rej != nil {
			t.Fatalf("PrepareFact reject: %v", rej)
		}
		var note string
		err := store.WithRootLock(root, func() error {
			var oldS string
			if oldContent != nil {
				oldS = *oldContent
			}
			if err := os.MkdirAll(root, 0o700); err != nil {
				return err
			}
			if err := os.WriteFile(file, []byte(p.Content), 0o600); err != nil {
				return err
			}
			note = store.AfterWriteLocked(context.Background(), root, file, oldS, oldContent != nil, p.Content, "ses_1")
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return note
	}

	raw := "---\nname: new-one\ndescription: First hook\nmetadata:\n  type: user\n---\n[Current Memory]\nRule one\n\n[Memory History]\n"
	n1 := run(raw, nil)
	if n1 != "[memory] saved new-one.md — index line added from description." {
		t.Fatalf("add note = %q", n1)
	}
	bodyChanged := strings.Replace(n1File(t, root, file), "Rule one", "Rule two updated", 1)
	n2 := run(bodyChanged, ptrStr(n1File(t, root, file)))
	if !strings.Contains(n2, "body changed but description did not.") || strings.Contains(n2, "index line unchanged") {
		t.Fatalf("body-only change note = %q", n2)
	}
}

func n1File(t *testing.T, root, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func ptrStr(s string) *string { return &s }

// Invariant: FormatIndexForPrompt strips frontmatter and top-level comments but
// keeps code/inline content, and caps cleanly with exact warning and no broken UTF-8.
func TestFormatIndexForPromptCleaningAndLimits(t *testing.T) {
	t.Parallel()
	in := "---\nname: ignored\n---\n<!-- top comment -->\n- [a](a.md) — keep\nInline `code` <!-- inline-comment --> kept\n```md\n<!-- inside code stays -->\n```\n"
	got := memory.FormatIndexForPrompt(in)
	if strings.Contains(got, "top comment") || !strings.Contains(got, "- [a](a.md) — keep") || !strings.Contains(got, "inside code stays") || !strings.Contains(got, "inline-comment") {
		t.Fatalf("index cleaning wrong:\n%s", got)
	}

	var b strings.Builder
	for i := 1; i <= 205; i++ {
		fmt.Fprintf(&b, "- line %03d\n", i)
	}
	out := memory.FormatIndexForPrompt(b.String())
	if !strings.Contains(out, "- line 200\n") || strings.Contains(out, "- line 201\n") {
		t.Fatalf("line cap wrong:\n%s", tailStr(out, 200))
	}
	if !strings.Contains(out, "> WARNING: MEMORY.md is 205 lines (limit: 200). Only part of it was loaded: 5 of 205 lines were cut off, starting at line 201") {
		t.Fatalf("missing exact line warning:\n%s", tailStr(out, 350))
	}

	// Single line longer than 25,000 UTF-16 units (with emojis near boundary)
	// truncates cleanly on UTF-16 units without splitting a surrogate pair.
	longLine := "- " + strings.Repeat("x", 24990) + strings.Repeat("😀", 30)
	o2 := memory.FormatIndexForPrompt(longLine)
	if !utf8.ValidString(o2) || strings.Contains(o2, "\uFFFD") {
		t.Fatal("UTF-16 boundary produced invalid UTF-8")
	}
	if !strings.Contains(o2, "everything after the first") || !strings.Contains(o2, "(limit: 24.4KB) — index entries are too long") || !strings.Contains(o2, "shorten their descriptions or merge related memory files") {
		t.Fatalf("char warning text wrong:\n%s", tailStr(o2, 400))
	}

	// Multi-line character overflow cuts at a line boundary.
	var mb strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&mb, "- %s\n", strings.Repeat(fmt.Sprintf("%d", i%10), 900))
	}
	o3 := memory.FormatIndexForPrompt(mb.String())
	for _, l := range strings.Split(strings.Split(o3, "\n\n> WARNING:")[0], "\n") {
		if len(l) > 902 {
			t.Fatalf("character truncation split a line (line len %d)", len(l))
		}
	}
}

func tailStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// Invariant: manifest sorts by metadata.updated before mtime and caps at 200,
// excluding MEMORY.md, and combined manifest tags scopes across all roots.
func TestManifestSortingCapAndCombinedScopes(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "mem")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "MEMORY.md"), []byte("index\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mk := func(name, updated, desc string) {
		txt := fmt.Sprintf("---\nname: %s\ndescription: %s\nmetadata:\n  type: reference\n  updated: %s\n---\nbody\n", name, desc, updated)
		if err := os.WriteFile(filepath.Join(root, name), []byte(txt), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mk("old.md", "2026-01-01", "old rule")
	mk("new.md", "2026-12-01", "new rule")
	// Invalid type is omitted from Type but file still scanned.
	_ = os.WriteFile(filepath.Join(root, "mid.md"), []byte("---\ndescription: mid rule\nmetadata:\n  type: bogus\n---\nx\n"), 0o600)
	mt := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	_ = os.Chtimes(filepath.Join(root, "mid.md"), mt, mt)

	m := memory.ScanManifest(root)
	if len(m) != 3 || m[0].Filename != "new.md" || m[1].Filename != "mid.md" || m[2].Filename != "old.md" {
		t.Fatalf("manifest order = %+v", m)
	}
	if m[1].Type != "" || m[0].Type != "reference" {
		t.Fatalf("manifest type filter wrong: %+v", m)
	}

	// Cap at 200 per scan.
	for i := 0; i < 210; i++ {
		mk(fmt.Sprintf("f%03d.md", i), "2025-06-01", fmt.Sprintf("desc %d", i))
	}
	m2 := memory.ScanManifest(root)
	if len(m2) != 200 {
		t.Fatalf("manifest len = %d, want 200", len(m2))
	}

	sr := memory.ScopeRoots{User: root, Host: root, Project: filepath.Join(t.TempDir(), "empty")}
	combined := memory.ScanCombinedManifest(sr)
	if len(combined) != 200 || combined[0].Scope != "user" {
		t.Fatalf("combined manifest wrong len/scope: len=%d first=%+v", len(combined), combined[0])
	}
}
