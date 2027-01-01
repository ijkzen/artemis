package ui

import (
	"context"
	"errors"
	"path"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The side pane: the shell side of the ZCode-style tabbed panel. The
// shared widgets live in internal/clientui; this file owns the pane's
// placement, its per-workspace tabs in memory, the review tab's fetch,
// and the resizable split the pane lives in.

// The pane's tab kinds.
const (
	paneTabLauncher = "launcher"
	paneTabFiles    = "files"
	paneTabReview   = "review"
	paneTabKanban   = "kanban"
)

const (
	// panePercentDefault/Min/Max bound the pane's saved width, a
	// percentage of the body. The split's SplitLimits keeps the DIPs
	// honest; the band only clamps what a preference file may restore.
	panePercentDefault = clientui.PaneDefaultPercent
	panePercentMin     = float32(10)
	panePercentMax     = float32(90)
	// panePrefsSettle is the drag's quiet period before the width saves.
	panePrefsSettle = 500 * time.Millisecond
	// paneOuterInset is the side pane card's outer gutter on top, right and
	// bottom (ZCode's h-1 top strip, pr-1 and pb-1 on #content); the left
	// gutter is the 4-DIP split gap (ZCode's w-1 resize handle).
	paneOuterInset = clientui.Space4
	// paneCardBorder is the card's hairline border on each side.
	paneCardBorder = clientui.Hairline
	// paneRecentClosedLimit is ZCode's RECENT_CLOSED_SIDE_PANE_TAB_LIMIT
	// (useAppPanels.ts:188).
	paneRecentClosedLimit = 8
)

// paneClosedPaneTab is one restorable closed tab remembered in memory for
// the overview's "Recently closed tabs" group. It mirrors ZCode's
// rememberClosedSidePaneTabs: newest first, deduped by tab kind, capped.
type paneClosedPaneTab struct {
	kind     string
	closedAt int64
}

// paneAnimation is the pane's open and close motion, the reference's
// 200 ms ease-out on the width.
const paneAnimation = 200 * time.Millisecond

// reviewState is one session's review fetch, guarded by mu.
type reviewState struct {
	loading  bool
	fetched  bool
	notGit   bool
	scope    string
	errText  string
	files    []clientui.SessionChangeFile
	expanded map[string]bool
}

// syncPane keeps the pane's tabs in step with its workspace: the open
// session's, the draft's, or the project the sidebar picked. A workspace
// change swaps the tab set from the per-workspace memory, the way the
// reference keeps them alive per workspace and forgets them on a restart.
func (d *Desktop) syncPane() {
	workspace := d.paneWorkspaceID()
	d.mu.Lock()
	if d.paneWorkspace == workspace {
		d.mu.Unlock()
		return
	}
	if d.paneWorkspace != "" {
		d.paneTabsByWS[d.paneWorkspace] = d.paneTabs
		d.paneActiveByWS[d.paneWorkspace] = d.paneActive
	}
	d.paneWorkspace = workspace
	d.paneTabs = append([]string(nil), d.paneTabsByWS[workspace]...)
	d.paneActive = d.paneActiveByWS[workspace]
	if d.paneActive >= len(d.paneTabs) {
		d.paneActive = 0
	}
	d.mu.Unlock()
	// The active subagent tab's child follows the workspace swap.
	d.updateSessionFocus()
}

// paneWorkspaceID resolves the pane's workspace the Files tab's state
// resolves its own: the open session's, the draft's, or the project the
// sidebar picked.
func (d *Desktop) paneWorkspaceID() string {
	workspace := ""
	if _, proj, ok := d.activeSession(); ok {
		workspace = string(proj.Session.WorkspaceID)
	} else if d.draftWorkspace != "" {
		workspace = d.draftWorkspace
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.panelWorkspace != "" {
		workspace = d.panelWorkspace
	}
	return workspace
}

// paneOpenNow reads the open flag under the lock, for the toggles and the
// fraction target.
func (d *Desktop) paneOpenNow() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.paneOpen
}

// paneFractionTarget is the animated share the pane tends to: its saved
// percentage while open, zero while closed.
func (d *Desktop) paneFractionTarget() float32 {
	if !d.paneOpenNow() {
		return 0
	}
	if d.panePercent <= 0 {
		return panePercentDefault
	}
	return d.panePercent
}

// togglePane flips the pane's open flag. Opening with no tabs for the
// workspace starts the launcher tab, as the reference's empty open does.
// View callbacks and the menu land here; the caller that runs outside the
// view loop — the menu — asks for the repaint itself.
func (d *Desktop) togglePane() {
	d.mu.Lock()
	d.paneOpen = !d.paneOpen
	if d.paneOpen && len(d.paneTabs) == 0 {
		d.paneTabs = []string{paneTabLauncher}
		d.paneActive = 0
		d.notePaneOpenedLocked(d.paneWorkspace, paneTabLauncher)
	}
	d.mu.Unlock()
	d.updateSessionFocus()
}

// notePaneOpenedLocked stamps a newly created tab kind's openedAt for the
// overview's relative-time column. Caller holds d.mu.
func (d *Desktop) notePaneOpenedLocked(workspace, kind string) {
	if workspace == "" {
		return
	}
	if d.paneOpenedAt == nil {
		d.paneOpenedAt = map[string]map[string]int64{}
	}
	if d.paneOpenedAt[workspace] == nil {
		d.paneOpenedAt[workspace] = map[string]int64{}
	}
	d.paneOpenedAt[workspace][kind] = time.Now().UnixMilli()
}

// rememberClosedPaneTabLocked prepends a restorable closed tab to the
// workspace's recent list (ZCode useAppPanels.ts:1922-1939): launcher
// tabs ("new-tab") and attachment previews (whose session payload was
// dropped on close) are excluded, duplicates move to the front, and the
// list caps at 8. Caller holds d.mu.
func (d *Desktop) rememberClosedPaneTabLocked(kind string) {
	if kind == paneTabLauncher {
		return
	}
	if _, isAttachment := paneTabAttachmentKey(kind); isAttachment {
		return
	}
	if d.recentClosedPaneTabs == nil {
		d.recentClosedPaneTabs = map[string][]paneClosedPaneTab{}
	}
	ws := d.paneWorkspace
	list := d.recentClosedPaneTabs[ws]
	out := make([]paneClosedPaneTab, 0, len(list)+1)
	out = append(out, paneClosedPaneTab{kind: kind, closedAt: time.Now().UnixMilli()})
	for _, entry := range list {
		if entry.kind != kind {
			out = append(out, entry)
		}
	}
	if len(out) > paneRecentClosedLimit {
		out = out[:paneRecentClosedLimit]
	}
	d.recentClosedPaneTabs[ws] = out
}

// openPaneWith opens the pane on one tab kind, adding the tab when the
// workspace does not carry it yet. The pane's tab state lives under mu,
// so a menu callback and a view click may both land here. The session
// check runs before the lock: activeSession takes the lock itself.
func (d *Desktop) openPaneWith(kind string) {
	if kind == paneTabReview {
		// A review tab needs a session; a workspace without one opens the
		// launcher's files entry instead.
		if _, _, ok := d.activeSession(); !ok {
			kind = paneTabFiles
		}
	}
	d.mu.Lock()
	d.paneOpen = true
	found := -1
	for i, tab := range d.paneTabs {
		if tab == kind {
			found = i
			break
		}
	}
	if found >= 0 {
		d.paneActive = found
	} else {
		d.paneTabs = append(d.paneTabs, kind)
		d.paneActive = len(d.paneTabs) - 1
		d.notePaneOpenedLocked(d.paneWorkspace, kind)
	}
	d.mu.Unlock()
	d.updateSessionFocus()
}

// openPaneFiles opens the pane on the Files tab: the project sidebar's
// show-files action.
func (d *Desktop) openPaneFiles(workspace string) {
	if workspace == "" {
		return
	}
	d.mu.Lock()
	d.panelWorkspace = workspace
	d.mu.Unlock()
	d.openPaneWith(paneTabFiles)
}

// activatePaneTab selects the tab at an index.
func (d *Desktop) activatePaneTab(index int) {
	d.mu.Lock()
	if index < 0 || index >= len(d.paneTabs) {
		d.mu.Unlock()
		return
	}
	d.paneActive = index
	d.mu.Unlock()
	d.updateSessionFocus()
}

// closePaneTab removes the tab at an index and keeps a sensible active:
// the removed tab's successor moves into its place, and the last tab's
// close reopens the launcher so the pane is never bare. An attachment
// preview's fetch state goes with its tab.
func (d *Desktop) closePaneTab(index int) {
	d.mu.Lock()
	if index < 0 || index >= len(d.paneTabs) {
		d.mu.Unlock()
		return
	}
	kind := d.paneTabs[index]
	closedChild, closedSubagent := paneTabSubagentChild(kind)
	if key, ok := paneTabAttachmentKey(kind); ok {
		d.closeTextPane(key)
	}
	if rel, ok := clientui.WorkspaceFileTabPath(kind); ok {
		delete(d.paneFiles, workspaceFileStateKey(d.paneWorkspace, rel))
		for k, entry := range d.paneFiles {
			if entry != nil && entry.kind == kind {
				delete(d.paneFiles, k)
			}
		}
	}
	d.rememberClosedPaneTabLocked(kind)
	d.paneTabs = append(d.paneTabs[:index], d.paneTabs[index+1:]...)
	switch {
	case len(d.paneTabs) == 0:
		if kind == paneTabLauncher {
			// Even the launcher is gone: the pane closes.
			d.paneOpen = false
			d.mu.Unlock()
			d.updateSessionFocus()
			return
		}
		d.paneTabs = []string{paneTabLauncher}
		d.paneActive = 0
	case index < d.paneActive:
		d.paneActive--
	case index == d.paneActive:
		if d.paneActive >= len(d.paneTabs) {
			d.paneActive = len(d.paneTabs) - 1
		}
	}
	d.mu.Unlock()
	if closedSubagent && closedChild != "" && d.paneTranscripts != nil {
		if _, stillOpen := d.subagentTabOpen(closedChild); !stillOpen {
			delete(d.paneTranscripts, closedChild)
		}
	}
	d.updateSessionFocus()
}

// subagentTabOpen reports whether another workspace's pane still carries a
// subagent tab for childID.
func (d *Desktop) subagentTabOpen(childID string) (string, bool) {
	kind := paneSubagentTabKind(childID)
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, tab := range d.paneTabs {
		if tab == kind {
			return childID, true
		}
	}
	for _, tabs := range d.paneTabsByWS {
		for _, tab := range tabs {
			if tab == kind {
				return childID, true
			}
		}
	}
	return childID, false
}

// paneTabAttachmentKey reports whether a pane tab kind is an attachment
// preview tab, whose entry carries the attachment's key after the prefix.
func paneTabAttachmentKey(kind string) (string, bool) {
	if strings.HasPrefix(kind, "att:") {
		return kind, true
	}
	return "", false
}

// paneActiveKind names the active tab's kind, "" when none. syncPanel
// reads it to start the files root's fetch.
func (d *Desktop) paneActiveKind() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.paneActive < 0 || d.paneActive >= len(d.paneTabs) {
		return ""
	}
	return d.paneTabs[d.paneActive]
}

// splitPane lays the content column beside the pane: the resizable split
// at rest, sized by the saved percentage, and a clipped slot at its share
// of the body while the pane opens or closes. The slot measures the pane
// at its final width, so the animation grows the pane without resizing
// the shell's rows frame by frame. fraction is the animated share the
// view's shell row drives.
func (d *Desktop) splitPane(c *ui.Context, fraction float32, content func()) {
	open := d.paneOpenNow()
	// Once the live split is mounted for an open pane, keep it mounted until
	// the pane closes. While open, paneFractionTarget animates toward
	// panePercent, so a drag that widens the pane makes panePercent jump ahead
	// of the animated fraction; testing fraction >= panePercent-0.5 again on
	// every frame swapped SplitPercent out for pane-slot on the first drag
	// frame, canceling the pointer press and losing the rest of the drag.
	if !open {
		d.paneSplitMounted = false
	}
	if open && (d.paneSplitMounted || fraction >= d.panePercent-0.5) {
		d.paneSplitMounted = true
		ui.SplitPercent(c, &d.panePercent, content, func() {
			d.paneOuter(c, 0)
		}).
			SplitSecond().
			// SplitGap leaves a 4-DIP gutter with no drawn divider line, so
			// the card's own rounded border stands alone (SplitGap docs).
			SplitGap(paneOuterInset).
			SplitLimits(ui.SplitLimits{
				FirstMin: clientui.PaneContentMinWidth,
				// The outer wrapper keeps 4 DIP on its right, so the visible
				// card still has at least PaneMinWidth inside the 240 floor.
				SecondMin: clientui.PaneMinWidth + paneOuterInset,
			}).
			SplitReset(panePercentDefault).
			Grow(1).FillHeight()
		d.persistPanePercent(c)
		return
	}
	if fraction <= 0 {
		content()
		return
	}
	// The open or close animation: a 4-DIP gutter separates the slot from
	// the content column, and paneOuter lays out the same rounded card.
	ui.Row(c.Key("pane-row")).Grow(1).FillHeight().Gap(paneOuterInset).Children(func() {
		content()
		width := d.contentWidth * fraction / 100
		slot := ui.Column(c.Key("pane-slot")).Width(width).FillHeight().Clip()
		slot.Children(func() {
			if width <= 0 {
				return
			}
			d.paneOuter(c, width)
		})
	})
}

// paneOuter builds the floating side pane card: ZCode's rounded, bordered
// bg-background frame inside outer gutters (4 on top/right/bottom and the
// 4-DIP split gap on its left). It passes the card's exact inner content
// width down to paneInner so the strip's tab math matches its render box.
func (d *Desktop) paneOuter(c *ui.Context, knownSlotW float32) {
	t := c.Theme()
	outer := ui.Column(c.Key("side-pane-outer")).FillWidth().FillHeight().
		Padding(paneOuterInset, paneOuterInset, paneOuterInset, 0)
	outer.Children(func() {
		slotW := knownSlotW
		if slotW <= 0 {
			slotW = outer.Bounds().W
		}
		if slotW <= 0 {
			slotW = clientui.PaneMinWidth + paneOuterInset
		}
		cardOuterW := slotW - paneOuterInset
		innerW := cardOuterW - 2*paneCardBorder
		card := ui.Column(c.Key("side-pane")).FillWidth().FillHeight().
			Radius(terminalPanelRadius()).Background(t.Background).
			BorderWidth(paneCardBorder).BorderColor(t.Border).Clip().
			Label(msg(c, "sidepane.title", nil))
		d.paneW = innerW
		card.Children(func() {
			d.paneInner(c, innerW)
		})
	})
}

// paneInner builds the strip and the active tab's body at the card's inner
// content width. The body's padding belongs to the tab: the launcher
// carries its own, the files and review lists keep the panel's 8/12 inset.
func (d *Desktop) paneInner(c *ui.Context, width float32) {
	tabs := d.paneTabViews(c)
	d.mu.Lock()
	activeIdx := d.paneActive
	d.mu.Unlock()
	clientui.PaneStrip(c, width, tabs, activeIdx, clientui.PaneStripOptions{
		OnActivate: d.activatePaneTab,
		OnClose:    d.closePaneTab,
		OnAdd: func() {
			d.openPaneWith(paneTabLauncher)
		},
		PlusPinned: &d.panePlusPinned,
		Overview:   d.paneOverviewOptions(c, tabs, activeIdx),
		Toggle: &clientui.PaneToggle{
			Icon:     icons.PanelRight,
			Label:    msg(c, "shell.togglePanel", nil),
			OnToggle: d.togglePane,
		},
	})
	kind := d.paneActiveKind()
	if kind == "" {
		return
	}
	if kind == paneTabLauncher {
		clientui.PaneLauncher(c, width, d.paneTools(c))
		return
	}
	if kind == paneTabFiles {
		// The Files tab is the reference's FileManagerPane: full-bleed
		// below the strip, its own 40-DIP header and split.
		d.filesPane(c, width)
		return
	}
	if kind == paneTabKanban {
		d.kanbanPaneView(c, width)
		return
	}
	if childID, ok := paneTabSubagentChild(kind); ok {
		d.subagentSessionPane(c, childID, width)
		return
	}
	if _, ok := clientui.WorkspaceFileTabPath(kind); ok {
		d.workspaceFilePaneView(c, kind)
		return
	}
	body := ui.Column(c.Key("pane-body")).Grow(1).FillWidth().Padding(8, 12).Gap(8)
	body.Children(func() {
		if key, ok := paneTabAttachmentKey(kind); ok {
			d.attachmentPaneView(c, key)
			return
		}
		switch kind {
		case paneTabReview:
			d.reviewView(c)
		}
	})
}

// paneTabViews builds the strip's tab list: each tab's icon, title, and
// the review tab's changed-file count.
func (d *Desktop) paneTabViews(c *ui.Context) []clientui.PaneTab {
	d.mu.Lock()
	kinds := append([]string(nil), d.paneTabs...)
	d.mu.Unlock()
	tabs := make([]clientui.PaneTab, 0, len(kinds))
	for _, kind := range kinds {
		if rel, ok := clientui.WorkspaceFileTabPath(kind); ok {
			tabs = append(tabs, clientui.PaneTab{
				Key:   kind,
				Icon:  icons.FileText,
				Title: path.Base(rel),
			})
			continue
		}
		if key, ok := paneTabAttachmentKey(kind); ok {
			// An attachment preview tab carries the file's name, as the
			// reference's tab does (workspaceSidePane.ts:603-625).
			title := key
			if tab, ok := d.paneAtt[key]; ok {
				title = tab.name
			}
			tabs = append(tabs, clientui.PaneTab{
				Key:   key,
				Icon:  icons.FileText,
				Title: title,
			})
			continue
		}
		if childID, ok := paneTabSubagentChild(kind); ok {
			server, _, _ := d.activeServer()
			tabs = append(tabs, clientui.PaneTab{
				Key:   kind,
				Icon:  icons.Bot,
				Title: d.subagentPaneTitle(c, server, childID),
			})
			continue
		}
		switch kind {
		case paneTabLauncher:
			// The reference's new-tab tab carries the plain file icon.
			tabs = append(tabs, clientui.PaneTab{
				Key:   paneTabLauncher,
				Icon:  icons.File,
				Title: msg(c, "sidepane.newTab", nil),
			})
		case paneTabFiles:
			title := msg(c, "sidepane.files", nil)
			if open := d.filesTabTitle(); open != "" {
				title = open
			}
			tabs = append(tabs, clientui.PaneTab{
				Key:   paneTabFiles,
				Icon:  icons.FolderOpen,
				Title: title,
			})
		case paneTabReview:
			tabs = append(tabs, clientui.PaneTab{
				Key:   paneTabReview,
				Icon:  icons.FileDiff,
				Title: msg(c, "sidepane.review", nil),
				Badge: d.reviewBadge(),
			})
		case paneTabKanban:
			tabs = append(tabs, clientui.PaneTab{
				Key:   paneTabKanban,
				Icon:  icons.SquareKanban,
				Title: msg(c, "sidepane.kanban", nil),
			})
		}
	}
	return tabs
}

// paneOverviewOptions binds the strip's tab overview to the pane's tab
// model and per-workspace in-memory opened/closed history. Pointer fields
// (Open, Query, FocusQuery) are UI-thread-only state owned by Desktop.
func (d *Desktop) paneOverviewOptions(c *ui.Context, tabs []clientui.PaneTab, activeIdx int) *clientui.PaneOverviewOptions {
	ws := d.paneWorkspaceID()
	d.mu.Lock()
	openedAt := make(map[string]int64, len(d.paneOpenedAt[ws]))
	for k, v := range d.paneOpenedAt[ws] {
		openedAt[k] = v
	}
	recent := append([]paneClosedPaneTab(nil), d.recentClosedPaneTabs[ws]...)
	d.mu.Unlock()

	now := time.Now().UnixMilli()
	openItems := make([]clientui.PaneOverviewItem, 0, len(tabs))
	for i, tab := range tabs {
		at := openedAt[tab.Key]
		if at <= 0 {
			at = now
		}
		openItems = append(openItems, clientui.PaneOverviewItem{
			Key:       tab.Key,
			Icon:      tab.Icon,
			Title:     tab.Title,
			TypeLabel: paneKindLabel(c, tab.Key),
			TimeLabel: sidebarRelativeTime(c, at),
			Active:    i == activeIdx,
		})
	}
	recentItems := make([]clientui.PaneOverviewItem, 0, len(recent))
	for _, entry := range recent {
		icon, title := d.closedPaneTabIconTitle(c, entry.kind)
		recentItems = append(recentItems, clientui.PaneOverviewItem{
			Key:       entry.kind,
			Icon:      icon,
			Title:     title,
			TypeLabel: paneKindLabel(c, entry.kind),
			TimeLabel: sidebarRelativeTime(c, entry.closedAt),
		})
	}

	return &clientui.PaneOverviewOptions{
		Open:         &d.overviewOpen,
		Query:        &d.overviewQuery,
		FocusQuery:   &d.overviewFocus,
		Tabs:         openItems,
		RecentClosed: recentItems,
		OnActivate: func(key string) {
			d.mu.Lock()
			idx := -1
			for i, kind := range d.paneTabs {
				if kind == key {
					idx = i
					break
				}
			}
			d.mu.Unlock()
			if idx >= 0 {
				d.activatePaneTab(idx)
			}
		},
		OnClose: func(key string) {
			d.mu.Lock()
			idx := -1
			for i, kind := range d.paneTabs {
				if kind == key {
					idx = i
					break
				}
			}
			d.mu.Unlock()
			if idx >= 0 {
				d.closePaneTab(idx)
			}
		},
		OnReopen: func(key string) {
			d.mu.Lock()
			list := d.recentClosedPaneTabs[ws]
			kept := make([]paneClosedPaneTab, 0, len(list))
			for _, entry := range list {
				if entry.kind != key {
					kept = append(kept, entry)
				}
			}
			d.recentClosedPaneTabs[ws] = kept
			d.mu.Unlock()
			d.openPaneWith(key)
		},
	}
}

func paneKindLabel(c *ui.Context, kind string) string {
	if _, ok := clientui.WorkspaceFileTabPath(kind); ok {
		return msg(c, "sidepane.file", nil)
	}
	if _, ok := paneTabAttachmentKey(kind); ok {
		return msg(c, "sidepane.attachment", nil)
	}
	if _, ok := paneTabSubagentChild(kind); ok {
		return msg(c, "sidepane.subagent", nil)
	}
	switch kind {
	case paneTabFiles:
		return msg(c, "sidepane.files", nil)
	case paneTabReview:
		return msg(c, "sidepane.review", nil)
	case paneTabKanban:
		return msg(c, "sidepane.kanban", nil)
	default:
		return msg(c, "sidepane.newTab", nil)
	}
}

func (d *Desktop) closedPaneTabIconTitle(c *ui.Context, kind string) (*ui.SVG, string) {
	if rel, ok := clientui.WorkspaceFileTabPath(kind); ok {
		return icons.FileText, path.Base(rel)
	}
	if childID, ok := paneTabSubagentChild(kind); ok {
		server, _, _ := d.activeServer()
		return icons.Bot, d.subagentPaneTitle(c, server, childID)
	}
	switch kind {
	case paneTabFiles:
		return icons.FolderOpen, msg(c, "sidepane.files", nil)
	case paneTabReview:
		return icons.FileDiff, msg(c, "sidepane.review", nil)
	case paneTabKanban:
		return icons.SquareKanban, msg(c, "sidepane.kanban", nil)
	default:
		return icons.File, msg(c, "sidepane.newTab", nil)
	}
}

// paneTools is the launcher's tool rows: the workspace's files, the review
// when a session is open, and Kanban for a non-loose project whose server
// advertises the kanban capability.
func (d *Desktop) paneTools(c *ui.Context) []clientui.PaneTool {
	tools := []clientui.PaneTool{{
		Key:    paneTabFiles,
		Icon:   icons.FolderOpen,
		Label:  msg(c, "sidepane.files", nil),
		OnOpen: func() { d.openPaneWith(paneTabFiles) },
	}}
	if _, _, ok := d.activeSession(); ok {
		tools = append(tools, clientui.PaneTool{
			Key:    paneTabReview,
			Icon:   icons.FileDiff,
			Label:  msg(c, "sidepane.review", nil),
			OnOpen: func() { d.openPaneWith(paneTabReview) },
		})
	}
	wsID := d.paneWorkspaceID()
	if wsID != "" && !clientcore.IsLooseWorkspace(clientcore.ParseID(wsID)) {
		if server, _, ok := d.activeServer(); ok && server != nil && server.SupportsKanban() {
			tools = append(tools, clientui.PaneTool{
				Key:    paneTabKanban,
				Icon:   icons.SquareKanban,
				Label:  msg(c, "sidepane.kanban", nil),
				OnOpen: func() { d.openPaneWith(paneTabKanban) },
			})
		}
	}
	return tools
}

// reviewBadge is the review tab's changed-file count, zero until the
// session's changes have been fetched once.
func (d *Desktop) reviewBadge() int {
	_, proj, ok := d.activeSession()
	if !ok {
		return 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.reviewBySession[string(proj.Session.ID)]
	if st == nil || st.loading || st.notGit || st.errText != "" || !st.fetched {
		return 0
	}
	return len(st.files)
}

// persistPanePercent saves a dragged width once it settles, the terminal
// height's debounced write.
func (d *Desktop) persistPanePercent(c *ui.Context) {
	now := c.Now()
	if d.panePercent != d.panePercentShown {
		d.panePercentShown = d.panePercent
		d.panePercentAt = now
		c.After(panePrefsSettle)
		return
	}
	d.mu.Lock()
	stored := d.prefs.PanePercent
	d.mu.Unlock()
	if d.panePercent == stored || now.Sub(d.panePercentAt) < panePrefsSettle {
		return
	}
	percent := d.panePercent
	d.mu.Lock()
	prefs := d.prefs
	prefs.PanePercent = percent
	d.prefs = prefs
	d.mu.Unlock()
	go savePrefs(d.prefsPath, prefs)
}

// reviewView renders the review tab as the live changes list in its fetch
// states. The fetch starts when the tab is the active one and the session's
// read is missing or stale.
func (d *Desktop) reviewView(c *ui.Context) {
	_, proj, ok := d.activeSession()
	if !ok {
		ui.Text(c, msg(c, "review.noSession", nil)).TextColor(c.Theme().TextMuted)
		return
	}
	session := proj.Session.ID
	d.maybeFetchReview(session)
	d.mu.Lock()
	st := d.reviewBySession[string(session)]
	data := clientui.ReviewViewData{Scope: d.reviewScope, Expanded: map[string]bool{}}
	if st != nil {
		data.Loading = st.loading
		data.NotGit = st.notGit
		data.Files = st.files
		for path, open := range st.expanded {
			data.Expanded[path] = open
		}
	}
	d.mu.Unlock()
	if st != nil && st.errText != "" {
		if st.errText == reviewNoServer {
			data.Failure = msg(c, "review.noServer", nil)
		} else {
			data.Failure = msg(c, "review.error.detail", map[string]any{"detail": st.errText})
		}
	}
	clientui.ReviewPane(c, data, clientui.ReviewPaneOptions{
		Scope: &d.reviewScope,
		OnScope: func() {
			d.fetchReview(session, d.reviewScope, true)
		},
		OnRefresh: func() {
			d.fetchReview(session, d.reviewScope, true)
		},
		OnRetry: func() {
			d.fetchReview(session, d.reviewScope, true)
		},
		OnToggle: func(path string, expand bool) {
			d.mu.Lock()
			if st := d.reviewBySession[string(session)]; st != nil {
				if st.expanded == nil {
					st.expanded = map[string]bool{}
				}
				st.expanded[path] = expand
			}
			d.mu.Unlock()
		},
	})
}

// maybeFetchReview starts the review tab's read when it has none: the tab
// activating with no fetch for the session, or a scope the state does not
// carry yet.
func (d *Desktop) maybeFetchReview(session clientcore.ID) {
	d.mu.Lock()
	st := d.reviewBySession[string(session)]
	need := st == nil || !st.fetched && !st.loading && !st.notGit && st.errText == ""
	scope := d.reviewScope
	if st != nil && !need {
		need = !st.loading && st.fetched && st.scope != scope
	}
	d.mu.Unlock()
	if need {
		d.fetchReview(session, scope, false)
	}
}

// reviewNoServer is the review fetch's marker for a connection that is
// not up yet: the view renders it as the offline state's copy.
const reviewNoServer = "no_server"

// fetchReview reads one session's changes off the connection. The busy
// mark keeps a re-entry from starting a second fetch; the result reports
// back through onMain.
func (d *Desktop) fetchReview(session clientcore.ID, scope string, force bool) {
	server, _, ok := d.activeServer()
	d.mu.Lock()
	if !ok || server == nil {
		st := d.reviewStateFor(session)
		st.loading = false
		st.errText = reviewNoServer
		d.mu.Unlock()
		return
	}
	st := d.reviewStateFor(session)
	busy := d.reviewBusy[string(session)]
	if busy || (!force && st.fetched && st.scope == scope) {
		d.mu.Unlock()
		return
	}
	d.reviewBusy[string(session)] = true
	st.loading = true
	st.scope = scope
	st.errText = ""
	d.mu.Unlock()
	go func() {
		changes, err := server.Connection().SessionChanges(context.Background(), session, scope)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.reviewBusy[string(session)] = false
			st := d.reviewStateFor(session)
			st.loading = false
			st.scope = scope
			if err != nil {
				var apiErr *clientkit.APIError
				if errors.As(err, &apiErr) && apiErr.Code == "snapshots_disabled" {
					st.notGit = true
					st.errText = ""
				} else {
					st.errText = apiDetail(err)
				}
				return
			}
			st.notGit = false
			st.fetched = true
			st.files = make([]clientui.SessionChangeFile, len(changes.Files))
			for i, file := range changes.Files {
				st.files[i] = clientui.SessionChangeFile{
					Path:    file.Path,
					Status:  string(file.Status),
					Added:   int(file.Added),
					Removed: int(file.Removed),
					Binary:  file.Binary,
					Diff:    file.Diff,
				}
			}
		})
	}()
}

// reviewStateFor returns one session's review state, creating it under the
// caller's lock.
func (d *Desktop) reviewStateFor(session clientcore.ID) *reviewState {
	st := d.reviewBySession[string(session)]
	if st == nil {
		st = &reviewState{expanded: map[string]bool{}}
		d.reviewBySession[string(session)] = st
	}
	return st
}

// apiDetail is one error's display text: the API error's message, or the
// error itself for the transport failures.
func apiDetail(err error) string {
	var apiErr *clientkit.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Message
	}
	return err.Error()
}
