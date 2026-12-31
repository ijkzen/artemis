package memory_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/memory"
)

// Invariant: project memory keys derive from the stable WorkspaceID (not session
// directory), so worktrees, forks, and workspace relocation share one root, while
// user and host roots are distinct and non-nesting.
func TestMemoryRootsUseWorkspaceIDAndStaySeparate(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	sum := sha256.Sum256([]byte("ws_alpha"))
	wantProject := filepath.Join(stateDir, "memories", "projects", "project-"+hex.EncodeToString(sum[:])[:16], "memory")

	roots := memory.RootsFor(stateDir, "ws_alpha")
	if roots.Project != wantProject {
		t.Fatalf("Project root = %q, want %q", roots.Project, wantProject)
	}
	if roots.User != filepath.Join(stateDir, "memories", "user", "memory") ||
		roots.Host != filepath.Join(stateDir, "memories", "host", "memory") {
		t.Fatalf("unexpected user/host roots: %+v", roots)
	}
	if other := memory.RootsFor(stateDir, "ws_beta").Project; other == roots.Project {
		t.Fatalf("different workspace IDs produced same project root %q", other)
	}
	gotList := roots.List()
	if len(gotList) != 3 || gotList[0] != roots.User || gotList[1] != roots.Host || gotList[2] != roots.Project {
		t.Fatalf("List() order = %v, want [user, host, project]", gotList)
	}

	// Containment must be component-wise, never a raw string-prefix match.
	sibling := roots.Project + "-sibling/note.md"
	if got := memory.ContainingRoot(roots.List(), sibling); got != "" {
		t.Fatalf("sibling prefix directory wrongly matched root %q", got)
	}
	inside := filepath.Join(roots.Project, "a.md")
	if got := memory.ContainingRoot(roots.List(), inside); got != roots.Project {
		t.Fatalf("inside path matched root %q, want %q", got, roots.Project)
	}
	if memory.IsFactPath(roots.Project, filepath.Join(roots.Project, "MEMORY.md")) {
		t.Fatal("top-level MEMORY.md must not be treated as a fact file")
	}
	if !memory.IsFactPath(roots.Project, inside) || memory.IsFactPath(roots.Project, filepath.Join(roots.Project, "NOTE.MD")) {
		t.Fatal("fact path must require lowercase .md and exclude top-level MEMORY.md")
	}
}

func validFactBody(current, history string) string {
	return "---\nname: pnpm-only\ndescription: Use pnpm for installs\nmetadata:\n  type: project\n---\n[Current Memory]\n" + current + "\n\n[Memory History]\n" + history + "\n"
}

// Invariant: malformed two-section bodies never reach disk, while legacy bodies
// are wrapped automatically and reported to the model via flags.
func TestPrepareFactBodyValidationAndLegacyWrapping(t *testing.T) {
	t.Parallel()
	roots := memory.RootsFor(t.TempDir(), "ws_1")
	file := filepath.Join(roots.Project, "pnpm-only.md")
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

	// Brand-new legacy body (no section markers) is wrapped into both sections.
	prepared, rej := memory.PrepareFact(roots.Project, file, "---\nname: pnpm-only\ndescription: Use pnpm\nmetadata:\n  type: project\n---\nInstall with pnpm only.\n", nil, "ses_1", now)
	if rej != nil {
		t.Fatalf("legacy new body rejected: %v", rej)
	}
	if !prepared.WrappedNewFile || prepared.ConvertedFromLegacy {
		t.Fatalf("expected WrappedNewFile only, got %+v", prepared)
	}
	if !strings.Contains(prepared.Content, "[Current Memory]\nInstall with pnpm only.\n\n[Memory History]\n") {
		t.Fatalf("wrapped body missing expected sections:\n%s", prepared.Content)
	}
	if !prepared.HasDescription || prepared.RelativePath != "pnpm-only.md" {
		t.Fatalf("expected relative path and description, got %+v", prepared)
	}

	// Valid two-section body passes untouched in body.
	valid := validFactBody("Use pnpm for all installs.", "")
	if p, r := memory.PrepareFact(roots.Project, file, valid, nil, "ses_1", now); r != nil || !strings.Contains(p.Content, "[Current Memory]\nUse pnpm for all installs.\n\n[Memory History]") {
		t.Fatalf("valid body failed: rej=%v content=%s", r, p.Content)
	}

	cases := []struct {
		name    string
		content string
		wantSub string
	}{
		{"missing marker", "---\nname: x\ndescription: y\n---\nIntro\nmore\n[Current Memory]\nrule\n", "must start with the line [Current Memory]"},
		{"inverted markers", "---\nname: x\ndescription: y\n---\n[Memory History]\n- [retired] old\n[Current Memory]\nrule\n", "must start with the line [Current Memory]"},
		{"history before second", "---\nname: x\ndescription: y\n---\n[Current Memory]\nrule\n[Memory History]\n- [retired] a\n[Memory History]\n", "must contain exactly one"},
		{"two currents", "---\nname: x\ndescription: y\n---\n[Current Memory]\na\n[Current Memory]\nb\n[Memory History]\n", "must contain exactly one"},
		{"empty current", "---\nname: x\ndescription: y\n---\n[Current Memory]\n\n[Memory History]\n", "is empty; write the current rule"},
		{"bad history prefix", "---\nname: x\ndescription: y\n---\n[Current Memory]\na\n\n[Memory History]\n- old rule\n", "every line under [Memory History] must start with"},
		{"empty retired rule", "---\nname: x\ndescription: y\n---\n[Current Memory]\na\n\n[Memory History]\n- [retired] \n", "every line under [Memory History] must start with"},
		{"retired in current", "---\nname: x\ndescription: y\n---\n[Current Memory]\nmentions [retired] here\n\n[Memory History]\n", "`[retired]` belongs only under [Memory History]"},
		{"retired in description", "---\nname: x\ndescription: do not use [retired] rules\n---\n[Current Memory]\na\n\n[Memory History]\n", "`[retired]` belongs only under [Memory History]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, rej := memory.PrepareFact(roots.Project, file, tc.content, nil, "ses_1", now)
			if rej == nil || rej.Code != "memory_write_rejected" || !strings.Contains(rej.Message, tc.wantSub) {
				t.Fatalf("got rejection %+v, want code memory_write_rejected containing %q", rej, tc.wantSub)
			}
			if rej != nil && !strings.Contains(rej.Message, "Your edit to pnpm-only.md was rejected:") {
				t.Fatalf("rejection message missing exact prefix: %s", rej.Message)
			}
		})
	}

	// YAML syntax failure gets the exact rolled-back + quoting guidance.
	badYAML := "---\nname: x\ndescription: broken: colon\n---\n[Current Memory]\nrule\n\n[Memory History]\n"
	if _, rej := memory.PrepareFact(roots.Project, file, badYAML, nil, "ses_1", now); rej == nil || rej.Code != "memory_write_rejected" || !strings.Contains(rej.Message, `was rolled back: the frontmatter is not valid YAML`) || !strings.Contains(rej.Message, `Quote any value that contains ": "`) {
		t.Fatalf("bad YAML rejection = %+v", rej)
	}
	// Unclosed frontmatter is also a YAML error.
	if _, rej := memory.PrepareFact(roots.Project, file, "---\nname: x\n", nil, "ses_1", now); rej == nil || rej.Code != "memory_write_rejected" {
		t.Fatalf("unclosed frontmatter rejection = %+v", rej)
	}
	// Non-.md files inside the root bypass body validation entirely.
	plain := "---\nnot even yaml: [\nplain text without markers\n"
	if p, r := memory.PrepareFact(roots.Project, filepath.Join(roots.Project, "notes.txt"), plain, nil, "ses_1", now); r != nil || p.Content != plain {
		t.Fatalf("non-.md file should pass through unchanged, got r=%v", r)
	}
	// Top-level MEMORY.md is rejected directly by PrepareFact too.
	if _, rej := memory.PrepareFact(roots.Project, filepath.Join(roots.Project, "MEMORY.md"), validFactBody("a", ""), nil, "ses_1", now); rej == nil || rej.Message != memory.IndexEditMessage {
		t.Fatalf("MEMORY.md rejection = %+v, want exact IndexEditMessage", rej)
	}
	// Missing description writes successfully with HasDescription=false.
	noDesc := "---\nname: x\nmetadata:\n  type: user\n---\n[Current Memory]\nrule\n\n[Memory History]\n"
	if p, r := memory.PrepareFact(roots.Project, file, noDesc, nil, "ses_1", now); r != nil || p.HasDescription {
		t.Fatalf("missing description should be allowed with HasDescription=false: r=%v p=%+v", r, p)
	}
}

// Invariant: created and originSessionId never drift; updated only moves when
// description or Current changes; dates use server-local timezone (not UTC date).
func TestPrepareFactMetadataDatesOriginAndComments(t *testing.T) {
	t.Parallel()
	roots := memory.RootsFor(t.TempDir(), "ws_1")
	file := filepath.Join(roots.Project, "style.md")
	// 01:30 on 2026-12-31 at UTC+8 is 2026-12-30 17:30 UTC — must stamp local 2026-12-31.
	loc := time.FixedZone("UTC+8", 8*3600)
	now := time.Date(2026, 12, 31, 1, 30, 0, 0, loc)

	src := "---\n# keep this comment\nname: style\ndescription: Be concise\nmetadata:\n  type: user\n  custom: keep-me\n---\n[Current Memory]\nAnswer briefly.\n\n[Memory History]\n"
	p1, rej := memory.PrepareFact(roots.Project, file, src, nil, "ses_first", now)
	if rej != nil {
		t.Fatalf("unexpected reject: %v", rej)
	}
	for _, want := range []string{"originSessionId: ses_first", "node_type: memory", "custom: keep-me"} {
		if !strings.Contains(p1.Content, want) {
			t.Fatalf("stamped file missing %q:\n%s", want, p1.Content)
		}
	}
	assertDateLine(t, p1.Content, "created", "2026-12-31")
	assertDateLine(t, p1.Content, "updated", "2026-12-31")

	// Day after in local zone: history-only change with a different session ID
	// preserves first origin, created, and updated.
	day2 := now.Add(24 * time.Hour)
	histChanged := strings.Replace(p1.Content, "[Memory History]\n", "[Memory History]\n- [retired] Be verbose\n", 1)
	p2, rej := memory.PrepareFact(roots.Project, file, histChanged, &p1.Content, "ses_second", day2)
	if rej != nil {
		t.Fatalf("history edit rejected: %v", rej)
	}
	if !strings.Contains(p2.Content, "originSessionId: ses_first") {
		t.Fatalf("history-only edit altered originSessionId:\n%s", p2.Content)
	}
	assertDateLine(t, p2.Content, "created", "2026-12-31")
	assertDateLine(t, p2.Content, "updated", "2026-12-31")

	// Current change on 2027-01-02 updates only updated, never created/origin.
	day3 := time.Date(2027, 1, 2, 8, 0, 0, 0, loc)
	curChanged := strings.Replace(p2.Content, "Answer briefly.", "Answer in two words.", 1)
	p3, rej := memory.PrepareFact(roots.Project, file, curChanged, &p2.Content, "ses_third", day3)
	if rej != nil {
		t.Fatalf("current edit rejected: %v", rej)
	}
	if !strings.Contains(p3.Content, "originSessionId: ses_first") {
		t.Fatalf("current edit altered originSessionId:\n%s", p3.Content)
	}
	assertDateLine(t, p3.Content, "created", "2026-12-31")
	assertDateLine(t, p3.Content, "updated", "2027-01-02")

	// Legacy file without created never gets a backfilled created date; when
	// body text itself is unchanged during auto-wrap, updated is not invented.
	legacy := "---\nname: old\ndescription: Old rule\nmetadata:\n  type: project\n---\nOriginal rule body\n"
	pNewLegacy, r1 := memory.PrepareFact(roots.Project, file, legacy, nil, "ses_l", now)
	if r1 != nil {
		t.Fatalf("new legacy failed: %v", r1)
	}
	// For a NEW file created is stamped; for an EXISTING legacy file without
	// dates whose text only gets wrapped, neither created nor updated appears.
	pWrapExisting, r2 := memory.PrepareFact(roots.Project, file, legacy, &legacy, "ses_l", now)
	if r2 != nil {
		t.Fatalf("wrap existing failed: %v", r2)
	}
	_ = pNewLegacy
	if strings.Contains(pWrapExisting.Content, "created:") || strings.Contains(pWrapExisting.Content, "updated:") {
		t.Fatalf("existing legacy without dates must not backfill dates on unchanged body:\n%s", pWrapExisting.Content)
	}
}

func assertDateLine(t *testing.T, content, field, wantDate string) {
	t.Helper()
	for _, line := range strings.Split(content, "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, field+":") {
			val := strings.TrimSpace(strings.TrimPrefix(trim, field+":"))
			val = strings.Trim(val, `"'`)
			if val != wantDate {
				t.Fatalf("%s = %q, want %q in:\n%s", field, val, wantDate, content)
			}
			return
		}
	}
	t.Fatalf("field %s not found in:\n%s", field, content)
}

// Invariant: high-confidence secrets never land in memory files, while local
// proxy host:port and short placeholders are allowed.
func TestSecretGateBlocksHighConfidenceSecretsOnly(t *testing.T) {
	t.Parallel()
	roots := memory.RootsFor(t.TempDir(), "ws_1")
	file := filepath.Join(roots.Host, "proxy.md")
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

	blocked := []string{
		"-----BEGIN OPENSSH PRIVATE KEY-----\nabc",
		"-----BEGIN PRIVATE KEY-----\nabc",
		"Use proxy http://alice:s3cretpw@127.0.0.1:7890 for git",
		"token sk-abcdefghijklmnopqrstuvwxyz123456",
		"token ghp_123456789012345678901234567890123456",
		"pat github_pat_12345678901234567890123456789012",
		"key AKIA1234567890ABCDEF",
	}
	for i, secret := range blocked {
		body := fmt.Sprintf("---\nname: proxy\ndescription: Local proxy note\nmetadata:\n  type: reference\n---\n[Current Memory]\n%s\n\n[Memory History]\n", secret)
		_, rej := memory.PrepareFact(roots.Host, file, body, nil, "ses_1", now)
		if rej == nil || rej.Code != "memory_secret_rejected" {
			t.Fatalf("case %d secret %q was not rejected with memory_secret_rejected: rej=%+v", i, secret, rej)
		}
	}

	allowed := []string{
		"Proxy is http://127.0.0.1:7897 for local curl retries",
		`Example placeholder "sk-..." or sk-short is fine`,
		"https://user@example.com/path without password userinfo",
	}
	for _, okText := range allowed {
		body := "---\nname: proxy\ndescription: Local proxy note\nmetadata:\n  type: reference\n---\n[Current Memory]\n" + okText + "\n\n[Memory History]\n"
		if _, rej := memory.PrepareFact(roots.Host, file, body, nil, "ses_1", now); rej != nil {
			t.Fatalf("benign text %q wrongly rejected: %v", okText, rej)
		}
	}
}
