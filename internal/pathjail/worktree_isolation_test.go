package pathjail_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/pathjail"
)

// TestExcludeWorkspaceRootTreatsMainCheckoutAsExternal proves a worktree
// session does not silently trust the main checkout for reads or writes.
func TestExcludeWorkspaceRootTreatsMainCheckoutAsExternal(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	mainCheckout := filepath.Join(base, "main")
	wtDir := filepath.Join(base, "wt")
	for _, d := range []string{mainCheckout, wtDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(mainCheckout, "a.txt"), []byte("main"), 0o600); err != nil {
		t.Fatal(err)
	}
	jail, err := pathjail.New(pathjail.Options{
		SessionDir:           wtDir,
		WorkspaceRoot:        mainCheckout,
		ExcludeWorkspaceRoot: true,
	})
	if err != nil {
		t.Fatalf("pathjail.New: %v", err)
	}
	mainTarget, err := jail.Resolve(filepath.Join(mainCheckout, "a.txt"))
	if err != nil {
		t.Fatalf("Resolve main file: %v", err)
	}
	if !mainTarget.External {
		t.Errorf("main checkout target classified internal, want External=true")
	}
	wtTarget, err := jail.Resolve(filepath.Join(wtDir, "b.txt"))
	if err != nil {
		t.Fatalf("Resolve worktree file: %v", err)
	}
	if wtTarget.External {
		t.Errorf("worktree target classified external, want internal")
	}

	// Even if Workspace.Root itself was deleted, jail construction succeeds.
	jail2, err := pathjail.New(pathjail.Options{
		SessionDir:           wtDir,
		WorkspaceRoot:        filepath.Join(base, "deleted-root"),
		ExcludeWorkspaceRoot: true,
	})
	if err != nil || jail2 == nil {
		t.Fatalf("ExcludeWorkspaceRoot with missing WorkspaceRoot = %v, want success", err)
	}
}
