package ui

import (
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"github.com/ijkzen/artemis/internal/ui/icons"
)

// maxTranscriptRows bounds the transcript's loaded window. Past the bound
// no earlier page is offered: the loaded history stays bounded even when a
// session is paged through for a long time.
const maxTranscriptRows = 500

// transcript is the virtualized transcript: a keyed ui.List of turns with
// stick-to-bottom, a jump-to-latest pill, anchored "load earlier" paging,
// and streamed markdown for the reply still arriving. Rows are keyed by
// stable IDs, so a prepend keeps the turn in view in view and an append
// never moves the viewport the user scrolled to.
//
// Appends coalesce per frame: the caller applies text growth to the rows and
// the frame shows it once; markdown.Stream renders the arriving reply.
type transcript struct {
	list ui.ListState
	// rows is the composed view: the pages loaded earlier, then the
	// projection's live window.
	rows   []TranscriptRow
	loaded []TranscriptRow
	live   []TranscriptRow

	// earlier supplies the next page of older rows and whether more may
	// remain. Nil disables paging.
	earlier func() ([]TranscriptRow, bool)
	// more reports that earlier pages may exist.
	more bool

	// open keeps the collapsed rows' state across rebuilds: a reasoning
	// block or tool card the user opened stays open while its key exists.
	open map[string]*bool

	md markdown.Options
}

// newTranscript returns a transcript pinned to the bottom.
func newTranscript() *transcript {
	tr := &transcript{}
	tr.list = ui.ListState{FollowEnd: true, FollowAnimation: &ui.Smooth}
	return tr
}

// setMore records whether earlier pages may exist.
func (tr *transcript) setMore(more bool) { tr.more = more }

// SetRows replaces the projection's live window, keeping the pages the
// user loaded earlier and the list's keyed place.
func (tr *transcript) SetRows(live []TranscriptRow) {
	tr.live = live
	tr.recompose()
}

// Reset clears the transcript: a session change carries nothing over.
func (tr *transcript) Reset() {
	tr.loaded = nil
	tr.live = nil
	tr.more = false
	tr.open = nil
	tr.recompose()
}

// openState returns a row's open flag, creating it on first use. The flag
// lives in the transcript, so a rebuild keeps the state.
func (tr *transcript) openState(key string) *bool {
	if tr.open == nil {
		tr.open = map[string]*bool{}
	}
	if flag, ok := tr.open[key]; ok {
		return flag
	}
	closed := false
	tr.open[key] = &closed
	return &closed
}

// recompose lays the loaded pages in front of the live window.
func (tr *transcript) recompose() {
	rows := make([]TranscriptRow, 0, len(tr.loaded)+len(tr.live))
	rows = append(rows, tr.loaded...)
	rows = append(rows, tr.live...)
	tr.rows = rows
}

// AtEnd reports whether the transcript shows the newest turn.
func (tr *transcript) AtEnd() bool { return tr.list.AtEnd() }

// JumpToEnd returns the transcript to the newest turn and resumes
// following it.
func (tr *transcript) JumpToEnd() { tr.list.ScrollToEnd() }

// loadEarlier prepends one page of older rows, anchored by the list's keys,
// until the loaded window's bound.
func (tr *transcript) loadEarlier() {
	if tr.earlier == nil || !tr.more {
		return
	}
	older, more := tr.earlier()
	if len(older) == 0 {
		tr.more = false
		return
	}
	room := maxTranscriptRows - len(tr.rows)
	if room <= 0 {
		tr.more = false
		return
	}
	if len(older) > room {
		older = older[len(older)-room:]
	}
	tr.loaded = append(older, tr.loaded...)
	tr.more = more
	tr.recompose()
}

// rowsInView copies the IDs of the rows the list currently shows.
func (tr *transcript) rowsInView() []string {
	first, last := tr.list.Visible()
	if first < 0 || last < first {
		return nil
	}
	if last >= len(tr.rows) {
		last = len(tr.rows) - 1
	}
	ids := make([]string, 0, last-first+1)
	for i := first; i <= last; i++ {
		ids = append(ids, tr.rows[i].ID)
	}
	return ids
}

// containsRow reports whether ids holds id, and where.
func containsRow(ids []string, id string) (int, bool) {
	for i, candidate := range ids {
		if candidate == id {
			return i, true
		}
	}
	return -1, false
}

// view builds the transcript into c.
func (tr *transcript) view(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Grow(1).Fill().Children(func() {
		if tr.more && tr.earlier != nil {
			ui.Row(c).Justify(ui.Center).Padding(4, 8).Children(func() {
				if ui.Button(c, "Load earlier").Clicked() {
					tr.loadEarlier()
				}
			})
		}
		tr.list.Key = func(i int) any { return tr.rows[i].ID }
		ui.List(c, &tr.list, len(tr.rows), func(i int) {
			tr.row(c, tr.rows[i])
		}).Grow(1).Gap(16).Padding(12, 24).Children(func() {
			if len(tr.rows) == 0 {
				ui.Column(c).Grow(1).Justify(ui.Center).AlignItems(ui.Center).Gap(6).Children(func() {
					ui.Text(c, "No messages yet").Bold()
					ui.Text(c, "Describe the task below. Artemis will show its work here.").TextColor(t.TextMuted).FontSize(12)
				})
			}
		})
		if !tr.list.AtEnd() {
			ui.Row(c).Justify(ui.Center).Padding(2, 0).Children(func() {
				if ui.Button(c, "Jump to latest").Clicked() {
					tr.list.ScrollToEnd()
				}
			})
		}
	})
}

// row builds one turn's chrome.
func (tr *transcript) row(c *ui.Context, r TranscriptRow) {
	t := c.Theme()
	switch r.Kind {
	case TranscriptUser:
		ui.Row(c).Children(func() {
			ui.Spacer(c)
			ui.Column(c).MaxWidth(640).Children(func() {
				ui.Row(c).Gap(6).AlignItems(ui.Center).Justify(ui.End).Children(func() {
					ui.Text(c, r.Label).TextColor(t.TextMuted).FontSize(11)
				})
				ui.Text(c, r.Text).Selectable().Padding(8, 12).Radius(12).
					Background(t.Surface).MaxWidth(640)
			})
		})
	case TranscriptAssistant:
		ui.Column(c).MaxWidth(800).Children(func() {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, icons.Bot)
				ui.Text(c, r.Label).TextColor(t.TextMuted).FontSize(11)
				if r.Streaming {
					ui.Text(c, "Working…").TextColor(t.Accent).FontSize(11)
				}
			})
			if r.Streaming {
				markdown.Stream(c, r.Text, &tr.md)
			} else {
				markdown.View(c, r.Text, &tr.md)
			}
		})
	case TranscriptReasoning:
		ui.Column(c).MaxWidth(800).Children(func() {
			ui.Collapsible(c, "Reasoning", tr.openState("rsn:"+r.ID), func() {
				if r.Text != "" {
					markdown.View(c, r.Text, &tr.md)
				}
			})
		})
	case TranscriptToolCard:
		card := r.Card
		if card == nil {
			return
		}
		ui.Column(c).MaxWidth(800).Children(func() {
			ui.Collapsible(c, card.Headline(), tr.openState("card:"+r.ID), func() {
				ui.Column(c).Gap(6).Children(func() {
					if card.Error != "" {
						ui.Text(c, card.Error).TextColor(t.Danger)
					}
					if card.Input != "" {
						ui.Text(c, card.Input).Font("monospace").FontSize(12).Selectable()
					}
					if card.Output != "" {
						ui.Text(c, card.Output).Selectable()
					}
				})
			})
		})
	default:
		ui.Row(c).Justify(ui.Center).Children(func() {
			ui.Text(c, r.Text).TextColor(t.TextMuted).FontSize(12)
		})
	}
}
