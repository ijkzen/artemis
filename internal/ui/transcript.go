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
	worktreeExpanded clientui.WorktreeMarkerExpansion
	list             ui.ListState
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

	// railScroll is the query map rail's own scroll place: the rail keeps
	// the active mark in view within its capped height.
	railScroll ui.ScrollState
	// inset is the message column's horizontal padding this frame: 16, or
	// the reference's rail-driven 48 while the query map shows. The
	// composer shares it, as the reference's --conversation-inset does.
	inset float32
	// keyPrefix distinguishes a side pane subagent transcript's stateful
	// keys from the main transcript's in the same window.
	keyPrefix string
	// onOpenFile opens a tool summary's filename in a file preview tab;
	// nil leaves filenames static. Set by the shell before view.
	onOpenFile func(string)
	// images and onOpenImage back Markdown and attachment image thumbnails.
	images      *clientui.ImageStore
	onOpenImage func([]clientui.TranscriptImage, int)
}

// viewKey names one stateful transcript element, prefixed for a secondary
// transcript such as a subagent side tab.
func (tr *transcript) viewKey(name string) string { return tr.keyPrefix + name }

// newTranscript returns a transcript pinned to the bottom.
func newTranscript() *transcript {
	tr := &transcript{}
	tr.list = ui.ListState{FollowEnd: true, FollowAnimation: &ui.Smooth}
	tr.inset = clientui.TranscriptInset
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
	tr.inset = clientui.TranscriptInset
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

// syncHistoryFolding folds a turn's work when it finishes normally, leaving
// forced-open turns (failed, interrupted, or no trailing reply) to the view's
// locked-open rule and leaving a manual open made after completion alone.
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
		if !was || turn.Running || turn.Failed || turn.Interrupted || turn.User == nil || turn.Text == nil {
			continue
		}
		if flag, ok := tr.open["history:"+turn.ID]; ok {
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
// As in the reference's .v4-conversation-inset, the horizontal gutter sits
// outside the centered max-w-6xl (1152) reading column — 16 normally, 48 while
// the query map floats over the root's left edge (at least two turns and the
// 800 wide breakpoint) so the rail's hit zone never covers the text. The
// message column therefore spans min(width - 2*inset, 1152), the exact width
// and center the composer below takes.
// designlint:allow raw-color: 黑 α 阴影效果层，非调色板 token；2026-12-23 确认
func (tr *transcript) view(c *ui.Context, width float32, copy func(*ui.Context, string, string), openAttachment func(string, clientui.TranscriptAttachment)) {
	wide := width >= clientui.TranscriptWideMin
	if wide {
		// The complete query directory, as the reference's loadAllOlder
		// hydrates once the rail can show: a jump then reaches any turn the
		// client holds, not just the loaded pages.
		tr.hydrateDirectory()
	}
	turns := transcriptTurns(tr.entries)
	rail := wide && len(turns) >= 2
	inset := clientui.TranscriptInset
	if rail {
		// The reference widens --conversation-inset to 48 while the query
		// map shows (ConversationTimeline's min-[800px] rule), and the
		// composer shares it below.
		inset = clientui.TranscriptRailInset
	}
	tr.inset = inset
	opts := tr.options(c, copy, openAttachment)
	root := ui.Column(c).Grow(1).Fill()
	rootH := root.Bounds().H
	root.Children(func() {
		if tr.more && tr.earlier != nil {
			ui.Row(c).Justify(ui.Center).Padding(clientui.Space4, clientui.Space8).Children(func() {
				if ui.Button(c, msg(c, "transcript.loadEarlier", nil)).Clicked() {
					tr.loadEarlier()
				}
			})
		}
		if rail {
			active := tr.activeTurn(turns)
			clientui.TranscriptNavigator(c, turns, active, rootH, &tr.railScroll, func(index int) {
				tr.jumpToTurn(index)
			}, opts)
		}
		// .v4-conversation-inset owns the horizontal gutter OUTSIDE the
		// max-w-6xl column, so the column's width is min(W - 2*inset, 1152)
		// and the message rows (whose desktop inline padding is 0) share
		// their exact left/right edges with the composer below.
		gutter := ui.Column(c).Grow(1).FillWidth().Padding(0, inset)
		gutter.Children(func() {
			content := ui.Row(c).Grow(1).FillWidth().MaxWidth(clientui.TranscriptMaxWidth).
				AlignSelf(ui.Center)
			content.Children(func() {
				ui.Column(c).Grow(1).FillHeight().Children(func() {
					tr.list.Key = func(i int) any { return tr.entries[i].ID }
					list := ui.List(c.Key(tr.viewKey("transcript-list")), &tr.list, len(tr.entries), func(i int) {
						entry := tr.entries[i]
						if entry.Turn != nil {
							clientui.TranscriptTurnView(c, entry.Turn, opts)
						} else if entry.Notice != nil {
							clientui.TranscriptNoticeView(c, entry.Notice, opts)
						} else if entry.Worktree != nil {
							wm := entry.Worktree
							clientui.WorktreeMarkerView(c, clientui.WorktreeMarkerViewOptions{
								ID: wm.ID, Path: wm.Path, SHA: wm.SHA, Ref: wm.Ref, Output: wm.Output,
								Expanded: tr.worktreeExpanded.IsExpanded(entry.Worktree.ID),
								OnToggle: func() { tr.worktreeExpanded.Toggle(entry.Worktree.ID) },
							})
						}
					})
					// MOT-01 keeps motion on opacity and transform: an
					// animated padding relayouts the whole list every frame,
					// and the cached row layouts then disagree about the
					// column's width — the overflow the expanded tool cards
					// showed. The inset lands in one frame. MyGo's scrollbar
					// is an overlay inside the list's box edge, so hide its
					// indicator while keeping wheel/keyboard scrolling.
					list.Grow(1).Scrollbars(false).
						Children(func() {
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
							button := ui.ButtonBase(c.Key(tr.viewKey("jump-latest"))).
								Width(clientui.ControlHeight).Height(clientui.ControlHeight).
								Radius(clientui.ControlHeight/2).Center().
								BorderWidth(1).BorderColor(c.Theme().Border).
								Shadow(0, 6, 16, 0, shadow).
								Label(msg(c, "transcript.jumpLatest", nil))
							clientui.Tooltip(c, button, msg(c, "transcript.jumpLatest", nil))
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
		Images:           tr.images,
		OnOpenImage:      tr.onOpenImage,
		OnOpenFile:       tr.onOpenFile,
	}
}

// transcriptTurns lists the entries' turns for the query map.
// transcriptTurns lists the turns the query map marks: the user's queries.
// A turn that opens the session without a prompt (a subagent result or a
// background notice) is no query; the reference's directory only marks
// realUser rows.
func transcriptTurns(entries []clientui.TranscriptEntry) []*clientui.TranscriptTurn {
	turns := make([]*clientui.TranscriptTurn, 0, len(entries))
	for _, entry := range entries {
		if entry.Turn != nil && entry.Turn.User != nil {
			turns = append(turns, entry.Turn)
		}
	}
	return turns
}

// activeTurn finds the turn the viewport starts on, for the query map's
// selected mark: the query the first visible entry belongs to.
func (tr *transcript) activeTurn(turns []*clientui.TranscriptTurn) int {
	first, _ := tr.list.Visible()
	if first < 0 || first >= len(tr.entries) {
		return -1
	}
	// Walk back to the query that owns the first visible entry, counting
	// the same turns the rail marks.
	active := -1
	for i := 0; i <= first && i < len(tr.entries); i++ {
		if entry := tr.entries[i]; entry.Turn != nil && entry.Turn.User != nil {
			active++
		}
	}
	return active
}

// hydrateDirectory merges every page the projection holds in front of the
// loaded window, as the reference's loadAllOlder does once the query map
// can show: the rail's directory then covers the whole history the client
// holds, and a jump reaches any turn. The pages are slices of the
// projection the shell already laid out, so this aliases memory the frame
// already holds; maxTranscriptRows keeps bounding the manual pager.
func (tr *transcript) hydrateDirectory() {
	if !tr.more || tr.earlier == nil {
		return
	}
	for tr.more {
		older, more := tr.earlier()
		if len(older) == 0 {
			tr.more = false
			break
		}
		tr.loaded = append(older, tr.loaded...)
		tr.more = more
	}
	tr.recompose()
}

// jumpToTurn scrolls the list to the index'th turn, its top at the
// viewport's. The reference glides to a query the timeline already shows
// and mounts an unmounted one straight there; MyGo's List has no smooth
// scroll of its own (its ListState scrolls by rows at once, an element's
// reveal glide does not move a List, and a tracked scroll write during
// the build is reset), so both land the closest way it does scroll:
// straight there.
func (tr *transcript) jumpToTurn(index int) {
	turns := 0
	for i, entry := range tr.entries {
		if entry.Turn == nil || entry.Turn.User == nil {
			continue
		}
		if turns == index {
			tr.list.ScrollTo(i, ui.Start)
			return
		}
		turns++
	}
}
