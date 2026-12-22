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
	// ModelPickerFlyoutMinWidth is the provider flyout's floor: the rows
	// keep breathing room past their names, with the check riding the row's
	// end as the reference's does.
	ModelPickerFlyoutMinWidth float32 = 160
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
	// ProviderID names the provider the catalog entry came from, and
	// Context its context window in tokens, 0 when unknown.
	ProviderID string
	Context    int64
}

// ModelPickerState is what a model picker keeps between frames: the search
// text, the provider the panel browses, and the effort slider's pending
// stop. A composer keeps one and resets it when the session changes.
type ModelPickerState struct {
	// Search filters the browsed provider's models.
	Search string
	// provider is the provider the panel browses: set when the user picks
	// one in the provider views or a model applies. Empty follows the
	// selection, as the reference's browse state does.
	provider string
	// providersOpen is the touch shell's drill-down: the provider row opened
	// the provider list in place. The desktop's flyout is its menu's own
	// state and needs none here.
	providersOpen bool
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
	s.provider = ""
	s.providersOpen = false
	s.stop = 0
	s.stopRef = ""
}

// SeedProvider sets the provider the panel opens on: the selection's, as
// the reference's menu opens on the selected group.
func (s *ModelPickerState) SeedProvider(id string) {
	s.provider = id
	s.providersOpen = false
}

// ProviderIDOf is the provider a selection's base reference belongs to,
// empty when the catalog lacks it.
func ProviderIDOf(models []ModelOption, reference string) string {
	base, _ := clientcore.SplitModelReference(reference)
	if model, ok := modelFor(models, base); ok {
		return model.ProviderID
	}
	return ""
}

// ProviderGroup is one provider's entry in the picker's provider views: its
// ID, the display name, and how many catalog models it carries.
type ProviderGroup struct {
	ID    string
	Title string
	Count int
}

// ModelPickerOptions is a model picker's content: a search over the browsed
// provider's models, one row per model, and the selected model's reasoning
// effort.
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
	// ProviderTitle names one provider for the catalog's provider menu. Nil
	// shows the raw provider ID.
	ProviderTitle func(id string) string
	// ProviderRow builds the panel's first row and its provider flyout:
	// viewed is the provider the panel browses, and pick switches to one.
	// The desktop builds them as its menu's submenu item and panel, which
	// open on a hover or a click as the reference's do; nil (a touch shell)
	// uses the reference's narrow drill-down in place.
	ProviderRow func(viewed string, providers []ProviderGroup, pick func(id string))
}

// ModelPickerBody builds a model picker's content: the provider row with its
// provider flyout, the search, the browsed provider's models, and the
// selected model's reasoning effort. The caller owns the panel around it and
// the trigger, so the desktop shows it in a menu and the mobile shell in a
// sheet. The provider row is the panel's first row and names the provider
// the panel browses; its flyout lists the catalog's providers, as the
// reference's panel does. Browsing another provider is navigation: the
// effort section follows the selection alone.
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
	// by another surface, or a refused patch, moves the thumb back. The view
	// follows the selection again too, as the reference's browse state does.
	// Wait for the catalog before recording the selection as synced: an
	// empty catalog cannot place the variant, and a stop left at the default
	// would re-apply the bare model the moment the catalog arrives.
	if model, ok := modelFor(models, base); ok {
		if current != state.stopRef {
			state.stopRef = current
			state.stop = float64(modelLevelIndex(model, current))
			state.provider = ""
		}
	} else if current != state.stopRef {
		state.stopRef = ""
		state.stop = 0
	}
	groups := groupCatalogModels(models, options.ProviderTitle)
	providers := make([]ProviderGroup, 0, len(groups))
	for _, group := range groups {
		providers = append(providers, ProviderGroup{ID: group.provider, Title: group.title, Count: len(group.models)})
	}

	// The provider the panel browses: the one the user picked, else the
	// selection's, else the catalog's first.
	viewed := ""
	if state.provider != "" {
		viewed = state.provider
	} else if model, ok := modelFor(models, base); ok {
		viewed = model.ProviderID
	} else if len(groups) > 0 {
		viewed = groups[0].provider
	}
	selected, hasSelection := modelFor(models, base)
	// Browsing another provider is navigation: the effort section follows
	// the selection alone and shows its placeholder until the view returns
	// to it.
	browsing := hasSelection && viewed != "" && viewed != selected.ProviderID

	if len(groups) > 0 {
		if options.ProviderRow != nil {
			options.ProviderRow(viewed, providers, func(id string) {
				state.provider = id
				state.providersOpen = false
				state.Search = ""
			})
		} else if state.providersOpen {
			// The touch shell's drill-down: the provider list replaces the
			// panel's body, as the reference's narrow variant does.
			state.showProviders(c, options, providers, viewed, func(id string) {
				state.provider = id
				state.providersOpen = false
				state.Search = ""
			})
			return
		} else {
			providerTrigger(c, state, options, viewed)
		}
	}
	ui.Box(c).Height(Hairline).FillWidth().Margin(Space4, 0).Background(t.Border)

	ui.Row(c.Key("model-search-row")).AlignItems(ui.Center).Gap(Space4).Padding(Space0, Space8).Children(func() {
		ui.Text(c, clienttext.Msg(c, "composer.model.heading", nil)).FontSize(12).
			TextColor(t.TextMuted).Shrink(0)
		SearchField(c, SearchFieldOptions{
			Key:   "model-search",
			Query: &state.Search,
			Label: clienttext.Msg(c, "composer.model.search", nil),
		})
	})

	ui.Box(c).Height(Hairline).FillWidth().Margin(Space4, 0).Background(t.Border)

	var group *modelGroup
	for index := range groups {
		if groups[index].provider == viewed {
			group = &groups[index]
			break
		}
	}
	query := strings.ToLower(strings.TrimSpace(state.Search))
	switch {
	case len(models) == 0:
		ui.Row(c.Key("model-empty")).MinHeight(options.RowHeight).Padding(Space0, Space8).
			AlignItems(ui.Center).Children(func() {
			ui.Text(c, clienttext.Msg(c, "composer.model.none", nil)).FontSize(12).TextColor(t.TextMuted)
		})
	case group == nil:
		// The browsed provider lost its models: the catalog changed under
		// the open panel.
		ui.Row(c.Key("model-empty")).MinHeight(options.RowHeight).Padding(Space0, Space8).
			AlignItems(ui.Center).Children(func() {
			ui.Text(c, clienttext.Msg(c, "composer.model.none", nil)).FontSize(12).TextColor(t.TextMuted)
		})
	default:
		matched := make([]ModelOption, 0, len(group.models))
		for _, model := range group.models {
			if query == "" || strings.Contains(strings.ToLower(model.Title), query) {
				matched = append(matched, model)
			}
		}
		if len(matched) == 0 {
			ui.Row(c.Key("model-search-empty")).MinHeight(options.RowHeight).Padding(Space0, Space8).
				AlignItems(ui.Center).Children(func() {
				ui.Text(c, clienttext.Msg(c, "composer.model.empty", nil)).FontSize(12).TextColor(t.TextMuted)
			})
		} else {
			ui.Column(c).Children(func() {
				ui.Scroll(c.Key("model-list")).MaxHeight(modelPickerListHeight).Children(func() {
					ui.Column(c).Children(func() {
						for _, model := range matched {
							model := model
							chosen := options.Row != nil && options.Row(model, model.Reference == base && !model.Unavailable)
							if !chosen || model.Unavailable {
								continue
							}
							// Choosing a model starts at its default level: the
							// effort slider below then applies the level the user
							// raises it to. The section follows the new model in
							// this same build, not the one the frame opened on,
							// and the view comes back to its provider.
							current = model.Reference
							base = model.Reference
							selected, hasSelection = model, true
							browsing = false
							state.stop = 0
							state.stopRef = model.Reference
							state.provider = model.ProviderID
							if options.Apply != nil {
								options.Apply(model.Reference)
							}
						}
					})
				})
			})
		}
	}

	// An effort the catalog does not know stays off the panel; one for a
	// model the panel is not browsing shows the placeholder, as the
	// reference's empty level does.
	if !hasSelection || selected.Unavailable || len(selected.Levels) == 0 {
		return
	}
	ui.Box(c).Height(Hairline).FillWidth().Margin(Space4, 0).Background(t.Border)
	ui.Column(c.Key("model-effort")).Gap(Space4).Padding(Space4, Space8).Children(func() {
		value := ""
		if !browsing {
			value = modelLevelValue(c, selected, int(math.Round(state.stop)))
		} else {
			value = clienttext.Msg(c, "composer.model.level.placeholder", nil)
		}
		ui.Row(c).Gap(Space8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, clienttext.Msg(c, "composer.model.effort", nil)).FontSize(12).
				TextColor(t.TextMuted).Shrink(0)
			ui.Text(c, value).FontSize(12).SingleLine()
		})
		if browsing {
			return
		}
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

// providerTrigger is the touch shell's provider row: a plain button that
// opens the drill-down, as the reference's narrow trigger does.
func providerTrigger(c *ui.Context, state *ModelPickerState, options ModelPickerOptions, viewed string) {
	t := c.Theme()
	name := viewed
	if options.ProviderTitle != nil {
		name = options.ProviderTitle(viewed)
	}
	row := ui.ButtonBase(c.Key("model-provider-trigger")).Padding(Space4, Space8).Radius(6).
		AlignItems(ui.Center).MinHeight(options.RowHeight).FillWidth()
	row.Label(clienttext.Msg(c, "composer.model.provider", map[string]any{"provider": name}))
	switch {
	case row.Pressed():
		row.Background(t.SurfacePressed)
	case row.Hovered():
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		ui.Text(c, name).FontSize(13).Grow(1).SingleLine()
		ui.Icon(c, icons.ChevronRight).FontSize(14).TextColor(t.TextMuted)
	})
	if row.Clicked() {
		state.providersOpen = true
	}
}

// showProviders lays the touch drill-down out: the way back, then one row
// per provider with a check on the browsed one, as the reference's narrow
// variant does. viewed, not the stored browse state, marks the check: an
// outside selection change resets the store while the view follows it.
func (s *ModelPickerState) showProviders(c *ui.Context, options ModelPickerOptions, providers []ProviderGroup, viewed string, pick func(id string)) {
	t := c.Theme()
	back := ui.ButtonBase(c.Key("model-back")).Padding(Space4, Space8).Radius(6).
		Gap(Space4).AlignItems(ui.Center).Justify(ui.Start)
	back.Label(clienttext.Msg(c, "common.back", nil))
	if back.Hovered() {
		back.Background(t.SurfaceHover)
	}
	back.Children(func() {
		ui.Icon(c, icons.ChevronLeft).FontSize(14)
		ui.Text(c, clienttext.Msg(c, "common.back", nil)).FontSize(12)
	})
	if back.Clicked() {
		s.providersOpen = false
	}
	ui.Box(c).Height(Hairline).FillWidth().Margin(Space4, 0).Background(t.Border)
	ui.Column(c).Children(func() {
		ui.Scroll(c.Key("provider-list")).MaxHeight(modelPickerListHeight).Children(func() {
			ui.Column(c).Children(func() {
				for _, provider := range providers {
					provider := provider
					active := provider.ID == viewed
					row := ui.ButtonBase(c.Key("provider-"+provider.ID)).Padding(Space0, Space8).
						Radius(6).Gap(Space8).AlignItems(ui.Center).MinHeight(options.RowHeight).FillWidth()
					if row.Hovered() {
						row.Background(t.SurfaceHover)
					}
					row.Children(func() {
						ui.Text(c, provider.Title).FontSize(13).Grow(1).SingleLine()
						if active {
							ui.Icon(c, icons.Check).FontSize(14)
						}
					})
					if row.Clicked() {
						pick(provider.ID)
					}
				}
			})
		})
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

// CatalogModel is the catalog entry a selection's base reference names, nil
// when the catalog lacks it.
func CatalogModel(models []ModelOption, reference string) *ModelOption {
	base, _ := clientcore.SplitModelReference(reference)
	if model, ok := modelFor(models, base); ok {
		return &model
	}
	return nil
}

// ModelLevelIndex is the selection's place among a model's reasoning
// levels: 0 for the model's default, 1..n for a level.
func ModelLevelIndex(model *ModelOption, reference string) int {
	return modelLevelIndex(*model, reference)
}

// NextEffortLevel is the selection after the current one: the levels wrap,
// and the model's default sits under the last level. Empty when the model
// has no levels.
func NextEffortLevel(models []ModelOption, reference string) string {
	base, _ := clientcore.SplitModelReference(reference)
	model, ok := modelFor(models, base)
	if !ok || len(model.Levels) == 0 {
		return ""
	}
	next := modelLevelIndex(model, reference) + 1
	if next > len(model.Levels) {
		next = 0
	}
	return modelReferenceAt(model, next)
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
// designlint:allow raw-color: 黑 α 阴影效果层，非调色板 token；2026-12-23 确认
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
