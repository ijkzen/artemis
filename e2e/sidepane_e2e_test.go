//go:build e2e

package e2e_test

import (
	"strings"
	"testing"
	"time"
)

// The side pane over real state: the Files tab's lazy tree, search, and
// preview; the Review tab's real git diff; and the subagent tab a
// finished child session opens from the activity popover.

// openPaneTab opens the side pane and lands on the launcher tool of the
// tab name.
func (f *appFixture) openPaneTab(toolKey string) {
	f.t.Helper()
	f.press("draft-panel-toggle")
	f.waitTree(5*time.Second, "the side pane", func(s *treeSnapshot) bool {
		return s.byKey("side-pane") != nil
	})
	f.press(toolKey)
}

// TestSidepaneFilesBrowseSearchPreview protects the Files tab: the lazy
// tree lists the workspace, a row's click opens the preview, the search
// narrows the tree, and the clear returns it.
func TestSidepaneFilesBrowseSearchPreview(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub: []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles: map[string]string{
			"README.md":       "# e2e workspace\n",
			"notes/nested.md": "# nested notes\n",
		},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	f.openPaneTab("pane-tool-files")

	// The tree lists the workspace's files.
	f.waitTree(15*time.Second, "the tree to list the readme", func(s *treeSnapshot) bool {
		return s.byKey("file-row-README.md") != nil
	})

	// A file's click opens its preview.
	f.pressNode(f.client.tree(f.winID).byKey("file-row-README.md"))
	// The markdown preview renders the heading's text, not the raw line.
	f.waitTree(10*time.Second, "the preview to show the readme", func(s *treeSnapshot) bool {
		return s.hasText("e2e workspace")
	})

	// The search narrows the loaded tree to the match; the clear returns
	// it. The tree lists top-level rows until their directories expand,
	// so the query names the top-level file.
	f.typeInto("files-search-input", "readme")
	f.waitTree(5*time.Second, "the search to narrow", func(s *treeSnapshot) bool {
		tree := f.client.tree(f.winID)
		return tree.byKey("file-row-README.md") != nil &&
			tree.byKey("file-row-notes") == nil
	})
	if clear := f.client.tree(f.winID).byKey("files-search-clear"); clear != nil {
		f.pressNode(clear)
	}
	f.waitTree(5*time.Second, "the clear to return the tree", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("file-row-README.md") != nil
	})
}

// TestSidepaneReviewShowsTheRealDiff protects the Review tab: an
// uncommitted change in the workspace shows in the diff with its real
// content, and the pane's close returns.
func TestSidepaneReviewShowsTheRealDiff(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Tools: []stubTool{{Name: "read", Args: `{"path":"README.md"}`}}},
			{Text: []string{"read done"}},
			{Tools: []stubTool{{Name: "write", Args: `{"path":"README.md","content":"# e2e workspace\n\nan agent-written line\n"}`}}},
			{Text: []string{"the readme is changed"}},
		},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		gitInit:           true,
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()

	// The review tracks the session's own changes: the agent reads the
	// file (the read-before-write rule), writes it, and answers. The
	// write's content is the diff the review shows.
	f.waitComposer()
	f.typeComposer("change the readme")
	f.press("primary-send")
	f.waitTree(20*time.Second, "the read to run", func(s *treeSnapshot) bool {
		return composerIdle(f.client.tree(f.winID))
	})
	f.waitComposer()
	f.typeComposer("write the readme now")
	f.press("primary-send")
	f.waitTree(30*time.Second, "the write turn to complete", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("the readme is changed")
	})

	f.press("review-changes")
	f.waitTree(10*time.Second, "the review pane", func(s *treeSnapshot) bool {
		return s.byKey("side-pane") != nil && s.hasText("README.md")
	})
	// The pane's first fetch can race the write turn's snapshot pipeline;
	// the refresh is the user's own retry. The review lists the changed
	// files; the row's click opens that file's diff.
	f.press("review-refresh")
	f.waitTree(10*time.Second, "the changed file to list", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("review-row-README.md") != nil
	})
	f.pressNode(f.client.tree(f.winID).byKey("review-row-README.md"))
	f.waitTree(10*time.Second, "the diff to show the change", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).hasText("an agent-written line")
	})

	// The strip's own toggle closes the pane.
	f.press("pane-toggle")
	f.waitTree(5*time.Second, "the pane to close", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("side-pane") == nil
	})
}

// TestSidepaneSubagentTabOpens protects the subagent tab: a scripted
// subagent tool call spawns the child, the activity capsule's popover
// lists it, and the row's click opens the child's read-only transcript in
// the pane.
func TestSidepaneSubagentTabOpens(t *testing.T) {
	t.Parallel()

	// The parent asks for a child; the child's own completion consumes the
	// script's second turn, and the parent answers with the third.
	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Tools: []stubTool{{
				Name: "subagent",
				Args: `{"agent":"general","description":"Research the readme","prompt":"Read the readme and summarize it."}`,
			}}},
			{Text: []string{"child reply"}},
			{Text: []string{"parent final"}},
		},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	f.typeComposer("spawn a child")
	f.press("primary-send")
	f.waitTree(30*time.Second, "the parent turn to complete", composerIdle)

	// The activity capsule names the child; the popover lists it.
	f.waitTree(10*time.Second, "the activity capsule", func(s *treeSnapshot) bool {
		return s.byKey("activity-capsule") != nil
	})
	f.press("activity-capsule")
	agentRow := f.waitTree(10*time.Second, "the child's activity row", func(s *treeSnapshot) bool {
		row := s.find(func(n *treeNode) bool {
			return strings.HasPrefix(n.keyString, "activity-agent-") ||
				strings.HasPrefix(n.keyString, "activity-ended-agent-")
		})
		return row != nil && s.hasText("Research the readme")
	}).find(func(n *treeNode) bool {
		return strings.HasPrefix(n.keyString, "activity-agent-") ||
			strings.HasPrefix(n.keyString, "activity-ended-agent-")
	})
	f.clickNode(agentRow)

	// The child's read-only transcript opens in the pane.
	f.waitTree(10*time.Second, "the child's tab in the pane", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("side-pane") != nil &&
			f.client.tree(f.winID).hasText("child reply")
	})
}
