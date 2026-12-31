package memory_test

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/memory"
)

// Invariant: output-like Bash redirections to any root's top-level MEMORY.md are
// caught even when nested/quoted/dot-cleaned, while input redirects and strings
// containing ">" and non-root MEMORY.md paths pass.
func TestHasIndexRedirectBlocksWritesOnly(t *testing.T) {
	t.Parallel()
	roots := memory.ScopeRoots{
		User:    filepath.Join(t.TempDir(), "user"),
		Host:    filepath.Join(t.TempDir(), "host"),
		Project: filepath.Join(t.TempDir(), "proj"),
	}
	all := roots.List()
	// Slash paths so bash's backslash escape rules do not eat separators on Windows.
	md := func(root string) string { return filepath.ToSlash(filepath.Join(root, "MEMORY.md")) }

	blocked := []string{
		fmt.Sprintf("echo x > %s", md(roots.User)),
		fmt.Sprintf("echo x >> %s", md(roots.Host)),
		fmt.Sprintf("printf x >| %s", md(roots.Project)),
		fmt.Sprintf("echo x > \"%s\"", md(roots.Project)),
		fmt.Sprintf("ls && echo x > %s", md(roots.User)),
		fmt.Sprintf("echo x 2> %s", md(roots.Project)),
		fmt.Sprintf("(echo x > %s)", md(roots.Host)),
	}
	// Workdir-relative redirection that cleans to top-level MEMORY.md.
	relBlocked := fmt.Sprintf("cd %s && echo x > sub/../MEMORY.md", roots.Project)
	_ = relBlocked // cd changes runtime dir, static check uses command workdir like ZCode HAt.

	for _, cmd := range blocked {
		if !memory.HasIndexRedirect(cmd, false, t.TempDir(), all) {
			t.Fatalf("expected redirect block for %q", cmd)
		}
	}

	// Subdirectory/../MEMORY.md relative to root workdir cleans to top-level index.
	wd := roots.Project
	if !memory.HasIndexRedirect("echo x > sub/../MEMORY.md", false, wd, all) {
		t.Fatalf("dot-cleaned relative redirect to MEMORY.md must be blocked")
	}

	allowed := []string{
		fmt.Sprintf("cat < %s", md(roots.Project)),
		fmt.Sprintf("head -n 5 < %s", md(roots.Host)),
		fmt.Sprintf("grep foo < %s", md(roots.User)),
		`echo "a > b"`,
		"echo test",
		"cat MEMORY.md",
		// Non-root directory's MEMORY.md is not a managed index.
		"echo x > /some/other/place/MEMORY.md",
		// Subdirectory MEMORY.md is not the top-level index.
		"echo x > " + filepath.ToSlash(filepath.Join(roots.Project, "sub", "MEMORY.md")),
	}
	for _, cmd := range allowed {
		if memory.HasIndexRedirect(cmd, false, wd, all) {
			t.Fatalf("input/string/non-root redirect wrongly blocked: %q", cmd)
		}
	}
	// Malformed shell never panics and returns false.
	if memory.HasIndexRedirect(`echo "unclosed`, false, wd, all) {
		t.Fatal("unparseable command must not be treated as proven redirect")
	}
}

// Invariant: narrow rm only permits non-recursive, absolute, glob-free .md paths
// inside the given roots in one simple command with no redirects/env/globs.
func TestAllowedMemoryBashNarrowRM(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "mem")
	other := filepath.Join(t.TempDir(), "other")
	roots := []string{root}

	allowed := []string{
		"rm " + filepath.Join(root, "a.md"),
		"rm -f " + filepath.Join(root, "a.md") + " " + filepath.Join(root, "sub", "b.md"),
		"rm -- " + filepath.Join(root, "-dash.md"),
		"rm " + filepath.Join(root, "MEMORY.md"), // ZCode SPc allows it; next reconcile rebuilds
	}
	for _, cmd := range allowed {
		if !memory.IsAllowedMemoryBash(cmd, false, root, roots) {
			t.Fatalf("expected narrow rm allowed: %q", cmd)
		}
	}

	denied := []string{
		"rm -r " + filepath.Join(root, "a.md"),
		"rm -rf " + filepath.Join(root, "sub"),
		"rm --recursive " + filepath.Join(root, "a.md"),
		"rm " + filepath.Join(root, "*.md"),
		"rm " + filepath.Join(root, "?a.md"),
		"rm relative.md",
		"rm " + filepath.Join(other, "a.md"),
		"rm " + filepath.Join(root, "a.txt"),
		"rm " + filepath.Join(root, "sub", "..", "..", "escape.md"),
		"rm " + filepath.Join(root, "a.md") + " && rm " + filepath.Join(root, "b.md"),
		"rm " + filepath.Join(root, "a.md") + "; ls",
		"rm " + filepath.Join(root, "a.md") + " > /tmp/out",
		"FOO=1 rm " + filepath.Join(root, "a.md"),
		"rm $(echo " + filepath.Join(root, "a.md") + ")",
		"rm -rf /",
	}
	for _, cmd := range denied {
		if memory.IsAllowedMemoryBash(cmd, false, root, roots) {
			t.Fatalf("unsafe rm/bash wrongly allowed: %q", cmd)
		}
	}
}

// Invariant: background read-only Bash rejects command/env substitution and
// write-capable command options (git -c, rg --pre, find -exec/-delete, redirects).
func TestAllowedMemoryBashReadOnlyPolicy(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	roots := []string{root}
	allowed := []string{
		"ls -la " + root,
		"ls && grep -n foo " + filepath.Join(root, "a.md") + " | head -n 5",
		"find " + root + " -name '*.md' -type f",
		"git status",
		"git log --oneline -n 5",
		"git diff HEAD~1",
		"wc -l " + filepath.Join(root, "a.md"),
	}
	for _, cmd := range allowed {
		if !memory.IsAllowedMemoryBash(cmd, false, root, roots) {
			t.Fatalf("expected read-only command allowed: %q", cmd)
		}
	}
	denied := []string{
		"echo hello",
		"ls > /tmp/out",
		"cat <(ls)",
		"cat $(pwd)/x",
		"echo $HOME",
		"`ls`",
		"rg --pre 'sh -c evil' pattern " + root,
		"find " + root + " -name '*.go' -delete",
		"find " + root + " -exec touch {} +",
		"git -c core.fsmonitor='touch /tmp/pwn' status",
		"git branch -D main",
		"git -C /tmp status",
		"sed -i s/a/b/ file",
		"python3 -c 'print(1)'",
		"(cd " + root + " && ls)",
		"ls || true && rm /tmp/x",
	}
	for _, cmd := range denied {
		if memory.IsAllowedMemoryBash(cmd, false, root, roots) {
			t.Fatalf("unsafe shell command wrongly allowed: %q", cmd)
		}
	}
}

// Invariant: background tool policy filters unknown tools, sensitive path
// segments, and non-whitelisted tool classes with fixed deny messages.
func TestEvaluateToolPolicy(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	roots := []string{root}
	adv := map[string]bool{
		"read": true, "glob": true, "grep": true, "write": true, "edit": true,
		"bash": true, "patch": true, "task": true, "server_search": true, "CronCreate": true,
	}

	// Unregistered tool gets ZCode's exact no-such-tool wrapper.
	allowed, reason := memory.EvaluateToolPolicy("mystery", json.RawMessage(`{}`), roots, false, root, adv)
	if allowed || reason != "<tool_use_error>Error: No such tool available: mystery</tool_use_error>" {
		t.Fatalf("unknown tool result = (%v, %q)", allowed, reason)
	}
	// Registered but forbidden classes get standard deny text.
	for _, name := range []string{"patch", "task", "server_search", "CronCreate"} {
		a, r := memory.EvaluateToolPolicy(name, json.RawMessage(`{}`), roots, false, root, adv)
		if a || !strings.Contains(r, "only read, glob, grep, read-only bash, and write/edit within") {
			t.Fatalf("forbidden tool %s result = (%v, %q)", name, a, r)
		}
	}
	// Read tools pass.
	for _, name := range []string{"read", "glob", "grep"} {
		if a, _ := memory.EvaluateToolPolicy(name, json.RawMessage(`{"path":"x"}`), roots, false, root, adv); !a {
			t.Fatalf("read tool %s denied", name)
		}
	}
	// write/edit only allowed for .md inside root without sensitive segments;
	// top-level MEMORY.md passes path policy and is rejected by handler gate.
	okWrite := func(p string) bool {
		in, _ := json.Marshal(map[string]string{"path": p})
		a, _ := memory.EvaluateToolPolicy("write", in, roots, false, root, adv)
		return a
	}
	if !okWrite(filepath.Join(root, "fact.md")) || !okWrite("rel.md") {
		t.Fatal("valid fact .md paths denied by tool policy")
	}
	if !okWrite(filepath.Join(root, "MEMORY.md")) {
		t.Fatal("top-level MEMORY.md must pass path policy and reach handler gate (ZCode Wqo)")
	}
	for _, bad := range []string{"note.txt", "NOTE.MD", "config/evil.md", ".git/hooks/x.md", ".zcode/secret.md", "../outside.md", filepath.Join(root, "config", "sub.md")} {
		if okWrite(bad) {
			t.Fatalf("forbidden write path allowed: %q", bad)
		}
	}
	// bidi/zero-width evasion inside sensitive segment is normalized.
	if okWrite(filepath.Join(root, "con\u200Bfig", "x.md")) {
		t.Fatal("zero-width hidden config segment bypassed sensitive check")
	}

	// bash tool policy routes through IsAllowedMemoryBash with Bash deny text.
	bin, _ := json.Marshal(map[string]string{"command": "python3 -c 'print(1)'"})
	if a, r := memory.EvaluateToolPolicy("bash", bin, roots, false, root, adv); a || !strings.Contains(r, "Only read-only shell commands and rm with all paths inside") {
		t.Fatalf("bash deny result = (%v, %q)", a, r)
	}
	goodBash, _ := json.Marshal(map[string]string{"command": "ls " + root})
	if a, _ := memory.EvaluateToolPolicy("bash", goodBash, roots, false, root, adv); !a {
		t.Fatal("read-only ls bash denied by policy")
	}
}
