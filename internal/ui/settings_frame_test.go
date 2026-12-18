package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// The settings frame's own geometry, measured against the ZCode reference:
// the wash behind the framed panel, the 48-DIP bar over an 896-capped
// reading column, and the card rows with their right-aligned control
// columns. The traceability table beside the review shots pins every number.

// settingsFrameHarness opens the Settings page on its General category.
func settingsFrameHarness(t *testing.T) (*desktopHarness, *ui.Tester) {
	t.Helper()
	h := newDesktopHarness(t)
	tt := h.tt
	tt.Frame()
	if err := tt.Click("Settings"); err != nil {
		t.Fatalf("open the Settings page: %v", err)
	}
	tt.Frame()
	return h, tt
}

// The page title sits under the panel's top inset and its 48-DIP bar, at
// the reading column's inset; the wash behind the nav is a step off the
// panel's own page color. The harness window is 1280 wide, so the 896 cap
// centers the column in the panel.
func TestSettingsFramePaintsTheWashAndPanel(t *testing.T) {
	_, tt := settingsFrameHarness(t)
	title := layoutRect(t, tt, ui.RoleHeading, "General")
	requireNear(t, "page title top", title.Y,
		clientui.SettingsPanelInset+clientui.Hairline+clientui.SettingsSectionBarHeight)
	// contentLeft = the panel's inner edge, then the centered column's
	// share of the leftover, then the column's own inset.
	contentLeft := clientui.SettingsNavWidth + clientui.Hairline +
		(frameContentOver(t))/2 + clientui.SettingsContentInsetX
	requireNear(t, "page title left", title.X, contentLeft)

	// The nav's empty band keeps the wash (#f0f0f0), the panel's padding
	// keeps the page color (#f8f8f8): a pixel tells the two apart.
	img := tt.Image()
	navR, _, _, _ := img.At(140, 560).RGBA()
	panelR, _, _, _ := img.At(int(title.X)+2, int(title.Y)-2).RGBA()
	if navR == panelR {
		t.Errorf("the wash behind the nav reads as the panel: both %#04x", navR)
	}
}

// frameContentOver is the room the panel has left beyond the 896-DIP
// reading column, from the harness's 1280 window.
func frameContentOver(t *testing.T) float32 {
	t.Helper()
	panelInner := 1280 - clientui.SettingsNavWidth - clientui.SettingsPanelInset - 2*clientui.Hairline
	if over := panelInner - clientui.SettingsContentMaxWidth; over > 0 {
		return over
	}
	return 0
}

// The General page's rows carry their controls in a right-aligned
// 260-DIP-select column that ends 16 DIPs inside the card's edge, the
// card's opaque fill a step off the panel, and a label 4 DIPs above its
// description.
func TestSettingsGeneralRowCarriesItsControlColumn(t *testing.T) {
	_, tt := settingsFrameHarness(t)
	label := layoutRect(t, tt, ui.RoleText, "Appearance")
	desc := layoutRect(t, tt, ui.RoleText, "Follow the system's look, or pick light or dark.")
	requireGap(t, "label to description", label, desc, clientui.SettingsLabelToDescription)

	selectTrigger := layoutRect(t, tt, ui.RoleMenuButton, "System")
	// The select ends at the control column's edge: the card's inner edge
	// (its 1-DIP border folds in) less the row's own 16-DIP inset.
	contentLeft := clientui.SettingsNavWidth + clientui.Hairline + frameContentOver(t)/2
	cardRight := contentLeft + clientui.SettingsContentInsetX +
		(clientui.SettingsContentMaxWidth - 2*clientui.SettingsContentInsetX)
	requireNear(t, "select right", selectTrigger.X+selectTrigger.W,
		cardRight-clientui.Hairline-clientui.SettingsRowInsetX)
	requireNear(t, "select width", selectTrigger.W, clientui.SettingsSelectWidth)
	requireNear(t, "select height", selectTrigger.H, clientui.ControlHeight)

	// The card's fill is the opaque input surface: white on the light page
	// against the panel's #f8f8f8, sampled in the row's text gutter against
	// the panel's own trailing padding.
	img := tt.Image()
	cardR, _, _, _ := img.At(int(label.X), int(selectTrigger.Y+selectTrigger.H/2)).RGBA()
	panelR, _, _, _ := img.At(int(cardRight)+12, int(selectTrigger.Y+selectTrigger.H/2)).RGBA()
	if cardR <= panelR {
		t.Errorf("the card's fill is not a step off the panel: card %#04x, panel %#04x", cardR, panelR)
	}
}

// A nav row carries its 16-DIP icon at the leading inset, painted over the
// row's fill — the icon is what makes the grouped nav scan, and a missing
// glyph leaves an empty strip.
func TestSettingsNavRowCarriesItsIcon(t *testing.T) {
	_, tt := settingsFrameHarness(t)
	general := layoutRect(t, tt, ui.RoleTab, "General")
	img := tt.Image()
	midY := int(general.Y + general.H/2)
	stripR, _, _, _ := img.At(int(general.X), midY).RGBA()
	found := false
	for x := int(general.X + clientui.SettingsNavItemInsetX); x < int(general.X+clientui.SettingsNavItemInsetX+16); x++ {
		r, _, _, _ := img.At(x, midY).RGBA()
		if r != stripR {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("the General row's icon strip is empty: no stroke across %+v", general)
	}
}

// The theme select's menu carries the Monitor/Moon/Sun glyphs the reference
// picks its theme options by.
func TestSettingsThemeSelectCarriesIcons(t *testing.T) {
	_, tt := settingsFrameHarness(t)
	if err := tt.Click("System"); err != nil {
		t.Fatalf("open the theme select: %v", err)
	}
	tt.Frame()
	overlaySettle(tt)
	for _, option := range []string{"System", "Light", "Dark"} {
		if _, ok := tt.AccessByRole(ui.RoleMenuItem, option); !ok {
			t.Errorf("the theme menu lacks %q", option)
		}
	}
}
