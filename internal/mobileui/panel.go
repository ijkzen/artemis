package mobileui

import (
	"path"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The context panel: one tabbed surface, two placements. On a phone it opens
// as a bottom sheet; on a tablet it is the resizable right pane. Both use the
// same per-workspace open-tab set and active tab, kept in memory like the
// desktop side pane, and default to the single launcher ("new tab") tab.

const (
	mobilePanelTabReview   = "review"
	mobilePanelTabFiles    = "files"
	mobilePanelTabKanban   = "kanban"
	mobilePanelTabLauncher = "launcher"
	panelPrefsSettle       = 500 * time.Millisecond
	// mobilePanelRecentLimit is ZCode's RECENT_CLOSED_SIDE_PANE_TAB_LIMIT
	// (same 8-cap desktop history rule).
	mobilePanelRecentLimit = 8
)

// mobileClosedPanelTab is one restorable closed panel tab remembered in
// memory for the overview's Recently closed group.
type mobileClosedPanelTab struct {
	kind     string
	closedAt int64
}

func (m *Mobile) defaultPanelWidth() float32 {
	return rightPanelWidth
}

// togglePanelLauncher flips the context panel from the session header.
// Opening lands on the launcher ("new tab") tab with its Files and Review
// entries rather than jumping straight into Review, matching the desktop
// header's panel toggle opening onto a new tab.
func (m *Mobile) togglePanelLauncher() {
	m.mu.Lock()
	open := m.panelOpen
	m.mu.Unlock()
	if open {
		m.mu.Lock()
		m.panelOpen = false
		m.storePanelTabsLocked()
		m.mu.Unlock()
		m.updateSessionFocus()
		return
	}
	m.openMobilePanelTab(mobilePanelTabLauncher)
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
	m.notePanelTabOpenedLocked(tab)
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
		tabs = []string{mobilePanelTabLauncher}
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
	wsKey := m.panelWorkspaceKey
	m.rememberClosedPanelTabLocked(kind)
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
	if kind == mobilePanelTabKanban {
		m.resetKanbanSubViewLocked(wsKey)
	}
	m.storePanelTabsLocked()
	m.mu.Unlock()
	if strings.HasPrefix(kind, "att:") {
		m.removeUnusedAttachmentTabState(kind)
	}
	if rel, ok := clientui.WorkspaceFileTabPath(kind); ok {
		m.mu.Lock()
		delete(m.panelWFiles, mobileWorkspaceFileKey(wsKey, rel))
		for k, entry := range m.panelWFiles {
			if entry != nil && entry.kind == kind {
				delete(m.panelWFiles, k)
			}
		}
		m.mu.Unlock()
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
		OnEscape: func() bool {
			// Kanban sub-views (forms, search, delete confirmations) are in-tab
			// steps rather than stacked sheets: Escape steps back one level and
			// keeps the panel sheet open. Runs before taking m.mu because the
			// helper locks m.mu itself.
			if m.kanbanStepBackForEscape() {
				c.Invalidate()
				return true
			}
			// On a phone the Files tab is a narrow single-pane stack: step back
			// from an open preview to its tree before dismissing the sheet.
			m.mu.Lock()
			defer m.mu.Unlock()
			p := m.filesPanel
			if m.panelTab != mobilePanelTabFiles || p == nil || p.viewer == nil || p.navOpen {
				return false
			}
			p.navOpen = true
			c.Invalidate()
			return true
		},
	}, func() {
		ui.Column(c).Padding(4, 8, 24, 8).Gap(8).FillWidth().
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
	m.panelTabStrip(c, width)
	ui.Column(c.Key("panel-body")).Grow(1).MinHeight(0).FillWidth().Padding(4, 0, 0, 0).Children(func() {
		m.panelTabBody(c, width)
	})
}

// notePanelTabOpenedLocked stamps a tab kind's openedAt for the overview's
// relative-time column. Caller holds m.mu.
func (m *Mobile) notePanelTabOpenedLocked(kind string) {
	ws := m.panelWorkspaceKey
	if ws == "" {
		return
	}
	if m.panelOpenedAt == nil {
		m.panelOpenedAt = map[string]map[string]int64{}
	}
	if m.panelOpenedAt[ws] == nil {
		m.panelOpenedAt[ws] = map[string]int64{}
	}
	m.panelOpenedAt[ws][kind] = time.Now().UnixMilli()
}

// rememberClosedPanelTabLocked records a restorable closed tab in the
// workspace's recent-closed list (same rules as desktop: launcher and
// attachment kinds excluded, deduped to front, capped at 8). Caller holds m.mu.
func (m *Mobile) rememberClosedPanelTabLocked(kind string) {
	if kind == mobilePanelTabLauncher || strings.HasPrefix(kind, "att:") {
		return
	}
	ws := m.panelWorkspaceKey
	if ws == "" {
		return
	}
	if m.panelRecentClosedTabs == nil {
		m.panelRecentClosedTabs = map[string][]mobileClosedPanelTab{}
	}
	list := m.panelRecentClosedTabs[ws]
	out := make([]mobileClosedPanelTab, 0, len(list)+1)
	out = append(out, mobileClosedPanelTab{kind: kind, closedAt: time.Now().UnixMilli()})
	for _, entry := range list {
		if entry.kind != kind {
			out = append(out, entry)
		}
	}
	if len(out) > mobilePanelRecentLimit {
		out = out[:mobilePanelRecentLimit]
	}
	m.panelRecentClosedTabs[ws] = out
}

// panelTabStrip renders the shared clientui.PaneStrip in its
// DensityComfortable touch adaptation: desktop's 48 band, overview slot +
// popover, left-aligned 14px icon tabs sharing room from 156 down to 60
// before sideways scroll, inline "+" moving to the right group on overflow,
// Zai selected/hover fills, and 28 visual pills inside 44-DIP touch boxes so
// every control clears the mobile 44-DIP audit floor. Both placements (phone
// sheet and tablet right pane) use this strip.
func (m *Mobile) panelTabStrip(c *ui.Context, width float32) {
	m.mu.Lock()
	kinds := append([]string(nil), m.panelTabs...)
	activeKind := m.panelTab
	m.mu.Unlock()

	tabs := make([]clientui.PaneTab, 0, len(kinds))
	activeIdx := 0
	for i, kind := range kinds {
		if kind == activeKind {
			activeIdx = i
		}
		tabs = append(tabs, clientui.PaneTab{
			Key:       kind,
			ButtonKey: "pt-select-" + kind,
			Icon:      mobilePanelTabIcon(kind),
			Title:     m.panelTabTitle(c, kind),
		})
	}

	// width is 0 from the phone sheet (full window width minus the sheet
	// body's 8+8 horizontal padding) and the split panel width from the
	// tablet (whose container has a 1px left border). Measure the wrapper
	// once laid out and use the exact fallback on the very first pass.
	fallbackW := width - 1
	if width <= 0 {
		winW, _ := c.Size()
		fallbackW = winW - 16
	}
	// The phone's modal sheet closes by drag, outside tap, or back gesture,
	// so only the tablet's persistent right pane carries the trailing toggle.
	var toggle *clientui.PaneToggle
	if width > 0 {
		toggle = &clientui.PaneToggle{
			ButtonKey: "panel-close",
			Icon:      icons.PanelRight,
			Label:     msg(c, "mobile.closePanel", nil),
			OnToggle: func() {
				m.mu.Lock()
				m.panelOpen = false
				m.mu.Unlock()
				m.updateSessionFocus()
			},
		}
	}
	wrap := ui.Column(c.Key("panel-tabs")).FillWidth()
	wrap.Children(func() {
		stripW := wrap.Bounds().W
		if stripW <= 0 {
			stripW = fallbackW
		}
		clientui.PaneStrip(c, stripW, tabs, activeIdx, clientui.PaneStripOptions{
			OnActivate: m.activateMobilePanelTab,
			OnClose:    m.closeMobilePanelTab,
			OnAdd: func() {
				m.openMobilePanelTab(mobilePanelTabLauncher)
			},
			Toggle:     toggle,
			PlusPinned: &m.panelPlusPinned,
			Overview:   m.panelOverviewOptions(c, tabs, activeIdx),
			Density:    clientui.DensityComfortable,
		})
	})
}

func mobilePanelTabIcon(kind string) *ui.SVG {
	if _, ok := mobileTabSubagentChild(kind); ok {
		return icons.Bot
	}
	switch kind {
	case mobilePanelTabFiles:
		return icons.FolderOpen
	case mobilePanelTabReview:
		return icons.FileDiff
	case mobilePanelTabKanban:
		return icons.SquareKanban
	case mobilePanelTabLauncher:
		return icons.File
	default:
		return icons.FileText
	}
}

func mobilePanelTypeLabel(c *ui.Context, kind string) string {
	if _, ok := clientui.WorkspaceFileTabPath(kind); ok {
		return msg(c, "sidepane.file", nil)
	}
	if strings.HasPrefix(kind, "att:") {
		return msg(c, "sidepane.attachment", nil)
	}
	if _, ok := mobileTabSubagentChild(kind); ok {
		return msg(c, "sidepane.subagent", nil)
	}
	switch kind {
	case mobilePanelTabFiles:
		return msg(c, "sidepane.files", nil)
	case mobilePanelTabReview:
		return msg(c, "sidepane.review", nil)
	case mobilePanelTabKanban:
		return msg(c, "sidepane.kanban", nil)
	default:
		return msg(c, "sidepane.newTab", nil)
	}
}

func (m *Mobile) panelOverviewOptions(c *ui.Context, tabs []clientui.PaneTab, activeIdx int) *clientui.PaneOverviewOptions {
	now := time.Now().UnixMilli()
	m.mu.Lock()
	ws := m.panelWorkspaceKey
	if m.panelOpenedAt == nil {
		m.panelOpenedAt = map[string]map[string]int64{}
	}
	if m.panelOpenedAt[ws] == nil {
		m.panelOpenedAt[ws] = map[string]int64{}
	}
	openedAt := make(map[string]int64, len(tabs))
	for _, tab := range tabs {
		at := m.panelOpenedAt[ws][tab.Key]
		if at <= 0 {
			at = now
			m.panelOpenedAt[ws][tab.Key] = at
		}
		openedAt[tab.Key] = at
	}
	recent := append([]mobileClosedPanelTab(nil), m.panelRecentClosedTabs[ws]...)
	m.mu.Unlock()

	openItems := make([]clientui.PaneOverviewItem, 0, len(tabs))
	for i, tab := range tabs {
		openItems = append(openItems, clientui.PaneOverviewItem{
			Key:       tab.Key,
			Icon:      tab.Icon,
			Title:     tab.Title,
			TypeLabel: mobilePanelTypeLabel(c, tab.Key),
			TimeLabel: relativeTime(c, openedAt[tab.Key]),
			Active:    i == activeIdx,
		})
	}
	recentItems := make([]clientui.PaneOverviewItem, 0, len(recent))
	for _, entry := range recent {
		recentItems = append(recentItems, clientui.PaneOverviewItem{
			Key:       entry.kind,
			Icon:      mobilePanelTabIcon(entry.kind),
			Title:     m.closedPanelTabTitle(c, entry.kind),
			TypeLabel: mobilePanelTypeLabel(c, entry.kind),
			TimeLabel: relativeTime(c, entry.closedAt),
		})
	}

	return &clientui.PaneOverviewOptions{
		Open:         &m.panelOverviewOpen,
		Query:        &m.panelOverviewQuery,
		FocusQuery:   &m.panelOverviewFocus,
		Tabs:         openItems,
		RecentClosed: recentItems,
		OnActivate: func(key string) {
			m.mu.Lock()
			idx := -1
			for i, kind := range m.panelTabs {
				if kind == key {
					idx = i
					break
				}
			}
			m.mu.Unlock()
			if idx >= 0 {
				m.activateMobilePanelTab(idx)
			}
		},
		OnClose: func(key string) {
			m.mu.Lock()
			idx := -1
			for i, kind := range m.panelTabs {
				if kind == key {
					idx = i
					break
				}
			}
			m.mu.Unlock()
			if idx >= 0 {
				m.closeMobilePanelTab(idx)
			}
		},
		OnReopen: func(key string) {
			m.mu.Lock()
			list := m.panelRecentClosedTabs[ws]
			kept := make([]mobileClosedPanelTab, 0, len(list))
			for _, entry := range list {
				if entry.kind != key {
					kept = append(kept, entry)
				}
			}
			m.panelRecentClosedTabs[ws] = kept
			m.mu.Unlock()
			m.openMobilePanelTab(key)
		},
	}
}

func (m *Mobile) closedPanelTabTitle(c *ui.Context, kind string) string {
	if rel, ok := clientui.WorkspaceFileTabPath(kind); ok {
		return path.Base(rel)
	}
	if childID, ok := mobileTabSubagentChild(kind); ok {
		return m.subagentTabTitle(c, childID)
	}
	switch kind {
	case mobilePanelTabFiles:
		return msg(c, "sidepane.files", nil)
	case mobilePanelTabReview:
		return msg(c, "sidepane.review", nil)
	case mobilePanelTabKanban:
		return msg(c, "sidepane.kanban", nil)
	default:
		return msg(c, "sidepane.newTab", nil)
	}
}

func (m *Mobile) panelTabTitle(c *ui.Context, kind string) string {
	if rel, ok := clientui.WorkspaceFileTabPath(kind); ok {
		return path.Base(rel)
	}
	switch kind {
	case mobilePanelTabReview:
		return msg(c, "sidepane.review", nil)
	case mobilePanelTabFiles:
		return msg(c, "sidepane.files", nil)
	case mobilePanelTabKanban:
		return msg(c, "sidepane.kanban", nil)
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
	case mobilePanelTabKanban:
		m.kanbanPanelBody(c, width)
	case mobilePanelTabLauncher, "":
		m.panelLauncherView(c)
	default:
		if _, ok := clientui.WorkspaceFileTabPath(tab); ok {
			m.workspaceFilePanelView(c, tab)
			return
		}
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
	server, _, serverOK := m.activeServer()
	if serverOK && m.kanbanLauncherEnabled(server, m.panelWorkspace()) {
		items = append(items, launcherItem{mobilePanelTabKanban, msg(c, "sidepane.kanban", nil), icons.SquareKanban})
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
