//go:build e2e

package e2e_test

import (
	"strings"
	"testing"
	"time"
)

// TestMobileTranscriptToolCardsExpandAndCopy expands a turn's work-history
// fold and a tool row, reads the tool output, and copies both the output
// and the prompt bubble to the real clipboard.
func TestMobileTranscriptToolCardsExpandAndCopy(t *testing.T) {
	t.Parallel()

	readme := "# e2e workspace\n"
	mf := startMobile(t, mobileOptions{
		stub: []stubTurn{
			{Tools: []stubTool{{Name: "read", Args: `{"path":"README.md"}`}}},
			{Text: []string{"done reading mobile"}},
		},
		workspaceFiles: map[string]string{"README.md": readme},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	mf.sendPrompt("read the readme")
	mf.waitTree(25*time.Second, "the read turn to complete", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("done reading mobile")
	})

	mf.waitTree(5*time.Second, "the work history fold", func(s *treeSnapshot) bool {
		return s.byKeyPrefix("disclosure-history-") != nil
	})
	mf.pressNode(mf.client.tree(mf.winID).byKeyPrefix("disclosure-history-"))
	fold := mf.waitTree(5*time.Second, "the tool row's fold", func(s *treeSnapshot) bool {
		return s.byKeyPrefix("disclosure-tool-") != nil
	}).byKeyPrefix("disclosure-tool-")
	mf.pressNode(fold)
	mf.waitTree(5*time.Second, "the tool output card to show the read content", func(s *treeSnapshot) bool {
		return s.hasText(readme)
	})

	clipboardMu.Lock()
	defer clipboardMu.Unlock()
	copyOut := mf.client.tree(mf.winID).byLabel("Copy output")
	if copyOut == nil {
		t.Fatal("no Copy output button on the expanded tool card")
	}
	mf.pressNode(copyOut)
	mf.settle()
	if got := pbpaste(t); !strings.Contains(got, readme) {
		t.Errorf("clipboard after Copy output = %q, want README content", got)
	}

	copyPrompt := mf.client.tree(mf.winID).byKeyPrefix("copy:msg_")
	if copyPrompt == nil {
		t.Fatal("no Copy button on the prompt bubble")
	}
	mf.pressNode(copyPrompt)
	mf.settle()
	if got := pbpaste(t); got != "read the readme" {
		t.Errorf("clipboard after prompt Copy = %q, want prompt text", got)
	}
}

// TestMobileTranscriptFailedToolAndReasoning runs a failed read and a
// reasoning stream and expands their transcript folds to the error and
// the reasoning text.
func TestMobileTranscriptFailedToolAndReasoning(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub: []stubTurn{
			{Reasoning: []string{"thinking about a missing file"}, Tools: []stubTool{{Name: "read", Args: `{"path":"missing.md"}`}}},
			{Text: []string{"the miss is honest"}},
		},
		workspaceFiles: map[string]string{"README.md": "# err\n"},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	mf.sendPrompt("read what is missing")
	mf.waitTree(25*time.Second, "the failing tool turn to complete", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("the miss is honest")
	})

	// Expand history fold, then the workgroup fold inside it if present,
	// then the failed tool row. Expanded rows do not carry an "expanded"
	// a11y state on every role, so expand one level at a time.
	mf.pressNode(mf.client.tree(mf.winID).byKeyPrefix("disclosure-history-"))
	mf.waitTree(5*time.Second, "the workgroup or tool fold inside history", func(s *treeSnapshot) bool {
		return s.byKeyPrefix("disclosure-workgroup-") != nil || s.byKeyPrefix("disclosure-tool-") != nil
	})
	if s := mf.client.tree(mf.winID); s.byKeyPrefix("disclosure-workgroup-") != nil {
		mf.tapNode(s.byKeyPrefix("disclosure-workgroup-"))
	}
	mf.waitTree(5*time.Second, "the failed tool row inside the folds", func(s *treeSnapshot) bool {
		return s.find(func(n *treeNode) bool {
			return strings.HasPrefix(n.keyString, "disclosure-tool-")
		}) != nil
	})
	tool := mf.client.tree(mf.winID).find(func(n *treeNode) bool {
		return strings.HasPrefix(n.keyString, "disclosure-tool-")
	})
	mf.tapNode(tool)
	mf.waitTree(5*time.Second, "the failed tool's error text", func(s *treeSnapshot) bool {
		return s.hasText("File not found: missing.md")
	})
}

// TestMobileReviewSheetShowsRealDiff changes a tracked file through the
// agent and opens Review changes to see the file row and its diff.
func TestMobileReviewSheetShowsRealDiff(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub: []stubTurn{
			{Tools: []stubTool{{Name: "read", Args: `{"path":"README.md"}`}}},
			{Text: []string{"read done"}},
			{Tools: []stubTool{{Name: "write", Args: `{"path":"README.md","content":"# e2e workspace\n\nan agent-written line\n"}`}}},
			{Text: []string{"the readme is changed"}},
		},
		workspaceFiles: map[string]string{"README.md": "# e2e workspace\n"},
		gitInit:        true,
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	mf.sendPrompt("change the readme")
	mf.waitTree(25*time.Second, "the read prompt to complete before write", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("read done")
	})
	mf.sendPrompt("write the readme now")
	mf.waitTree(30*time.Second, "the write prompt to complete", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("the readme is changed")
	})

	mf.press("session-panel-toggle")
	mf.waitTree(10*time.Second, "the launcher with Files and Review entries on the phone panel", func(s *treeSnapshot) bool {
		return s.byKey("panel-launch-files") != nil && s.byKey("panel-launch-review") != nil &&
			s.byKey("panel-close") == nil
	})
	mf.press("panel-launch-review")
	mf.waitTree(10*time.Second, "the review tab on the phone panel", func(s *treeSnapshot) bool {
		return s.hasText("README.md")
	})
	if mf.client.tree(mf.winID).byKey("review-refresh") != nil {
		mf.press("review-refresh")
	}
	mf.waitTree(15*time.Second, "the review row for README.md", func(s *treeSnapshot) bool {
		return s.byKey("review-row-README.md") != nil
	})
	mf.press("review-row-README.md")
	mf.waitTree(10*time.Second, "the diff to show the added line", func(s *treeSnapshot) bool {
		return s.hasText("an agent-written line")
	})
}

// TestMobileFilesTabBrowsesAndPreviews opens the panel's Files tab from a
// session, lists the seeded workspace root, and opens a file's preview.
func TestMobileFilesTabBrowsesAndPreviews(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		workspaceFiles: map[string]string{
			"README.md":     "# preview me from files tab\n",
			"docs/guide.md": "guide body line\n",
		},
	})
	mf.primary.api.createSession(mf.primary.workspace.ID, "Files Session")
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openSessionByTitle("Files Session")

	mf.press("session-panel-toggle")
	mf.waitTree(10*time.Second, "the panel sheet's launcher Files entry", func(s *treeSnapshot) bool {
		return s.byKey("panel-launch-files") != nil && s.byKey("panel-close") == nil
	})
	mf.press("panel-launch-files")
	mf.waitTree(10*time.Second, "the workspace root listing", func(s *treeSnapshot) bool {
		return s.hasText("README.md") && s.hasText("docs")
	})
	mf.pressLabel("README.md")
	mf.waitTree(10*time.Second, "the file preview to show the file body", func(s *treeSnapshot) bool {
		return s.hasText("preview me from files tab")
	})
}

// TestMobileRowMenuViewFilesOpensSessionFiles runs View files from a
// session row's action sheet and lands on the session's files panel.
func TestMobileRowMenuViewFilesOpensSessionFiles(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		workspaceFiles: map[string]string{"notes.txt": "note body contents here\n"},
	})
	sid := mf.primary.api.createSession(mf.primary.workspace.ID, "Row Files Session")
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.waitTree(10*time.Second, "the session row", func(s *treeSnapshot) bool {
		return s.byKey("ses-row-"+sid) != nil
	})

	mf.openMenuKey("ses-row-" + sid)
	mf.chooseAction("View files")
	mf.waitTree(15*time.Second, "the files tab showing notes.txt in its tree", func(s *treeSnapshot) bool {
		return s.byKey("file-row-notes.txt") != nil
	})
	if got := readMobileSaveState(t, mf.mobileDataDir).Session; string(got) != sid {
		t.Errorf("View files savestate session = %q, want %q", got, sid)
	}
	mf.tapNode(mf.client.tree(mf.winID).byKey("file-row-notes.txt"))
	mf.waitTree(10*time.Second, "the preview for notes.txt", func(s *treeSnapshot) bool {
		return s.hasText("note body contents here")
	})
}
