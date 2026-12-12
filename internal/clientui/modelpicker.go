package clientui

import (
	"math"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clienttext"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The model picker's measured metrics: the reference layout's 288-wide
// dropdown, its 32-high desktop rows, the 44-high touch target the design
// system requires, and the 240-high scrolling list (the reference's max-h-60).
const (
	// ModelPickerWidth is the desktop popover's width.
	ModelPickerWidth float32 = 288
	// ModelPickerRowHeight is one desktop model row's height.
	ModelPickerRowHeight float32 = 32
	// ModelPickerTouchRowHeight is one model row's height on touch.
	ModelPickerTouchRowHeight float32 = 44
	// modelPickerListHeight caps the scrolling model list.
	modelPickerListHeight float32 = 240
	// modelPickerThumb is the effort slider's thumb diameter.
	modelPickerThumb float32 = 28
	// modelPickerTrackHeight is the effort slider's track height.
	modelPickerTrackHeight float32 = 24
)

// ModelOption is one catalog model a composer's model picker offers. Its
// Reference is the base `provider/model`; the picker adds a reasoning level
// as the `#variant` suffix.
type ModelOption struct {
	Reference string
	Title     string
	// Levels are the model's reasoning variant IDs, low to high. Empty means
	// the model offers no reasoning choice.
	Levels []string
	// Unavailable marks a configured model the picker lists but cannot
	// choose, such as one whose provider has no credential. Reason is the
	// stable availability code behind it.
	Unavailable bool
	Reason      string
}

// ModelPickerState is what a model picker keeps between frames: the search
// text and the effort slider's pending stop. A composer keeps one and resets
// it when the session changes.
type ModelPickerState struct {
	// Search filters the model list.
	Search string
	// stop is the effort slider's position: 0 selects the model's default,
	// 1..n the level at that index. stopRef is the selection it was last set
	// from, so a selection the shell reports resets it, while a patch in
	// flight does not.
	stop    float64
	stopRef string
}

// Reset clears the picker's transient state for a new session.
func (s *ModelPickerState) Reset() {
	s.Search = ""
	s.stop = 0
	s.stopRef = ""
}

// ModelPickerOptions is a model picker's content: a search over the catalog,
// one row per model, and the selected model's reasoning effort.
type ModelPickerOptions struct {
	// Models lists the catalog.
	Models func() []ModelOption
	// Current is the live selection, `provider/model#variant`, or empty when
	// no model is chosen.
	Current func() string
	// Apply applies one selection to the session or the draft.
	Apply func(reference string)
	// RowHeight is one model row's height: the desktop row or the touch
	// target.
	RowHeight float32
	// SliderHeight is the effort slider's height: 32 on the desktop, the
	// touch target on mobile. Zero uses the desktop height.
	SliderHeight float32
	// Row builds one model row and reports whether the pointer or the keys
	// chose it. selected marks the model the shell reports as current.
	Row func(model ModelOption, selected bool) (chosen bool)
	// OpenProviders opens the surface that fixes a catalog with nothing
	// usable: the provider settings. Nil hides the action, as on a shell
	// without provider settings.
	OpenProviders func()
}

// ModelPickerBody builds a model picker's content: the search, the list of
// models, and the selected model's reasoning effort. The caller owns the
// panel around it and the trigger, so the desktop shows it in a menu and the
// mobile shell in a sheet.
func ModelPickerBody(c *ui.Context, state *ModelPickerState, options ModelPickerOptions) {
	t := c.Theme()
	var models []ModelOption
	if options.Models != nil {
		models = options.Models()
	}
	current := ""
	if options.Current != nil {
		current = options.Current()
	}
	base, _ := clientcore.SplitModelReference(current)
	// The shell's selection wins over a pending slider stop: a level applied
	// by another surface, or a refused patch, moves the thumb back.
	if current != state.stopRef {
		state.stopRef = current
		model, _ := modelFor(models, base)
		state.stop = float64(modelLevelIndex(model, current))
	}

	ui.Row(c.Key("model-search-row")).AlignItems(ui.Center).Padding(Space0, Space8).Children(func() {
		SearchField(c, SearchFieldOptions{
			Key:   "model-search",
			Query: &state.Search,
			Label: clienttext.Msg(c, "composer.model.search", nil),
		})
	})

	ui.Box(c).Height(Hairline).FillWidth().Margin(Space4, 0).Background(t.Border)

	query := strings.ToLower(strings.TrimSpace(state.Search))
	filtered := make([]ModelOption, 0, len(models))
	usable := 0
	for _, model := range models {
		if !model.Unavailable {
			usable++
		}
		if query == "" || strings.Contains(strings.ToLower(model.Title), query) {
			filtered = append(filtered, model)
		}
	}
	if len(filtered) == 0 {
		empty := "composer.model.empty"
		if len(models) == 0 {
			empty = "composer.model.none"
		}
		ui.Row(c.Key("model-empty")).MinHeight(options.RowHeight).Padding(Space0, Space8).
			AlignItems(ui.Center).Children(func() {
			ui.Text(c, clienttext.Msg(c, empty, nil)).FontSize(12).TextColor(t.TextMuted)
		})
	} else {
		ui.Scroll(c.Key("model-list")).MaxHeight(modelPickerListHeight).Children(func() {
			ui.Column(c).Children(func() {
				for _, model := range filtered {
					model := model
					chosen := options.Row != nil && options.Row(model, model.Reference == base && !model.Unavailable)
					if !chosen || model.Unavailable {
						continue
					}
					// Choosing a model starts at its default level: the
					// effort slider below then applies the level the user
					// raises it to. The section follows the new model in this
					// same build, not the one the frame opened on.
					current = model.Reference
					base = model.Reference
					state.stop = 0
					state.stopRef = model.Reference
					if options.Apply != nil {
						options.Apply(model.Reference)
					}
				}
			})
		})
	}

	// An empty catalog, or one whose models are all unusable, gets the
	// reason and the way out: the rows carry each model's reason, and this
	// block names the surface that fixes it.
	if usable == 0 && options.OpenProviders != nil {
		hint := "composer.model.noneHint"
		if len(models) > 0 {
			hint = "composer.model.unavailableHint"
		}
		label := clienttext.Msg(c, "composer.model.manage", nil)
		ui.Box(c).Height(Hairline).FillWidth().Margin(Space4, 0).Background(t.Border)
		ui.Column(c.Key("model-none")).Gap(Space4).Padding(Space4, Space8).Children(func() {
			ui.Text(c, clienttext.Msg(c, hint, nil)).FontSize(12).TextColor(t.TextMuted)
			action := ui.ButtonBase(c.Key("model-manage-providers")).
				Padding(Space4, Space8).Radius(6).AlignItems(ui.Center).Justify(ui.Start)
			if action.Hovered() {
				action.Background(t.SurfaceHover)
			}
			action.Label(label)
			action.Children(func() {
				ui.Text(c, label).FontSize(12).TextColor(t.Text)
			})
			if action.Clicked() {
				options.OpenProviders()
			}
		})
	}

	selected, ok := modelFor(models, base)
	if !ok || selected.Unavailable || len(selected.Levels) == 0 {
		return
	}
	ui.Box(c).Height(Hairline).FillWidth().Margin(Space4, 0).Background(t.Border)
	ui.Column(c.Key("model-effort")).Gap(Space4).Padding(Space4, Space8).Children(func() {
		ui.Row(c).Gap(Space8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, clienttext.Msg(c, "composer.model.effort", nil)).FontSize(12).
				TextColor(t.TextMuted).Shrink(0)
			ui.Text(c, modelLevelValue(c, selected, int(math.Round(state.stop)))).FontSize(12).
				SingleLine()
		})
		sliderHeight := options.SliderHeight
		if sliderHeight == 0 {
			sliderHeight = Space32
		}
		slider := ui.SliderBase(c.Key("model-effort-slider"), &state.stop, 0, float64(len(selected.Levels))).
			Step(1).Height(sliderHeight).
			Label(clienttext.Msg(c, "composer.model.effortAdjust", nil))
		slider.Draw(func(p *ui.Painter, r ui.Rect) {
			paintModelEffort(p, r, t, state.stop, len(selected.Levels))
		})
		// A pointer drag applies once it rests on a stop, so the session is
		// patched once per choice rather than once per frame.
		if !slider.Dragging() {
			index := int(math.Round(state.stop))
			if index != modelLevelIndex(selected, current) {
				reference := modelReferenceAt(selected, index)
				state.stopRef = reference
				if options.Apply != nil {
					options.Apply(reference)
				}
			}
		}
	})
}

// ModelRow lays out one model row: the title, and a check on the model the
// session uses. text is the row's text color, which the caller picks after
// painting the highlight.
func ModelRow(c *ui.Context, row ui.Element, title string, selected bool, text ui.Color, height float32) {
	row.Padding(Space0, Space8).Radius(6).Gap(Space8).AlignItems(ui.Center).MinHeight(height)
	row.Children(func() {
		ui.Text(c, title).FontSize(13).Grow(1).SingleLine().TextColor(text)
		if selected {
			ui.Icon(c, icons.Check).FontSize(14).TextColor(text)
		}
	})
}

// ModelUnavailableRow lays out one catalog model the picker cannot choose:
// the title and the reason, both muted, with no check and no hover surface.
func ModelUnavailableRow(c *ui.Context, row ui.Element, model ModelOption, height float32) {
	t := c.Theme()
	row.Padding(Space0, Space8).Radius(6).Gap(Space8).AlignItems(ui.Center).
		MinHeight(height).Label(model.Title + " · " + ProviderReasonText(c, model.Reason))
	row.Children(func() {
		ui.Text(c, model.Title).FontSize(13).Grow(1).SingleLine().TextColor(t.TextMuted)
		ui.Text(c, ProviderReasonText(c, model.Reason)).FontSize(12).Shrink(0).SingleLine().
			TextColor(t.TextMuted)
	})
}

// ProviderReasonText localizes the stable provider and model availability
// codes the server reports, so a picker row and a provider page say the same
// thing about the same reason.
func ProviderReasonText(c *ui.Context, reason string) string {
	switch reason {
	case "provider_unsupported_protocol":
		return clienttext.Msg(c, "settings.providers.reasonProtocol", nil)
	case "provider_base_url_missing":
		return clienttext.Msg(c, "settings.providers.reasonBaseURL", nil)
	case "provider_base_url_invalid":
		return clienttext.Msg(c, "settings.providers.reasonBaseURLInvalid", nil)
	case "provider_auth_missing":
		return clienttext.Msg(c, "settings.providers.reasonAuth", nil)
	case "provider_disabled", "model_disabled":
		return clienttext.Msg(c, "settings.providers.reasonDisabled", nil)
	case "provider_not_configured":
		return clienttext.Msg(c, "settings.providers.reasonNotConfigured", nil)
	}
	return reason
}

// ModelDisplay returns the chip's text for a selection: the catalog title and
// the localized level label. A selection the catalog does not know, and one
// with no model at all, still show something sensible.
func ModelDisplay(c *ui.Context, models []ModelOption, reference string) (title, level string) {
	base, variant := clientcore.SplitModelReference(reference)
	if base == "" {
		return "", ""
	}
	if model, ok := modelFor(models, base); ok {
		title = model.Title
	}
	if title == "" {
		title = base
		if index := strings.Index(title, "/"); index >= 0 {
			title = title[index+1:]
		}
	}
	return title, clienttext.ModelLevelLabel(c, variant)
}

// modelFor finds the catalog model a base reference names.
func modelFor(models []ModelOption, base string) (ModelOption, bool) {
	if base == "" {
		return ModelOption{}, false
	}
	for _, model := range models {
		if model.Reference == base {
			return model, true
		}
	}
	return ModelOption{}, false
}

// modelLevelIndex is the effort slider's stop for a selection: 0 for the
// model's default, 1..n for a level.
func modelLevelIndex(model ModelOption, reference string) int {
	_, variant := clientcore.SplitModelReference(reference)
	if variant == "" {
		return 0
	}
	for index, level := range model.Levels {
		if level == variant {
			return index + 1
		}
	}
	return 0
}

// modelReferenceAt is the selection at one of the effort slider's stops.
func modelReferenceAt(model ModelOption, index int) string {
	if index <= 0 || index > len(model.Levels) {
		return model.Reference
	}
	return clientcore.JoinModelReference(model.Reference, model.Levels[index-1])
}

// modelLevelValue names the level at one of the effort slider's stops.
func modelLevelValue(c *ui.Context, model ModelOption, index int) string {
	if index <= 0 || index > len(model.Levels) {
		return clienttext.Msg(c, "composer.model.level.default", nil)
	}
	return clienttext.ModelLevelLabel(c, model.Levels[index-1])
}

// paintModelEffort draws the effort slider: a 24-high track, the filled part
// up to the thumb, one dot per stop, and the thumb. The monochrome palette
// keeps the control inside the design system's neutral layers.
func paintModelEffort(p *ui.Painter, r ui.Rect, t *ui.Theme, value float64, levels int) {
	track := ui.Rect{X: r.X, Y: r.Y + (r.H-modelPickerTrackHeight)/2, W: r.W, H: modelPickerTrackHeight}
	p.Fill(track, t.Text.Alpha(0.08), modelPickerTrackHeight/2)
	if levels > 0 {
		progress := float32(math.Max(0, math.Min(value, float64(levels)))) / float32(levels)
		if progress > 0 {
			fill := modelPickerThumb/2 + (r.W-modelPickerThumb)*progress
			p.Fill(ui.Rect{X: track.X, Y: track.Y, W: fill, H: track.H},
				t.Text.Alpha(0.18), modelPickerTrackHeight/2)
		}
	}
	thumbY := r.Y + (r.H-modelPickerThumb)/2
	for i := 0; i <= levels; i++ {
		x := r.X + modelPickerThumb/2 + (r.W-modelPickerThumb)*float32(i)/float32(max(levels, 1))
		color := t.Text.Alpha(0.35)
		if float64(i) <= value {
			color = t.Text.Alpha(0.8)
		}
		p.Fill(ui.Rect{X: x - 2, Y: r.Y + r.H/2 - 2, W: 4, H: 4}, color, 2)
	}
	x := r.X + modelPickerThumb/2
	if levels > 0 {
		x += (r.W - modelPickerThumb) * float32(math.Max(0, math.Min(value, float64(levels)))) / float32(levels)
	}
	p.Fill(ui.Rect{X: x - modelPickerThumb/2, Y: thumbY, W: modelPickerThumb, H: modelPickerThumb}, t.Text, modelPickerThumb/2)
}

// ModelPickerPanel styles the panel a model picker's body sits in: the menu
// surface, one hairline, 8-DIP corners, 4-DIP padding, and the shadow of a
// floating layer.
func ModelPickerPanel(t *ui.Theme, panel ui.Element, width float32) {
	shadow := ui.RGBA(0, 0, 0, 0.18)
	if t.Dark {
		shadow = ui.RGBA(0, 0, 0, 0.45)
	}
	panel.Background(sidebarMenuColor(t.Dark)).BorderWidth(Hairline).BorderColor(t.Border).
		Radius(8).Padding(Space4).NoShadow().Shadow(0, 16, 40, 0, shadow)
	if width > 0 {
		panel.Width(width)
	}
}
