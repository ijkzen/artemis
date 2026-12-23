package mobileui

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

// Subagent sessions live in the panel as read-only tabs keyed by child
// session ID, reused when opened again and kept alongside one another in the
// per-workspace tab set. The active child joins the focus set alongside the
// main session so its projection stays live.

const (
	mobilePanelTabSubagent  = "subagent"
	mobileSubagentTabPrefix = "subagent:"
)

func mobileSubagentTabKind(childID string) string {
	return mobileSubagentTabPrefix + childID
}

func mobileTabSubagentChild(kind string) (string, bool) {
	if !strings.HasPrefix(kind, mobileSubagentTabPrefix) {
		return "", false
	}
	child := strings.TrimPrefix(kind, mobileSubagentTabPrefix)
	return child, child != ""
}

func (m *Mobile) openPanelSubagent(childID, title string) {
	if childID == "" {
		return
	}
	m.subagentTitleRemember(childID, title)
	m.openMobilePanelTab(mobileSubagentTabKind(childID))
}

func (m *Mobile) subagentTitleRemember(childID, title string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.subagentTitles == nil {
		m.subagentTitles = map[string]string{}
	}
	if strings.TrimSpace(title) != "" {
		m.subagentTitles[childID] = title
	}
}

// updateSessionFocus keeps the main session and the active subagent tab's
// child session focused so both projections stay live.
func (m *Mobile) updateSessionFocus() {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	m.mu.Lock()
	var ids []clientcore.ID
	if m.activeSessionID != "" {
		ids = append(ids, clientcore.ParseID(m.activeSessionID))
	}
	if m.panelOpen {
		if child, isSub := mobileTabSubagentChild(m.panelTab); isSub && child != m.activeSessionID {
			ids = append(ids, clientcore.ParseID(child))
		}
	}
	m.mu.Unlock()
	_ = server.SetFocus(ids)
}

// prunePanelSubagent closes subagent tabs whose child session no longer
// exists once the server's session list is live, across the current and
// remembered per-workspace tab sets.
func (m *Mobile) prunePanelSubagent() {
	server, _, ok := m.activeServer()
	if !ok || server.State() != clientkit.StateLive {
		return
	}
	known := map[string]bool{}
	for _, summary := range server.Summaries() {
		known[string(summary.ID)] = true
	}
	changed := false
	filter := func(tabs []string) ([]string, bool) {
		out := tabs[:0]
		dropped := false
		for _, kind := range tabs {
			if child, isSub := mobileTabSubagentChild(kind); isSub && !known[child] {
				dropped = true
				continue
			}
			out = append(out, kind)
		}
		return out, dropped
	}
	m.mu.Lock()
	for ws, tabs := range m.panelTabsByWS {
		if next, dropped := filter(append([]string(nil), tabs...)); dropped {
			m.panelTabsByWS[ws] = next
			if m.panelWorkspaceKey == ws {
				m.panelTabs = append([]string(nil), next...)
			}
			changed = true
		}
	}
	if next, dropped := filter(append([]string(nil), m.panelTabs...)); dropped {
		m.panelTabs = next
		changed = true
	}
	if changed {
		valid := false
		for _, kind := range m.panelTabs {
			if kind == m.panelTab {
				valid = true
				break
			}
		}
		if !valid {
			if len(m.panelTabs) == 0 {
				m.panelTabs = []string{mobilePanelTabLauncher}
				m.panelTab = mobilePanelTabLauncher
			} else {
				m.panelTab = m.panelTabs[0]
			}
		}
		m.storePanelTabsLocked()
	}
	m.mu.Unlock()
	if changed {
		m.updateSessionFocus()
	}
}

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

// subagentPanelView renders one child session's read-only conversation in
// the panel with its own scroll place and disclosures.
func (m *Mobile) subagentPanelView(c *ui.Context, childID string) {
	t := c.Theme()
	server, _, ok := m.activeServer()
	if !ok || childID == "" {
		ui.Column(c.Key("subagent-pane-empty")).Grow(1).Justify(ui.Center).AlignItems(ui.Center).Children(func() {
			ui.Text(c, msg(c, "sidepane.subagentOpening", nil)).TextColor(t.TextMuted)
		})
		return
	}
	proj, ok := server.Session(clientcore.ParseID(childID))
	if !ok {
		ui.Column(c.Key("subagent-pane-empty")).Grow(1).Justify(ui.Center).AlignItems(ui.Center).Children(func() {
			ui.Text(c, msg(c, "sidepane.subagentOpening", nil)).TextColor(t.TextMuted)
		})
		return
	}
	if proj.Stale {
		ui.Column(c.Key("subagent-pane-stale")).Grow(1).Justify(ui.Center).AlignItems(ui.Center).Children(func() {
			ui.Text(c, msg(c, "transcript.stale", nil)).TextColor(t.TextMuted)
		})
		return
	}
	entries := transcriptEntries(&proj)
	if len(entries) == 0 {
		ui.Column(c.Key("subagent-pane-empty")).Grow(1).Justify(ui.Center).AlignItems(ui.Center).Children(func() {
			ui.Text(c, msg(c, "sidepane.subagentOpening", nil)).TextColor(t.TextMuted)
		})
		return
	}
	opts := m.transcriptOptions(c)
	ui.Column(c.Key("subagent-pane-" + childID)).Grow(1).MinHeight(0).FillWidth().Children(func() {
		ui.Scroll(c.Key("subagent-scroll-" + childID)).Grow(1).FillWidth().Children(func() {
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
