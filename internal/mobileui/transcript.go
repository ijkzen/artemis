package mobileui

import (
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The mobile transcript shares the desktop's model and rows: ZCode's
// conversation folds a turn's work under one header, and the phone adapts
// it with touch-visible actions instead of hover.

// transcriptEntries turns one projection into the shared transcript
// entries.
func transcriptEntries(proj *clientcore.SessionProjection) []clientui.TranscriptEntry {
	return clientui.BuildTranscript(proj)
}

// transcriptView builds the transcript into c: the entries' turns and
// notices, oldest first, with the streaming reply's live text.
func (m *Mobile) transcriptView(c *ui.Context) {
	entries := m.transcript.entries
	if len(entries) == 0 {
		t := c.Theme()
		ui.Column(c.Key("transcript-empty")).Padding(clientui.Space24, clientui.Space8).
			Gap(clientui.Space4).Children(func() {
			ui.Text(c, msg(c, "transcript.empty.title", nil)).FontSize(22).FontWeight(600)
			ui.Text(c, msg(c, "transcript.empty.hint", nil)).TextColor(t.TextMuted).FontSize(13)
		})
		return
	}
	// The reading column caps at the shared transcript's width and centers
	// on the tablet's wide content pane (LAY-01, TYP-05).
	ui.Column(c.Key("transcript")).FillWidth().MaxWidth(clientui.TranscriptMaxWidth).
		AlignSelf(ui.Center).Children(func() {
		opts := m.transcriptOptions(c)
		for _, entry := range entries {
			if entry.Turn != nil {
				clientui.TranscriptTurnView(c, entry.Turn, opts)
			} else if entry.Notice != nil {
				clientui.TranscriptNoticeView(c, entry.Notice, opts)
			}
		}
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

// scrollState returns a transcript row's scroll place, creating it on first
// use. It lives on the shell, so a streaming rebuild keeps the place the
// bottom-following kept.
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

// syncHistoryFolding folds a turn's work when it stops running, unless the
// user opened it while the turn was still working.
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
		if !was || turn.Running || turn.Failed || turn.Interrupted || turn.User == nil {
			continue
		}
		if flag, ok := m.open["history:"+turn.ID]; ok && *flag {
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
