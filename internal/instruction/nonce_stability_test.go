package instruction_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/instruction"
)

// Invariant: a session-pinned Nonce produces a byte-identical untrusted tag
// across repeated Builds of the same workspace (so the system prefix never
// drifts step to step), while distinct nonces stay distinct and self-closing.
func TestBuildPinnedNonceByteIdenticalAcrossCalls(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	home := t.TempDir()
	cfg := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("Follow project rules strictly."), 0o600); err != nil {
		t.Fatal(err)
	}

	build := func(nonceVal string) string {
		p := instruction.Build(context.Background(), instruction.Options{
			Root: root, SessionDir: root, Home: home, ConfigHome: cfg,
			AgentPrompt: "agent prompt", AgentID: "build", Model: "m",
			Nonce: nonceVal,
			Now:   func() time.Time { return time.Unix(1_700_000_000, 0) },
		})
		return p.Text
	}

	a := build("stable123")
	b := build("stable123")
	c := build("other456")
	if a != b {
		t.Fatalf("two Builds with same session nonce differ:\nfirst=%s\nsecond=%s", a, b)
	}
	if a == c {
		t.Errorf("distinct session nonces produced identical untrusted wrapper")
	}
	if !strings.Contains(a, "<untrusted-stable123>") || !strings.Contains(a, "</untrusted-stable123>") {
		t.Errorf("expected untrusted wrapper tag with pinned nonce; got:\n%s", a)
	}

	// Empty nonce still self-closes consistently within a single Build.
	d := build("")
	if strings.Count(d, "<untrusted-") != strings.Count(d, "</untrusted-") {
		t.Errorf("empty nonce build has unbalanced tags: %s", d)
	}
}
