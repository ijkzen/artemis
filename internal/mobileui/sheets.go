package mobileui

import (
	"context"
	"sort"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The ask dock's state machine, the mobile port of the desktop's sheets.go:
// the oldest pending approval or question shows as the bottom card that
// takes the composer's slot, a vanished ask the projection watched resolve
// becomes the handled-elsewhere notice, and a reply this shell sent settles
// silently. Both ask kinds are never dismissible — an ask leaves pending
// only through a decision, an answer, a skip, or the server's own
// resolution.

// sheetEntry is one pending ask in the queue's order.
type sheetEntry struct {
	id         string
	at         int64
	permission bool
}

// syncSheet mirrors the open session's pending asks into the dock: the
// oldest ask shows, and a vanished ask becomes the notice its resolution
// carried. It runs on the UI thread before the page builds, so a fresh ask
// shows on its first frame.
func (m *Mobile) syncSheet() {
	_, proj, ok := m.activeSession()
	entries := []sheetEntry{}
	if ok {
		entries = pendingAsks(&proj)
	}
	ask := ""
	if len(entries) > 0 {
		ask = entries[0].id
	}
	if ask == m.sheetAsk {
		return
	}
	previous := m.sheetAsk
	m.sheetAsk = ask
	m.sheetDraft = newSheetDraft(proj, ask)
	delete(m.sheetSent, previous)
	if ask != "" {
		// A new decision point is a clean slate: the notice, the reply
		// error, the previews, and both cards' keyboard state. The
		// approval's selection starts on its first option, the way the
		// reference's selection does; the question's starts on nothing, as
		// the reference's card does.
		m.sheetNotice = ""
		m.sheetError = ""
		m.approvalCommandOpen = false
		m.approvalFileOpen = false
		m.approvalFeedback = ""
		m.questionCursor = 0
		m.questionFocus = clientui.QuestionFocusCard
		m.approvalSel = 0
		open := true
		m.sheetOpen = &open
		return
	}
	if !ok {
		return
	}
	// The ask left pending: the projection carries what a watched
	// resolution said. An ask this shell settled, or one a fresh sync read
	// replaced, stays silent.
	if resolved, resolvedOK := proj.Resolved[clientcore.ID(previous)]; resolvedOK &&
		!m.sheetSent[previous] {
		m.sheetNotice = resolvedNotice(resolved)
	}
}

// pendingAsks merges a projection's permissions and questions into the
// queue's creation order, approvals first on a tie.
func pendingAsks(proj *clientcore.SessionProjection) []sheetEntry {
	entries := make([]sheetEntry, 0, len(proj.Permissions)+len(proj.Questions))
	for _, request := range proj.Permissions {
		entries = append(entries, sheetEntry{id: string(request.ID), at: request.CreatedAt, permission: true})
	}
	for _, question := range proj.Questions {
		entries = append(entries, sheetEntry{id: string(question.ID), at: question.CreatedAt})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].at != entries[j].at {
			return entries[i].at < entries[j].at
		}
		if entries[i].permission != entries[j].permission {
			return entries[i].permission
		}
		return entries[i].id < entries[j].id
	})
	return entries
}

// newSheetDraft builds one ask's input state: a question's prompt count
// shapes it; an approval carries only the shared note.
func newSheetDraft(proj clientcore.SessionProjection, ask string) *clientui.QuestionDraft {
	draft := &clientui.QuestionDraft{}
	for _, question := range proj.Questions {
		if string(question.ID) != ask {
			continue
		}
		draft.Reset(len(question.Questions))
	}
	return draft
}

// resolvedNotice is the notice one watched resolution becomes. The actor's
// device ID names who acted when the reply carried one.
func resolvedNotice(resolved clientcore.ResolvedAsk) string {
	switch {
	case resolved.Cancelled:
		notice := msgNow("sheet.withdrawn", nil)
		if resolved.Reason != "" {
			notice += " (" + resolved.Reason + ")"
		}
		return notice
	case resolved.Dismissed:
		return msgNow("sheet.skipped", nil) + sheetActor(resolved.Actor)
	case resolved.Decision != "":
		return msgNow("sheet.handledDecision", map[string]any{"decision": resolved.Decision}) +
			sheetActor(resolved.Actor)
	case resolved.Answered != "":
		return msgNow("sheet.handledAnswer", map[string]any{"answer": resolved.Answered}) +
			sheetActor(resolved.Actor)
	}
	return msgNow("sheet.handled", nil)
}

// sheetActor is a resolution's actor clause.
func sheetActor(actor string) string {
	if actor == "" {
		return ""
	}
	return msgNow("sheet.by", map[string]any{"actor": actor})
}

// askSheetMaxHeight caps an ask card's scroll inside the shared sheet: the
// sheet's FitContent body reserves the content padding, so the card keeps
// to the window fraction the sheet family caps at (the 0.92 detent).
func askSheetMaxHeight(c *ui.Context) float32 {
	return max(120, clientui.MobileSheetMaxContentHeight(c, 0.92)-clientui.Space16-clientui.Space24)
}

// sheetDockView renders the shown ask's bottom card — the approval card or
// the question card — in the shared bottom sheet, and reports that it did,
// so the caller holds the composer back. The sheet covers the page the way
// the platform's sheets do, and it is never dismissible: an ask leaves
// pending only through a decision, an answer, a skip, or the server's own
// resolution.
func (m *Mobile) sheetDockView(c *ui.Context) bool {
	if m.sheetAsk == "" {
		m.sheetOpen = nil
		return false
	}
	server, proj, ok := m.activeSession()
	if !ok {
		m.sheetOpen = nil
		return false
	}
	if request, isPermission := findSheetPermission(&proj, m.sheetAsk); isPermission {
		return m.approvalCardView(c, server, &proj, request)
	}
	if question, isQuestion := findSheetQuestion(&proj, m.sheetAsk); isQuestion {
		return m.questionCardView(c, server, &proj, question)
	}
	m.sheetOpen = nil
	return false
}

// questionCardView renders the open ask's question card in the shared
// bottom sheet, the approval card's sibling: the same shared card the
// desktop's dock renders, at the touch density. The sheet sizes to its
// content, caps its width on wide screens, and closes only when the ask
// resolves — never by drag, a tap outside, or back.
func (m *Mobile) questionCardView(c *ui.Context, server *clientcore.ServerCore,
	proj *clientcore.SessionProjection, question clientcore.Question) bool {
	_, replying := proj.ReplyingRequests[question.ID]
	clientui.MobileSheet(c, m.sheetOpen, clientui.MobileSheetOptions{
		FitContent: true,
		MaxWidth:   480,
		NoDismiss:  true,
		NoGrabber:  true,
		Label:      msg(c, "question.title", nil),
	}, func() {
		ui.Column(c).Padding(clientui.Space16, clientui.Space16, clientui.Space24, clientui.Space16).
			FillWidth().MaxHeight(askSheetMaxHeight(c)).Shrink(1).MinHeight(0).Children(func() {
			clientui.QuestionCard(c, question.Questions, clientui.QuestionCardOptions{
				Draft:       m.sheetDraft,
				Density:     clientui.DensityComfortable,
				Embedded:    true,
				Cursor:      &m.questionCursor,
				Replying:    replying,
				Err:         m.sheetError,
				SourceLabel: subagentAskSourceLabel(c, server, proj.Session.ID, question.SessionID),
				OnAnswer: func(answers [][]string) {
					m.answerQuestion(server, proj, question, answers, false, "")
				},
				OnDismiss: func(note string) {
					m.answerQuestion(server, proj, question, nil, true, note)
				},
			})
		})
	})
	return true
}

// sheetNoticeView is the transient notice a watched resolution or a lost
// race leaves: the card that was showing the ask says who handled it, and
// the user dismisses the notice.
func (m *Mobile) sheetNoticeView(c *ui.Context) {
	if m.sheetNotice == "" {
		return
	}
	t := c.Theme()
	notice := m.sheetNotice
	ui.Row(c.Key("sheet-notice")).Gap(4).AlignItems(ui.Center).Justify(ui.Center).
		Padding(4, 0).Children(func() {
		pill := ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(4, 8).
			Background(t.Surface).Radius(10).
			Role(ui.RoleStatus).Label(notice)
		pill.Children(func() {
			ui.Icon(c, icons.Bell).FontSize(14)
			ui.Text(c, notice).FontSize(12)
			if ui.Button(c, "").Label(msg(c, "shell.dismissNotice", nil)).Children(func() {
				ui.Icon(c, icons.Close).FontSize(12)
			}).Clicked() {
				m.sheetNotice = ""
			}
		})
	})
}

// askOwnerSession routes a reply to the session that owns the ask, falling
// back to the open session only if a legacy fixture omitted SessionID.
func askOwnerSession(openSession, askSession clientcore.ID) clientcore.ID {
	if askSession != "" {
		return askSession
	}
	return openSession
}

// subagentAskSourceLabel names the subagent behind an ask aggregated into the
// root session's sheet; empty when the ask belongs to the open session itself.
func subagentAskSourceLabel(c *ui.Context, server *clientcore.ServerCore, openSession, askSession clientcore.ID) string {
	if askSession == "" || askSession == openSession {
		return ""
	}
	name := ""
	for _, summary := range server.Summaries() {
		if summary.ID == askSession {
			name = strings.TrimSpace(summary.Title)
			break
		}
	}
	if name == "" {
		return msg(c, "sidepane.subagent", nil)
	}
	return msg(c, "approval.subagentSource", map[string]any{"name": name})
}

// replyApproval sends one approval reply through the core's overlay and
// settles the card on the result. A failure leaves the ask pending; the
// card shows the retry line until the next attempt.
func (m *Mobile) replyApproval(server *clientcore.ServerCore, proj *clientcore.SessionProjection,
	request clientcore.PermissionRequest, decision clientcore.Decision, note string) {
	m.markSheetSent(string(request.ID))
	m.sheetError = ""
	result := server.ReplyPermission(context.Background(), askOwnerSession(proj.Session.ID, request.SessionID), request.ID, decision, note)
	go func() {
		settle := <-result
		m.onMain(func() { m.sheetReplySettled(settle) })
	}()
}

// answerQuestion sends one question reply the way replyApproval does.
func (m *Mobile) answerQuestion(server *clientcore.ServerCore, proj *clientcore.SessionProjection,
	question clientcore.Question, answers [][]string, dismissed bool, note string) {
	m.markSheetSent(string(question.ID))
	m.sheetError = ""
	result := server.ReplyQuestion(context.Background(), askOwnerSession(proj.Session.ID, question.SessionID), question.ID,
		answers, dismissed, note)
	go func() {
		settle := <-result
		m.onMain(func() { m.sheetReplySettled(settle) })
	}()
}

// markSheetSent records one reply this shell sent, so the watched
// resolution that follows its own send stays silent.
func (m *Mobile) markSheetSent(id string) {
	if m.sheetSent == nil {
		m.sheetSent = map[string]bool{}
	}
	m.sheetSent[id] = true
}

// sheetReplySettled settles the reply: a transport or validation failure
// leaves the ask pending and shows the card's retry line until the next
// attempt; a reply that lost to another client's shows the handled notice.
// An applied reply stays silent: the ask vanishes and the card with it.
func (m *Mobile) sheetReplySettled(settle clientcore.ReplyResult) {
	if settle.Err != nil {
		m.sheetError = msgNow("approval.responseFailed", nil)
		return
	}
	if settle.Outcome != clientcore.ReplyAlreadyAnswered {
		return
	}
	notice := msgNow("sheet.handled", nil)
	if winner := settle.Winner; winner != nil {
		switch {
		case winner.Decision != "":
			notice = msgNow("sheet.handledDecision", map[string]any{"decision": winner.Decision})
		case winner.Message != "":
			notice = msgNow("sheet.handledDecision", map[string]any{"decision": winner.Message})
		}
		if winner.Actor != "" {
			notice += sheetActor(winner.Actor)
		}
	}
	m.sheetNotice = notice
}

// clearSheet drops the sheet state: a session or server change carries
// nothing over.
func (m *Mobile) clearSheet() {
	m.sheetAsk = ""
	m.sheetNotice = ""
	m.sheetDraft = nil
	m.sheetSent = nil
	m.sheetError = ""
	m.sheetOpen = nil
	m.approvalSel = 0
	m.approvalCommandOpen = false
	m.approvalFileOpen = false
	m.approvalFeedback = ""
	m.questionCursor = 0
	m.questionFocus = 0
}

// findSheetPermission locates one pending permission by ID.
func findSheetPermission(proj *clientcore.SessionProjection, id string) (clientcore.PermissionRequest, bool) {
	for _, request := range proj.Permissions {
		if string(request.ID) == id {
			return request, true
		}
	}
	return clientcore.PermissionRequest{}, false
}

// findSheetQuestion locates one pending question by ID.
func findSheetQuestion(proj *clientcore.SessionProjection, id string) (clientcore.Question, bool) {
	for _, question := range proj.Questions {
		if string(question.ID) == id {
			return question, true
		}
	}
	return clientcore.Question{}, false
}
