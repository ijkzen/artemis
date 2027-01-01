package mobileui

import (
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The mobile transcript is the desktop transcript's touch twin: the same
// shared turn rows over a virtualized list with stick-to-bottom, a
// jump-to-latest pill, anchored "load earlier" paging, and the query map
// at the wide layout's left. The shell owns the disclosure and copy state
// (m.open, m.scroll, m.running, m.copied); this file owns the paging and
// the list.

const (
	// mobileTranscriptPageRows is how many rows of the open session's
	// projection the transcript shows at once, the desktop page size.
	mobileTranscriptPageRows = 40
	// maxMobileTranscriptRows bounds the loaded window. Past the bound no
	// earlier page is offered: the loaded history stays bounded even when
	// a session is paged through for a long time.
	maxMobileTranscriptRows = 500
)

// mobileTranscriptPaging anchors the loaded window on the entries' stable
// IDs, the desktop transcriptPaging's twin: a rebuild re-anchors on the
// rows it kept, and a history rewrite restarts from the newest page.
type mobileTranscriptPaging struct {
	entries []clientui.TranscriptEntry
	liveAt  int
	pagedAt int
	// liveFrom and pagedFrom are the row IDs the window anchored on.
	liveFrom  string
	pagedFrom string
}

// mobileTranscript is the paged transcript: the composed view (the pages
// loaded earlier, then the projection's live window), the virtualized
// list's state, and the query map rail's scroll place.
type mobileTranscript struct {
	worktreeExpanded clientui.WorktreeMarkerExpansion
	list             ui.ListState
	// entries is the composed view: the pages loaded earlier, then the
	// projection's live window.
	entries []clientui.TranscriptEntry
	loaded  []clientui.TranscriptEntry
	live    []clientui.TranscriptEntry
	paging  mobileTranscriptPaging
	// earlier supplies the next page of older entries and whether more may
	// remain. Nil disables paging.
	earlier func() ([]clientui.TranscriptEntry, bool)
	// more reports that earlier pages may exist.
	more bool
	// railScroll is the query map rail's own scroll place.
	railScroll ui.ScrollState
}

// newMobileTranscript returns a transcript pinned to the bottom.
func newMobileTranscript() mobileTranscript {
	tr := mobileTranscript{}
	tr.list = ui.ListState{FollowEnd: true, FollowAnimation: &ui.Smooth}
	return tr
}

// transcriptEntries turns one projection into the shared transcript
// entries.
func transcriptEntries(proj *clientcore.SessionProjection) []clientui.TranscriptEntry {
	return clientui.BuildTranscript(proj)
}

// setEntries replaces the projection's live window, keeping the pages the
// user loaded earlier and the list's keyed place. fresh restarts the
// paging at the newest page.
func (tr *mobileTranscript) setEntries(entries []clientui.TranscriptEntry, fresh bool) {
	tr.paging.entries = entries
	open := func() []clientui.TranscriptEntry {
		tr.paging.liveAt = max(0, len(entries)-mobileTranscriptPageRows)
		tr.paging.pagedAt = tr.paging.liveAt
		tr.paging.liveFrom = rowIDAt(entries, tr.paging.liveAt)
		tr.paging.pagedFrom = tr.paging.liveFrom
		// More pages exist above the live window when the projection
		// carries older rows than the newest page.
		tr.more = tr.paging.pagedAt > 0
		return entries[tr.paging.liveAt:]
	}
	if fresh || len(entries) == 0 {
		tr.loaded = nil
		tr.live = open()
		tr.recompose()
		return
	}
	p := &tr.paging
	p.liveAt = indexOfRowID(entries, p.liveFrom)
	if p.liveAt < 0 {
		// The entry the live window anchored on is gone — a history rewrite
		// changed the transcript the user was paging. The stale pages go with
		// it: a fresh transcript opens the newest page again.
		earlier := tr.earlier
		*tr = newMobileTranscript()
		tr.earlier = earlier
		tr.paging.entries = entries
		tr.live = open()
		tr.recompose()
		return
	}
	p.pagedAt = indexOfRowID(entries, p.pagedFrom)
	if p.pagedAt < 0 {
		// The oldest loaded entry is gone — the client bound trimmed the
		// front. Walk down to the oldest loaded entry the projection still
		// holds; the dropped entries stay visible in their loaded pages.
		p.pagedAt = p.liveAt
		for i := p.liveAt - 1; i >= 0; i-- {
			if !tr.loadedHasRow(entries[i].ID) {
				break
			}
			p.pagedAt = i
		}
	}
	p.liveFrom = entries[p.liveAt].ID
	p.pagedFrom = entries[p.pagedAt].ID
	tr.live = entries[p.liveAt:]
	tr.recompose()
}

// loadedHasRow reports whether the loaded pages carry an entry ID.
func (tr *mobileTranscript) loadedHasRow(id string) bool {
	for _, entry := range tr.loaded {
		if entry.ID == id {
			return true
		}
	}
	return false
}

// recompose lays the loaded pages in front of the live window.
func (tr *mobileTranscript) recompose() {
	entries := make([]clientui.TranscriptEntry, 0, len(tr.loaded)+len(tr.live))
	entries = append(entries, tr.loaded...)
	entries = append(entries, tr.live...)
	tr.entries = entries
}

// loadEarlierPage is the transcript's earlier source: the next page of
// rows the open session's projection holds above the loaded pages, and
// whether still older rows remain after it. It runs on the UI thread.
func (m *Mobile) loadEarlierPage() ([]clientui.TranscriptEntry, bool) {
	p := &m.transcript.paging
	start := max(0, p.pagedAt-mobileTranscriptPageRows)
	page := p.entries[start:p.pagedAt]
	p.pagedAt = start
	p.pagedFrom = rowIDAt(p.entries, start)
	return page, p.pagedAt > 0
}

// hydrateDirectory merges every page the projection holds in front of the
// loaded window, as the reference's loadAllOlder does once the query map
// can show: the rail's directory then covers the whole history the client
// holds, and a jump reaches any turn.
func (tr *mobileTranscript) hydrateDirectory() {
	for tr.more && tr.earlier != nil {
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

// loadEarlier prepends one page of older entries, anchored by the list's
// keys, until the loaded window's bound.
func (tr *mobileTranscript) loadEarlier() {
	if tr.earlier == nil || !tr.more {
		return
	}
	older, more := tr.earlier()
	if len(older) == 0 {
		tr.more = false
		return
	}
	room := maxMobileTranscriptRows - len(tr.entries)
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
func indexOfRowID(entries []clientui.TranscriptEntry, id string) int {
	for i, entry := range entries {
		if entry.ID == id {
			return i
		}
	}
	return -1
}

// rowIDAt is the entry ID at an index, empty when the index is out of
// range.
func rowIDAt(entries []clientui.TranscriptEntry, i int) string {
	if i >= 0 && i < len(entries) {
		return entries[i].ID
	}
	return ""
}

// transcriptView builds the transcript into c: the anchored "load
// earlier" row, the query map rail at the wide layout's left, the
// virtualized turn list, and the jump-to-latest pill while scrolled away
// from the end. The reading column caps at the shared transcript width
// and centers on the tablet's wide content pane (LAY-01, TYP-05).
func (m *Mobile) transcriptView(c *ui.Context) {
	m.transcriptViewWith(c, &m.transcript)
}

// transcriptViewWith renders tr's entries: the leaving page's snapshot view
// passes its own mobileTranscript so two lists never share one ListState.
// designlint:allow raw-color: 黑 α 阴影效果层，非调色板 token；2026-12-23 确认
func (m *Mobile) transcriptViewWith(c *ui.Context, tr *mobileTranscript) {
	if len(tr.entries) == 0 {
		t := c.Theme()
		ui.Column(c.Key("transcript-empty")).Padding(clientui.Space24, clientui.Space8).
			Gap(clientui.Space4).Children(func() {
			ui.Text(c, msg(c, "transcript.empty.title", nil)).FontSize(22).FontWeight(600)
			ui.Text(c, msg(c, "transcript.empty.hint", nil)).TextColor(t.TextMuted).FontSize(13)
		})
		return
	}
	root := ui.Column(c.Key("transcript")).Grow(1).FillWidth()
	rootH := root.Bounds().H
	width := root.Bounds().W
	root.Children(func() {
		if tr.more && tr.earlier != nil {
			ui.Row(c).Justify(ui.Center).Padding(clientui.Space4, clientui.Space8).Children(func() {
				if ui.Button(c, msg(c, "transcript.loadEarlier", nil)).Clicked() {
					tr.loadEarlier()
				}
			})
		}
		wide := width >= clientui.TranscriptWideMin
		if wide {
			// The complete query directory, as the reference's
			// loadAllOlder hydrates once the rail can show.
			tr.hydrateDirectory()
		}
		opts := m.transcriptOptions(c)
		turns := transcriptTurns(tr.entries)
		if wide && len(turns) >= 2 {
			active := tr.activeTurn()
			clientui.TranscriptNavigator(c, turns, active, rootH, &tr.railScroll, func(index int) {
				tr.jumpToTurn(index)
			}, opts)
		}
		content := ui.Row(c).Grow(1).FillWidth().MaxWidth(clientui.TranscriptMaxWidth).
			AlignSelf(ui.Center)
		content.Children(func() {
			ui.Column(c).Grow(1).FillHeight().Children(func() {
				tr.list.Key = func(i int) any { return tr.entries[i].ID }
				list := ui.List(c.Key("transcript-list"), &tr.list, len(tr.entries), func(i int) {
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
				// Both callers (sessionPageView, sessionSnapshotView) already
				// inset this list by Space16, matching the composer's outer
				// inset; adding TranscriptInset here would double it to 32.
				// MyGo's scrollbar is an overlay inside the box edge, so on
				// a 16-inset list it paints over the content's right edge;
				// hide the indicator while keeping touch/wheel scrolling.
				list.Grow(1).Scrollbars(false)
				if !tr.list.AtEnd() {
					// The reference floats its scroll-to-latest control
					// over the transcript's bottom edge (TR-06, TR-11).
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
}

// transcriptOptions is the shared transcript's state on touch: actions
// always visible, disclosures kept on the shell.
func (m *Mobile) transcriptOptions(c *ui.Context) clientui.TranscriptOptions {
	md := clientui.TranscriptMarkdown(c)
	// TYP-06: the touch layout's conversation body reads at 16.
	md.Theme.FontSize = 16 * clientui.TextScale(c)
	return clientui.TranscriptOptions{
		Density:       clientui.DensityComfortable,
		BodySize:      16,
		Markdown:      &md,
		Now:           time.Now(),
		ActionsAlways: true,
		Open: func(key string, defaultOpen bool) *bool {
			return m.openFlag(key, defaultOpen)
		},
		Scroll:           m.scrollState,
		Copied:           func(id string) bool { return m.copied[id] },
		OnCopy:           func(id, text string) { m.copyTranscript(c, id, text) },
		OnOpenAttachment: m.openTranscriptAttachment,
		Images:           m.imageStore(),
		OnOpenImage:      m.openTranscriptImages,
		OnOpenFile:       m.openWorkspaceFilePreview,
	}
}

// transcriptTurns lists the entries' turns for the query map: the user's
// queries. A turn that opens the session without a prompt (a subagent
// result or a background notice) is no query; the reference's directory
// only marks realUser rows.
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
func (tr *mobileTranscript) activeTurn() int {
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

// jumpToTurn scrolls the list to the index'th turn, its top at the
// viewport's. MyGo's List has no smooth scroll of its own, so both the
// mounted and the unmounted land the closest way it does scroll: straight
// there.
func (tr *mobileTranscript) jumpToTurn(index int) {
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

// openFlag returns a disclosure flag, creating it with defaultOpen on
// first use. It lives on the shell, so a streaming rebuild keeps what the
// user opened.
func (m *Mobile) openFlag(key string, defaultOpen bool) *bool {
	if m.open == nil {
		m.open = map[string]*bool{}
	}
	if flag, ok := m.open[key]; ok {
		return flag
	}
	flag := defaultOpen
	m.open[key] = &flag
	return &flag
}

// scrollState returns a transcript row's scroll place, creating it on
// first use. It lives on the shell, so a streaming rebuild keeps the
// place the bottom-following kept.
func (m *Mobile) scrollState(key string) *ui.ScrollState {
	if m.scroll == nil {
		m.scroll = map[string]*ui.ScrollState{}
	}
	if state, ok := m.scroll[key]; ok {
		return state
	}
	state := &ui.ScrollState{}
	m.scroll[key] = state
	return state
}

// syncHistoryFolding folds a turn's work when it finishes normally, leaving
// forced-open turns (failed, interrupted, or no trailing reply) to the view's
// locked-open rule.
func (m *Mobile) syncHistoryFolding(entries []clientui.TranscriptEntry) {
	if m.running == nil {
		m.running = map[string]bool{}
	}
	for _, entry := range entries {
		if entry.Turn == nil {
			continue
		}
		turn := entry.Turn
		was := m.running[turn.ID]
		m.running[turn.ID] = turn.Running
		if !was || turn.Running || turn.Failed || turn.Interrupted || turn.User == nil || turn.Text == nil {
			continue
		}
		if flag, ok := m.open["history:"+turn.ID]; ok {
			*flag = false
		}
	}
}

// transcriptCopyNotice is how long a copied row shows its confirmation.
const transcriptCopyNotice = 2 * time.Second

// copyTranscript writes one row's text and confirms it on that row's copy
// button.
func (m *Mobile) copyTranscript(c *ui.Context, id, text string) {
	c.WriteClipboardThen(text, func(err error) {
		m.onMain(func() {
			if err != nil {
				return
			}
			if m.copied == nil {
				m.copied = map[string]bool{}
			}
			m.copied[id] = true
			m.copySeq++
			seq := m.copySeq
			time.AfterFunc(transcriptCopyNotice, func() {
				m.onMain(func() {
					if m.copySeq == seq {
						m.copied = nil
					}
				})
			})
		})
	})
}
