package worktree

import (
	"context"
	"strings"
)

// StartRefs is the read-only starting-point inventory for the worktree picker.
type StartRefs struct {
	IsGit          bool
	SHA            string
	Branch         string
	LocalBranches  []string
	RemoteBranches []string
	IncludeEntries []string
}

// StartRefs lists HEAD, local branches, remote-tracking branches (excluding
// <remote>/HEAD), and .worktreeinclude pattern lines for the workspace. It
// never fetches and never switches branches.
func (m *Manager) StartRefs(ctx context.Context, workspaceID string) (*StartRefs, error) {
	workspace, err := m.store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	out := &StartRefs{
		LocalBranches:  make([]string, 0),
		RemoteBranches: make([]string, 0),
		IncludeEntries: make([]string, 0),
	}
	if err := m.requireGit(ctx, workspace.Root); err != nil {
		return out, nil
	}
	out.IsGit = true
	if headOut, err := m.git.run(ctx, workspace.Root, "rev-parse", "--verify", "--quiet", "HEAD"); err == nil {
		out.SHA = strings.TrimSpace(string(headOut))
	}
	if brOut, err := m.git.run(ctx, workspace.Root, "symbolic-ref", "--quiet", "--short", "HEAD"); err == nil {
		out.Branch = strings.TrimSpace(string(brOut))
	}
	refsOut, err := m.git.run(ctx, workspace.Root, "for-each-ref", "--format=%(refname)", "refs/heads", "refs/remotes")
	if err != nil {
		return nil, err
	}
	for _, ref := range strings.Split(strings.TrimSpace(string(refsOut)), "\n") {
		ref = strings.TrimSpace(ref)
		switch {
		case strings.HasPrefix(ref, "refs/heads/") && len(ref) > len("refs/heads/"):
			out.LocalBranches = append(out.LocalBranches, strings.TrimPrefix(ref, "refs/heads/"))
		case strings.HasPrefix(ref, "refs/remotes/") && len(ref) > len("refs/remotes/") && !strings.HasSuffix(ref, "/HEAD"):
			out.RemoteBranches = append(out.RemoteBranches, strings.TrimPrefix(ref, "refs/remotes/"))
		}
	}
	entries, err := m.IncludeEntries(workspace.Root)
	if err != nil {
		return nil, err
	}
	if entries != nil {
		out.IncludeEntries = entries
	}
	return out, nil
}
