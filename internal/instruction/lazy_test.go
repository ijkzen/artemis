package instruction_test

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/instruction"
)

// Nearby discovery walks from the read file's parent or read directory up to
// the session root exclusively, returning nearest-first AGENTS.md paths and
// never escaping the root.
func TestDiscoverNearbyWalksUpToRootExclusive(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	root := filepath.Join(base, "ws")
	outer := filepath.Join(base, "outer")
	sub := filepath.Join(root, "pkg", "sub")
	writeFile(t, filepath.Join(root, "AGENTS.md"), "ROOT")
	writeFile(t, filepath.Join(outer, "AGENTS.md"), "OUTER")
	writeFile(t, filepath.Join(root, "pkg", "AGENTS.md"), "PKG")
	agents := filepath.Join(sub, "AGENTS.md")
	writeFile(t, agents, "SUB")
	writeFile(t, filepath.Join(sub, "main.go"), "package sub\n")

	want := []string{agents, filepath.Join(root, "pkg", "AGENTS.md")}
	if got := instruction.DiscoverNearby(root, filepath.Join(sub, "main.go"), false); !reflect.DeepEqual(got, want) {
		t.Errorf("file discovery = %v, want %v", got, want)
	}
	if got := instruction.DiscoverNearby(root, sub, true); !reflect.DeepEqual(got, want) {
		t.Errorf("directory discovery = %v, want %v", got, want)
	}
	if got := instruction.DiscoverNearby(root, root, true); len(got) != 0 {
		t.Errorf("root directory discovery = %v, want none", got)
	}
	if got := instruction.DiscoverNearby(root, filepath.Join(root, "main.go"), false); len(got) != 0 {
		t.Errorf("root file discovery = %v, want none", got)
	}
	if got := instruction.DiscoverNearby(root, filepath.Join(outer, "main.go"), false); got != nil {
		t.Errorf("outside-root discovery = %v, want nil", got)
	}

	nonDir := filepath.Join(base, "non-dir")
	writeFile(t, filepath.Join(nonDir, "AGENTS.md", "placeholder"), "x")
	if got := instruction.DiscoverNearby(nonDir, nonDir, true); len(got) != 0 {
		t.Errorf("directory named AGENTS.md discovered = %v, want none", got)
	}
}

// Baseline initial instructions preload only the workspace root and the
// session root, leaving intermediate nested files to lazy read discovery.
func TestBaselinePreloadsRootAndSessionRootOnly(t *testing.T) {
	t.Parallel()

	_, configHome, root, session := newTree(t)
	intermediate := filepath.Dir(session)
	writeFile(t, filepath.Join(root, "AGENTS.md"), "WORKSPACE_ROOT_RULES")
	writeFile(t, filepath.Join(intermediate, "AGENTS.md"), "INTERMEDIATE_NESTED_RULES")
	writeFile(t, filepath.Join(session, "AGENTS.md"), "SESSION_ROOT_RULES")
	writeFile(t, filepath.Join(session, "deeper", "AGENTS.md"), "DEEPER_NESTED_RULES")

	prefix := instruction.Build(context.Background(), instruction.Options{
		Home: configHome, ConfigHome: filepath.Join(configHome, "none"),
		Root: root, SessionDir: session,
	})
	for _, want := range []string{"WORKSPACE_ROOT_RULES", "SESSION_ROOT_RULES"} {
		if !strings.Contains(prefix.Text, want) {
			t.Errorf("baseline missing %q:\n%s", want, prefix.Text)
		}
	}
	for _, unwanted := range []string{"INTERMEDIATE_NESTED_RULES", "DEEPER_NESTED_RULES"} {
		if strings.Contains(prefix.Text, unwanted) {
			t.Errorf("baseline preloaded nested %q:\n%s", unwanted, prefix.Text)
		}
	}

	sameRoot := instruction.Build(context.Background(), instruction.Options{
		Root: root, SessionDir: root, ConfigHome: filepath.Join(configHome, "none"),
	})
	if count := strings.Count(sameRoot.Text, "WORKSPACE_ROOT_RULES"); count != 1 {
		t.Errorf("root instruction count when session root equals workspace root = %d, want 1", count)
	}
}

// Lazy content loading applies sensitive-file refusal (including through a
// symlink named AGENTS.md) and wraps repository text as untrusted data.
func TestReadLazyContentHonorsSensitiveAndUntrustedRules(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	normal := filepath.Join(dir, "normal", "AGENTS.md")
	writeFile(t, normal, "NORMAL RULES\n")
	body, ok := instruction.ReadLazyContent(normal)
	if !ok || !strings.Contains(body, "NORMAL RULES") || !strings.Contains(body, "<untrusted-") {
		t.Errorf("ReadLazyContent = %q, %v; want wrapped rule body", body, ok)
	}

	secret := filepath.Join(dir, ".env")
	writeFile(t, secret, "SECRET_TOKEN_VALUE")
	linked := filepath.Join(dir, "linked", "AGENTS.md")
	writeFile(t, linked, "placeholder")
	if err := os.Remove(linked); err != nil {
		t.Fatalf("remove placeholder: %v", err)
	}
	if err := os.Symlink(secret, linked); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if body, ok := instruction.ReadLazyContent(linked); ok || strings.Contains(body, "SECRET_TOKEN_VALUE") {
		t.Errorf("sensitive symlink returned %q, %v", body, ok)
	}
}
