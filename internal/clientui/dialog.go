package clientui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// KeyValueLabelWidth is the label box width for read-only key/value rows in
// compact dialogs (96 on the 4/8 grid).
const KeyValueLabelWidth float32 = 96

// KeyValueRow draws one borderless read-only row: a muted label box of
// KeyValueLabelWidth on the left, the value wrapping in the rest on the right.
// size <= 0 uses SettingsIntroSize. Shared by desktop dialogs and mobile sheets.
func KeyValueRow(c *ui.Context, label, value string, size float32) {
	if size <= 0 {
		size = SettingsIntroSize
	}
	t := c.Theme()
	ui.Row(c).FillWidth().AlignItems(ui.Start).Children(func() {
		ui.Box(c).Width(KeyValueLabelWidth).Shrink(0).Children(func() {
			ui.Text(c, label).FontSize(size).TextColor(t.TextMuted)
		})
		ui.Text(c, value).Grow(1).FontSize(size).TextColor(t.Text)
	})
}

// DialogCloseButton draws the 24x24 ghost X button of a dialog's header row
// (ZCode DialogContent's top-right icon-sm close) and reports Clicked.
func DialogCloseButton(c *ui.Context, key, label string) bool {
	t := c.Theme()
	btn := ui.ButtonBase(c.Key(key)).Width(24).Height(24).Radius(4).Center().Label(label)
	if btn.Hovered() {
		btn.Background(t.SurfaceHover)
	}
	btn.Children(func() {
		ui.Icon(c, icons.Close).FontSize(16).TextColor(t.Text)
	})
	return btn.Clicked()
}
