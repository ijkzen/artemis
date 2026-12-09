package clientui

import "github.com/egoist/mygo/ui"

// Density selects the control metrics for a form factor.
type Density uint8

const (
	// DensityCompact is the desktop's keyboard-and-pointer density.
	DensityCompact Density = iota
	// DensityComfortable provides touch-sized controls and readable mobile text.
	DensityComfortable
)

func textScale(c *ui.Context) float32 {
	scale := c.Preferences().TextScale
	if scale <= 0 {
		return 1
	}
	return scale
}

// QuietRowOptions adjusts a quiet row for its form factor.
type QuietRowOptions struct {
	Density Density
}

// QuietRow is a row without a resting face, with shared selection and input
// states and ButtonBase's keyboard and accessibility behavior.
func QuietRow(c *ui.Context, key string, selected bool, build func(), options ...QuietRowOptions) ui.Element {
	t := c.Theme()
	density := DensityCompact
	if len(options) > 0 {
		density = options[0].Density
	}
	row := ui.ButtonBase(c.Key(key)).Justify(ui.Start).AlignItems(ui.Center).Gap(8).
		Radius(8).FillWidth()
	if density == DensityComfortable {
		row.Padding(8, 12).Height(44).FontSize(16 * textScale(c))
	} else {
		row.Padding(4, 8)
	}
	switch {
	case selected:
		row.Background(t.SurfacePressed)
	case row.Pressed():
		row.Background(t.SurfacePressed)
	case row.Hovered():
		row.Background(t.SurfaceHover)
	}
	row.Children(build)
	return row
}

// QuietIconOptions adjusts an icon action for its form factor.
type QuietIconOptions struct {
	Density Density
}

// QuietIcon is an icon-only action with shared input states and an accessible
// label. Comfortable density provides a 44x44 touch target.
func QuietIcon(c *ui.Context, key, label, tooltip string, icon *ui.SVG, options ...QuietIconOptions) ui.Element {
	t := c.Theme()
	density := DensityCompact
	if len(options) > 0 {
		density = options[0].Density
	}
	size, iconSize, radius := float32(28), float32(14), float32(6)
	if density == DensityComfortable {
		size, iconSize, radius = 44, 20, 8
	}
	button := ui.ButtonBase(c.Key(key)).Width(size).Height(size).Radius(radius).Center().
		Label(label).Tooltip(tooltip)
	switch {
	case button.Pressed():
		button.Background(t.SurfacePressed)
	case button.Hovered():
		button.Background(t.SurfaceHover)
	}
	button.Children(func() { ui.Icon(c, icon).FontSize(iconSize).TextColor(t.TextMuted) })
	return button
}
