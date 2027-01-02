package ui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The approval dock takes the composer's slot while a permission ask
// waits: the reference renders its PermissionDialog as a bottom dock card
// in the conversation column, never as a modal over the page. The card is
// not dismissible — the ask leaves pending only through a decision, the
// server's own resolution, or a withdrawal — and the composer stays hidden
// until then, exactly as the reference hides it.

// approvalDockView renders the open ask's approval card in the content
// column when the shown ask is a permission, and reports that it did, so
// the caller holds the pending chip and the composer back while it shows.
func (d *Desktop) approvalDockView(c *ui.Context) bool {
	d.mu.Lock()
	ask := d.sheetAsk
	errText := d.sheetError
	draft := d.sheetDraft
	if draft == nil {
		draft = &clientui.QuestionDraft{}
		d.sheetDraft = draft
	}
	d.mu.Unlock()
	if ask == "" {
		return false
	}
	server, proj, ok := d.activeSession()
	if !ok {
		return false
	}
	request, isPermission := findSheetPermission(&proj, ask)
	if !isPermission {
		return false
	}
	options := clientui.ApprovalOptions(&proj, request)
	inset := d.transcript.inset
	width := d.contentWidth - 2*inset
	if width > clientui.TranscriptMaxWidth {
		width = clientui.TranscriptMaxWidth
	}
	dock := ui.Column(c.Key("approval-dock")).FillWidth().
		Padding(clientui.Space12, inset)
	dock.Children(func() {
		row := ui.Row(c).FillWidth().MaxWidth(clientui.TranscriptMaxWidth).
			AlignSelf(ui.Center)
		row.Children(func() {
			clientui.ApprovalCard(c, request, options, clientui.ApprovalCardOptions{
				Density:     clientui.DensityCompact,
				Selected:    &d.approvalSel,
				Focus:       &d.approvalFocus,
				Feedback:    &draft.Note,
				CommandOpen: &d.approvalCommandOpen,
				FileOpen:    &d.approvalFileOpen,
				Replying:    sheetReplying(&proj, request),
				Err:         errText,
				Width:       width,
				SourceLabel: subagentAskSourceLabel(c, server, proj.Session.ID, request.SessionID),
				OnSubmit: func(index int) {
					d.replyApproval(server, &proj, request, options[index].Decision, "")
				},
				OnSubmitFeedback: func(note string) {
					d.replyApproval(server, &proj, request, clientcore.DecisionReject, note)
				},
			})
		})
	})
	return true
}
