//go:build e2e

package e2e_test

import (
	"testing"
	"time"
)

// TestMobileAttachmentMessageDuringRunDisplays sends an attachment prompt
// from the phone while an agent turn is running, so it queues (delivery
// queue), and requires the message with its attachments to appear in the
// transcript once the queue delivers it.
func TestMobileAttachmentMessageDuringRunDisplays(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub: []stubTurn{
			// The first turn holds the run open while the second prompt queues.
			{Text: []string{"first turn done"}, Hold: 12 * time.Second},
			{Text: []string{"second turn done"}},
		},
		workspaceFiles: map[string]string{"README.md": "# e2e workspace\n"},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	mf.sendPrompt("start the first turn")
	mf.waitTree(25*time.Second, "the first turn to start running", func(s *treeSnapshot) bool {
		return s.byKey("primary-stop") != nil
	})

	// While running, send the attachment prompt through the real API the way
	// the phone's queue send does.
	sid := mf.sessionIDs()[len(mf.sessionIDs())-1]
	notes := uploadAttachment(t, mf.primary.api, sid, "notes.txt", []byte("attachment body"))
	promptWithAttachment(t, mf.primary.api, sid, "queued with notes", notes)
	mf.waitTree(10*time.Second, "the queued item in the queue panel", func(s *treeSnapshot) bool {
		return s.hasText("queued with notes")
	})

	// The first turn ends, the queue delivers, and the attachment message
	// must show with its chip.
	mf.waitTree(35*time.Second, "the queued attachment turn to run and finish", func(s *treeSnapshot) bool {
		return composerIdle(s) && mf.client.tree(mf.winID).hasText("second turn done")
	})
	s := mf.client.tree(mf.winID)
	if !s.hasText("queued with notes") {
		t.Errorf("the queued attachment message never showed in the transcript:\n%s", s.summarize(120))
	}
	if s.byLabel("Open text preview") == nil {
		t.Errorf("the queued attachment message's chip never showed:\n%s", s.summarize(120))
	}
}
