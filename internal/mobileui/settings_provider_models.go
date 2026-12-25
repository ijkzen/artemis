package mobileui

import (
	"context"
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

// The Providers page's models area and its sheet: the models in the detail
// as rows, the add/edit through one bottom sheet, the removals through
// confirmations. The smart match and the remote fetch ride along.

// loadProviderModels fetches the selected provider's models once.
func (m *Mobile) loadProviderModels(server *clientcore.ServerCore, id string) {
	m.mu.Lock()
	if m.providerModelsLoading {
		m.mu.Unlock()
		return
	}
	m.providerModelsLoading = true
	m.providerModelsErr = ""
	m.mu.Unlock()
	go func() {
		list, err := server.Connection().ProviderModels(context.Background(), id)
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.providerModelsLoading = false
			if m.providerOpenID != id {
				return
			}
			if err != nil {
				m.providerModelsErr = providerErrorText(err.Error())
				return
			}
			rows := make([]mobileProviderModel, 0, len(list.Models))
			for _, model := range list.Models {
				row := mobileProviderModel{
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
					row.variants = append(row.variants, mobileModelLevel{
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
			m.providerModels = rows
			m.providerModelsRevision = list.Revision
			if m.providerDoc != nil && m.providerDoc.id == id {
				m.providerDoc.revision = list.Revision
			}
			if m.modelOpen && m.modelDialog.providerID == id {
				m.modelDialog.revision = list.Revision
			}
		})
	}()
}

// providerModelsSection is the detail's Models area: the muted section label
// with its add action, then the models as rows, or a dashed placeholder
// while it is empty.
func (m *Mobile) providerModelsSection(c *ui.Context, server *clientcore.ServerCore, doc *mobileProviderDocState) {
	t := c.Theme()
	m.mu.Lock()
	models := append([]mobileProviderModel(nil), m.providerModels...)
	modelsErr := m.providerModelsErr
	loading := m.providerModelsLoading
	expanded := m.providerModelsExpanded
	revision := m.providerModelsRevision
	m.mu.Unlock()
	readOnly := doc.source == "project"
	addLabel := msg(c, "settings.providers.addModel", nil)
	ui.Column(c).FillWidth().Gap(clientui.Space8).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
			ui.Text(c, msg(c, "settings.providers.models", nil)).FontSize(13).
				TextColor(t.TextMuted).Grow(1)
			if !readOnly {
				if clientui.QuietIcon(c, "provider-add-model", addLabel, addLabel, icons.Plus,
					clientui.QuietIconOptions{Density: clientui.DensityComfortable}).
					Disabled(revision == "").Clicked() {
					m.openModelDialog(server, true, nil)
				}
			}
		})
		if modelsErr != "" {
			ui.Text(c, modelsErr).TextColor(t.Danger).Role(ui.RoleAlert).FontSize(13)
			if ui.Button(c, msg(c, "settings.providers.retry", nil)).Height(44).Padding(0, 12).Clicked() {
				m.mu.Lock()
				m.providerModels = nil
				m.providerModelsErr = ""
				m.mu.Unlock()
			}
			return
		}
		if loading && models == nil {
			// The placeholder holds the empty list's height: the rows below
			// never jump when the request lands.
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
				m.mobileModelRow(c, server, model, readOnly, index < limit-1)
			}
		})
		if len(models) > 8 {
			label := msg(c, "settings.providers.showAllModels", map[string]any{"count": len(models)})
			if expanded {
				label = msg(c, "settings.providers.showFewerModels", nil)
			}
			if ui.Button(c, label).Height(44).Padding(0, 12).Clicked() {
				m.mu.Lock()
				m.providerModelsExpanded = !m.providerModelsExpanded
				m.mu.Unlock()
			}
		}
	})
}

// mobileModelRow is one two-line model row: the ID and actions, then the
// context, capability icons, levels, source, and status. Rows sit in the
// bordered list, a hairline apart.
func (m *Mobile) mobileModelRow(c *ui.Context, server *clientcore.ServerCore, model mobileProviderModel, readOnly, divider bool) {
	t := c.Theme()
	row := ui.Column(c.Key("model-"+model.id)).FillWidth().Gap(2).
		Padding(clientui.Space8, clientui.Space12)
	if divider {
		row.BorderWidth(0, 0, 1, 0).BorderColor(t.Border)
	}
	row.Children(func() {
		editLabel := msg(c, "settings.providers.edit", nil)
		if !model.configured {
			editLabel = msg(c, "settings.providers.overrideModel", nil)
		}
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(4).Children(func() {
			ui.Text(c, model.id).FontSize(14).Grow(1).SingleLine()
			if !readOnly {
				if model.configured {
					if clientui.QuietIcon(c, "model-remove-"+model.id,
						msg(c, "settings.providers.removeModel", nil),
						msg(c, "settings.providers.removeModel", nil), icons.Trash,
						clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
						m.mu.Lock()
						m.modelConfirm = &mobileModelConfirm{
							providerID: m.providerOpenID,
							modelID:    model.id,
							revision:   m.providerModelsRevision,
						}
						m.modelConfirmOpen = true
						m.mu.Unlock()
					}
				}
				if clientui.QuietIcon(c, "model-edit-"+model.id,
					editLabel, editLabel, icons.Pencil,
					clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
					edit := model
					m.openModelDialog(server, false, &edit)
				}
			}
		})
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			contextBadge := msg(c, "settings.providers.contextBadge", map[string]any{"value": model.context})
			ui.Text(c, formatTokens(model.context)).FontSize(11).TextColor(t.TextMuted).Label(contextBadge)
			m.modelCapabilityIcons(c, model)
			if len(model.variants) > 0 {
				levels := make([]string, 0, len(model.variants))
				for _, level := range model.variants {
					levels = append(levels, level.id)
				}
				label := msg(c, "settings.providers.levelsBadge", map[string]any{
					"count": len(model.variants), "levels": strings.Join(levels, ", "),
				})
				ui.Icon(c, icons.Layers).FontSize(14).TextColor(t.TextMuted).Label(label)
				ui.Text(c, strconv.Itoa(len(model.variants))).FontSize(11).TextColor(t.TextMuted)
			}
			ui.Text(c, modelSourceText(c, model.source)).FontSize(11).TextColor(t.TextMuted)
			if !model.available {
				reason := model.reason
				if reason != "" {
					reason = clientui.ProviderReasonText(c, reason)
				} else {
					reason = msg(c, "settings.providers.unavailable", map[string]any{"reason": ""})
				}
				ui.Icon(c, icons.CircleSlash).FontSize(14).TextColor(t.TextMuted).Label(reason)
			}
		})
	})
}

// modelCapabilityIcons renders only the capabilities the model has.
func (m *Mobile) modelCapabilityIcons(c *ui.Context, model mobileProviderModel) {
	t := c.Theme()
	add := func(icon *ui.SVG, label string) {
		ui.Icon(c, icon).FontSize(14).TextColor(t.TextMuted).Label(label)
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

// openModelDialog opens the add or edit sheet.
func (m *Mobile) openModelDialog(server *clientcore.ServerCore, creating bool, model *mobileProviderModel) {
	m.mu.Lock()
	providerID := m.providerOpenID
	revision := m.providerModelsRevision
	protocolName := ""
	if m.providerDoc != nil && m.providerDoc.form != nil {
		protocolName = m.providerDoc.form.protocol
	}
	m.mu.Unlock()
	if providerID == "" || revision == "" {
		return
	}
	form := mobileModelForm{
		context:   "200000",
		maxOutput: "32000",
		tools:     true,
		image:     true,
	}
	if !creating && model != nil {
		form = mobileModelForm{
			id:         model.id,
			context:    strconv.FormatInt(model.context, 10),
			maxOutput:  strconv.FormatInt(model.maxOutput, 10),
			tools:      model.tools,
			reasoning:  model.reasoning,
			image:      hasModality(model.input, "image"),
			extraInput: extraModalities(model.input),
			levels:     len(model.variants) > 0,
			levelList:  append([]mobileModelLevel(nil), model.variants...),
		}
	}
	m.mu.Lock()
	m.modelDialog = mobileModelDialogState{
		creating:   creating,
		providerID: providerID,
		protocol:   protocolName,
		revision:   revision,
		form:       form,
		smart:      creating,
	}
	m.modelOpen = true
	m.mu.Unlock()
}

// modelSheet is the add/edit-model sheet, the touch shape of the desktop's
// modal: the smart match, the ID with its remote fetch, the numbers, the
// capabilities, and the levels.
func (m *Mobile) modelSheet(c *ui.Context, server *clientcore.ServerCore) {
	if !m.modelOpen {
		return
	}
	m.mu.Lock()
	dialog := m.modelDialog
	m.mu.Unlock()
	if dialog.creating && dialog.smart {
		id := strings.TrimSpace(dialog.form.id)
		m.mu.Lock()
		changed := m.modelDialog.matchID != id
		m.mu.Unlock()
		if changed {
			m.scheduleModelMatch(server, id)
		}
	}
	title := msg(c, "settings.providers.addModel", nil)
	if !dialog.creating {
		title = msg(c, "settings.providers.editModel", nil)
	}
	m.settingsSheet(c, &m.modelOpen, title, func() {
		if dialog.creating {
			smart := dialog.smart
			ui.Checkbox(c, &smart, msg(c, "settings.providers.smart", nil))
			if smart != dialog.smart {
				m.mu.Lock()
				m.modelDialog.smart = smart
				if smart {
					m.modelDialog.matchID = ""
				}
				m.mu.Unlock()
			}
			m.modelSmartStatus(c, server, dialog)
		}
		if dialog.err != "" {
			ui.Text(c, dialog.err).TextColor(c.Theme().Danger).Role(ui.RoleAlert).
				FontSize(13 * clientui.TextScale(c)).LineHeight(1.5)
		}
		ui.Scroll(c).MaxHeight(400).FillWidth().Children(func() {
			ui.Column(c).FillWidth().Gap(clientui.Space12).Children(func() {
				m.modelIDField(c, server, dialog)
				ui.Row(c).FillWidth().Gap(clientui.Space12).Children(func() {
					ui.Column(c).Grow(1).Children(func() {
						clientui.SettingsField(c, msg(c, "settings.providers.contextWindow", nil), func() {
							settingsInput(c, "model-context", &m.modelDialog.form.context,
								msg(c, "settings.providers.contextWindow", nil), "").FillWidth()
						})
					})
					ui.Column(c).Grow(1).Children(func() {
						clientui.SettingsField(c, msg(c, "settings.providers.maxOutput", nil), func() {
							settingsInput(c, "model-output", &m.modelDialog.form.maxOutput,
								msg(c, "settings.providers.maxOutput", nil), "").FillWidth()
						})
					})
				})
				m.touchCheck(c, "model-tools", &m.modelDialog.form.tools, msg(c, "settings.providers.capTools", nil))
				m.touchCheck(c, "model-reasoning", &m.modelDialog.form.reasoning, msg(c, "settings.providers.capReasoning", nil))
				m.touchCheck(c, "model-image", &m.modelDialog.form.image, msg(c, "settings.providers.capImage", nil))
				if !m.modelDialog.form.reasoning {
					m.modelDialog.form.levels = false
				}
				levels := m.touchCheck(c, "model-levels", &m.modelDialog.form.levels, msg(c, "settings.providers.setLevels", nil))
				levels.Disabled(!m.modelDialog.form.reasoning)
				if m.modelDialog.form.levels {
					m.modelLevelsEditor(c)
				}
			})
		})
		settingsButtons(c, settingsActions{
			cancelKey: "model-cancel", cancelLabel: msg(c, "common.cancel", nil),
			onCancel:  func() { m.modelOpen = false },
			actionKey: "model-save", actionLabel: msg(c, "settings.providers.saveModel", nil),
			actionDisabled: dialog.saving,
			onAction:       func() { m.saveModelDialog(server) },
		})
	})
}

// touchCheck is one checkbox at the touch row's height: the check at its
// leading edge and the label beside it, the whole row the target.
func (m *Mobile) touchCheck(c *ui.Context, key string, value *bool, label string) ui.Element {
	row := ui.Row(c.Key(key)).FillWidth().MinHeight(44).Gap(clientui.Space8).
		AlignItems(ui.Center)
	row.Children(func() {
		ui.Checkbox(c, value, label)
		ui.Text(c, label).FontSize(14).Grow(1)
	})
	return row
}

// modelIDField is the model ID input and the remote fetch action.
func (m *Mobile) modelIDField(c *ui.Context, server *clientcore.ServerCore, dialog mobileModelDialogState) {
	t := c.Theme()
	ready := true
	if row, ok := m.providerRowByID(dialog.providerID); ok {
		ready = row.available
	}
	clientui.SettingsField(c, msg(c, "settings.providers.modelID", nil), func() {
		ui.Row(c).FillWidth().Gap(clientui.Space8).AlignItems(ui.Center).Children(func() {
			id := settingsInput(c, "model-id", &m.modelDialog.form.id,
				msg(c, "settings.providers.modelID", nil),
				msg(c, "settings.providers.modelIDPlaceholder", nil)).Grow(1).
				Disabled(!dialog.creating)
			if dialog.field == "id" {
				id.AutoFocus()
				m.mu.Lock()
				m.modelDialog.field = ""
				m.mu.Unlock()
			}
			if dialog.creating {
				label := msg(c, "settings.providers.fetchModels", nil)
				if dialog.remoteLoading {
					label = msg(c, "settings.providers.fetching", nil)
				}
				if clientui.TouchButton(c, clientui.TouchButtonOptions{
					Key: "model-fetch", Label: label, Disabled: dialog.remoteLoading || !ready,
				}).Clicked() {
					m.fetchRemoteModels(server, dialog.providerID)
				}
			}
		})
		if !dialog.creating {
			ui.Text(c, msg(c, "settings.providers.editOverrideHint", nil)).
				TextColor(t.TextMuted).FontSize(13)
		} else if !ready {
			ui.Text(c, msg(c, "settings.providers.fetchNotReady", nil)).
				TextColor(t.TextMuted).FontSize(13)
		}
		if dialog.remoteOpen {
			m.remoteModelsList(c, server, dialog)
		}
	})
}

// remoteModelsList is the fetched model IDs, a scrollable choice list.
func (m *Mobile) remoteModelsList(c *ui.Context, server *clientcore.ServerCore, dialog mobileModelDialogState) {
	t := c.Theme()
	ui.Column(c).FillWidth().Gap(4).Children(func() {
		if dialog.remoteLoading {
			ui.Text(c, msg(c, "settings.providers.fetching", nil)).
				FontSize(13 * clientui.TextScale(c)).TextColor(t.TextMuted)
			return
		}
		if dialog.remoteErr != "" {
			ui.Text(c, dialog.remoteErr).TextColor(t.Danger).Role(ui.RoleAlert).
				FontSize(13 * clientui.TextScale(c))
			if clientui.TouchButton(c, clientui.TouchButtonOptions{
				Key: "remote-retry", Label: msg(c, "settings.providers.retry", nil),
			}).Clicked() {
				m.fetchRemoteModels(server, dialog.providerID)
			}
			return
		}
		if len(dialog.remote) == 0 {
			ui.Text(c, msg(c, "settings.providers.fetchEmpty", nil)).
				FontSize(13 * clientui.TextScale(c)).TextColor(t.TextMuted)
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
					if ui.Button(c, label).Justify(ui.Start).Height(44).Padding(0, 12).Clicked() {
						m.modelDialog.form.id = model.id
						m.mu.Lock()
						m.modelDialog.remoteOpen = false
						m.modelDialog.matchID = ""
						m.mu.Unlock()
					}
				}
			})
		})
	})
}

// fetchRemoteModels asks the server for the provider's own model list.
func (m *Mobile) fetchRemoteModels(server *clientcore.ServerCore, providerID string) {
	if server == nil {
		return
	}
	m.mu.Lock()
	m.modelDialog.remoteOpen = true
	m.modelDialog.remoteLoading = true
	m.modelDialog.remoteErr = ""
	m.mu.Unlock()
	go func() {
		list, err := server.Connection().RemoteProviderModels(context.Background(), providerID)
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.modelDialog.remoteLoading = false
			if err != nil {
				m.modelDialog.remoteErr = providerErrorText(err.Error())
				return
			}
			rows := make([]mobileRemoteModel, 0, len(list.Models))
			for _, model := range list.Models {
				rows = append(rows, mobileRemoteModel{id: model.ID, name: model.Name.Or("")})
			}
			m.modelDialog.remote = rows
		})
	}()
}

// scheduleModelMatch debounces one smart-match request. A newer ID or a
// closed sheet invalidates an older answer.
func (m *Mobile) scheduleModelMatch(server *clientcore.ServerCore, id string) {
	if server == nil {
		return
	}
	m.mu.Lock()
	m.modelDialog.matchSeq++
	seq := m.modelDialog.matchSeq
	m.modelDialog.matchID = id
	m.modelDialog.match = mobileModelMatch{}
	m.modelDialog.matchPending = id != ""
	m.mu.Unlock()
	if id == "" {
		return
	}
	go func() {
		time.Sleep(1200 * time.Millisecond)
		m.mu.Lock()
		current := m.modelOpen && m.modelDialog.smart &&
			m.modelDialog.matchSeq == seq && m.modelDialog.matchID == id
		providerID := m.modelDialog.providerID
		protocolName := m.modelDialog.protocol
		m.mu.Unlock()
		if !current {
			return
		}
		rec, err := server.Connection().RecommendModel(context.Background(), id, providerID, protocolName)
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if !m.modelOpen || m.modelDialog.matchSeq != seq || m.modelDialog.matchID != id {
				return
			}
			m.modelDialog.matchPending = false
			if err != nil {
				m.modelDialog.err = providerErrorText(err.Error())
				return
			}
			m.modelDialog.err = ""
			form := &m.modelDialog.form
			form.context = strconv.FormatInt(rec.Context, 10)
			form.maxOutput = strconv.FormatInt(rec.MaxOutput, 10)
			form.tools = rec.Tools
			form.reasoning = rec.Reasoning
			form.image = hasModality(rec.Input, "image")
			form.extraInput = extraModalities(rec.Input)
			levels := make([]mobileModelLevel, 0, len(rec.Variants))
			for _, variant := range rec.Variants {
				settings := variant.Settings.Value
				levels = append(levels, mobileModelLevel{
					id:              variant.ID,
					reasoningEffort: settings.ReasoningEffort.Or(""),
					thinking:        string(settings.Thinking.Or("")),
					budget:          settings.ThinkingBudgetTokens.Or(0),
				})
			}
			form.levels = len(levels) > 0
			form.levelList = levels
			m.modelDialog.match = mobileModelMatch{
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
func (m *Mobile) modelSmartStatus(c *ui.Context, server *clientcore.ServerCore, dialog mobileModelDialogState) {
	t := c.Theme()
	switch {
	case dialog.matchPending:
		ui.Text(c, msg(c, "settings.providers.matching", nil)).
			FontSize(13 * clientui.TextScale(c)).TextColor(t.TextMuted)
	case dialog.matchID == "":
		return
	case dialog.match.matched:
		label := msg(c, "settings.providers.matched", map[string]any{
			"provider": dialog.match.sourceProvider, "model": dialog.match.sourceModel,
		})
		if dialog.match.kind == "rule" {
			label = msg(c, "settings.providers.matchedRule", nil)
		}
		ui.Row(c).FillWidth().Gap(clientui.Space8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, label).FontSize(13 * clientui.TextScale(c)).TextColor(t.TextMuted).
				Role(ui.RoleStatus).Label(label).Grow(1)
			if clientui.TouchButton(c, clientui.TouchButtonOptions{
				Key: "model-match-reset", Label: msg(c, "settings.providers.resetMatch", nil),
			}).Clicked() {
				m.mu.Lock()
				m.modelDialog.matchID = ""
				m.mu.Unlock()
			}
		})
	default:
		ui.Text(c, msg(c, "settings.providers.matchNone", nil)).
			FontSize(13 * clientui.TextScale(c)).TextColor(t.TextMuted)
	}
}

// modelLevelsEditor edits the reasoning levels in low-to-high order.
func (m *Mobile) modelLevelsEditor(c *ui.Context) {
	ui.Column(c).FillWidth().Gap(clientui.Space4).Children(func() {
		ui.Text(c, msg(c, "settings.providers.levels", nil)).FontWeight(600).Role(ui.RoleHeading).Level(3)
		ui.Text(c, msg(c, "settings.providers.levelsHint", nil)).
			TextColor(c.Theme().TextMuted).FontSize(13)
	})
	action := ""
	for i := range m.modelDialog.form.levelList {
		i := i
		ui.Row(c).FillWidth().Gap(clientui.Space4).AlignItems(ui.Center).Children(func() {
			settingsInput(c, "level-"+strconv.Itoa(i), &m.modelDialog.form.levelList[i].id,
				msg(c, "settings.providers.levelName", map[string]any{"index": i + 1}),
				msg(c, "settings.providers.levelPlaceholder", nil)).Grow(1)
			upLabel := msg(c, "settings.providers.levelUp", nil)
			downLabel := msg(c, "settings.providers.levelDown", nil)
			removeLabel := msg(c, "settings.providers.levelRemove", nil)
			if clientui.QuietIcon(c, "level-up-"+strconv.Itoa(i), upLabel, upLabel, icons.ArrowUp,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				action = "up:" + strconv.Itoa(i)
			}
			if clientui.QuietIcon(c, "level-down-"+strconv.Itoa(i), downLabel, downLabel, icons.ArrowDown,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				action = "down:" + strconv.Itoa(i)
			}
			if clientui.QuietIcon(c, "level-remove-"+strconv.Itoa(i), removeLabel, removeLabel, icons.Close,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				action = "remove:" + strconv.Itoa(i)
			}
		})
	}
	if clientui.TouchButton(c, clientui.TouchButtonOptions{
		Key: "level-add", Label: msg(c, "settings.providers.levelAdd", nil),
		Disabled: len(m.modelDialog.form.levelList) >= 16,
	}).Clicked() {
		action = "add"
	}
	applyModelLevelAction(&m.modelDialog.form, action)
}

// applyModelLevelAction applies one level edit after the rows are built.
func applyModelLevelAction(form *mobileModelForm, action string) {
	if action == "" {
		return
	}
	if action == "add" {
		if len(form.levelList) < 16 {
			form.levelList = append(form.levelList, mobileModelLevel{})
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
func (m *Mobile) saveModelDialog(server *clientcore.ServerCore) {
	m.mu.Lock()
	dialog := m.modelDialog
	existing := append([]mobileProviderModel(nil), m.providerModels...)
	m.mu.Unlock()
	editingID := ""
	if !dialog.creating {
		editingID = dialog.form.id
	}
	field, key, contextWindow, maxOutput := validateModelForm(dialog.form, existing, editingID)
	if key != "" {
		m.mu.Lock()
		m.modelDialog.field = field
		m.modelDialog.err = msgNow(key, nil)
		m.mu.Unlock()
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
	m.mu.Lock()
	m.modelDialog.saving = true
	m.modelDialog.err = ""
	m.mu.Unlock()
	go func() {
		list, err := server.Connection().PutProviderModelInput(context.Background(), dialog.providerID, input)
		m.onMain(func() {
			m.mu.Lock()
			m.modelDialog.saving = false
			if err != nil {
				m.modelDialog.err = providerErrorText(err.Error())
				if strings.Contains(err.Error(), "provider_conflict") {
					m.providerModels = nil
					m.providerModelsRevision = ""
				}
				m.mu.Unlock()
				return
			}
			m.modelOpen = false
			m.providerModels = nil
			m.providerModelsErr = ""
			m.providerModelsRevision = list.Revision
			if m.providerDoc != nil && m.providerDoc.id == dialog.providerID {
				m.providerDoc.revision = list.Revision
			}
			if m.providersTried == nil {
				m.providersTried = map[string]bool{}
			}
			delete(m.providersTried, server.ID())
			if dialog.creating {
				m.providersNote = msgNow("settings.providers.modelAdded", nil)
			} else {
				m.providersNote = msgNow("settings.providers.modelSaved", nil)
			}
			m.mu.Unlock()
			m.refreshModelCatalog(server)
		})
	}()
}

// validateModelForm checks the fields the model editor owns.
func validateModelForm(form mobileModelForm, existing []mobileProviderModel, editingID string) (field, key string, context, maxOutput int64) {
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

// providerSheets renders the providers page's overlays while they are open:
// the model sheet, and the three confirmations.
func (m *Mobile) providerSheets(c *ui.Context) {
	server, _, _ := m.activeServer()
	m.providerDiscardDialog(c, server)
	m.providerConfirmDialog(c, server)
	m.modelConfirmDialog(c, server)
	m.modelSheet(c, server)
}

// settingsConfirmOverlay frames one centered confirmation card, the touch
// shape of the desktop's small modal: the 20/600 heading, the readable
// body, and the touch buttons with the danger-colored action.
// designlint:allow raw-color: 黑 α overlay scrim 效果层，非调色板 token；2026-12-23 确认
func (m *Mobile) settingsConfirmOverlay(c *ui.Context, key, title, body, action string, danger bool, confirm func(), cancel func()) {
	t := c.Theme()
	ui.Overlay(c, func() {
		back := ui.Box(c.Key(key + "-backdrop")).Absolute().Left(0).Top(0).Right(0).Bottom(0).
			Background(ui.RGBA(0, 0, 0, 0.4)).Modal().Transition(clientui.BackdropTransition())
		if back.OverlayShortcut(0, ui.KeyEscape) {
			cancel()
		}
		card := ui.Column(c.Key(key + "-card")).MaxWidth(420).Padding(clientui.Space16).Gap(clientui.Space12).
			Background(t.Background).Radius(10).Role(ui.RoleAlertDialog).Label(title).
			Transition(clientui.DialogTransition())
		card.Children(func() {
			ui.Text(c, title).FontSize(20 * clientui.TextScale(c)).FontWeight(600).LineHeight(1.3)
			ui.Text(c, body).FontSize(16 * clientui.TextScale(c)).TextColor(t.TextMuted).LineHeight(1.5)
			settingsButtons(c, settingsActions{
				cancelKey: key + "-cancel", cancelLabel: msg(c, "common.cancel", nil),
				onCancel:  cancel,
				actionKey: key + "-action", actionLabel: action,
				actionDanger: danger,
				onAction:     confirm,
			})
		})
		card.AttachTo(back, ui.AnchorCenter, ui.AnchorCenter)
	})
}

// providerDiscardDialog confirms abandoning the add draft's dirty input.
func (m *Mobile) providerDiscardDialog(c *ui.Context, server *clientcore.ServerCore) {
	if !m.providerDraftDiscardOpen {
		return
	}
	m.settingsConfirmOverlay(c, "provider-discard",
		msg(c, "settings.providers.discardTitle", nil),
		msg(c, "settings.providers.discardBody", nil),
		msg(c, "settings.providers.discardAction", nil), true,
		func() {
			m.providerDraftDiscardOpen = false
			if server != nil {
				m.cancelProviderDraft(server)
			}
		},
		func() { m.providerDraftDiscardOpen = false })
}

// providerConfirmDialog confirms a provider delete.
func (m *Mobile) providerConfirmDialog(c *ui.Context, server *clientcore.ServerCore) {
	if !m.providerConfirmOpen || m.providerConfirm == nil {
		return
	}
	confirm := *m.providerConfirm
	m.mu.Lock()
	revision := ""
	if m.providerDoc != nil {
		revision = m.providerDoc.revision
	}
	m.mu.Unlock()
	// The overlay names the provider the way the page does; the ID stays in
	// the body because model references and the credential key use it.
	name := confirm.id
	if row, ok := m.providerRowByID(confirm.id); ok && strings.TrimSpace(row.name) != "" {
		name = row.name
	}
	title := msg(c, "settings.providers.deleteTitle", map[string]any{"name": name})
	body := msg(c, "settings.providers.deleteBody", map[string]any{"name": name, "id": confirm.id})
	m.settingsConfirmOverlay(c, "provider-confirm", title, body,
		msg(c, "settings.providers.deleteConfirmAction", nil), true,
		func() {
			m.providerConfirmOpen = false
			m.providerConfirm = nil
			if server != nil {
				m.deleteProvider(server, confirm.id, revision)
			}
		},
		func() {
			m.providerConfirmOpen = false
			m.providerConfirm = nil
		})
}

// modelConfirmDialog confirms removing one model overlay.
func (m *Mobile) modelConfirmDialog(c *ui.Context, server *clientcore.ServerCore) {
	if !m.modelConfirmOpen || m.modelConfirm == nil {
		return
	}
	confirm := *m.modelConfirm
	title := msg(c, "settings.providers.modelRemoveTitle", map[string]any{"id": confirm.modelID})
	m.settingsConfirmOverlay(c, "model-confirm", title,
		msg(c, "settings.providers.modelRemoveBody", map[string]any{"id": confirm.modelID}),
		msg(c, "settings.providers.removeModel", nil), true,
		func() {
			m.modelConfirmOpen = false
			m.modelConfirm = nil
			if server != nil {
				m.deleteProviderModel(server, confirm)
			}
		},
		func() {
			m.modelConfirmOpen = false
			m.modelConfirm = nil
		})
}

// deleteProviderModel removes one overlay and refreshes the list.
func (m *Mobile) deleteProviderModel(server *clientcore.ServerCore, confirm mobileModelConfirm) {
	go func() {
		err := server.Connection().DeleteProviderModelInput(
			context.Background(), confirm.providerID, confirm.modelID, confirm.revision)
		m.onMain(func() {
			m.mu.Lock()
			if err != nil {
				m.providerModelsErr = providerErrorText(err.Error())
				m.mu.Unlock()
				return
			}
			m.providerModels = nil
			m.providerModelsErr = ""
			m.providerModelsRevision = ""
			m.providersNote = msgNow("settings.providers.modelRemoved", nil)
			m.mu.Unlock()
			m.refreshModelCatalog(server)
		})
	}()
}
