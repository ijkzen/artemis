package clientui

import "github.com/egoist/mygo/ui"

// The layout scale and the measured settings metrics. A page composes these
// names instead of writing numbers, so its spacing cannot drift from
// DESIGN.md §4.1 or from the reference the metrics were measured on.

// Spacing is the only allowed spacing scale: base 4, rhythm 8, per DESIGN.md
// SPC-01.
const (
	Space0  float32 = 0
	Space2  float32 = 2
	Space4  float32 = 4
	Space8  float32 = 8
	Space12 float32 = 12
	Space16 float32 = 16
	Space20 float32 = 20
	Space24 float32 = 24
	Space32 float32 = 32
	Space40 float32 = 40
	Space48 float32 = 48
	Space64 float32 = 64
)

// Settings layout metrics. The page margins and field rhythm come from
// DESIGN.md §4.1; the provider split metrics are measured from ZCode's
// settings frame and ModelProviderSection: navigation column 224 DIP wide,
// navigation inset 8 with 12-DIP groups and 8-DIP rows, detail inset 24 on
// every edge.
const (
	// SettingsPageInset is the desktop page margin: 24 DIP on every edge
	// (SPC-03).
	SettingsPageInset float32 = Space24
	// SettingsNavWidth is the settings category column (SET-01: 180–220).
	SettingsNavWidth float32 = 200

	// ProviderNavWidth is the provider list column inside the split.
	ProviderNavWidth float32 = 224
	// ProviderNavInset is the padding around the provider list.
	ProviderNavInset float32 = Space8
	// ProviderNavGroupGap separates the search from the list and one
	// provider group from the next.
	ProviderNavGroupGap float32 = Space12
	// ProviderNavRowGap separates adjacent provider rows (A11Y-03: 8).
	ProviderNavRowGap float32 = Space8
	// ProviderDetailInset is the padding inside the provider detail.
	ProviderDetailInset float32 = Space24

	// ControlHeight is the standard desktop control height.
	ControlHeight float32 = 32
	// IconControlSize is the desktop icon-button target (A11Y-03: 28).
	IconControlSize float32 = 28

	// SearchFieldHeight is the search field's measured height, 36 DIP: the
	// ZCode reference's SettingsSearchInput (size="lg"). One step above
	// ControlHeight, so a column's filter reads as one box rather than as
	// another list row.
	SearchFieldHeight float32 = 36
	// SearchFieldInset is the search field's horizontal padding, 12 DIP,
	// which puts the magnifier 12 in from the box's leading edge as the
	// reference does.
	SearchFieldInset float32 = Space12
	// SearchFieldGap separates the magnifier from the text inside the
	// search field, 8 DIP, so the text follows the glyph and never starts
	// at the box's edge.
	SearchFieldGap float32 = Space8
	// Hairline is the width of a one-DIP divider.
	Hairline float32 = 1
	// ScrollbarGutter reserves the scroll bar's strip inside a scroll pane,
	// like CSS scrollbar-gutter: stable, so a scrolling list or form never
	// paints its controls under the bar.
	ScrollbarGutter float32 = Space8
	// ProviderModelEmptyHeight is the provider model list's empty
	// placeholder, 48 DIP as the reference's dashed h-12 box.
	ProviderModelEmptyHeight float32 = 48
	// ProviderFeedbackHeight is the minimum height of the provider detail's
	// floating save feedback, 44 DIP as the reference's min-h-11 bar.
	ProviderFeedbackHeight float32 = 44
)

// SettingsField renders a label above its control, four DIPs apart, as
// SET-02 requires. The label is visible as well as accessible.
func SettingsField(c *ui.Context, label string, build func()) ui.Element {
	field := ui.Column(c).FillWidth().Gap(Space4)
	field.Children(func() {
		ui.Text(c, label).FontSize(12).TextColor(c.Theme().TextMuted)
		build()
	})
	return field
}

// SettingsSection renders a section heading followed by the section's
// content, twelve DIPs apart.
func SettingsSection(c *ui.Context, title string, build func()) ui.Element {
	section := ui.Column(c).FillWidth().Gap(Space12)
	section.Children(func() {
		ui.Text(c, title).Bold().Role(ui.RoleHeading).Level(3)
		build()
	})
	return section
}

// SearchFieldOptions names a search field and the text it filters.
type SearchFieldOptions struct {
	// Key identifies the field across frames.
	Key string
	// Query is the text the field edits and the view filters by.
	Query *string
	// Label names the field; the placeholder defaults to it.
	Label string
	// Placeholder shows while the field is empty; empty uses Label.
	Placeholder string
}

// SearchField is the shared search field: one bordered box with the
// magnifier inside its leading edge, the text after it, and a clear button
// at its trailing edge while it holds text. The box is the search landmark
// and its input carries the label. The glyph can never sit outside the
// field, and the box takes the measured metrics above.
func SearchField(c *ui.Context, o SearchFieldOptions) ui.Element {
	if o.Placeholder == "" {
		o.Placeholder = o.Label
	}
	return ui.SearchField(c.Key(o.Key), o.Query).
		Role(ui.RoleSearch).Label(o.Label).Placeholder(o.Placeholder).
		Padding(Space8, SearchFieldInset).Gap(SearchFieldGap).
		MinHeight(SearchFieldHeight)
}

// SettingsSplitOptions describes a two-column settings split.
type SettingsSplitOptions struct {
	// NavWidth is the navigation column's width.
	NavWidth float32
	// NavInset is the padding inside the navigation column.
	NavInset float32
	// DetailInset is the padding inside the detail column.
	DetailInset float32
	Nav         func()
	Detail      func()
}

// SettingsSplit renders the navigation column, one hairline, and the detail
// column. The detail column owns the measured inset, so every settings page
// gets the same gutter and the page cannot hand-write a one-sided padding.
func SettingsSplit(c *ui.Context, o SettingsSplitOptions) ui.Element {
	split := ui.Row(c).Grow(1).FillWidth()
	split.Children(func() {
		nav := ui.Column(c).Width(o.NavWidth).FillHeight()
		if o.NavInset > 0 {
			nav.Padding(o.NavInset)
		}
		nav.Children(o.Nav)
		ui.Box(c).Width(Hairline).FillHeight().Background(c.Theme().Border)
		detail := ui.Column(c).Grow(1).FillHeight()
		if o.DetailInset > 0 {
			detail.Padding(o.DetailInset)
		}
		detail.Children(o.Detail)
	})
	return split
}
