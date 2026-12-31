package contextsnapshot_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/contextsnapshot"
	"github.com/ijkzen/artemis/internal/memory"
	"github.com/ijkzen/artemis/internal/state"
)

// Invariant: root sessions get # Memory system rules and 3 roots; child
// subagent sessions get neither; system text is byte-stable across calls.
func TestContextSnapshotMemoryRootsForRootsNotChildren(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := t.TempDir()
	store, err := state.Open(ctx, base+"/state")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if err := os.MkdirAll(base+"/ws", 0o755); err != nil {
		t.Fatal(err)
	}
	ws, err := store.RegisterWorkspace(ctx, base+"/ws")
	if err != nil {
		t.Fatal(err)
	}
	rootSess, err := store.CreateSession(ctx, ws.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	childSess, err := store.CreateChildSession(ctx, rootSess.ID, "child", "general")
	if err != nil {
		t.Fatal(err)
	}

	mgr := contextsnapshot.New(contextsnapshot.Options{
		Store: store, Home: base + "/home", ConfigHome: base + "/cfg",
	})
	snap1, err := mgr.Resolve(ctx, contextsnapshot.ResolveRequest{SessionID: rootSess.ID, WorkspaceID: ws.ID})
	if err != nil {
		t.Fatal(err)
	}
	want := memory.CanonicalScopeRoots(memory.RootsFor(store.Dir, ws.ID))
	if len(snap1.MemoryRoots) != 3 || snap1.MemoryRoots[0] != want.User || snap1.MemoryRoots[1] != want.Host || snap1.MemoryRoots[2] != want.Project {
		t.Fatalf("MemoryRoots = %v, want [%s %s %s]", snap1.MemoryRoots, want.User, want.Host, want.Project)
	}
	if snap1.MemoryNonce == "" {
		t.Fatal("MemoryNonce empty")
	}
	for _, needle := range []string{"# Memory\n", filepath.ToSlash(want.User) + "/", filepath.ToSlash(want.Host) + "/", filepath.ToSlash(want.Project) + "/", "[Current Memory]", "stated as a default or supported across distinct tasks"} {
		if !strings.Contains(snap1.Prefix.Text, needle) {
			t.Fatalf("system prefix missing %q", needle)
		}
	}
	snap2, err := mgr.Resolve(ctx, contextsnapshot.ResolveRequest{SessionID: rootSess.ID, WorkspaceID: ws.ID})
	if err != nil {
		t.Fatal(err)
	}
	if snap1.Prefix.Text != snap2.Prefix.Text {
		a, b := snap1.Prefix.Text, snap2.Prefix.Text
		i := 0
		for i < len(a) && i < len(b) && a[i] == b[i] {
			i++
		}
		lo := max(0, i-60)
		t.Fatalf("system prefix bytes changed between consecutive resolves at byte %d:\nA: %q\nB: %q", i, a[lo:min(len(a), i+120)], b[lo:min(len(b), i+120)])
	}

	// Moving a session's directory (e.g. into a worktree) keeps WorkspaceID and
	// therefore keeps the exact same project memory root and rules bytes.
	wtDir := base + "/wt"
	if err := os.MkdirAll(wtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := store.MoveSessionDirectory(ctx, rootSess.ID, wtDir); err != nil {
		t.Fatal(err)
	}
	movedSnap, err := mgr.Resolve(ctx, contextsnapshot.ResolveRequest{SessionID: rootSess.ID, WorkspaceID: ws.ID})
	if err != nil {
		t.Fatal(err)
	}
	mark := "# Memory\n"
	i1 := strings.Index(snap1.Prefix.Text, mark)
	i2 := strings.Index(movedSnap.Prefix.Text, mark)
	if len(movedSnap.MemoryRoots) != 3 || movedSnap.MemoryRoots[2] != snap1.MemoryRoots[2] || i1 < 0 || i2 < 0 || movedSnap.Prefix.Text[i2:] != snap1.Prefix.Text[i1:] {
		t.Fatalf("worktree directory move changed project memory roots or # Memory rules (env cwd change is expected)")
	}

	childSnap, err := mgr.Resolve(ctx, contextsnapshot.ResolveRequest{SessionID: childSess.ID, WorkspaceID: ws.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(childSnap.MemoryRoots) != 0 || strings.Contains(childSnap.Prefix.Text, "# Memory\n") {
		t.Fatalf("child session leaked project memory prompt/roots: roots=%v", childSnap.MemoryRoots)
	}
}
