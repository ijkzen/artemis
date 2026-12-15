package ui

import (
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// maxTranscriptRows bounds the transcript's loaded window. Past the bound
// no earlier page is offered: the loaded history stays bounded even when a
// session is paged through for a long time.
const maxTranscriptRows = 500

// transcript is the virtualized transcript: a keyed ui.List of turns with
// stick-to-bottom, a jump-to-latest pill, anchored "load earlier" paging,
// the query map at the wide layout's left, and streamed markdown for the
// reply still arriving. Entries are keyed by stable IDs, so a prepend keeps
// the turn in view and an append never moves the viewport the user scrolled
// to.
type transcript struct {
	list ui.ListState
	// entries is the composed view: the pages loaded earlier, then the
	// projection's live window.
	entries []clientui.TranscriptEntry
	loaded  []clientui.TranscriptEntry
	live    []clientui.TranscriptEntry

	// earlier supplies the next page of older entries and whether more may
	// remain. Nil disables paging.
	earlier func() ([]clientui.TranscriptEntry, bool)
	// more reports that earlier pages may exist.
	more bool

	// open keeps the disclosures' state across rebuilds: a folded history,
	// reasoning block, or tool card the user opened stays open while its key
	// exists.
	open map[string]*bool

	// scroll keeps the transcript rows' scroll places: a streaming thought
	// follows its newest text in its summary line and in its opened body.
	scroll map[string]*ui.ScrollState

	// running remembers which turns ran in the previous frame, so a turn
	// that just finished folds its work as the reference does.
	running map[string]bool

	// copied reports a row's transient copy confirmation.
	copied func(string) bool
}

// newTranscript returns a transcript pinned to the bottom.
func newTranscript() *transcript {
	tr := &transcript{}
	tr.list = ui.ListState{FollowEnd: true, FollowAnimation: &ui.Smooth}
	return tr
}

// setMore records whether earlier pages may exist.
func (tr *transcript) setMore(more bool) { tr.more = more }

// SetEntries replaces the projection's live window, keeping the pages the
// user loaded earlier and the list's keyed place.
func (tr *transcript) SetEntries(live []clientui.TranscriptEntry) {
	tr.live = live
	tr.recompose()
}

// Reset clears the transcript: a session change carries nothing over.
func (tr *transcript) Reset() {
	tr.loaded = nil
	tr.live = nil
	tr.more = false
	tr.open = nil
	tr.scroll = nil
	tr.running = nil
	tr.recompose()
}

// openState returns a row's open flag, creating it with defaultOpen on
// first use. The flag lives in the transcript, so a rebuild keeps the
// state.
func (tr *transcript) openState(key string, defaultOpen bool) *bool {
	if tr.open == nil {
		tr.open = map[string]*bool{}
	}
	if flag, ok := tr.open[key]; ok {
		return flag
	}
	flag := defaultOpen
	tr.open[key] = &flag
	return &flag
}

// scrollState returns a row's scroll place, creating it on first use.
func (tr *transcript) scrollState(key string) *ui.ScrollState {
	if tr.scroll == nil {
		tr.scroll = map[string]*ui.ScrollState{}
	}
	if state, ok := tr.scroll[key]; ok {
		return state
	}
	state := &ui.ScrollState{}
	tr.scroll[key] = state
	return state
}

// syncHistoryFolding folds a turn's work when it stops running, unless the
// user opened it while the turn was still working. This mirrors the
// reference's auto-collapse at the end of a turn.
func (tr *transcript) syncHistoryFolding(entries []clientui.TranscriptEntry) {
	if tr.running == nil {
		tr.running = map[string]bool{}
	}
	for _, entry := range entries {
		if entry.Turn == nil {
			continue
		}
		turn := entry.Turn
		was := tr.running[turn.ID]
		tr.running[turn.ID] = turn.Running
		if !was || turn.Running || turn.Failed || turn.Interrupted || turn.User == nil {
			continue
		}
		if flag, ok := tr.open["history:"+turn.ID]; ok && *flag {
			*flag = false
		}
	}
}

// recompose lays the loaded pages in front of the live window.
func (tr *transcript) recompose() {
	entries := make([]clientui.TranscriptEntry, 0, len(tr.loaded)+len(tr.live))
	entries = append(entries, tr.loaded...)
	entries = append(entries, tr.live...)
	tr.entries = entries
}

// AtEnd reports whether the transcript shows the newest turn.
func (tr *transcript) AtEnd() bool { return tr.list.AtEnd() }

// JumpToEnd returns the transcript to the newest turn and resumes
// following it.
func (tr *transcript) JumpToEnd() { tr.list.ScrollToEnd() }

// loadEarlier prepends one page of older entries, anchored by the list's
// keys, until the loaded window's bound.
func (tr *transcript) loadEarlier() {
	if tr.earlier == nil || !tr.more {
		return
	}
	older, more := tr.earlier()
	if len(older) == 0 {
		tr.more = false
		return
	}
	room := maxTranscriptRows - len(tr.entries)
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

// containsEntry reports whether ids holds id, and where.
func containsEntry(ids []string, id string) (int, bool) {
	for i, candidate := range ids {
		if candidate == id {
			return i, true
		}
	}
	return -1, false
}

// view builds the transcript into c at the content column's measured width.
// The wide layout caps the reading column at the reference's 1152 and adds
// the query map once the column can hold it.
func (tr *transcript) view(c *ui.Context, width float32, copy func(*ui.Context, string, string), openAttachment func(string, clientui.TranscriptAttachment)) {
	wide := width >= clientui.TranscriptWideMin
	inset := clientui.TranscriptInset
	if wide {
		inset = clientui.TranscriptWideInset
	}
	turns := transcriptTurns(tr.entries)
	rail := wide && len(turns) >= 2
	opts := tr.options(c, copy, openAttachment)
	ui.Column(c).Grow(1).Fill().Children(func() {
		if tr.more && tr.earlier != nil {
			ui.Row(c).Justify(ui.Center).Padding(clientui.Space4, clientui.Space8).Children(func() {
				if ui.Button(c, msg(c, "transcript.loadEarlier", nil)).Clicked() {
					tr.loadEarlier()
				}
			})
		}
		content := ui.Row(c).Grow(1).FillWidth().MaxWidth(clientui.TranscriptMaxWidth).
			AlignSelf(ui.Center)
		content.Children(func() {
			if rail {
				active := tr.activeTurn(turns)
				clientui.TranscriptNavigator(c, turns, active, func(index int) {
					tr.jumpToTurn(index)
				}, opts)
			}
			ui.Column(c).Grow(1).FillHeight().Children(func() {
				tr.list.Key = func(i int) any { return tr.entries[i].ID }
				ui.List(c, &tr.list, len(tr.entries), func(i int) {
					entry := tr.entries[i]
					if entry.Turn != nil {
						clientui.TranscriptTurnView(c, entry.Turn, opts)
					} else if entry.Notice != nil {
						clientui.TranscriptNoticeView(c, entry.Notice, opts)
					}
				}).Grow(1).Padding(0, inset).Children(func() {
					if len(tr.entries) == 0 {
						clientui.TranscriptEmptyView(c)
					}
				})
				if !tr.list.AtEnd() {
					// The reference floats its scroll-to-latest control over
					// the transcript's bottom edge. It is an opaque input
					// surface, not a translucent hover layer: a 3-5% layer
					// over the page reads as no background at all.
					jump := ui.Row(c).Absolute().Bottom(clientui.Space16).FillWidth().
						Justify(ui.Center)
					jump.Children(func() {
						shadow := ui.RGBA(0, 0, 0, 0.12)
						if c.Theme().Dark {
							shadow = ui.RGBA(0, 0, 0, 0.45)
						}
						button := ui.ButtonBase(c.Key("jump-latest")).
							Width(clientui.ControlHeight).Height(clientui.ControlHeight).
							Radius(clientui.ControlHeight/2).Center().
							BorderWidth(1).BorderColor(c.Theme().Border).
							Shadow(0, 6, 16, 0, shadow).
							Label(msg(c, "transcript.jumpLatest", nil)).
							Tooltip(msg(c, "transcript.jumpLatest", nil))
						background := clientui.InputSurface(c.Theme())
						if button.Hovered() {
							background = clientui.InputSurfaceHover(c.Theme())
						}
						button.Background(button.AnimateColor("jump-latest-bg", background,
							ui.Animation{Duration: 120 * time.Millisecond, Ease: ui.EaseOut}))
						button.Children(func() {
							ui.Icon(c, icons.ArrowDown).FontSize(16).TextColor(c.Theme().Text)
						})
						if button.Clicked() {
							tr.list.ScrollToEnd()
						}
					})
				}
			})
		})
	})
}

// options is the shared transcript's per-frame state.
func (tr *transcript) options(c *ui.Context, copy func(*ui.Context, string, string), openAttachment func(string, clientui.TranscriptAttachment)) clientui.TranscriptOptions {
	md := clientui.TranscriptMarkdown(c)
	return clientui.TranscriptOptions{
		Density:  clientui.DensityCompact,
		Markdown: &md,
		Now:      time.Now(),
		Open:     tr.openState,
		Scroll:   tr.scrollState,
		Copied: func(id string) bool {
			return tr.copied != nil && tr.copied(id)
		},
		OnCopy: func(id, text string) {
			if copy != nil {
				copy(c, id, text)
			} else {
				c.WriteClipboard(text)
			}
		},
		OnOpenAttachment: openAttachment,
	}
}

// transcriptTurns lists the entries' turns for the query map.
func transcriptTurns(entries []clientui.TranscriptEntry) []*clientui.TranscriptTurn {
	turns := make([]*clientui.TranscriptTurn, 0, len(entries))
	for _, entry := range entries {
		if entry.Turn != nil {
			turns = append(turns, entry.Turn)
		}
	}
	return turns
}

// activeTurn finds the turn the viewport starts on, for the query map's
// selected mark.
func (tr *transcript) activeTurn(turns []*clientui.TranscriptTurn) int {
	first, _ := tr.list.Visible()
	if first < 0 || first >= len(tr.entries) {
		return -1
	}
	// Walk back to the turn that owns the first visible entry.
	active := -1
	for i := 0; i <= first && i < len(tr.entries); i++ {
		if tr.entries[i].Turn != nil {
			active++
		}
	}
	return active
}

// jumpToTurn scrolls the list to the index'th turn.
func (tr *transcript) jumpToTurn(index int) {
	turns := 0
	for i, entry := range tr.entries {
		if entry.Turn == nil {
			continue
		}
		if turns == index {
			tr.list.ScrollTo(i, ui.Start)
			return
		}
		turns++
	}
}
