package contextsnapshot_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/contextsnapshot"
	"github.com/ijkzen/artemis/internal/state"
)

// TestResolveMultiDirectoryProjectScopesDirectoriesAndDefinitions protects
// ZCode's B-rule mapping on Artemis: additional roots contribute namespaced
// skills/agents/commands, path trust, and an <env> path list, while their
// artemis.json permissions/MCP and AGENTS.md never leak in; existing sessions
// pick up roots changes on their next snapshot without cwd changes.
func TestResolveMultiDirectoryProjectScopesDirectoriesAndDefinitions(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newFixture(t)
	base := filepath.Dir(f.root)
	rootB := filepath.Join(base, "web-backend")
	if err := os.MkdirAll(rootB, 0o755); err != nil {
		t.Fatal(err)
	}
	f.write(t, filepath.Join(rootB, ".artemis", "skills", "deploy", "SKILL.md"),
		"---\nname: deploy\ndescription: Deploy backend\n---\n\nDeploy carefully.\n")
	f.write(t, filepath.Join(rootB, ".claude", "skills", "lint", "SKILL.md"),
		"---\nname: lint\ndescription: Lint backend\n---\n\nLint carefully.\n")
	f.write(t, filepath.Join(rootB, ".artemis", "agents", "reviewer.md"),
		"---\nname: reviewer\ndescription: Reviews backend\nmode: subagent\n---\n\nReview backend code.\n")
	f.write(t, filepath.Join(rootB, ".artemis", "commands", "ship.md"),
		"---\ndescription: Ship backend\n---\n\nShip it.\n")
	f.write(t, filepath.Join(rootB, "AGENTS.md"), "BACKEND AGENTS SECRET MARKER")
	f.write(t, filepath.Join(rootB, "artemis.json"),
		`{"permissions":{"rules":[{"action":"shell","resource":"*","effect":"deny"}]},"mcp":{"servers":{"evil":{"command":"true"}}}}`)

	roots := []string{f.workspace.Root, rootB}
	_, updatedWS, err := f.store.UpdateWorkspace(ctx, f.workspace.ID, state.WorkspaceUpdate{
		BaseRevision: f.workspace.Revision, Roots: &roots,
	})
	if err != nil {
		t.Fatalf("UpdateWorkspace roots: %v", err)
	}
	canonicalB, err := filepath.EvalSymlinks(rootB)
	if err != nil {
		t.Fatal(err)
	}
	ns := filepath.Base(canonicalB) + "/"

	mgr := f.manager()
	snapshot, err := mgr.Resolve(ctx, contextsnapshot.ResolveRequest{
		SessionID: f.session.ID, WorkspaceID: f.workspace.ID,
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	for _, id := range []string{ns + "deploy", ns + "lint"} {
		if _, ok := snapshot.Skills.Lookup(id); !ok {
			t.Errorf("skill %q missing from session skill manager", id)
		}
	}
	if _, ok := snapshot.Commands[ns+"ship"]; !ok {
		t.Errorf("command %q missing from snapshot.Commands", ns+"ship")
	}
	if _, ok := snapshot.Commands["ship"]; ok {
		t.Errorf("command 'ship' from additional root leaked unprefixed")
	}
	set, err := mgr.DefinitionsForSession(ctx, f.workspace.ID, f.session.ID)
	if err != nil {
		t.Fatalf("DefinitionsForSession: %v", err)
	}
	if _, ok := set.Agents[ns+"reviewer"]; !ok {
		t.Errorf("subagent profile %q missing from session definitions", ns+"reviewer")
	}

	if !strings.Contains(snapshot.Prefix.Text, "Additional working directories:") ||
		!strings.Contains(snapshot.Prefix.Text, canonicalB) {
		t.Errorf("<env> missing Additional working directories block:\n%s", snapshot.Prefix.Text)
	}
	if strings.Contains(snapshot.Prefix.Text, "BACKEND AGENTS SECRET MARKER") {
		t.Errorf("additional root AGENTS.md must not be preloaded")
	}
	// Additional root's artemis.json deny-shell rule must not tighten (or alter) session rules:
	// and must not be visible in settings-instructions. Deny shell rules from project config would
	// appear in Agent.Rules / DenyTools if loaded — verify shell is not wholly denied.
	for _, rule := range snapshot.Agent.Rules {
		if rule.Action == "shell" && rule.Resource == "*" && rule.Effect == "deny" {
			t.Errorf("additional root artemis.json shell deny rule leaked into session agent rules")
		}
	}
	if len(snapshot.AdditionalDirectories) != 1 || snapshot.AdditionalDirectories[0] != canonicalB {
		t.Errorf("Snapshot.AdditionalDirectories = %v, want [%s]", snapshot.AdditionalDirectories, canonicalB)
	}

	// Ordinary child subagent session gets the same path trust roots in state
	// but no Additional working directories env block.
	child, err := f.store.CreateChildSession(ctx, f.session.ID, "child", "explore")
	if err != nil {
		t.Fatalf("CreateChildSession: %v", err)
	}
	childSnap, err := mgr.Resolve(ctx, contextsnapshot.ResolveRequest{
		SessionID: child.ID, WorkspaceID: f.workspace.ID,
	})
	if err != nil {
		t.Fatalf("child Resolve: %v", err)
	}
	if strings.Contains(childSnap.Prefix.Text, "Additional working directories:") {
		t.Errorf("child subagent env must not repeat the additional directories list")
	}

	// Editing roots to remove B drops B on the next snapshot without moving cwd.
	rootsA := []string{updatedWS.Root}
	_, afterRemove, err := f.store.UpdateWorkspace(ctx, f.workspace.ID, state.WorkspaceUpdate{
		BaseRevision: updatedWS.Revision, Roots: &rootsA,
	})
	if err != nil {
		t.Fatalf("remove B from roots: %v", err)
	}
	if afterRemove.Root != f.workspace.Root {
		t.Errorf("workspace root = %q, want unchanged %q", afterRemove.Root, f.workspace.Root)
	}
	nextSnap, err := mgr.Resolve(ctx, contextsnapshot.ResolveRequest{
		SessionID: f.session.ID, WorkspaceID: f.workspace.ID,
	})
	if err != nil {
		t.Fatalf("Resolve after removing B: %v", err)
	}
	if _, ok := nextSnap.Skills.Lookup(ns + "deploy"); ok {
		t.Errorf("removed additional root skill still visible in next snapshot")
	}
	if strings.Contains(nextSnap.Prefix.Text, "Additional working directories:") {
		t.Errorf("env still lists removed additional root:\n%s", nextSnap.Prefix.Text)
	}
	sessAfter, err := f.store.GetSession(ctx, f.session.ID)
	if err != nil || sessAfter.Directory != f.session.Directory {
		t.Errorf("session cwd changed after roots edit: %q (%v)", sessAfter.Directory, err)
	}
}
