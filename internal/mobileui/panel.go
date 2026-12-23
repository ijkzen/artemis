package mobileui

import (
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The context panel: one tabbed surface, two placements. On a phone it opens
// as a bottom sheet; on a tablet it is the resizable right pane. Both use the
// same per-workspace open-tab set and active tab, kept in memory like the
// desktop side pane, and the same launcher when all tabs are closed.

const (
	mobilePanelTabReview   = "review"
	mobilePanelTabFiles    = "files"
	mobilePanelTabLauncher = "launcher"
	panelPrefsSettle       = 500 * time.Millisecond
)

func (m *Mobile) defaultPanelWidth() float32 {
	return rightPanelWidth
}

// togglePanelTab opens the panel on one tab, or closes it when that tab is
// already active and shown.
func (m *Mobile) togglePanelTab(tab string) {
	m.mu.Lock()
	open := m.panelOpen && m.panelTab == tab
	if open {
		m.panelOpen = false
		m.storePanelTabsLocked()
	}
	m.mu.Unlock()
	if open {
		m.updateSessionFocus()
		return
	}
	m.openMobilePanelTab(tab)
}

func (m *Mobile) openPanelTab(tab string) {
	m.openMobilePanelTab(tab)
}

// openMobilePanelTab adds (or focuses) kind in the current workspace's tab
// set and shows the panel on it.
func (m *Mobile) openMobilePanelTab(tab string) {
	if tab == "" {
		tab = mobilePanelTabFiles
	}
	m.syncMobilePanelWorkspace()
	ws := m.panelWorkspace()
	m.mu.Lock()
	if m.panelTabsByWS == nil {
		m.panelTabsByWS = map[string][]string{}
	}
	if m.panelTabByWS == nil {
		m.panelTabByWS = map[string]string{}
	}
	m.panelOpen = true
	found := false
	for _, kind := range m.panelTabs {
		if kind == tab {
			found = true
			break
		}
	}
	if !found {
		m.panelTabs = append(m.panelTabs, tab)
	}
	m.panelTab = tab
	// Bind the open to the tab's own workspace before storing, so the next
	// frame's workspace sync keeps this tab instead of restoring an older
	// workspace's remembered active tab.
	m.panelWorkspaceKey = ws
	m.storePanelTabsLocked()
	m.mu.Unlock()
	m.updateSessionFocus()
}

// storePanelTabsLocked mirrors the current tab slice and active key into
// the per-workspace maps. Caller holds m.mu.
func (m *Mobile) storePanelTabsLocked() {
	if m.panelWorkspaceKey == "" {
		return
	}
	if m.panelTabsByWS == nil {
		m.panelTabsByWS = map[string][]string{}
	}
	if m.panelTabByWS == nil {
		m.panelTabByWS = map[string]string{}
	}
	m.panelTabsByWS[m.panelWorkspaceKey] = append([]string(nil), m.panelTabs...)
	m.panelTabByWS[m.panelWorkspaceKey] = m.panelTab
}

// syncMobilePanelWorkspace swaps the tab set when the panel's workspace
// changes, saving the old workspace's tabs and restoring the new one's.
func (m *Mobile) syncMobilePanelWorkspace() {
	ws := m.panelWorkspace()
	m.mu.Lock()
	defer m.mu.Unlock()
	if ws == m.panelWorkspaceKey {
		return
	}
	m.storePanelTabsLocked()
	m.panelWorkspaceKey = ws
	tabs, saved := m.panelTabsByWS[ws]
	if !saved || tabs == nil {
		tabs = []string{mobilePanelTabReview, mobilePanelTabFiles}
	}
	m.panelTabs = append([]string(nil), tabs...)
	active := m.panelTabByWS[ws]
	valid := false
	for _, kind := range m.panelTabs {
		if kind == active {
			valid = true
			break
		}
	}
	if !valid {
		if len(m.panelTabs) > 0 {
			active = m.panelTabs[0]
		} else {
			m.panelTabs = []string{mobilePanelTabLauncher}
			active = mobilePanelTabLauncher
		}
	}
	m.panelTab = active
	m.storePanelTabsLocked()
}

func (m *Mobile) activateMobilePanelTab(index int) {
	m.mu.Lock()
	if index < 0 || index >= len(m.panelTabs) {
		m.mu.Unlock()
		return
	}
	m.panelTab = m.panelTabs[index]
	m.storePanelTabsLocked()
	m.mu.Unlock()
	m.updateSessionFocus()
}

func (m *Mobile) closeMobilePanelTab(index int) {
	m.mu.Lock()
	if index < 0 || index >= len(m.panelTabs) {
		m.mu.Unlock()
		return
	}
	kind := m.panelTabs[index]
	if kind == mobilePanelTabLauncher && len(m.panelTabs) == 1 {
		m.panelTabs = nil
		m.panelTab = ""
		m.panelOpen = false
		m.storePanelTabsLocked()
		if m.panelTabsByWS != nil {
			m.panelTabsByWS[m.panelWorkspaceKey] = nil
		}
		m.mu.Unlock()
		m.updateSessionFocus()
		return
	}
	m.panelTabs = append(append([]string(nil), m.panelTabs[:index]...), m.panelTabs[index+1:]...)
	switch {
	case len(m.panelTabs) == 0:
		m.panelTabs = []string{mobilePanelTabLauncher}
		m.panelTab = mobilePanelTabLauncher
	default:
		activeFound := false
		for _, t := range m.panelTabs {
			if t == m.panelTab {
				activeFound = true
				break
			}
		}
		if !activeFound || m.panelTab == "" {
			if index >= len(m.panelTabs) {
				m.panelTab = m.panelTabs[len(m.panelTabs)-1]
			} else {
				m.panelTab = m.panelTabs[index]
			}
		}
	}
	m.storePanelTabsLocked()
	m.mu.Unlock()
	if strings.HasPrefix(kind, "att:") {
		m.removeUnusedAttachmentTabState(kind)
	}
	m.updateSessionFocus()
}

func (m *Mobile) removeUnusedAttachmentTabState(kind string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, tab := range m.panelTabs {
		if tab == kind {
			return
		}
	}
	for _, tabs := range m.panelTabsByWS {
		for _, tab := range tabs {
			if tab == kind {
				return
			}
		}
	}
	delete(m.panelAtts, kind)
}

// panelSheet is the phone's panel sheet: the shared bottom sheet, which a
// drag, a tap outside or back closes. Tab state survives closing the sheet.
func (m *Mobile) panelSheet(c *ui.Context) {
	clientui.MobileSheet(c, &m.panelOpen, clientui.MobileSheetOptions{
		Detents: []float32{0.92},
		Label:   msg(c, "mobile.panel.title", nil),
	}, func() {
		ui.Column(c).Padding(4, 16, 24, 16).Gap(8).FillWidth().
			Grow(1).Basis(0).MinHeight(0).Children(func() {
			m.panelInner(c, 0)
		})
	})
}

// panelView is the tablet right pane's content. SplitPercent owns its width.
func (m *Mobile) panelView(c *ui.Context, width float32) {
	ui.Column(c.Key("right-panel")).FillWidth().FillHeight().BorderWidth(0, 0, 0, 1).
		BorderColor(c.Theme().Border).Label(msg(c, "shell.contextPanel", nil)).Children(func() {
		m.panelInner(c, width)
	})
}

func (m *Mobile) panelInner(c *ui.Context, width float32) {
	m.panelTabStrip(c)
	ui.Column(c.Key("panel-body")).Grow(1).MinHeight(0).FillWidth().Padding(4, 0, 0, 0).Children(func() {
		m.panelTabBody(c, width)
	})
}

// panelTabStrip renders the touch 44-DIP tab strip: horizontally scrollable
// tabs with close actions, then the add-tab and close-panel buttons.
func (m *Mobile) panelTabStrip(c *ui.Context) {
	t := c.Theme()
	m.mu.Lock()
	tabs := append([]string(nil), m.panelTabs...)
	active := m.panelTab
	m.mu.Unlock()

	ui.Row(c.Key("panel-tabs")).MinHeight(48).FillWidth().Gap(4).AlignItems(ui.Center).
		BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
		ui.ScrollHorizontal(c).Grow(1).Children(func() {
			ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
				for i, kind := range tabs {
					i, kind := i, kind
					title := m.panelTabTitle(c, kind)
					ui.Row(c.Key("pt-row-" + kind)).AlignItems(ui.Center).Gap(4).Radius(8).Children(func() {
						button := ui.ButtonBase(c.Key("pt-select-"+kind)).Height(44).MinWidth(64).Shrink(0).
							Padding(0, 8).Radius(8).AlignItems(ui.Center).Gap(4).Label(title)
						if kind == active {
							button.Background(t.SurfacePressed)
						}
						button.Children(func() {
							ui.Text(c, title).FontSize(14).TextColor(t.Text).SingleLine()
						})
						if button.Clicked() {
							m.activateMobilePanelTab(i)
						}
						closeLabel := msg(c, "sidepane.closeTab", map[string]any{"title": title})
						closeBtn := ui.ButtonBase(c.Key("pt-close-" + kind)).Width(44).Height(44).Shrink(0).
							Center().Label(closeLabel)
						closeBtn.Children(func() {
							ui.Icon(c, icons.Close).FontSize(14).TextColor(t.TextMuted)
						})
						if closeBtn.Clicked() {
							m.closeMobilePanelTab(i)
						}
					})
				}
			})
		})
		addLabel := msg(c, "sidepane.addTab", nil)
		if clientui.QuietIcon(c, "panel-add-tab", addLabel, addLabel, icons.Plus,
			clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
			m.openMobilePanelTab(mobilePanelTabLauncher)
		}
		closePanel := msg(c, "mobile.closePanel", nil)
		if clientui.QuietIcon(c, "panel-close", closePanel, closePanel, icons.PanelRight,
			clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
			m.mu.Lock()
			m.panelOpen = false
			m.mu.Unlock()
			m.updateSessionFocus()
		}
	})
}

func (m *Mobile) panelTabTitle(c *ui.Context, kind string) string {
	switch kind {
	case mobilePanelTabReview:
		return msg(c, "sidepane.review", nil)
	case mobilePanelTabFiles:
		return msg(c, "sidepane.files", nil)
	case mobilePanelTabLauncher:
		return msg(c, "sidepane.newTab", nil)
	}
	if childID, ok := mobileTabSubagentChild(kind); ok {
		return m.subagentTabTitle(c, childID)
	}
	m.mu.Lock()
	att := m.panelAtts[kind]
	m.mu.Unlock()
	if att != nil && att.ref.name != "" {
		return att.ref.name
	}
	return msg(c, "sidepane.attachment", nil)
}

func (m *Mobile) panelTabBody(c *ui.Context, width float32) {
	m.mu.Lock()
	tab := m.panelTab
	m.mu.Unlock()
	switch tab {
	case mobilePanelTabReview:
		ui.Column(c).Grow(1).MinHeight(0).FillWidth().Padding(4, 0, 0, 0).Children(func() {
			m.reviewTabView(c)
		})
	case mobilePanelTabFiles:
		ui.Column(c).Grow(1).MinHeight(0).FillWidth().Children(func() {
			m.filesTabView(c, width)
		})
	case mobilePanelTabLauncher, "":
		m.panelLauncherView(c)
	default:
		if childID, ok := mobileTabSubagentChild(tab); ok {
			m.subagentPanelView(c, childID)
			return
		}
		if strings.HasPrefix(tab, "att:") {
			m.attachmentPanelView(c, tab)
			return
		}
		m.panelLauncherView(c)
	}
}

func (m *Mobile) panelLauncherView(c *ui.Context) {
	t := c.Theme()
	type launcherItem struct {
		key   string
		label string
		icon  *ui.SVG
	}
	items := []launcherItem{
		{mobilePanelTabFiles, msg(c, "sidepane.files", nil), icons.FolderOpen},
	}
	if _, _, ok := m.activeSession(); ok {
		items = append(items, launcherItem{mobilePanelTabReview, msg(c, "sidepane.review", nil), icons.FileDiff})
	}
	ui.Column(c).FillWidth().Gap(8).Padding(4, 8).Children(func() {
		ui.Text(c, msg(c, "sidepane.open", nil)).FontSize(13).TextColor(t.TextMuted)
		for _, item := range items {
			item := item
			row := ui.ButtonBase(c.Key("panel-launch-"+item.key)).FillWidth().Height(44).Shrink(0).
				Padding(4, 8).Radius(8).AlignItems(ui.Center).Gap(8).Label(item.label)
			row.Children(func() {
				ui.Icon(c, item.icon).FontSize(16).TextColor(t.TextMuted)
				ui.Text(c, item.label).FontSize(14).TextColor(t.Text)
			})
			if row.Clicked() {
				m.openMobilePanelTab(item.key)
			}
		}
	})
}

// persistMobilePanelWidth saves a dragged panel width after it settles.
func (m *Mobile) persistMobilePanelWidth(c *ui.Context) {
	now := c.Now()
	if m.panelWidth != m.panelWidthShown {
		m.panelWidthShown = m.panelWidth
		m.panelWidthAt = now
		c.After(panelPrefsSettle)
		return
	}
	m.mu.Lock()
	stored := m.prefs.PanelWidth
	m.mu.Unlock()
	if m.panelWidth == stored || now.Sub(m.panelWidthAt) < panelPrefsSettle {
		return
	}
	m.mu.Lock()
	prefs := m.prefs
	prefs.PanelWidth = m.panelWidth
	m.prefs = prefs
	m.mu.Unlock()
	go savePrefs(m.prefsPath, prefs)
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
	if top := m.topRoute(); top.workspace != "" {
		return string(top.workspace)
	}
	return ""
}
