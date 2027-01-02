//go:build e2e

package e2e_test

import (
	"testing"
	"time"
)

// TestMobileLargeAttachmentMessageStaysDisplayed sends a user message whose
// attachment alone exceeds the mobile profile's per-session byte budget and
// requires it to stay displayed, including across a fresh sync read: the
// client's display budget weighs what the client retains — attachment
// metadata, never the attachment bytes, which live server-side only.
func TestMobileLargeAttachmentMessageStaysDisplayed(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub:           []stubTurn{{Text: []string{"attachment read"}}},
		workspaceFiles: map[string]string{"README.md": "# e2e workspace\n"},
	})
	sid := mf.primary.api.createSession(mf.primary.workspace.ID, "Heavy Attach Session")
	// A picture heavier than the 1 MiB mobile message budget: a phone photo
	// territory that must not evict the message from the transcript.
	shot := uploadAttachment(t, mf.primary.api, sid, "shot.png", encodePng(t, 800, 800, true))
	promptWithAttachment(t, mf.primary.api, sid, "read the heavy shot", shot)

	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openSessionByTitle("Heavy Attach Session")
	mf.waitTree(25*time.Second, "the heavy-attachment prompt to display", func(s *treeSnapshot) bool {
		return s.hasText("read the heavy shot") && s.byLabel("Open image preview") != nil
	})

	// Back out and reopen: a fresh sync read must keep the message too.
	mf.press("session-back")
	mf.waitTree(10*time.Second, "the session list after backing out", func(s *treeSnapshot) bool {
		return s.byKey("sessions-new") != nil
	})
	mf.openSessionByTitle("Heavy Attach Session")
	mf.waitTree(25*time.Second, "the heavy-attachment prompt after a fresh sync", func(s *treeSnapshot) bool {
		return s.hasText("read the heavy shot") && s.byLabel("Open image preview") != nil
	})
}
