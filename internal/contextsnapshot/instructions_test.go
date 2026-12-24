package contextsnapshot_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/contextsnapshot"
)

// Step context snapshots preload workspace and session root instructions only;
// intermediate nested AGENTS.md files are left to read-triggered injection.
func TestResolvePreloadsOnlyWorkspaceAndSessionRootInstructions(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	sessionDir := filepath.Join(f.root, "packages", "app")
	f.write(t, filepath.Join(f.root, "AGENTS.md"), "ROOT RULES")
	f.write(t, filepath.Join(f.root, "packages", "AGENTS.md"), "INTERMEDIATE RULES")
	f.write(t, filepath.Join(sessionDir, "AGENTS.md"), "SESSION ROOT RULES")
	if _, err := f.store.MoveSessionDirectory(context.Background(), f.session.ID, sessionDir); err != nil {
		t.Fatalf("MoveSessionDirectory: %v", err)
	}

	snapshot, err := f.manager().Resolve(context.Background(), contextsnapshot.ResolveRequest{
		SessionID: f.session.ID, WorkspaceID: f.workspace.ID,
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	for _, want := range []string{"ROOT RULES", "SESSION ROOT RULES"} {
		if !strings.Contains(snapshot.Prefix.Text, want) {
			t.Errorf("snapshot prefix missing %q:\n%s", want, snapshot.Prefix.Text)
		}
	}
	if strings.Contains(snapshot.Prefix.Text, "INTERMEDIATE RULES") {
		t.Errorf("snapshot prefix preloaded intermediate AGENTS.md:\n%s", snapshot.Prefix.Text)
	}
}
