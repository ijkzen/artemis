package clientui

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// Measured metrics for the scheduled-task pages, taken from ZCode's
// AutomationsSection and AutomationEditView. Page content is centered at
// max-w-4xl (896) inside a max-w-5xl frame with its 32-DIP gutter; cards are
// 132 high with a 12-DIP radius and 12-DIP padding; fields sit 16 apart and a
// label 6 above its control.
const (
	automationPageMaxWidth     float32 = 896
	automationPageInsetX       float32 = Space32
	automationPageInsetXSmall  float32 = Space16
	automationPageInsetTop     float32 = Space24
	automationPageInsetTopMob  float32 = Space16
	automationPageInsetBottom  float32 = Space40
	automationCardHeight       float32 = 132
	automationCardRadius       float32 = 12
	automationCardPadding      float32 = Space12
	automationCardGap          float32 = Space16
	automationCardGridMaxH     float32 = 606
	automationCardGridMaxHSlim float32 = 1198
	automationEmptyHeight      float32 = 226
	automationFieldGap         float32 = Space16
	automationFieldLabelGap    float32 = Space6
	automationControlHeight    float32 = 36
	automationComposerMinH     float32 = 156
	automationTextareaHeight   float32 = 116
	automationToolbarHeight    float32 = Space40
	automationDialogWidth      float32 = 400
	automationRunsPageSize     int     = 8
)

// AutomationsPageOptions describes the page's placement in its shell.
type AutomationsPageOptions struct {
	Density          Density
	Width            float32
	DefaultWorkspace string
	ShowListBack     bool
	BackLabel        string
}

func automationDensityScale(c *ui.Context) float32 { return TextScale(c) }

func automationPageWidth(c *ui.Context, o AutomationsPageOptions) float32 {
	width := o.Width
	if width <= 0 {
		width, _ = c.Size()
	}
	inset := automationPageInsetX
	if o.Density == DensityComfortable {
		inset = automationPageInsetXSmall
	}
	if width > automationPageMaxWidth+2*inset {
		width = automationPageMaxWidth + 2*inset
	}
	if width < 0 {
		width = 0
	}
	return width
}

func automationBodyFont(c *ui.Context, density Density) float32 {
	if density == DensityComfortable {
		return 16 * automationDensityScale(c)
	}
	return 14 * automationDensityScale(c)
}

func automationSmallFont(c *ui.Context) float32 {
	return 12 * automationDensityScale(c)
}

func automationTitleFont(c *ui.Context, density Density) float32 {
	if density == DensityComfortable {
		return 28 * automationDensityScale(c)
	}
	return 30 * automationDensityScale(c)
}

func automationEditTitleFont(c *ui.Context) float32 {
	return 18 * automationDensityScale(c)
}

// automationField wraps a label above its control six DIPs apart.
func automationField(c *ui.Context, label string, build func()) ui.Element {
	field := ui.Column(c).FillWidth().Gap(automationFieldLabelGap)
	field.Children(func() {
		ui.Text(c, label).FontSize(automationBodyFont(c, DensityCompact)).
			TextColor(c.Theme().TextMuted)
		build()
	})
	return field
}

// automationInputSurface is the input fill shared by the form's fields.
func automationInputSurface(t *ui.Theme) ui.Color { return InputSurface(t) }

// automationPrimaryButton renders the page's primary action.
func automationPrimaryButton(c *ui.Context, key, label string, disabled bool) ui.Element {
	t := c.Theme()
	button := ui.ButtonBase(c.Key(key)).Height(28).Radius(8).Padding(0, 12).
		AlignItems(ui.Center).Justify(ui.Center).Disabled(disabled).Label(label)
	button.Background(t.Accent)
	if disabled {
		button.Opacity(0.4)
	} else if button.Pressed() {
		button.Background(t.AccentPressed)
	} else if button.Hovered() {
		button.Background(t.AccentHover)
	}
	button.Children(func() {
		ui.Text(c, label).FontSize(14 * automationDensityScale(c)).TextColor(t.AccentText).SingleLine()
	})
	return button
}

// automationSecondaryButton renders a quiet bordered action.
func automationSecondaryButton(c *ui.Context, key, label string, disabled bool, icon *ui.SVG) ui.Element {
	t := c.Theme()
	button := ui.ButtonBase(c.Key(key)).Height(32).Radius(8).Padding(0, 12).
		AlignItems(ui.Center).Justify(ui.Center).Gap(6).Disabled(disabled).Label(label)
	button.Background(InputSurface(t)).BorderWidth(1).BorderColor(t.Border)
	if disabled {
		button.Opacity(0.4)
	} else if button.Pressed() {
		button.Background(t.SurfacePressed)
	} else if button.Hovered() {
		button.Background(t.SurfaceHover)
	}
	button.Children(func() {
		if icon != nil {
			ui.Icon(c, icon).FontSize(16).TextColor(t.Text)
		}
		ui.Text(c, label).FontSize(14 * automationDensityScale(c)).TextColor(t.Text).SingleLine()
	})
	return button
}

// automationIconButton renders a 28-DIP icon action with the reference's
// quiet hover face.
func automationIconButton(c *ui.Context, key, label string, icon *ui.SVG, disabled bool) ui.Element {
	t := c.Theme()
	button := ui.ButtonBase(c.Key(key)).Width(28).Height(28).Radius(8).Center().
		Disabled(disabled).Label(label)
	switch {
	case disabled:
		button.Opacity(0.4)
	case button.Pressed():
		button.Background(t.SurfacePressed)
	case button.Hovered():
		button.Background(t.SurfaceHover)
	}
	button.Children(func() {
		ui.Icon(c, icon).FontSize(14).TextColor(t.TextMuted)
	})
	return button
}

func automationItalicMenuPanel(t *ui.Theme, panel ui.Element) {
	MenuPanel(t, panel)
	panel.Padding(Space4)
}

// automationFormWidth returns the inner content width the edit page's
// full-width form controls span, which a full-width picker menu matches.
func automationFormWidth(c *ui.Context, o AutomationsPageOptions) float32 {
	inset := automationPageInsetX
	if o.Density == DensityComfortable {
		inset = automationPageInsetXSmall
	}
	width := automationPageWidth(c, o) - 2*inset
	if width < 0 {
		return 0
	}
	return width
}

// automationMenuButtonOptions styles the compact picker menus: the panel is
// narrow enough for a pill and rows are 28 high at 13.
func automationMenuButtonOptions(t *ui.Theme, width float32) ui.PopoverMenuButtonOptions {
	return ui.PopoverMenuButtonOptions{
		At:   ui.AnchorBottomEnd,
		Self: ui.AnchorTopEnd,
		Panel: func(panel ui.Element) {
			automationItalicMenuPanel(t, panel)
			if width > 0 {
				panel.Width(width)
			}
		},
		Item: func(item ui.Element) {
			item.Padding(4, 8).Radius(6).FontSize(13).MinHeight(28)
		},
	}
}

// automationFieldMenuOptions styles a menu that drops from a full-width
// field: it opens below the field's start edge, matches the field's width,
// and uses the reference's 32-DIP rows at 14 with 6-DIP panel padding
// (ZCode's DropdownMenuContent w-[148px] p-1.5 and min-h-8 px-2 py-2 items,
// widened to the trigger).
func automationFieldMenuOptions(t *ui.Theme, width float32) ui.PopoverMenuButtonOptions {
	return ui.PopoverMenuButtonOptions{
		At:   ui.AnchorBottomStart,
		Self: ui.AnchorTopStart,
		Panel: func(panel ui.Element) {
			MenuPanel(t, panel)
			panel.Padding(Space6)
			if width > 0 {
				panel.MinWidth(width).Width(width)
			}
		},
		Item: func(item ui.Element) {
			item.Padding(8, 8).Radius(6).FontSize(14).MinHeight(32)
		},
	}
}

// automationPill renders a compact pill trigger for a picker control.
func automationPill(c *ui.Context, key, label, text string, disabled bool, icon *ui.SVG, iconEnd bool) ui.Element {
	t := c.Theme()
	pill := ui.ButtonBase(c.Key(key)).MinHeight(24).Radius(12).Padding(2, 8).
		AlignItems(ui.Center).Gap(4).Disabled(disabled).Label(label)
	pill.Background(t.SurfaceHover)
	if disabled {
		pill.Opacity(0.4)
	} else if pill.Pressed() || pill.Hovered() {
		pill.Background(t.SurfacePressed)
	}
	pill.Children(func() {
		if icon != nil && !iconEnd {
			ui.Icon(c, icon).FontSize(14).TextColor(t.TextMuted)
		}
		ui.Text(c, text).FontSize(automationBodyFont(c, DensityCompact)).TextColor(t.Text).SingleLine()
		if iconEnd {
			ui.Icon(c, icon).FontSize(12).TextColor(t.TextMuted)
		}
	})
	return pill
}

// automationNumberSelect is a pill picker backed by a menu of integer values.
func automationNumberSelect(c *ui.Context, key, label string, value *int, min, max int, format func(int) string, width float32, disabled bool) ui.Element {
	t := c.Theme()
	text := format(*value)
	pill := automationPill(c, key, label, text, disabled, icons.ChevronDown, true)
	opts := automationMenuButtonOptions(t, width)
	opts.At, opts.Self = ui.AnchorBottomStart, ui.AnchorTopStart
	pill.PopoverMenuButton(func(m *ui.Menu) {
		if width > 0 {
			m.MaxWidth(width)
		}
		for option := min; option <= max; option++ {
			option := option
			if m.Item(format(option)).ID(key + "-" + itoa(option)).Checked(option == *value).Chosen() {
				*value = option
			}
		}
	}, opts)
	return pill
}

// automationTextInput styles one single-line input on the 36-DIP form
// control geometry.

// automationCardStatusDot draws the small status dot used in pills.
func automationCardStatusDot(c *ui.Context, kind string) ui.Element {
	t := c.Theme()
	color := t.TextMuted
	switch kind {
	case "active":
		color = t.Success
	case "paused":
		color = t.Warning
	case "failed":
		color = t.Danger
	case "completed":
		color = TextSubtle(t)
	}
	return ui.Box(c).Width(6).Height(6).Radius(3).Background(color)
}

// automationRunStatusColors maps a run status to its dot and text colors.
func automationRunStatusColors(t *ui.Theme, status string) (ui.Color, ui.Color) {
	switch status {
	case "succeeded":
		return t.Success, t.Success
	case "failed":
		return t.Danger, t.Danger
	case "skipped":
		return t.Warning, t.Warning
	case "stopped":
		return TextSubtle(t), TextSubtle(t)
	default:
		return t.Accent, t.Accent
	}
}

// menuIconFor maps the shared SVG constants to their menu rasterizations.
func menuIconFor(icon *ui.SVG) ui.MenuIcon {
	switch icon {
	case icons.Play:
		return icons.MenuPlay()
	case icons.RotateCcw:
		return icons.MenuRotateCcw()
	case icons.CircleStop:
		return icons.MenuCircleStop()
	case icons.CirclePlay:
		return icons.MenuCirclePlay()
	case icons.Pencil:
		return icons.MenuPencil()
	case icons.Trash:
		return icons.MenuTrash()
	case icons.ExternalLink:
		return icons.MenuExternalLink()
	}
	return nil
}

func trimmedPrompt(prompt string) string {
	normalized := strings.Join(strings.Fields(prompt), " ")
	if normalized == "" {
		return " "
	}
	return normalized
}

func automationLifecycle(task clientcore.Automation) string { return string(task.LifecycleStatus) }
func automationDispatch(task clientcore.Automation) string  { return string(task.DispatchStatus) }
func automationLastError(task clientcore.Automation) string {
	return task.LastError.Or("")
}
func automationNextRun(task clientcore.Automation) int64 {
	if value, ok := task.NextRunAt.Get(); ok {
		return value
	}
	return 0
}
func automationRunCount(task clientcore.Automation) int64 { return task.RunCount }
func automationID(task clientcore.Automation) string      { return string(task.ID) }

func automationRuleOf(task clientcore.Automation) *clientcore.AutomationScheduleRule {
	return automationRule(&task)
}

func automationRunOutcome(run clientcore.AutomationRun) string {
	if value, ok := run.Outcome.Get(); ok {
		return string(value)
	}
	return ""
}
func automationRunDispatch(run clientcore.AutomationRun) string {
	return string(run.DispatchStatus)
}
func automationRunSession(run clientcore.AutomationRun) string {
	if value, ok := run.SessionID.Get(); ok {
		return string(value)
	}
	return ""
}
func automationRunScheduled(run clientcore.AutomationRun) int64 {
	if value, ok := run.ScheduledAt.Get(); ok {
		return value
	}
	return 0
}
func automationRunError(run clientcore.AutomationRun) string { return run.Error.Or("") }
func automationRunTrigger(run clientcore.AutomationRun) string {
	return string(run.Trigger)
}
