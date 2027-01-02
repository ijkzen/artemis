package ui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// The question dock takes the composer's slot while a question ask waits:
// the reference renders its ElicitationDialog as a bottom dock card in the
// conversation column, never as a modal over the page. The card is not
// dismissible — the ask leaves pending only through an answer, a skip, or
// a withdrawal — and the composer stays hidden until then, exactly as the
// reference hides it.

// questionDockView renders the open ask's question card in the content
// column when the shown ask is a question, and reports that it did, so the
// caller holds the pending chip and the composer back while it shows.
func (d *Desktop) questionDockView(c *ui.Context) bool {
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
	question, isQuestion := findSheetQuestion(&proj, ask)
	if !isQuestion {
		return false
	}
	_, replying := proj.ReplyingRequests[question.ID]
	dock := ui.Column(c.Key("question-dock")).FillWidth().
		Padding(clientui.Space12, d.transcript.inset)
	dock.Children(func() {
		row := ui.Row(c).FillWidth().MaxWidth(clientui.TranscriptMaxWidth).
			AlignSelf(ui.Center)
		row.Children(func() {
			clientui.QuestionCard(c, question.Questions, clientui.QuestionCardOptions{
				Draft:       draft,
				Cursor:      &d.questionCursor,
				Focus:       &d.questionFocus,
				Replying:    replying,
				Err:         errText,
				SourceLabel: subagentAskSourceLabel(c, server, proj.Session.ID, question.SessionID),
				OnAnswer: func(answers [][]string) {
					d.answerQuestion(server, &proj, question, answers, false, "")
				},
				OnDismiss: func(note string) {
					d.answerQuestion(server, &proj, question, nil, true, note)
				},
			})
		})
	})
	return true
}
