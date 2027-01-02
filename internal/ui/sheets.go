package ui

import (
	"context"
	"sort"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The ask dock's state lives here: the shown ask, its draft, the reply
// paths, and the handled-elsewhere notice. Both ask kinds render as bottom
// dock cards in the page — the approval card and the question card, the
// reference's PermissionDialog and ElicitationDialog — never as a modal
// over it. Both cards are non-dismissible: an ask leaves pending only
// through a decision, the server's own resolution, or a withdrawal — and a
// resolution this client did not make shows the handled-on-another-device
// notice.

// sheetEntry is one pending ask in the queue's order.
type sheetEntry struct {
	id         string
	at         int64
	permission bool
}

// syncSheet mirrors the open session's pending asks into the sheet: the
// oldest ask shows, and a vanished ask becomes the notice its resolution
// carried. It runs on the UI thread every frame.
func (d *Desktop) syncSheet() {
	_, proj, ok := d.activeSession()
	entries := []sheetEntry{}
	if ok {
		entries = pendingAsks(&proj)
	}
	ask := ""
	if len(entries) > 0 {
		ask = entries[0].id
	}
	d.mu.Lock()
	previous := d.sheetAsk
	if ask != previous {
		d.sheetAsk = ask
		d.sheetDraft = newSheetDraft(proj, ask)
		delete(d.sheetSent, previous)
		if ask != "" {
			// A new decision point is a clean slate: the notice, the reply
			// error, the previews, and both docks' keyboard state. The
			// approval's selection starts on the first option with the
			// focus requested there, the way the reference's selection
			// does; the question's starts on nothing, as the reference's
			// card does.
			d.sheetNotice = ""
			d.sheetError = ""
			d.approvalCommandOpen = false
			d.approvalFileOpen = false
			d.questionCursor = 0
			d.questionFocus = clientui.QuestionFocusCard
			if entries[0].permission {
				d.approvalSel = 0
				d.approvalFocus = 1
			} else {
				d.approvalSel = 0
				d.approvalFocus = 0
			}
		} else if ok {
			// The ask left pending: the projection carries what a watched
			// resolution said. An ask this shell settled, or one a fresh
			// sync read replaced, stays silent.
			if resolved, resolvedOK := proj.Resolved[clientcore.ID(previous)]; resolvedOK &&
				!d.sheetSent[previous] {
				d.sheetNotice = resolvedNotice(resolved)
			}
		}
	}
	d.mu.Unlock()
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

// replyApproval sends one approval reply through the core's overlay and
// settles the dock on the result. It runs off the UI thread; the result
// lands on it.
func (d *Desktop) replyApproval(server *clientcore.ServerCore, proj *clientcore.SessionProjection,
	request clientcore.PermissionRequest, decision clientcore.Decision, note string) {
	d.mu.Lock()
	if d.sheetSent == nil {
		d.sheetSent = map[string]bool{}
	}
	d.sheetSent[string(request.ID)] = true
	// A fresh attempt clears the last one's retry line.
	d.sheetError = ""
	d.mu.Unlock()
	result := server.ReplyPermission(context.Background(), askOwnerSession(proj.Session.ID, request.SessionID), request.ID, decision, note)
	go func() {
		settle := <-result
		d.onMain(func() { d.sheetReplySettled(settle) })
	}()
}

// answerQuestion sends one question reply the way replyApproval does.
func (d *Desktop) answerQuestion(server *clientcore.ServerCore, proj *clientcore.SessionProjection,
	question clientcore.Question, answers [][]string, dismissed bool, note string) {
	d.mu.Lock()
	if d.sheetSent == nil {
		d.sheetSent = map[string]bool{}
	}
	d.sheetSent[string(question.ID)] = true
	d.mu.Unlock()
	result := server.ReplyQuestion(context.Background(), askOwnerSession(proj.Session.ID, question.SessionID), question.ID,
		answers, dismissed, note)
	go func() {
		settle := <-result
		d.onMain(func() { d.sheetReplySettled(settle) })
	}()
}

// sheetReplySettled settles the reply: a transport or validation failure
// leaves the ask pending and shows the dock's retry line until the next
// attempt; a reply that lost to another client's shows the handled notice.
// An applied reply stays silent: the ask vanishes and the card with it.
func (d *Desktop) sheetReplySettled(settle clientcore.ReplyResult) {
	if settle.Err != nil {
		d.mu.Lock()
		d.sheetError = msgNow("approval.responseFailed", nil)
		d.mu.Unlock()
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
	d.mu.Lock()
	d.sheetNotice = notice
	d.mu.Unlock()
}

// clearSheet drops the sheet state: a session or server change carries
// nothing over.
func (d *Desktop) clearSheet() {
	d.mu.Lock()
	d.sheetAsk = ""
	d.sheetDraft = nil
	d.sheetNotice = ""
	d.sheetSent = nil
	d.approvalSel = 0
	d.approvalFocus = 0
	d.approvalCommandOpen = false
	d.approvalFileOpen = false
	d.sheetError = ""
	d.mu.Unlock()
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
// root session's dock; empty when the ask belongs to the open session itself.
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

// sheetReplying reports whether one of this shell's replies for the ask is
// in flight, so the actions hold still until the overlay reconciles.
func sheetReplying(proj *clientcore.SessionProjection, request clientcore.PermissionRequest) bool {
	if request.ID != "" {
		if _, replying := proj.ReplyingRequests[request.ID]; replying {
			return true
		}
	}
	return false
}
