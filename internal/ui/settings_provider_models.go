package ui

import (
	"context"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The provider detail's model list and the add/edit-model modal. The list
// shows capabilities as icons; the modal owns the smart match, the remote
// fetch, and the reasoning-level editor.

// variantIDPattern is the accepted reasoning-level ID shape.
var variantIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// providerModelRow is one model in the provider detail.
type providerModelRow struct {
	id         string
	name       string
	source     string
	configured bool
	available  bool
	reason     string
	disabled   bool
	context    int64
	maxOutput  int64
	tools      bool
	input      []string
	reasoning  bool
	variants   []modelLevel
}

// modelLevel is one reasoning level. The settings ride along so an Anthropic
// thinking budget survives a save.
type modelLevel struct {
	id              string
	reasoningEffort string
	thinking        string
	budget          int64
}

// modelForm is the modal's editable values.
type modelForm struct {
	id        string
	context   string
	maxOutput string
	tools     bool
	reasoning bool
	image     bool
	// extraInput preserves the modalities the form does not expose, such as
	// video, audio, and PDF, so an edit does not drop catalog metadata.
	extraInput []string
	levels     bool
	levelList  []modelLevel
}

// modelMatch is the smart match's outcome.
type modelMatch struct {
	matched        bool
	kind           string
	sourceProvider string
	sourceModel    string
	name           string
}

// modelDialogState is the add/edit-model modal.
type modelDialogState struct {
	creating   bool
	providerID string
	protocol   string
	revision   string
	form       modelForm
	err        string
	field      string
	saving     bool
	smart      bool

	match        modelMatch
	matchID      string
	matchPending bool
	matchSeq     int

	remoteOpen    bool
	remoteLoading bool
	remoteErr     string
	remote        []remoteModelRow
}

// remoteModelRow is one model ID the provider serves.
type remoteModelRow struct {
	id   string
	name string
}

// modelConfirm is a pending model removal.
type modelConfirm struct {
	providerID string
	modelID    string
	revision   string
}

// loadProviderModels fetches the selected provider's models once.
func (d *Desktop) loadProviderModels(server *clientcore.ServerCore, id string) {
	d.mu.Lock()
	if d.providerModelsLoading {
		d.mu.Unlock()
		return
	}
	d.providerModelsLoading = true
	d.providerModelsErr = ""
	d.mu.Unlock()
	go func() {
		list, err := server.Connection().ProviderModels(context.Background(), id)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.providerModelsLoading = false
			if d.openProvider != id {
				return
			}
			if err != nil {
				d.providerModelsErr = providerErrorText(err.Error())
				return
			}
			rows := make([]providerModelRow, 0, len(list.Models))
			for _, model := range list.Models {
				row := providerModelRow{
					id:         model.ID,
					name:       model.Name.Or(""),
					source:     string(model.Source),
					configured: model.Configured,
					available:  model.Available,
					reason:     model.Reason.Or(""),
					disabled:   model.Disabled.Or(false),
					context:    model.Context,
					maxOutput:  model.MaxOutput,
					tools:      model.Tools,
					input:      append([]string(nil), model.Input...),
					reasoning:  model.Reasoning,
				}
				for _, variant := range model.Variants {
					settings := variant.Settings.Value
					row.variants = append(row.variants, modelLevel{
						id:              variant.ID,
						reasoningEffort: settings.ReasoningEffort.Or(""),
						thinking:        string(settings.Thinking.Or("")),
						budget:          settings.ThinkingBudgetTokens.Or(0),
					})
				}
				rows = append(rows, row)
			}
			sort.SliceStable(rows, func(i, j int) bool {
				if rows[i].configured != rows[j].configured {
					return rows[i].configured
				}
				return rows[i].id < rows[j].id
			})
			d.providerModels = rows
			d.providerModelsRevision = list.Revision
			if d.providerDoc != nil && d.providerDoc.id == id {
				d.providerDoc.revision = list.Revision
			}
			if d.modelOpen && d.modelDialog.providerID == id {
				d.modelDialog.revision = list.Revision
			}
		})
	}()
}

// providerModelsSection is the detail's Models area: the reference's muted
// section label with its add action on one row, then the models in a bordered
// list, or a dashed placeholder while it is empty.
func (d *Desktop) providerModelsSection(c *ui.Context, server *clientcore.ServerCore, doc *providerDocState) {
	t := c.Theme()
	d.mu.Lock()
	models := append([]providerModelRow(nil), d.providerModels...)
	err := d.providerModelsErr
	loading := d.providerModelsLoading
	expanded := d.providerModelsExpanded
	revision := d.providerModelsRevision
	d.mu.Unlock()
	readOnly := doc.source == "project"
	ui.Column(c).FillWidth().Gap(clientui.Space8).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
			ui.Text(c, msg(c, "settings.providers.models", nil)).FontSize(12).
				TextColor(t.TextMuted).Grow(1)
			if !readOnly {
				providerSecondaryButton(c, "provider-add-model",
					msg(c, "settings.providers.addModel", nil), icons.Plus,
					revision == "", func() { d.openModelDialog(server, true, nil) })
			}
		})
		if err != "" {
			settingsError(c, err)
			if ui.Button(c, msg(c, "settings.providers.retry", nil)).Clicked() {
				d.mu.Lock()
				d.providerModels = nil
				d.providerModelsErr = ""
				d.mu.Unlock()
			}
			return
		}
		if loading && models == nil {
			// The placeholder holds the empty list's height: the rows below
			// never jump when the request lands, which also keeps the form's
			// hit geometry stable.
			ui.Row(c).FillWidth().Height(clientui.ProviderModelEmptyHeight).Radius(8).
				BorderWidth(1).BorderStyle(ui.BorderDashed).BorderColor(t.Border).
				AlignItems(ui.Center).Gap(clientui.Space8).
				Padding(0, clientui.Space12).Children(func() {
				ui.Text(c, "…").FontSize(12).TextColor(t.TextMuted)
			})
			return
		}
		if len(models) == 0 {
			ui.Row(c).FillWidth().Height(clientui.ProviderModelEmptyHeight).Radius(8).
				BorderWidth(1).BorderStyle(ui.BorderDashed).BorderColor(t.Border).
				AlignItems(ui.Center).Gap(clientui.Space8).
				Padding(0, clientui.Space12).Children(func() {
				ui.Icon(c, icons.Info).FontSize(14).TextColor(t.TextMuted)
				ui.Text(c, msg(c, "settings.providers.modelsEmpty", nil)).
					FontSize(12).TextColor(t.TextMuted)
			})
			return
		}
		limit := len(models)
		if !expanded && limit > 8 {
			limit = 8
		}
		list := ui.Column(c).FillWidth().Radius(8).
			BorderWidth(1).BorderColor(t.Border).Background(clientui.InputSurface(t))
		list.Children(func() {
			for index, model := range models[:limit] {
				d.providerModelRow(c, server, model, readOnly, index < limit-1)
			}
		})
		if len(models) > 8 {
			label := msg(c, "settings.providers.showAllModels", map[string]any{"count": len(models)})
			if expanded {
				label = msg(c, "settings.providers.showFewerModels", nil)
			}
			if ui.Button(c, label).Clicked() {
				d.mu.Lock()
				d.providerModelsExpanded = !d.providerModelsExpanded
				d.mu.Unlock()
			}
		}
	})
}

// providerSecondaryButton is the reference's secondary control: a filled
// surface with no border, a 14-DIP icon, and a 28-DIP height.
func providerSecondaryButton(c *ui.Context, key, label string, icon *ui.SVG, disabled bool, click func()) {
	t := c.Theme()
	button := ui.ButtonBase(c.Key(key)).Height(clientui.IconControlSize).Radius(6).
		Padding(0, clientui.Space8).Gap(clientui.Space4).AlignItems(ui.Center).
		Background(clientui.InputSurface(t)).Label(label).Disabled(disabled)
	switch {
	case button.Pressed():
		button.Background(t.SurfacePressed)
	case button.Hovered():
		button.Background(t.SurfaceHover)
	}
	button.Children(func() {
		ui.Icon(c, icon).FontSize(14).TextColor(t.TextMuted)
		ui.Text(c, label).FontSize(12)
	})
	if button.Clicked() {
		click()
	}
}

// providerModelRow is one two-line model row: the ID and actions, then the
// context, capability icons, levels, source, and status. Rows sit in the
// bordered list, a hairline apart.
func (d *Desktop) providerModelRow(c *ui.Context, server *clientcore.ServerCore, model providerModelRow, readOnly, divider bool) {
	t := c.Theme()
	row := ui.Column(c.Key("model-"+model.id)).FillWidth().Gap(2).
		Padding(clientui.Space8, clientui.Space12)
	if divider {
		row.BorderWidth(0, 0, 1, 0).BorderColor(t.Border)
	}
	row.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(4).Children(func() {
			name := model.id
			modelName := ui.Text(c, name).FontSize(12).Grow(1).SingleLine().TruncateMiddle()
			clientui.Tooltip(c, modelName, name)
			if !readOnly {
				if model.configured {
					if clientui.QuietIcon(c, "model-edit-"+model.id,
						msg(c, "settings.providers.edit", nil),
						msg(c, "settings.providers.edit", nil), icons.Pencil).Clicked() {
						edit := model
						d.openModelDialog(server, false, &edit)
					}
					if clientui.QuietIcon(c, "model-remove-"+model.id,
						msg(c, "settings.providers.removeModel", nil),
						msg(c, "settings.providers.removeModel", nil), icons.Trash).Clicked() {
						d.mu.Lock()
						d.modelConfirm = &modelConfirm{
							providerID: d.openProvider,
							modelID:    model.id,
							revision:   d.providerModelsRevision,
						}
						d.modelConfirmOpen = true
						d.mu.Unlock()
					}
				} else {
					if clientui.QuietIcon(c, "model-edit-"+model.id,
						msg(c, "settings.providers.overrideModel", nil),
						msg(c, "settings.providers.overrideModel", nil), icons.Pencil).Clicked() {
						edit := model
						d.openModelDialog(server, false, &edit)
					}
				}
			}
		})
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			contextBadge := msg(c, "settings.providers.contextBadge", map[string]any{"value": model.context})
			contextText := ui.Text(c, formatTokens(model.context)).FontSize(11).TextColor(t.TextMuted).
				Label(contextBadge)
			clientui.Tooltip(c, contextText, contextBadge)
			modelCapabilityIcons(c, model)
			if len(model.variants) > 0 {
				levels := make([]string, 0, len(model.variants))
				for _, level := range model.variants {
					levels = append(levels, level.id)
				}
				label := msg(c, "settings.providers.levelsBadge", map[string]any{
					"count": len(model.variants), "levels": strings.Join(levels, ", "),
				})
				clientui.Tooltip(c, ui.Icon(c, icons.Layers).FontSize(14).TextColor(t.TextMuted).Label(label), label)
				ui.Text(c, strconv.Itoa(len(model.variants))).FontSize(11).TextColor(t.TextMuted)
			}
			ui.Text(c, modelSourceText(c, model.source)).FontSize(11).TextColor(t.TextMuted)
			if !model.available {
				reason := model.reason
				if reason != "" {
					reason = providerReasonText(c, reason)
				} else {
					reason = msg(c, "settings.providers.unavailable", map[string]any{"reason": ""})
				}
				clientui.Tooltip(c, ui.Icon(c, icons.CircleSlash).FontSize(14).TextColor(t.TextMuted).
					Label(reason), reason)
			}
		})
	})
}

// modelCapabilityIcons renders only the capabilities the model has.
func modelCapabilityIcons(c *ui.Context, model providerModelRow) {
	t := c.Theme()
	add := func(icon *ui.SVG, label string) {
		clientui.Tooltip(c, ui.Icon(c, icon).FontSize(14).TextColor(t.TextMuted).Label(label), label)
	}
	if model.tools {
		add(icons.Wrench, msg(c, "settings.providers.capTools", nil))
	}
	if hasModality(model.input, "image") {
		add(icons.Image, msg(c, "settings.providers.capImage", nil))
	}
	if model.reasoning {
		add(icons.Brain, msg(c, "settings.providers.capReasoning", nil))
	}
	if hasModality(model.input, "video") {
		add(icons.Video, msg(c, "settings.providers.capVideo", nil))
	}
	if hasModality(model.input, "audio") {
		add(icons.AudioLines, msg(c, "settings.providers.capAudio", nil))
	}
	if hasModality(model.input, "pdf") {
		add(icons.FileText, msg(c, "settings.providers.capPDF", nil))
	}
	// Text output is the model's primary contract; show it last so the
	// capability group reads tools → media → reasoning → output.
	add(icons.Type, msg(c, "settings.providers.capText", nil))
}

// modelSourceText localizes a model's source.
func modelSourceText(c *ui.Context, source string) string {
	if source == "config" {
		return msg(c, "settings.providers.sourceConfig", nil)
	}
	return msg(c, "settings.providers.sourceCatalog", nil)
}

// extraModalities returns the input modalities the form does not edit.
func extraModalities(input []string) []string {
	var out []string
	for _, modality := range input {
		if modality != "text" && modality != "image" {
			out = append(out, modality)
		}
	}
	return out
}

// hasModality reports whether the list names one modality.
func hasModality(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// formatTokens renders a compact context badge.
func formatTokens(value int64) string {
	switch {
	case value >= 1_000_000 && value%1_000_000 == 0:
		return strconv.FormatInt(value/1_000_000, 10) + "M"
	case value >= 1_000 && value%1_000 == 0:
		return strconv.FormatInt(value/1_000, 10) + "K"
	default:
		return strconv.FormatInt(value, 10)
	}
}

// modelDialogView is the add/edit-model modal.
func (d *Desktop) modelDialogView(c *ui.Context, server *clientcore.ServerCore) {
	d.mu.Lock()
	open := d.modelOpen
	dialog := d.modelDialog
	d.mu.Unlock()
	if !open {
		return
	}
	if dialog.creating && dialog.smart {
		id := strings.TrimSpace(d.modelDialog.form.id)
		d.mu.Lock()
		changed := d.modelDialog.matchID != id
		d.mu.Unlock()
		if changed {
			d.scheduleModelMatch(server, id)
		}
	}
	title := msg(c, "settings.providers.addModel", nil)
	if !dialog.creating {
		title = msg(c, "settings.providers.editModel", nil)
	}
	modal, dismissed := clientui.Modal(c, "model-dialog", open, func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
			ui.Text(c, title).FontSize(15).FontWeight(500).Grow(1)
			if clientui.QuietIcon(c, "model-dialog-close",
				msg(c, "common.close", nil), msg(c, "common.close", nil), icons.Close).Clicked() {
				d.mu.Lock()
				d.modelOpen = false
				d.mu.Unlock()
			}
		})
		if dialog.creating {
			smart := dialog.smart
			ui.Checkbox(c, &smart, msg(c, "settings.providers.smart", nil)).MinHeight(clientui.Space24)
			if smart != dialog.smart {
				d.mu.Lock()
				d.modelDialog.smart = smart
				if smart {
					d.modelDialog.matchID = ""
				}
				d.mu.Unlock()
			}
			d.modelSmartStatus(c, dialog)
		}
		if dialog.err != "" {
			settingsError(c, dialog.err)
		}
		ui.Scroll(c).MaxHeight(400).FillWidth().Children(func() {
			ui.Column(c).FillWidth().Gap(clientui.Space12).
				Padding(0, clientui.ScrollbarGutter, 0, 0).Children(func() {
				d.modelIDField(c, server, dialog)
				ui.Row(c).FillWidth().Gap(clientui.Space12).Children(func() {
					ui.Column(c).Grow(1).Children(func() {
						clientui.SettingsField(c, msg(c, "settings.providers.contextWindow", nil), func() {
							context := ui.TextInput(c.Key("model-context"), &d.modelDialog.form.context).
								Label(msg(c, "settings.providers.contextWindow", nil)).Grow(1)
							if dialog.field == "context" {
								context.AutoFocus()
							}
						})
					})
					ui.Column(c).Grow(1).Children(func() {
						clientui.SettingsField(c, msg(c, "settings.providers.maxOutput", nil), func() {
							maxOutput := ui.TextInput(c.Key("model-output"), &d.modelDialog.form.maxOutput).
								Label(msg(c, "settings.providers.maxOutput", nil)).Grow(1)
							if dialog.field == "maxOutput" {
								maxOutput.AutoFocus()
							}
						})
					})
				})
				ui.Checkbox(c, &d.modelDialog.form.tools, msg(c, "settings.providers.capTools", nil)).MinHeight(clientui.Space24)
				ui.Checkbox(c, &d.modelDialog.form.reasoning, msg(c, "settings.providers.capReasoning", nil)).MinHeight(clientui.Space24)
				ui.Checkbox(c, &d.modelDialog.form.image, msg(c, "settings.providers.capImage", nil)).MinHeight(clientui.Space24)
				if !d.modelDialog.form.reasoning {
					d.modelDialog.form.levels = false
				}
				ui.Checkbox(c, &d.modelDialog.form.levels, msg(c, "settings.providers.setLevels", nil)).
					MinHeight(clientui.Space24).Disabled(!d.modelDialog.form.reasoning)
				if d.modelDialog.form.levels {
					d.modelLevelsEditor(c)
				}
			})
		})
		ui.Row(c).FillWidth().Gap(clientui.Space8).Justify(ui.End).Children(func() {
			if ui.Button(c, msg(c, "common.cancel", nil)).
				Height(clientui.ControlHeight).Clicked() {
				d.mu.Lock()
				d.modelOpen = false
				d.mu.Unlock()
			}
			if ui.PrimaryButton(c, msg(c, "settings.providers.saveModel", nil)).
				Height(clientui.ControlHeight).Disabled(dialog.saving).Clicked() {
				d.saveModelDialog(server)
			}
		})
	})
	modal.Width(providerDialogWidth).Label(title)
	if dismissed {
		d.mu.Lock()
		d.modelOpen = false
		d.mu.Unlock()
	}
}

// openModelDialog opens the add or edit modal.
func (d *Desktop) openModelDialog(server *clientcore.ServerCore, creating bool, model *providerModelRow) {
	d.mu.Lock()
	providerID := d.openProvider
	revision := d.providerModelsRevision
	protocolName := ""
	if d.providerDoc != nil && d.providerDoc.form != nil {
		protocolName = d.providerDoc.form.protocol
	}
	d.mu.Unlock()
	if providerID == "" || revision == "" {
		return
	}
	form := modelForm{
		context:   "200000",
		maxOutput: "32000",
		tools:     true,
		image:     true,
	}
	if !creating && model != nil {
		form = modelForm{
			id:         model.id,
			context:    strconv.FormatInt(model.context, 10),
			maxOutput:  strconv.FormatInt(model.maxOutput, 10),
			tools:      model.tools,
			reasoning:  model.reasoning,
			image:      hasModality(model.input, "image"),
			extraInput: extraModalities(model.input),
			levels:     len(model.variants) > 0,
			levelList:  append([]modelLevel(nil), model.variants...),
		}
	}
	d.mu.Lock()
	d.modelDialog = modelDialogState{
		creating:   creating,
		providerID: providerID,
		protocol:   protocolName,
		revision:   revision,
		form:       form,
		smart:      creating,
	}
	d.modelOpen = true
	d.mu.Unlock()
}

// modelIDField is the model ID input and the remote fetch action.
func (d *Desktop) modelIDField(c *ui.Context, server *clientcore.ServerCore, dialog modelDialogState) {
	ready := true
	if row, ok := d.providerRowByID(dialog.providerID); ok {
		ready = row.available
	}
	clientui.SettingsField(c, msg(c, "settings.providers.modelID", nil), func() {
		ui.Row(c).FillWidth().Gap(clientui.Space8).AlignItems(ui.End).Children(func() {
			id := ui.TextInput(c.Key("model-id"), &d.modelDialog.form.id).
				Label(msg(c, "settings.providers.modelID", nil)).
				Placeholder(msg(c, "settings.providers.modelIDPlaceholder", nil)).Grow(1).
				Disabled(!dialog.creating)
			if dialog.field == "id" {
				id.AutoFocus()
				d.mu.Lock()
				d.modelDialog.field = ""
				d.mu.Unlock()
			}
			if dialog.creating {
				label := msg(c, "settings.providers.fetchModels", nil)
				if dialog.remoteLoading {
					label = msg(c, "settings.providers.fetching", nil)
				}
				if ui.Button(c, label).Height(clientui.ControlHeight).
					Disabled(dialog.remoteLoading || !ready).Clicked() {
					d.fetchRemoteModels(server, dialog.providerID)
				}
			}
		})
		if !dialog.creating {
			settingsNote(c, "settings.providers.editOverrideHint", nil)
		} else if !ready {
			settingsNote(c, "settings.providers.fetchNotReady", nil)
		}
		if dialog.remoteOpen {
			d.remoteModelsList(c, dialog)
		}
	})
}

// remoteModelsList is the fetched model IDs, a scrollable choice list.
func (d *Desktop) remoteModelsList(c *ui.Context, dialog modelDialogState) {
	t := c.Theme()
	ui.Column(c).FillWidth().Gap(4).Children(func() {
		if dialog.remoteLoading {
			ui.Text(c, msg(c, "settings.providers.fetching", nil)).FontSize(12).TextColor(t.TextMuted)
			return
		}
		if dialog.remoteErr != "" {
			settingsError(c, dialog.remoteErr)
			if ui.Button(c, msg(c, "settings.providers.retry", nil)).Clicked() {
				d.fetchRemoteModels(d.currentServer(), dialog.providerID)
			}
			return
		}
		if len(dialog.remote) == 0 {
			ui.Text(c, msg(c, "settings.providers.fetchEmpty", nil)).FontSize(12).TextColor(t.TextMuted)
			return
		}
		ui.Scroll(c).MaxHeight(200).FillWidth().Children(func() {
			ui.Column(c).FillWidth().Gap(2).Children(func() {
				for _, model := range dialog.remote {
					model := model
					label := model.id
					if model.name != "" && model.name != model.id {
						label += " — " + model.name
					}
					if ui.Button(c, label).Justify(ui.Start).Clicked() {
						d.modelDialog.form.id = model.id
						d.mu.Lock()
						d.modelDialog.remoteOpen = false
						d.modelDialog.matchID = ""
						d.mu.Unlock()
					}
				}
			})
		})
	})
}

// currentServer is the active server for callbacks that only need one.
func (d *Desktop) currentServer() *clientcore.ServerCore {
	server, _, _ := d.activeServer()
	return server
}

// fetchRemoteModels asks the server for the provider's own model list.
func (d *Desktop) fetchRemoteModels(server *clientcore.ServerCore, providerID string) {
	if server == nil {
		return
	}
	d.mu.Lock()
	d.modelDialog.remoteOpen = true
	d.modelDialog.remoteLoading = true
	d.modelDialog.remoteErr = ""
	d.mu.Unlock()
	go func() {
		list, err := server.Connection().RemoteProviderModels(context.Background(), providerID)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.modelDialog.remoteLoading = false
			if err != nil {
				d.modelDialog.remoteErr = providerErrorText(err.Error())
				return
			}
			rows := make([]remoteModelRow, 0, len(list.Models))
			for _, model := range list.Models {
				rows = append(rows, remoteModelRow{id: model.ID, name: model.Name.Or("")})
			}
			d.modelDialog.remote = rows
		})
	}()
}

// scheduleModelMatch debounces one smart-match request. A newer ID or a
// closed dialog invalidates an older answer.
func (d *Desktop) scheduleModelMatch(server *clientcore.ServerCore, id string) {
	if server == nil {
		return
	}
	d.mu.Lock()
	d.modelDialog.matchSeq++
	seq := d.modelDialog.matchSeq
	d.modelDialog.matchID = id
	d.modelDialog.match = modelMatch{}
	d.modelDialog.matchPending = id != ""
	d.mu.Unlock()
	if id == "" {
		return
	}
	go func() {
		time.Sleep(1200 * time.Millisecond)
		d.mu.Lock()
		current := d.modelOpen && d.modelDialog.smart &&
			d.modelDialog.matchSeq == seq && d.modelDialog.matchID == id
		providerID := d.modelDialog.providerID
		protocolName := d.modelDialog.protocol
		d.mu.Unlock()
		if !current {
			return
		}
		rec, err := server.Connection().RecommendModel(context.Background(), id, providerID, protocolName)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if !d.modelOpen || d.modelDialog.matchSeq != seq || d.modelDialog.matchID != id {
				return
			}
			d.modelDialog.matchPending = false
			if err != nil {
				d.modelDialog.err = providerErrorText(err.Error())
				return
			}
			d.modelDialog.err = ""
			form := &d.modelDialog.form
			form.context = strconv.FormatInt(rec.Context, 10)
			form.maxOutput = strconv.FormatInt(rec.MaxOutput, 10)
			form.tools = rec.Tools
			form.reasoning = rec.Reasoning
			form.image = hasModality(rec.Input, "image")
			form.extraInput = extraModalities(rec.Input)
			levels := make([]modelLevel, 0, len(rec.Variants))
			for _, variant := range rec.Variants {
				settings := variant.Settings.Value
				levels = append(levels, modelLevel{
					id:              variant.ID,
					reasoningEffort: settings.ReasoningEffort.Or(""),
					thinking:        string(settings.Thinking.Or("")),
					budget:          settings.ThinkingBudgetTokens.Or(0),
				})
			}
			form.levels = len(levels) > 0
			form.levelList = levels
			d.modelDialog.match = modelMatch{
				matched:        rec.Matched,
				kind:           string(rec.Match.Or("")),
				sourceProvider: rec.SourceProviderID.Or(""),
				sourceModel:    rec.SourceModelID.Or(""),
				name:           rec.Name.Or(""),
			}
		})
	}()
}

// modelSmartStatus is the muted match line and the reset action.
func (d *Desktop) modelSmartStatus(c *ui.Context, dialog modelDialogState) {
	t := c.Theme()
	switch {
	case dialog.matchPending:
		ui.Text(c, msg(c, "settings.providers.matching", nil)).FontSize(12).TextColor(t.TextMuted)
	case dialog.matchID == "":
		return
	case dialog.match.matched:
		label := msg(c, "settings.providers.matched", map[string]any{
			"provider": dialog.match.sourceProvider, "model": dialog.match.sourceModel,
		})
		if dialog.match.kind == "rule" {
			label = msg(c, "settings.providers.matchedRule", nil)
		}
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, label).FontSize(12).TextColor(t.TextMuted).
				Role(ui.RoleStatus).Label(label).Grow(1)
			if ui.Button(c, msg(c, "settings.providers.resetMatch", nil)).Clicked() {
				d.mu.Lock()
				d.modelDialog.matchID = ""
				d.mu.Unlock()
			}
		})
	default:
		ui.Text(c, msg(c, "settings.providers.matchNone", nil)).FontSize(12).TextColor(t.TextMuted)
	}
}

// modelLevelsEditor edits the reasoning levels in low-to-high order.
func (d *Desktop) modelLevelsEditor(c *ui.Context) {
	ui.Text(c, msg(c, "settings.providers.levels", nil)).Bold().Role(ui.RoleHeading).Level(3)
	settingsNote(c, "settings.providers.levelsHint", nil)
	action := ""
	for i := range d.modelDialog.form.levelList {
		i := i
		ui.Row(c).FillWidth().Gap(4).AlignItems(ui.End).Children(func() {
			ui.Column(c).Grow(1).Gap(2).Children(func() {
				ui.Text(c, msg(c, "settings.providers.levelName", map[string]any{"index": i + 1})).
					FontSize(12).TextColor(c.Theme().TextMuted)
				ui.TextInput(c.Key("level-"+strconv.Itoa(i)), &d.modelDialog.form.levelList[i].id).
					Label(msg(c, "settings.providers.levelName", map[string]any{"index": i + 1})).
					Placeholder(msg(c, "settings.providers.levelPlaceholder", nil)).Grow(1)
			})
			if clientui.QuietIcon(c, "level-up-"+strconv.Itoa(i),
				msg(c, "settings.providers.levelUp", nil),
				msg(c, "settings.providers.levelUp", nil), icons.ArrowUp).Clicked() {
				action = "up:" + strconv.Itoa(i)
			}
			if clientui.QuietIcon(c, "level-down-"+strconv.Itoa(i),
				msg(c, "settings.providers.levelDown", nil),
				msg(c, "settings.providers.levelDown", nil), icons.ArrowDown).Clicked() {
				action = "down:" + strconv.Itoa(i)
			}
			if clientui.QuietIcon(c, "level-remove-"+strconv.Itoa(i),
				msg(c, "settings.providers.levelRemove", nil),
				msg(c, "settings.providers.levelRemove", nil), icons.Close).Clicked() {
				action = "remove:" + strconv.Itoa(i)
			}
		})
	}
	if ui.Button(c, msg(c, "settings.providers.levelAdd", nil)).
		Disabled(len(d.modelDialog.form.levelList) >= 16).Clicked() {
		action = "add"
	}
	applyModelLevelAction(&d.modelDialog.form, action)
}

// applyModelLevelAction applies one level edit after the rows are built.
func applyModelLevelAction(form *modelForm, action string) {
	if action == "" {
		return
	}
	if action == "add" {
		if len(form.levelList) < 16 {
			form.levelList = append(form.levelList, modelLevel{})
		}
		return
	}
	parts := strings.SplitN(action, ":", 2)
	if len(parts) != 2 {
		return
	}
	index, err := strconv.Atoi(parts[1])
	if err != nil || index < 0 || index >= len(form.levelList) {
		return
	}
	switch parts[0] {
	case "up":
		if index > 0 {
			form.levelList[index-1], form.levelList[index] = form.levelList[index], form.levelList[index-1]
		}
	case "down":
		if index < len(form.levelList)-1 {
			form.levelList[index], form.levelList[index+1] = form.levelList[index+1], form.levelList[index]
		}
	case "remove":
		form.levelList = append(form.levelList[:index], form.levelList[index+1:]...)
	}
}

// saveModelDialog validates and writes one model overlay.
func (d *Desktop) saveModelDialog(server *clientcore.ServerCore) {
	d.mu.Lock()
	dialog := d.modelDialog
	existing := append([]providerModelRow(nil), d.providerModels...)
	d.mu.Unlock()
	editingID := ""
	if !dialog.creating {
		editingID = dialog.form.id
	}
	field, key, contextWindow, maxOutput := validateModelForm(dialog.form, existing, editingID)
	if key != "" {
		d.mu.Lock()
		d.modelDialog.field = field
		d.modelDialog.err = msgNow(key, nil)
		d.mu.Unlock()
		return
	}
	input := clientkit.ProviderModelInput{
		BaseRevision: dialog.revision,
		ModelID:      strings.TrimSpace(dialog.form.id),
		Context:      contextWindow,
		MaxOutput:    maxOutput,
		Tools:        dialog.form.tools,
		Input:        []string{"text"},
		Reasoning:    dialog.form.reasoning || dialog.form.levels,
	}
	if dialog.form.image {
		input.Input = append(input.Input, "image")
	}
	input.Input = append(input.Input, dialog.form.extraInput...)
	if dialog.form.levels {
		for _, level := range dialog.form.levelList {
			input.Variants = append(input.Variants, clientkit.ProviderModelVariantInput{
				ID:                   strings.TrimSpace(level.id),
				ReasoningEffort:      level.reasoningEffort,
				Thinking:             level.thinking,
				ThinkingBudgetTokens: level.budget,
			})
		}
	}
	d.mu.Lock()
	d.modelDialog.saving = true
	d.modelDialog.err = ""
	d.mu.Unlock()
	go func() {
		list, err := server.Connection().PutProviderModelInput(context.Background(), dialog.providerID, input)
		d.onMain(func() {
			d.mu.Lock()
			d.modelDialog.saving = false
			if err != nil {
				d.modelDialog.err = providerErrorText(err.Error())
				if strings.Contains(err.Error(), "provider_conflict") {
					d.providerModels = nil
					d.providerModelsRevision = ""
				}
				d.mu.Unlock()
				return
			}
			d.modelOpen = false
			d.providerModels = nil
			d.providerModelsErr = ""
			d.providerModelsRevision = list.Revision
			if d.providerDoc != nil && d.providerDoc.id == dialog.providerID {
				d.providerDoc.revision = list.Revision
			}
			if d.providersTried == nil {
				d.providersTried = map[string]bool{}
			}
			delete(d.providersTried, server.ID())
			if dialog.creating {
				d.providersNote = msgNow("settings.providers.modelAdded", nil)
			} else {
				d.providersNote = msgNow("settings.providers.modelSaved", nil)
			}
			d.mu.Unlock()
			d.refreshModelCatalog(server)
		})
	}()
}

// validateModelForm checks the fields the model editor owns.
func validateModelForm(form modelForm, existing []providerModelRow, editingID string) (field, key string, context, maxOutput int64) {
	id := strings.TrimSpace(form.id)
	if id == "" {
		return "id", "settings.providers.errModelID", 0, 0
	}
	if len(id) > 256 || strings.Contains(id, "#") {
		return "id", "settings.providers.errModelIDShape", 0, 0
	}
	for _, r := range id {
		if r < 0x20 || r == 0x7f {
			return "id", "settings.providers.errModelIDShape", 0, 0
		}
	}
	for _, model := range existing {
		if model.id == id && model.id != editingID {
			return "id", "settings.providers.errModelExists", 0, 0
		}
	}
	context, err := strconv.ParseInt(strings.TrimSpace(form.context), 10, 64)
	if err != nil || context <= 0 {
		return "context", "settings.providers.errContext", 0, 0
	}
	maxOutput, err = strconv.ParseInt(strings.TrimSpace(form.maxOutput), 10, 64)
	if err != nil || maxOutput <= 0 {
		return "maxOutput", "settings.providers.errMaxOutput", 0, 0
	}
	if maxOutput > context {
		return "maxOutput", "settings.providers.errMaxOutputOverContext", 0, 0
	}
	if form.levels {
		if len(form.levelList) == 0 {
			return "levels", "settings.providers.errLevelsEmpty", 0, 0
		}
		seen := map[string]bool{}
		for _, level := range form.levelList {
			name := strings.TrimSpace(level.id)
			if name == "" || name == "default" || !variantIDPattern.MatchString(name) {
				return "levels", "settings.providers.errLevelName", 0, 0
			}
			if seen[name] {
				return "levels", "settings.providers.errLevelDuplicate", 0, 0
			}
			seen[name] = true
		}
	}
	return "", "", context, maxOutput
}

// providerDialogs renders the providers page's modals at the window root.
func (d *Desktop) providerDialogs(c *ui.Context) {
	if d.settingsNav != settingsPage("providers") {
		return
	}
	server, _, _ := d.activeServer()
	d.providerDiscardDialog(c, server)
	d.providerConfirmDialog(c, server)
	d.modelConfirmDialog(c, server)
	d.modelDialogView(c, server)
}

// providerDiscardDialog confirms dropping the unsaved add-provider draft.
// The detail editor saves itself, so only the new-provider form can hold input
// worth this question.
func (d *Desktop) providerDiscardDialog(c *ui.Context, server *clientcore.ServerCore) {
	if !d.providerDraftDiscardOpen {
		return
	}
	title := msg(c, "settings.providers.discardTitle", nil)
	modal, dismissed := clientui.Modal(c, "provider-discard", d.providerDraftDiscardOpen, func() {
		ui.Text(c, title).Bold().FontSize(15)
		ui.Text(c, msg(c, "settings.providers.discardBody", nil)).
			FontSize(13).TextColor(c.Theme().TextMuted)
		ui.Row(c).Gap(clientui.Space8).Wrap().Justify(ui.End).Children(func() {
			if ui.Button(c, msg(c, "common.cancel", nil)).Height(clientui.ControlHeight).AutoFocus().Clicked() {
				d.providerDraftDiscardOpen = false
			}
			if ui.Button(c, msg(c, "settings.providers.discardAction", nil)).
				Height(clientui.ControlHeight).TextColor(c.Theme().Danger).Clicked() {
				d.providerDraftDiscardOpen = false
				if server == nil {
					return
				}
				d.cancelProviderDraft(server)
			}
		})
	})
	modal.Width(420).Label(title)
	if dismissed {
		d.providerDraftDiscardOpen = false
	}
}

// providerConfirmDialog confirms a provider delete.
func (d *Desktop) providerConfirmDialog(c *ui.Context, server *clientcore.ServerCore) {
	if !d.providerConfirmOpen || d.providerConfirm == nil {
		return
	}
	confirm := *d.providerConfirm
	d.mu.Lock()
	revision := ""
	if d.providerDoc != nil {
		revision = d.providerDoc.revision
	}
	d.mu.Unlock()
	// The dialog names the provider the way the page does; the ID stays in
	// the body because model references and the credential key use it.
	name := confirm.id
	if row, ok := d.providerRowByID(confirm.id); ok && strings.TrimSpace(row.name) != "" {
		name = row.name
	}
	title := msg(c, "settings.providers.deleteTitle", map[string]any{"name": name})
	body := msg(c, "settings.providers.deleteBody", map[string]any{"name": name, "id": confirm.id})
	action := msg(c, "settings.providers.deleteConfirmAction", nil)
	modal, dismissed := clientui.Modal(c, "provider-confirm", d.providerConfirmOpen, func() {
		ui.Text(c, title).Bold().FontSize(15)
		ui.Text(c, body).FontSize(13).TextColor(c.Theme().TextMuted)
		ui.Row(c).Gap(clientui.Space8).Wrap().Justify(ui.End).Children(func() {
			if ui.Button(c, msg(c, "common.cancel", nil)).Height(clientui.ControlHeight).AutoFocus().Clicked() {
				d.providerConfirmOpen = false
				d.providerConfirm = nil
			}
			if ui.Button(c, action).Height(clientui.ControlHeight).TextColor(c.Theme().Danger).Clicked() {
				d.providerConfirmOpen = false
				d.providerConfirm = nil
				if server != nil {
					d.deleteProvider(server, confirm.id, revision)
				}
			}
		})
	})
	modal.Width(420).Label(title)
	if dismissed {
		d.providerConfirmOpen = false
		d.providerConfirm = nil
	}
}

// modelConfirmDialog confirms removing one model overlay.
func (d *Desktop) modelConfirmDialog(c *ui.Context, server *clientcore.ServerCore) {
	if !d.modelConfirmOpen || d.modelConfirm == nil {
		return
	}
	confirm := *d.modelConfirm
	title := msg(c, "settings.providers.modelRemoveTitle", map[string]any{"id": confirm.modelID})
	modal, dismissed := clientui.Modal(c, "model-confirm", d.modelConfirmOpen, func() {
		ui.Text(c, title).Bold().FontSize(15)
		ui.Text(c, msg(c, "settings.providers.modelRemoveBody", map[string]any{"id": confirm.modelID})).
			FontSize(13).TextColor(c.Theme().TextMuted)
		ui.Row(c).Gap(clientui.Space8).Wrap().Justify(ui.End).Children(func() {
			if ui.Button(c, msg(c, "common.cancel", nil)).Height(clientui.ControlHeight).AutoFocus().Clicked() {
				d.modelConfirmOpen = false
				d.modelConfirm = nil
			}
			if ui.Button(c, msg(c, "settings.providers.removeModel", nil)).
				Height(clientui.ControlHeight).TextColor(c.Theme().Danger).Clicked() {
				d.modelConfirmOpen = false
				d.modelConfirm = nil
				if server != nil {
					d.deleteProviderModel(server, confirm)
				}
			}
		})
	})
	modal.Width(420).Label(title)
	if dismissed {
		d.modelConfirmOpen = false
		d.modelConfirm = nil
	}
}

// deleteProviderModel removes one overlay and refreshes the list.
func (d *Desktop) deleteProviderModel(server *clientcore.ServerCore, confirm modelConfirm) {
	go func() {
		err := server.Connection().DeleteProviderModelInput(
			context.Background(), confirm.providerID, confirm.modelID, confirm.revision)
		d.onMain(func() {
			d.mu.Lock()
			if err != nil {
				d.providerModelsErr = providerErrorText(err.Error())
				d.mu.Unlock()
				return
			}
			d.providerModels = nil
			d.providerModelsErr = ""
			d.providerModelsRevision = ""
			d.providersNote = msgNow("settings.providers.modelRemoved", nil)
			d.mu.Unlock()
			d.refreshModelCatalog(server)
		})
	}()
}
