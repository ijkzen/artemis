package mobileui

import (
	"context"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The approval card takes the composer's place while a permission waits:
// the reference renders its PermissionDialog as a bottom dock card, and on
// the phone the same card anchors to the bottom over the transcript. It is
// never dismissible — the ask leaves pending only through a decision or
// the server's own resolution — and the composer stays hidden until then.

// syncApproval mirrors the open session's oldest pending permission into
// the card: a vanished ask closes the card without a notice. It runs on
// the view thread every frame the session page builds.
func (m *Mobile) syncApproval() {
	_, proj, ok := m.activeSession()
	ask := ""
	if ok && len(proj.Permissions) > 0 {
		ask = string(proj.Permissions[0].ID)
	}
	if ask == m.approvalAsk {
		return
	}
	// A new decision point is a clean slate.
	m.approvalAsk = ask
	m.approvalSel = 0
	m.approvalCommandOpen = false
	m.approvalFileOpen = false
	m.approvalFeedback = ""
	m.approvalErr = ""
}

// approvalShown reports the shown ask when the open session's card waits.
func (m *Mobile) approvalShown() (*clientcore.ServerCore, *clientcore.SessionProjection, clientcore.PermissionRequest, bool) {
	m.mu.Lock()
	ask := m.approvalAsk
	m.mu.Unlock()
	if ask == "" {
		return nil, nil, clientcore.PermissionRequest{}, false
	}
	server, proj, ok := m.activeSession()
	if !ok {
		return nil, nil, clientcore.PermissionRequest{}, false
	}
	for _, request := range proj.Permissions {
		if string(request.ID) == ask {
			return server, &proj, request, true
		}
	}
	return nil, nil, clientcore.PermissionRequest{}, false
}

// approvalView renders the bottom card while a permission waits, and
// reports that it did, so the caller holds the composer back.
func (m *Mobile) approvalView(c *ui.Context) bool {
	server, proj, request, ok := m.approvalShown()
	if !ok {
		return false
	}
	m.mu.Lock()
	errText := m.approvalErr
	options := clientui.ApprovalOptions(proj, request)
	replying := false
	if _, flying := proj.ReplyingRequests[request.ID]; flying {
		replying = true
	}
	m.mu.Unlock()

	width, _ := c.Size()
	// The card and its dim sit above the tab bar: navigation stays
	// reachable while the ask waits, as the reference's in-flow dock never
	// blocks the page.
	_, _, safeBottom, _ := c.SafeArea()
	ui.Overlay(c, func() {
		dim := ui.Box(c.Key("approval-backdrop")).Absolute().Left(0).Top(0).Right(0).
			Bottom(tabBarHeight + safeBottom).Background(ui.RGBA(0, 0, 0, 0.4)).Modal().
			Transition(clientui.SheetBackdropTransition())
		// The card anchors to the bottom the way the reference's dock does,
		// full width with the page's side insets, sliding up from the window's
		// bottom edge as the reference's mobile sheet does.
		panel := ui.Row(c.Key("approval-sheet")).FillWidth().Justify(ui.Center).
			Padding(0, clientui.Space12, clientui.Space24, clientui.Space12).
			Transition(clientui.SheetTransition())
		// Clicks in the card stay in it; navigation and the tab bar stay
		// reachable while the ask waits.
		panel.Clicked()
		panel.Children(func() {
			ui.Column(c).Children(func() {
				scroll := ui.Scroll(c).MaxWidth(480).MaxHeight(560)
				scroll.Children(func() {
					clientui.ApprovalCard(c, request, options, clientui.ApprovalCardOptions{
						Density:     clientui.DensityComfortable,
						Selected:    &m.approvalSel,
						Feedback:    &m.approvalFeedback,
						CommandOpen: &m.approvalCommandOpen,
						FileOpen:    &m.approvalFileOpen,
						Replying:    replying,
						Err:         errText,
						Width:       width,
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
		panel.AttachTo(dim, ui.AnchorBottom, ui.AnchorBottom)
	})
	return true
}

// replyApproval sends one approval reply through the core's overlay. A
// failure leaves the ask pending; the card shows the retry line until the
// next attempt.
func (m *Mobile) replyApproval(server *clientcore.ServerCore, proj *clientcore.SessionProjection,
	request clientcore.PermissionRequest, decision clientcore.Decision, note string) {
	m.mu.Lock()
	m.approvalErr = ""
	m.mu.Unlock()
	result := server.ReplyPermission(context.Background(), proj.Session.ID, request.ID, decision, note)
	go func() {
		settle := <-result
		if settle.Err == nil {
			return
		}
		m.onMain(func() {
			m.mu.Lock()
			m.approvalErr = msgNow("approval.responseFailed", nil)
			m.mu.Unlock()
		})
	}()
}
