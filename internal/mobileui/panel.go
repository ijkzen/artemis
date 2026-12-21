package mobileui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The context panel: one tabbed surface, two placements. On a phone it
// opens as a bottom sheet from the session header; on a tablet the
// collapsible right panel shows it directly. Its tabs carry the desktop
// side pane's session tools: the review (the session's changes and diffs)
// and the files tree.

// The panel's tab kinds.
const (
	mobilePanelTabReview = "review"
	mobilePanelTabFiles  = "files"
)

// togglePanelTab opens the panel on one tab, or closes it when that tab
// already shows — the phone sheet and the tablet panel share the behavior.
func (m *Mobile) togglePanelTab(tab string) {
	m.mu.Lock()
	if m.panelOpen && m.panelTab == tab {
		m.panelOpen = false
	} else {
		m.panelTab = tab
		m.panelOpen = true
	}
	m.mu.Unlock()
	m.updateSessionFocus()
}

// openPanelTab opens the panel on one tab: the session row's view-files
// action and the header's review action land here without flipping the
// open state closed.
func (m *Mobile) openPanelTab(tab string) {
	m.mu.Lock()
	m.panelTab = tab
	m.panelOpen = true
	m.mu.Unlock()
}

// panelSheet is the phone's panel sheet: the shared bottom sheet, which a
// drag, a tap outside or back closes.
func (m *Mobile) panelSheet(c *ui.Context) {
	clientui.MobileSheet(c, &m.panelOpen, clientui.MobileSheetOptions{
		Detents: []float32{0.92},
		Label:   msg(c, "mobile.panel.title", nil),
	}, func() {
		// Grow carries the sheet's bounded height into the pane: a
		// percent-height child would measure against the body's unresolved
		// content height and stay unbounded, leaving the tab body's Scroll
		// at full content height (an unbounded tree cannot scroll).
		ui.Column(c).Padding(4, 16, 24, 16).Gap(8).FillWidth().
			Grow(1).Basis(0).MinHeight(0).Children(func() {
			m.panelTabs(c)
			m.panelTabBody(c, 0)
		})
	})
}

// panelView is the tablet right panel's content: the tab strip and the
// active tab's body at the panel width.
func (m *Mobile) panelView(c *ui.Context, width float32) {
	ui.Column(c.Key("right-panel")).Width(rightPanelWidth).FillHeight().Padding(8, 12).Gap(8).
		Label(msg(c, "shell.contextPanel", nil)).
		BorderWidth(0, 0, 0, 1).BorderColor(c.Theme().Border).
		Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, msg(c, "mobile.panel.title", nil)).Bold()
				ui.Spacer(c)
				if ui.Button(c, "").Label(msg(c, "mobile.closePanel", nil)).Height(44).Width(44).Children(func() {
					ui.Icon(c, icons.Close)
				}).Clicked() {
					m.mu.Lock()
					m.panelOpen = false
					m.mu.Unlock()
					m.updateSessionFocus()
				}
			})
			m.panelTabs(c)
			m.panelTabBody(c, width)
		})
}

// panelTabs is the strip switching the panel's tabs: the review, the
// files, and the subagent child while one is open. The shown tab reads
// through its pressed surface, one selected-state signal (COL-07).
func (m *Mobile) panelTabs(c *ui.Context) {
	m.mu.Lock()
	active := m.panelTab
	if active == "" {
		active = mobilePanelTabFiles
	}
	subagent := m.panelSubagent
	m.mu.Unlock()
	tabs := []struct {
		key   string
		label string
	}{
		{mobilePanelTabReview, msg(c, "sidepane.review", nil)},
		{mobilePanelTabFiles, msg(c, "sidepane.files", nil)},
	}
	if subagent != "" {
		tabs = append(tabs, struct {
			key   string
			label string
		}{mobilePanelTabSubagent, m.subagentTabTitle(c, subagent)})
	}
	ui.Row(c.Key("panel-tabs")).Gap(4).FillWidth().Children(func() {
		t := c.Theme()
		for _, tab := range tabs {
			tab := tab
			row := ui.ButtonBase(c.Key("panel-tab-"+tab.key)).AlignItems(ui.Center).
				Gap(8).Radius(8).MinHeight(44).Padding(8, 12).
				Label(tab.label).Role(ui.RoleButton)
			switch {
			case active == tab.key:
				row.Background(t.SurfacePressed)
			case row.Pressed():
				row.Background(t.SurfacePressed)
			case row.Hovered():
				row.Background(t.SurfaceHover)
			}
			row.Children(func() {
				ui.Text(c, tab.label).FontSize(14 * clientui.TextScale(c)).SingleLine()
			})
			if row.Clicked() {
				m.mu.Lock()
				m.panelTab = tab.key
				m.mu.Unlock()
			}
		}
	})
}

// panelTabBody renders the active tab's content. The width is the tablet
// panel's width, zero on the phone sheet, where the sheet measures its
// own.
func (m *Mobile) panelTabBody(c *ui.Context, width float32) {
	m.mu.Lock()
	tab := m.panelTab
	m.mu.Unlock()
	switch tab {
	case mobilePanelTabReview:
		m.reviewTabView(c)
	case mobilePanelTabSubagent:
		m.subagentPanelView(c)
	default:
		m.filesTabView(c, width)
	}
}

// panelWorkspace resolves the workspace the review and files tabs read: the
// open session's, else the draft's, the way the desktop pane resolves it.
func (m *Mobile) panelWorkspace() string {
	if _, proj, ok := m.activeSession(); ok {
		return string(proj.Session.WorkspaceID)
	}
	if top, active := m.draftActive(); active {
		return string(top.workspace)
	}
	return ""
}
