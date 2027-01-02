package mobileui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The approval card is the sheet dock's permission branch: while a
// permission waits, the shared ApprovalCard rides the shared bottom sheet
// over the transcript and the composer stays hidden, exactly as the
// reference hides its composer. The sheet is never dismissible — the ask
// leaves pending only through a decision or the server's own resolution.

// approvalCardView renders the bottom sheet while the shown ask is a
// permission, and reports that it did, so the caller holds the composer
// back. The sheet sizes to its content, caps its width on wide screens, and
// closes only when the ask resolves — never by drag, a tap outside, or
// back.
func (m *Mobile) approvalCardView(c *ui.Context, server *clientcore.ServerCore,
	proj *clientcore.SessionProjection, request clientcore.PermissionRequest) bool {
	options := clientui.ApprovalOptions(proj, request)
	replying := false
	if _, flying := proj.ReplyingRequests[request.ID]; flying {
		replying = true
	}

	clientui.MobileSheet(c, m.sheetOpen, clientui.MobileSheetOptions{
		FitContent: true,
		MaxWidth:   480,
		NoDismiss:  true,
		NoGrabber:  true,
		Label:      msg(c, "approval.title", nil),
	}, func() {
		ui.Column(c).Padding(clientui.Space16, clientui.Space16, clientui.Space24, clientui.Space16).
			FillWidth().Children(func() {
			scroll := ui.Scroll(c).MaxHeight(askSheetMaxHeight(c))
			scroll.Children(func() {
				clientui.ApprovalCard(c, request, options, clientui.ApprovalCardOptions{
					Density:     clientui.DensityComfortable,
					Embedded:    true,
					Selected:    &m.approvalSel,
					Feedback:    &m.approvalFeedback,
					CommandOpen: &m.approvalCommandOpen,
					FileOpen:    &m.approvalFileOpen,
					Replying:    replying,
					Err:         m.sheetError,
					SourceLabel: subagentAskSourceLabel(c, server, proj.Session.ID, request.SessionID),
					OnSubmit: func(index int) {
						m.replyApproval(server, proj, request, options[index].Decision, "")
					},
					OnSubmitFeedback: func(note string) {
						m.replyApproval(server, proj, request, clientcore.DecisionReject, note)
					},
				})
			})
		})
	})
	return true
}
