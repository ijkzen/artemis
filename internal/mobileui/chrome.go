package mobileui

import (
	"strconv"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"

	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The phone shell's platform chrome: the bottom destination bar and the
// page bars' shared bits. DESIGN.md §0.2 names MyGo's ui/mobile primitives
// (TopBar, BottomBar, Sheet, ListRow) as the phone's building blocks; the
// hand-rolled bar rows they replace carried the desktop's widget chrome
// onto the phone.

// phoneTabBar renders the phone's bottom destination bar: Sessions and
// Settings, with the pending badge mirroring every server's waiting count
// on the Sessions tab. The bar is ui/mobile's BottomBar — the platform's
// own tab bar (Cupertino's 49 on the test renders, Material's 80 on
// Android), which carries the surface background, the safe-area inset, the
// keyboard's hiding and the badge chip itself.
func (m *Mobile) phoneTabBar(c *ui.Context) {
	m.mu.Lock()
	tab := m.tab
	m.mu.Unlock()
	total := 0
	for _, serverID := range m.core.Servers() {
		server, err := m.core.Server(serverID)
		if err != nil {
			continue
		}
		total += clientui.PendingTotal(clientui.PendingBySession(server, m.core))
	}
	sessions := mobile.BarButton{
		Label: msg(c, "mobile.tab.sessions", nil),
		Icon:  paintTabIcon(icons.MessageSquare),
	}
	if total > 0 {
		sessions.Badge = strconv.Itoa(total)
	}
	automations := mobile.BarButton{
		Label: msg(c, "shell.automations", nil),
		Icon:  paintTabIcon(icons.CalendarClock),
	}
	settings := mobile.BarButton{
		Label: msg(c, "mobile.tab.settings", nil),
		Icon:  paintTabIcon(icons.Settings),
	}
	selected := tab
	mobile.BottomBar(c, &selected, sessions, automations, settings)
	// The bar writes its own pointer at click time; the shell's tab state
	// stays under mu, so the write goes through the guarded setter.
	if selected != tab {
		m.setTab(selected)
	}
}

// paintTabIcon draws one bottom-tab glyph from the shared vendored Lucide
// set (DESIGN.md §4.4) in the 24×24 slot BottomBar hands its icon callback.
func paintTabIcon(svg *ui.SVG) func(*ui.Painter, ui.Rect, ui.Color) {
	return func(p *ui.Painter, r ui.Rect, color ui.Color) {
		p.Icon(svg, r, color)
	}
}

// pageTitleBar is a page's top bar: the title at the page's own 16-DIP
// margin — the edge its sections and rows read from, in the mobile page-title
// role (28 / 600, DESIGN.md §3.1). A root tab (no leading action) keeps the
// title in a bar at least 56 DIP tall; a pushed page puts its back and
// trailing actions in a 48-DIP action row above the title, so the title still
// starts at the content's left edge instead of after the back button. Bars
// use MinHeight so 200% text grows the bar instead of clipping it (A11Y-06,
// TYP-10).
func (m *Mobile) pageTitleBar(c *ui.Context, title string, leading, trailing func()) {
	scale := clientui.TextScale(c)
	if leading != nil {
		ui.Row(c.Key("page-bar-actions")).Height(48).FillWidth().Padding(0, 16).Gap(4).
			AlignItems(ui.Center).Children(func() {
			leading()
			ui.Spacer(c)
			if trailing != nil {
				ui.Row(c).Gap(4).AlignItems(ui.Center).Children(trailing)
			}
		})
		ui.Row(c.Key("page-bar-title")).FillWidth().Padding(0, 16, 4, 16).Children(func() {
			ui.Text(c, title).FontSize(28 * scale).FontWeight(600).Grow(1).Basis(0).SingleLine().
				Role(ui.RoleHeading).Level(1)
		})
		return
	}
	ui.Row(c.Key("page-bar")).MinHeight(56).FillWidth().Padding(0, 16).Gap(4).
		AlignItems(ui.Center).Children(func() {
		ui.Text(c, title).FontSize(28 * scale).FontWeight(600).Grow(1).Basis(0).SingleLine().
			Role(ui.RoleHeading).Level(1)
		if trailing != nil {
			ui.Row(c).Gap(4).AlignItems(ui.Center).Children(trailing)
		}
	})
}
