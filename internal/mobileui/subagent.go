package mobileui

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The subagent session in the tablet's right panel: the desktop side
// pane's read-only child-session tab on the touch shell. One child at a
// time rides the panel as its own tab; opening it from the activity
// capsule focuses the child alongside the main session so both
// projections stay live. On a phone the capsule keeps navigating to the
// child session's page.

// mobilePanelTabSubagent names the panel's subagent tab.
const mobilePanelTabSubagent = "subagent"

// openPanelSubagent opens the panel's subagent tab for one child session:
// the tab rides until the child vanishes from the session list, and the
// child joins the focus set so its projection stays live.
func (m *Mobile) openPanelSubagent(childID, title string) {
	if childID == "" {
		return
	}
	m.mu.Lock()
	if m.subagentTitles == nil {
		m.subagentTitles = map[string]string{}
	}
	if strings.TrimSpace(title) != "" {
		m.subagentTitles[childID] = title
	}
	m.panelSubagent = childID
	m.panelTab = mobilePanelTabSubagent
	m.panelOpen = true
	m.mu.Unlock()
	m.updateSessionFocus()
}

// updateSessionFocus keeps the main session and the subagent tab's child
// session focused, so both projections stay live, the desktop's two-focus
// hold.
func (m *Mobile) updateSessionFocus() {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	var ids []clientcore.ID
	m.mu.Lock()
	if m.activeSessionID != "" {
		ids = append(ids, clientcore.ParseID(m.activeSessionID))
	}
	if m.panelOpen && m.panelTab == mobilePanelTabSubagent && m.panelSubagent != "" &&
		m.panelSubagent != m.activeSessionID {
		ids = append(ids, clientcore.ParseID(m.panelSubagent))
	}
	m.mu.Unlock()
	_ = server.SetFocus(ids)
}

// prunePanelSubagent closes the subagent tab's state when its child
// session no longer exists in the session list. It runs from the view so
// a deleted child closes its tab without a separate event path.
func (m *Mobile) prunePanelSubagent() {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	m.mu.Lock()
	child := m.panelSubagent
	if child == "" {
		m.mu.Unlock()
		return
	}
	known := false
	for _, summary := range server.Summaries() {
		if string(summary.ID) == child {
			known = true
			break
		}
	}
	if known {
		m.mu.Unlock()
		return
	}
	m.panelSubagent = ""
	delete(m.subagentTitles, child)
	if m.panelTab == mobilePanelTabSubagent {
		m.panelTab = mobilePanelTabFiles
	}
	m.mu.Unlock()
	m.updateSessionFocus()
}

// subagentTabTitle resolves the subagent tab's label: the child's current
// summary title, the title remembered when opened, then the generic noun.
func (m *Mobile) subagentTabTitle(c *ui.Context, childID string) string {
	server, _, ok := m.activeServer()
	if ok {
		for _, summary := range server.Summaries() {
			if string(summary.ID) == childID && strings.TrimSpace(summary.Title) != "" {
				return summary.Title
			}
		}
	}
	m.mu.Lock()
	title := m.subagentTitles[childID]
	m.mu.Unlock()
	if strings.TrimSpace(title) != "" {
		return title
	}
	return msg(c, "sidepane.subagent", nil)
}

// subagentPanelView renders the child session's read-only conversation in
// the panel: its live projection's transcript, with no composer or
// composer-owned actions.
func (m *Mobile) subagentPanelView(c *ui.Context) {
	t := c.Theme()
	server, _, ok := m.activeServer()
	m.mu.Lock()
	childID := m.panelSubagent
	m.mu.Unlock()
	if !ok || childID == "" {
		ui.Column(c.Key("subagent-pane-empty")).Grow(1).Justify(ui.Center).AlignItems(ui.Center).
			Children(func() {
				ui.Text(c, msg(c, "sidepane.subagentOpening", nil)).TextColor(t.TextMuted)
			})
		return
	}
	proj, ok := server.Session(clientcore.ParseID(childID))
	if !ok {
		ui.Column(c.Key("subagent-pane-empty")).Grow(1).Justify(ui.Center).AlignItems(ui.Center).
			Children(func() {
				ui.Text(c, msg(c, "sidepane.subagentOpening", nil)).TextColor(t.TextMuted)
			})
		return
	}
	if proj.Stale {
		ui.Column(c.Key("subagent-pane-stale")).Grow(1).Justify(ui.Center).AlignItems(ui.Center).
			Children(func() {
				ui.Text(c, msg(c, "transcript.stale", nil)).TextColor(t.TextMuted)
			})
		return
	}
	entries := transcriptEntries(&proj)
	if len(entries) == 0 {
		ui.Column(c.Key("subagent-pane-empty")).Grow(1).Justify(ui.Center).AlignItems(ui.Center).
			Children(func() {
				ui.Text(c, msg(c, "sidepane.subagentOpening", nil)).TextColor(t.TextMuted)
			})
		return
	}
	opts := m.transcriptOptions(c)
	ui.Column(c.Key("subagent-pane")).Grow(1).Children(func() {
		ui.Scroll(c).Grow(1).Children(func() {
			ui.Column(c).Gap(12).FillWidth().Children(func() {
				for _, entry := range entries {
					if entry.Turn != nil {
						clientui.TranscriptTurnView(c, entry.Turn, opts)
					} else if entry.Notice != nil {
						clientui.TranscriptNoticeView(c, entry.Notice, opts)
					}
				}
			})
		})
	})
}
