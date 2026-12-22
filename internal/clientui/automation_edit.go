package clientui

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clienttext"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// automationEditPage renders the create/edit page: back row, title block,
// settings/history tabs with the page actions, and the settings form or run
// history.
func automationEditPage(c *ui.Context, ctrl *AutomationsController, snap automationListSnapshot, o AutomationsPageOptions) {
	t := c.Theme()
	f := &ctrl.form
	body := automationBodyFont(c, o.Density)
	scale := automationDensityScale(c)
	editing := f.EditingID != ""

	// Clear stale required-field markers once the field has a value.
	if f.Validation == nil {
		f.Validation = map[string]bool{}
	}
	if strings.TrimSpace(f.Title) != "" {
		delete(f.Validation, "title")
	}
	if strings.TrimSpace(f.Prompt) != "" {
		delete(f.Validation, "prompt")
	}
	if !f.Removed && BuildCronExpr(f.Builder) != "" {
		delete(f.Validation, "schedule")
	}

	// Select the first usable model for a new task, as the reference's
	// preferred-selection effect does.
	if !editing && !f.ModelTouched && f.Model == "" && len(snap.models) > 0 {
		for _, model := range snap.models {
			if !model.Unavailable {
				f.Model = model.Reference
				break
			}
		}
	}

	ui.Column(c.Key("automation-edit")).FillWidth().Gap(Space24).Children(func() {
		// Back row: quiet breadcrumb leading the page.
		backLabel := message(c, "automations.list.title", nil)
		back := ui.ButtonBase(c.Key("automation-back")).Height(32).Radius(8).
			Padding(0, 4).Justify(ui.Start).AlignItems(ui.Center).Gap(4).Label(backLabel)
		if back.Hovered() || back.Pressed() {
			back.Background(t.SurfaceHover)
		}
		back.Children(func() {
			ui.Icon(c, icons.ArrowLeft).FontSize(16).TextColor(TextSubtle(t))
			ui.Text(c, backLabel).FontSize(14 * scale).TextColor(TextSubtle(t)).SingleLine()
		})
		if back.Clicked() {
			ctrl.Back()
		}

		// Title block: 18-DIP semibold heading and one muted subtitle.
		ui.Column(c.Key("automation-edit-heading")).FillWidth().Gap(Space6).Children(func() {
			titleKey := "automations.form.createTitle"
			subtitleKey := "automations.edit.createSubtitle"
			if editing {
				titleKey = "automations.form.editTitle"
				subtitleKey = "automations.edit.editSubtitle"
			}
			ui.Text(c, message(c, titleKey, nil)).FontSize(automationEditTitleFont(c)).
				TextColor(t.Text).Bold().Role(ui.RoleHeading).Level(2)
			ui.Text(c, message(c, subtitleKey, nil)).FontSize(body).TextColor(TextSubtle(t))
		})

		// Tabs (left) and actions (right); on a phone they stack so the
		// action buttons never cover the tab pills at 320 DIPs.
		if o.Density == DensityComfortable {
			ui.Column(c.Key("automation-edit-bar")).FillWidth().Gap(Space12).Children(func() {
				ctrl.buildTabs(c)
				ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
					automationEditActions(c, ctrl, snap, editing)
				})
			})
		} else {
			ui.Row(c.Key("automation-edit-bar")).FillWidth().AlignItems(ui.Center).
				Justify(ui.SpaceBetween).Gap(Space12).Children(func() {
				ctrl.buildTabs(c)
				automationEditActions(c, ctrl, snap, editing)
			})
		}

		if snap.notice != "" {
			automationNotice(c, snap.notice, snap.noticeErr)
		}

		if snap.tab == "history" {
			automationHistory(c, ctrl, snap, editing, o)
			return
		}
		automationSettingsForm(c, ctrl, snap, editing, o)
	})
}

func (a *AutomationsController) buildTabs(c *ui.Context) {
	t := c.Theme()
	scale := automationDensityScale(c)
	row := ui.Row(c.Key("automation-edit-tabs")).Height(32).Radius(16).
		Background(t.Surface).Padding(2).Gap(0).AlignItems(ui.Center)
	row.Children(func() {
		for _, tab := range []string{"settings", "history"} {
			tab := tab
			active := a.tab == tab
			label := message(c, "automations.edit.tab."+tab, nil)
			button := ui.ButtonBase(c.Key("automation-tab-"+tab)).Height(28).Radius(14).
				Padding(0, 10).AlignItems(ui.Center).Justify(ui.Center).
				AccessSelected(active).Label(label)
			if active {
				button.Background(t.Background)
			} else if button.Hovered() {
				button.Background(t.SurfaceHover)
			}
			button.Children(func() {
				color := TextSubtle(t)
				if active {
					color = t.Text
				}
				ui.Text(c, label).FontSize(14 * scale).TextColor(color).SingleLine()
			})
			if button.Clicked() {
				a.SelectTab(tab)
			}
		}
	})
}

func automationEditActions(c *ui.Context, ctrl *AutomationsController, snap automationListSnapshot, editing bool) {
	t := c.Theme()
	scale := automationDensityScale(c)
	saving := snap.operation != ""
	if !editing {
		label := message(c, "automations.edit.createButton", nil)
		if saving {
			label = message(c, "automations.form.saving", nil)
		}
		disabled := saving || ctrl.form.WorkspaceID == ""
		create := automationPrimaryButton(c, "automation-create", label, disabled)
		if create.Clicked() && !disabled {
			ctrl.Submit()
		}
		return
	}
	ui.Row(c.Key("automation-edit-actions")).Gap(Space6).AlignItems(ui.Center).Children(func() {
		saveLabel := message(c, "automations.form.save", nil)
		if saving {
			saveLabel = message(c, "automations.form.saving", nil)
		}
		save := automationPrimaryButton(c, "automation-save", saveLabel, saving)
		if save.Clicked() && !saving {
			ctrl.Submit()
		}
		runLabel := message(c, "automations.runNow", nil)
		runBusy := ctrl.Busy(ctrl.form.EditingID)
		run := automationSecondaryButton(c, "automation-run-now", runLabel, saving || runBusy, icons.Play)
		if run.Clicked() && !saving && !runBusy {
			ctrl.SaveAndRun()
		}
		liveTask, hasLive := ctrl.Find(ctrl.form.EditingID)
		moreLabel := message(c, "automations.moreActions", nil)
		more := ui.ButtonBase(c.Key("automation-edit-more")).Width(32).Height(32).Radius(8).Center().
			Background(InputSurface(t)).BorderWidth(1).BorderColor(t.Border).Label(moreLabel)
		if more.Hovered() || more.Pressed() {
			more.Background(t.SurfaceHover)
		}
		more.Children(func() {
			ui.Icon(c, icons.Ellipsis).FontSize(16).TextColor(TextSubtle(t))
		})
		more.PopoverMenuButton(func(m *ui.Menu) {
			if hasLive && AutomationCanToggle(automationLifecycle(liveTask)) {
				label := message(c, "automations.pause", nil)
				icon := icons.CircleStop
				if !liveTask.Enabled {
					label = message(c, "automations.resume", nil)
					icon = icons.CirclePlay
				}
				if m.Item(label).Icon(menuIconFor(icon)).ID("edit-toggle").Chosen() {
					ctrl.Toggle(liveTask)
				}
			}
			if hasLive {
				m.Separator()
				if m.Item(message(c, "automations.delete", nil)).Icon(icons.MenuTrash()).
					ID("edit-delete").Danger().Chosen() {
					ctrl.RequestDelete(liveTask)
				}
			}
		}, automationMenuButtonOptions(t, 190))
		_ = scale
	})
}

// designlint:allow raw-color: 黑 α 透明重置效果层，非调色板 token；2026-12-23 确认
func automationSettingsForm(c *ui.Context, ctrl *AutomationsController, snap automationListSnapshot, editing bool, o AutomationsPageOptions) {
	t := c.Theme()
	f := &ctrl.form
	body := automationBodyFont(c, o.Density)
	small := automationSmallFont(c)
	formWidth := automationFormWidth(c, o)

	form := ui.Column(c.Key("automation-form")).FillWidth().Gap(automationFieldGap)
	form.Children(func() {
		// Status (edit only).
		if editing {
			liveTask, hasLive := ctrl.Find(f.EditingID)
			lifecycle := f.EditLifecycle
			enabled := f.EditEnabled
			if hasLive {
				lifecycle = automationLifecycle(liveTask)
				enabled = liveTask.Enabled
			}
			kind := AutomationStatus(lifecycle, enabled)
			automationField(c, message(c, "automations.form.status.label", nil), func() {
				ui.Row(c).Height(32).Radius(8).Background(t.Surface).Padding(0, 16, 0, 8).
					Gap(Space4).AlignItems(ui.Center).Children(func() {
					ui.Box(c).Width(20).Height(20).Center().Children(func() {
						automationCardStatusDot(c, kind)
					})
					ui.Text(c, message(c, "automations.lifecycle."+kind, nil)).
						FontSize(body).TextColor(t.Text).SingleLine()
				})
			})
		}

		// Task title.
		automationField(c, message(c, "automations.form.title.label", nil), func() {
			input := ui.TextInputBase(c.Key("automation-title"), &f.Title).
				Height(automationControlHeight).FillWidth().Padding(0, 12).Radius(12).
				BorderWidth(1).Background(automationInputSurface(t)).
				FontSize(body).TextColor(t.Text).
				Placeholder(message(c, "automations.edit.titlePlaceholder", nil)).
				Label(message(c, "automations.form.title.label", nil))
			if f.Validation["title"] && strings.TrimSpace(f.Title) == "" {
				input.BorderColor(t.Danger)
			} else {
				input.BorderColor(t.Border)
			}
		})

		// Schedule.
		automationField(c, message(c, "automations.form.schedule.label", nil), func() {
			if f.Removed {
				automationAddScheduleButton(c, ctrl, formWidth)
				return
			}
			automationScheduleRow(c, ctrl)
		})

		// Instructions composer with project and model selectors.
		automationField(c, message(c, "automations.form.prompt.label", nil), func() {
			composer := ui.Column(c.Key("automation-instructions")).FillWidth().
				MinHeight(automationComposerMinH).Radius(12).Background(t.Surface).Clip()
			composer.Children(func() {
				textarea := ui.TextAreaBase(c.Key("automation-prompt"), &f.Prompt).
					Height(automationTextareaHeight).FillWidth().Padding(12).Radius(12).
					BorderWidth(1).Background(automationInputSurface(t)).
					FontSize(body).TextColor(t.Text).
					Placeholder(message(c, "automations.edit.promptPlaceholder", nil)).
					Label(message(c, "automations.form.prompt.label", nil))
				if f.Validation["prompt"] && strings.TrimSpace(f.Prompt) == "" {
					textarea.BorderColor(t.Danger)
				} else {
					textarea.BorderColor(t.Border)
				}
				ui.Row(c.Key("automation-instructions-toolbar")).FillWidth().
					MinHeight(automationToolbarHeight).Padding(6).Gap(4).
					AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
					automationWorkspacePicker(c, ctrl, snap, editing, body)
					ui.Row(c).Gap(0).AlignItems(ui.Center).Children(func() {
						automationModelPicker(c, ctrl, snap, body)
						automationLevelPicker(c, ctrl, snap, body)
						if snap.modelsErr != "" {
							retry := ui.ButtonBase(c.Key("automation-models-retry")).Height(28).
								Radius(12).Padding(4, 8).Label(message(c, "automations.form.model.previewRetry", nil))
							if retry.Hovered() {
								retry.Background(t.SurfaceHover)
							}
							retry.Children(func() {
								ui.Text(c, message(c, "automations.form.model.previewRetry", nil)).
									FontSize(12 * automationDensityScale(c)).TextColor(t.Danger)
							})
							if retry.Clicked() {
								ctrl.RetryModels()
							}
						}
					})
				})
			})
		})

		// Repeat indefinitely and max runs.
		ui.Column(c.Key("automation-repeat")).FillWidth().Gap(Space6).Children(func() {
			ui.Checkbox(c, &f.Recurring, message(c, "automations.form.recurring.label", nil))
			ui.Text(c, message(c, "automations.form.recurring.hint", nil)).
				FontSize(small).TextColor(TextSubtle(t))
		})
		if !f.Recurring {
			automationField(c, message(c, "automations.form.maxRuns.label", nil), func() {
				maxRuns := ui.Row(c).Width(160).Height(automationControlHeight).Radius(12).
					BorderWidth(1).BorderColor(t.Border).Background(automationInputSurface(t)).
					Padding(0, 12).AlignItems(ui.Center)
				maxRuns.Children(func() {
					ui.TextInputBase(c.Key("automation-max-runs"), &f.MaxRuns).Height(automationControlHeight).
						FillWidth().BorderWidth(0).Background(ui.RGBA(0, 0, 0, 0)).
						FontSize(body).TextColor(t.Text).
						Placeholder(message(c, "automations.form.maxRuns.placeholder", nil)).
						Label(message(c, "automations.form.maxRuns.label", nil))
				})
			})
		}
	})
}

func automationAddScheduleButton(c *ui.Context, ctrl *AutomationsController, menuWidth float32) {
	t := c.Theme()
	f := &ctrl.form
	label := message(c, "scheduledPreview.addSchedule", nil)
	button := ui.ButtonBase(c.Key("automation-schedule-add")).Height(automationControlHeight).
		FillWidth().Radius(12).BorderWidth(1).Padding(0, 8).Gap(6).
		AlignItems(ui.Center).Label(label)
	button.Background(automationInputSurface(t))
	if f.Validation["schedule"] {
		button.BorderColor(t.Danger)
	} else {
		button.BorderColor(t.Border)
	}
	if button.Hovered() {
		button.Background(t.SurfaceHover)
	}
	button.Children(func() {
		ui.Box(c).Width(20).Height(20).Center().Children(func() {
			ui.Icon(c, icons.Plus).FontSize(16).TextColor(TextSubtle(t))
		})
		ui.Text(c, label).FontSize(14 * automationDensityScale(c)).TextColor(TextSubtle(t)).SingleLine()
	})
	button.PopoverMenuButton(func(m *ui.Menu) {
		for _, frequency := range AutomationFrequencies {
			frequency := frequency
			itemLabel := message(c, "automations.frequency."+frequency, nil)
			if m.Item(itemLabel).ID("schedule-freq-" + frequency).Chosen() {
				chooseFrequency(c, ctrl, frequency)
			}
		}
	}, automationFieldMenuOptions(t, menuWidth))
}

func chooseFrequency(c *ui.Context, ctrl *AutomationsController, frequency string) {
	f := &ctrl.form
	if frequency == "custom" {
		openCustomRepeat(c, ctrl, false)
		return
	}
	if !IsAutomationFrequency(frequency) {
		return
	}
	f.Builder.Frequency = frequency
	if frequency == "weekdays" {
		f.Builder.Weekdays = []int{1, 2, 3, 4, 5}
		f.Builder.CustomWeekdays = []int{1, 2, 3, 4, 5}
	}
	f.Removed = false
	f.ScheduleDirty = true
	delete(f.Validation, "schedule")
}

func automationScheduleRow(c *ui.Context, ctrl *AutomationsController) {
	t := c.Theme()
	f := &ctrl.form
	body := automationBodyFont(c, DensityCompact)
	row := ui.Row(c.Key("automation-schedule-row")).FillWidth().Height(automationControlHeight).
		Radius(12).BorderWidth(1).BorderColor(t.Border).
		Background(automationInputSurface(t)).Padding(2, 4, 2, 8).
		Gap(4).AlignItems(ui.Center).Clip()
	row.Children(func() {
		// Frequency pill.
		freqLabel := message(c, "automations.form.schedule.label", nil)
		freqText := message(c, "automations.frequency."+f.Builder.Frequency, nil)
		freqPill := automationPill(c, "automation-frequency", freqLabel, freqText, false, icons.ChevronDown, true)
		freqPill.PopoverMenuButton(func(m *ui.Menu) {
			for _, frequency := range AutomationFrequencies {
				frequency := frequency
				if m.Item(message(c, "automations.frequency."+frequency, nil)).
					ID("frequency-" + frequency).Checked(frequency == f.Builder.Frequency).Chosen() {
					chooseFrequency(c, ctrl, frequency)
				}
			}
		}, automationMenuButtonOptions(t, 148))

		switch f.Builder.Frequency {
		case "monthly":
			day := f.Builder.DayOfMonth
			automationNumberSelect(c, "automation-day", message(c, "automations.form.schedule.label", nil),
				&f.Builder.DayOfMonth, 1, 31, func(value int) string {
					return message(c, "automations.form.dayOfMonth", map[string]any{"day": itoa(value)})
				}, 120, false)
			_ = day
		case "weekly":
			automationWeekdayPicker(c, ctrl)
		}

		if f.Builder.Frequency == "hourly" {
			ui.Text(c, message(c, "automations.form.schedule.minutePrefix", nil)).
				FontSize(body).TextColor(t.Text)
			automationNumberSelect(c, "automation-minute", message(c, "automations.form.schedule.label", nil),
				&f.Builder.Minute, 0, 59, func(value int) string { return pad2(value) }, 84, false)
			if suffix := message(c, "automations.form.schedule.minuteSuffix", nil); suffix != "" {
				ui.Text(c, suffix).FontSize(body).TextColor(t.Text)
			}
		}

		if f.Builder.Frequency == "custom" {
			unitLabel := automationCustomUnitLabel(c, f.Builder.CustomUnit)
			compact := message(c, "automations.customRepeat.compactFrequency", map[string]any{
				"interval": itoa(f.Builder.CustomInterval), "unit": unitLabel,
			})
			customPill := automationPill(c, "automation-custom-repeat", message(c, "automations.customRepeat.title", nil),
				compact, false, icons.ChevronDown, true)
			customPill.PopoverMenuButton(func(m *ui.Menu) {
				if m.Item(message(c, "automations.customRepeat.title", nil)).ID("edit-custom").Chosen() {
					openCustomRepeat(c, ctrl, true)
				}
			}, automationMenuButtonOptions(t, 180))
			if f.Builder.CustomUnit == "hourly" {
				ui.Text(c, message(c, "automations.form.schedule.at", nil)).FontSize(body).TextColor(t.Text)
				automationNumberSelect(c, "automation-custom-minute", message(c, "automations.form.schedule.label", nil),
					&f.Builder.Minute, 0, 59, func(value int) string { return pad2(value) }, 84, false)
				ui.Text(c, message(c, "automations.customRepeat.minutes", nil)).FontSize(body).TextColor(t.Text)
			}
			if f.Builder.CustomUnit == "yearly" {
				automationNumberSelect(c, "automation-year-month", message(c, "automations.form.schedule.yearDateLabel", nil),
					&f.Builder.CustomMonth, 1, 12, func(value int) string {
						return message(c, "automations.form.schedule.monthValue", map[string]any{"month": itoa(value)})
					}, 112, false)
				maxDay := DaysInMonth(f.Builder.CustomMonth)
				day := 1
				if len(f.Builder.CustomMonthDays) > 0 {
					day = f.Builder.CustomMonthDays[0]
				}
				if day > maxDay {
					day = maxDay
				}
				automationNumberSelect(c, "automation-year-day", message(c, "automations.form.schedule.yearDateLabel", nil),
					&day, 1, maxDay, func(value int) string {
						return message(c, "automations.form.dayOfMonth", map[string]any{"day": itoa(value)})
					}, 104, false)
				f.Builder.CustomMonthDays = []int{day}
			}
			if f.Builder.CustomUnit != "minute" && f.Builder.CustomUnit != "hourly" {
				automationTimePickers(c, &f.Builder.Hour, &f.Builder.Minute, body)
			}
		} else if f.Builder.Frequency != "hourly" {
			automationTimePickers(c, &f.Builder.Hour, &f.Builder.Minute, body)
		}

		// Preview summary, single line, growing to the right edge.
		if !f.Removed && BuildCronExpr(f.Builder) != "" {
			preview := DescribeCronBuilder(c, f.Builder)
			ui.Text(c, preview).FontSize(body).TextColor(TextSubtle(t)).
				SingleLine().Grow(1).Shrink(1).Clip().Padding(0, 4, 0, 0)
		} else {
			ui.Spacer(c)
		}
		removeLabel := message(c, "common.delete", nil)
		remove := ui.ButtonBase(c.Key("automation-schedule-remove")).Width(20).Height(20).
			Radius(4).Center().Label(removeLabel)
		if remove.Hovered() || remove.Pressed() {
			remove.Background(t.SurfaceHover)
		}
		remove.Children(func() {
			ui.Icon(c, icons.Trash).FontSize(16).TextColor(TextSubtle(t))
		})
		if remove.Clicked() {
			f.Removed = true
			f.ScheduleDirty = true
			delete(f.Validation, "schedule")
		}
	})
}

func automationCustomUnitLabel(c *ui.Context, unit string) string {
	key := "automations.customRepeat.unit.day"
	switch unit {
	case "minute":
		key = "automations.customRepeat.unit.minute"
	case "hourly":
		key = "automations.customRepeat.unit.hour"
	case "weekly":
		key = "automations.customRepeat.unit.week"
	case "monthly":
		key = "automations.customRepeat.unit.month"
	case "yearly":
		key = "automations.customRepeat.unit.year"
	}
	return message(c, key, nil)
}

func automationTimePickers(c *ui.Context, hour, minute *int, body float32) {
	t := c.Theme()
	ui.Text(c, message(c, "automations.form.schedule.at", nil)).FontSize(body).TextColor(t.Text)
	automationNumberSelect(c, "automation-hour", message(c, "automations.form.schedule.label", nil),
		hour, 0, 23, func(value int) string { return pad2(value) }, 80, false)
	ui.Text(c, ":").FontSize(body).TextColor(t.Text)
	automationNumberSelect(c, "automation-clock-minute", message(c, "automations.form.schedule.label", nil),
		minute, 0, 59, func(value int) string { return pad2(value) }, 80, false)
	ui.Text(c, FormatGmtOffset()).FontSize(12 * automationDensityScale(c)).
		TextColor(TextSubtle(t)).SingleLine()
}

func automationWeekdayPicker(c *ui.Context, ctrl *AutomationsController) {
	t := c.Theme()
	f := &ctrl.form
	ordered := orderedWeekdays(f.Builder.Weekdays)
	labels := make([]string, len(ordered))
	for i, day := range ordered {
		labels[i] = weekdayLabel(c, day)
	}
	if len(labels) == 0 {
		labels = []string{weekdayLabel(c, 1)}
	}
	text := strings.Join(labels, message(c, "automations.weekday.separator", nil))
	pill := automationPill(c, "automation-weekdays", message(c, "automations.form.schedule.weekdaysLabel", nil),
		text, false, icons.ChevronDown, true)
	pill.PopoverMenuButton(func(m *ui.Menu) {
		for _, day := range AutomationWeekdayOrder {
			day := day
			active := containsInt(f.Builder.Weekdays, day)
			item := m.Item(weekdayLabel(c, day)).ID("weekday-" + itoa(day)).Checked(active)
			if item.Chosen() {
				if active && len(f.Builder.Weekdays) == 1 {
					continue
				}
				if active {
					f.Builder.Weekdays = removeInt(f.Builder.Weekdays, day)
				} else {
					f.Builder.Weekdays = append(f.Builder.Weekdays, day)
				}
				f.ScheduleDirty = true
			}
		}
	}, automationMenuButtonOptions(t, 160))
	_ = t
}

func containsInt(values []int, target int) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func removeInt(values []int, target int) []int {
	out := make([]int, 0, len(values))
	for _, value := range values {
		if value != target {
			out = append(out, value)
		}
	}
	return out
}

func (a *AutomationsController) Workspaces() []clientcore.Workspace {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.server == nil {
		return nil
	}
	return a.server.Workspaces()
}

func automationWorkspacePicker(c *ui.Context, ctrl *AutomationsController, snap automationListSnapshot, editing bool, body float32) {
	t := c.Theme()
	f := &ctrl.form
	workspaces := ctrl.Workspaces()
	name := ""
	for _, workspace := range workspaces {
		if string(workspace.ID) == f.WorkspaceID {
			name = workspace.Name
			break
		}
	}
	label := message(c, "automations.form.prompt.label", nil)
	if editing {
		if name == "" {
			name = message(c, "automations.form.workspaceUnavailableLabel", nil)
		}
		pill := automationPill(c, "automation-workspace", label, name, true, icons.FolderOpen, false)
		pill.Padding(4, 8)
		return
	}
	if len(workspaces) == 0 {
		pill := automationPill(c, "automation-workspace", label,
			message(c, "automations.form.project.localRequired", nil), true, icons.FolderOpen, false)
		pill.Padding(4, 8)
		return
	}
	if name == "" {
		name = message(c, "automations.form.prompt.label", nil)
	}
	pill := automationPill(c, "automation-workspace", label, name, false, icons.FolderOpen, false)
	pill.Padding(4, 8)
	opts := automationMenuButtonOptions(t, 220)
	opts.At, opts.Self = ui.AnchorTopStart, ui.AnchorBottomStart
	pill.PopoverMenuButton(func(m *ui.Menu) {
		for _, workspace := range workspaces {
			workspace := workspace
			if m.Item(workspace.Name).ID("workspace-" + string(workspace.ID)).
				Checked(string(workspace.ID) == f.WorkspaceID).Chosen() {
				f.WorkspaceID = string(workspace.ID)
			}
		}
	}, opts)
	_ = snap
	_ = body
}

func automationModelPicker(c *ui.Context, ctrl *AutomationsController, snap automationListSnapshot, body float32) {
	t := c.Theme()
	f := &ctrl.form
	title, _ := ModelDisplay(c, snap.models, f.Model)
	if title == "" {
		title = message(c, "automations.form.model.label", nil)
	}
	pill := automationPill(c, "automation-model", message(c, "automations.form.model.label", nil),
		title, len(snap.models) == 0, icons.CPU, false)
	pill.Padding(4, 8)
	opts := automationMenuButtonOptions(t, 280)
	opts.At, opts.Self = ui.AnchorTopEnd, ui.AnchorBottomEnd
	pill.PopoverMenuButton(func(m *ui.Menu) {
		for i, model := range snap.models {
			model := model
			label := model.Title
			if label == "" {
				label = model.Reference
			}
			item := m.Item(label).ID("model-" + itoa(i)).Disabled(model.Unavailable)
			base, _ := clientcore.SplitModelReference(f.Model)
			item.Checked(base == model.Reference)
			if item.Chosen() {
				f.Model = model.Reference
				f.ModelTouched = true
			}
		}
	}, opts)
	_ = body
}

func automationLevelPicker(c *ui.Context, ctrl *AutomationsController, snap automationListSnapshot, body float32) {
	t := c.Theme()
	f := &ctrl.form
	base, variant := clientcore.SplitModelReference(f.Model)
	if base == "" {
		return
	}
	model, ok := modelFor(snap.models, base)
	if !ok || len(model.Levels) == 0 {
		return
	}
	label := message(c, "automations.form.level.default", nil)
	if variant != "" {
		label = clienttext.ModelLevelLabel(c, variant)
	}
	pill := automationPill(c, "automation-thinking", message(c, "automations.form.thinking.label", nil), label, false, icons.ChevronDown, true)
	pill.Padding(4, 8)
	opts := automationMenuButtonOptions(t, 160)
	opts.At, opts.Self = ui.AnchorTopEnd, ui.AnchorBottomEnd
	pill.PopoverMenuButton(func(m *ui.Menu) {
		if m.Item(message(c, "automations.form.level.default", nil)).ID("level-default").
			Checked(variant == "").Chosen() {
			f.Model = clientcore.JoinModelReference(base, "")
			f.ModelTouched = true
		}
		for _, level := range model.Levels {
			level := level
			if m.Item(clienttext.ModelLevelLabel(c, level)).ID("level-" + level).
				Checked(variant == level).Chosen() {
				f.Model = clientcore.JoinModelReference(base, level)
				f.ModelTouched = true
			}
		}
	}, opts)
	_ = body
}

func automationHistory(c *ui.Context, ctrl *AutomationsController, snap automationListSnapshot, editing bool, o AutomationsPageOptions) {
	t := c.Theme()
	body := automationBodyFont(c, o.Density)
	scale := automationDensityScale(c)
	f := &ctrl.form
	if !editing {
		empty := ui.Row(c.Key("automation-history-empty")).FillWidth().MinHeight(226).
			Radius(12).BorderWidth(1).BorderColor(t.Border).Background(t.Background).
			Center().Children(func() {
			ui.Text(c, message(c, "automations.runs.empty", nil)).FontSize(body).TextColor(TextSubtle(t))
		})
		_ = empty
		return
	}
	entry := ctrl.Runs(f.EditingID)
	if !entry.loaded && !entry.loading && entry.err == "" {
		ctrl.loadRuns(f.EditingID)
	}
	if entry.loading && len(entry.runs) == 0 {
		ui.Row(c.Key("automation-history-loading")).FillWidth().Height(128).Center().Children(func() {
			ui.Spinner(c).Label(message(c, "automations.loading", nil))
		})
		return
	}
	if entry.err != "" {
		ui.Row(c.Key("automation-history-error")).FillWidth().Padding(8, 12).Radius(8).
			BorderWidth(1).BorderColor(t.Danger.Alpha(0.3)).Background(t.Danger.Alpha(0.08)).
			Children(func() {
				ui.Text(c, entry.err).FontSize(12 * scale).TextColor(t.Danger)
			})
		return
	}
	if len(entry.runs) == 0 {
		ui.Row(c.Key("automation-history-empty")).FillWidth().MinHeight(226).
			Radius(12).BorderWidth(1).BorderColor(t.Border).Background(t.Background).
			Center().Children(func() {
			ui.Text(c, message(c, "automations.runs.empty", nil)).FontSize(body).TextColor(TextSubtle(t))
		})
		return
	}
	totalPages := (len(entry.runs) + automationRunsPageSize - 1) / automationRunsPageSize
	if totalPages < 1 {
		totalPages = 1
	}
	page := f.RunsPage
	if page < 1 {
		page = 1
	}
	if page > totalPages {
		page = totalPages
	}
	f.RunsPage = page
	start := (page - 1) * automationRunsPageSize
	end := start + automationRunsPageSize
	if end > len(entry.runs) {
		end = len(entry.runs)
	}
	pageRuns := entry.runs[start:end]
	if o.Density == DensityComfortable {
		automationHistoryMobile(c, ctrl, pageRuns)
	} else {
		automationHistoryTable(c, ctrl, pageRuns)
	}
	if totalPages > 1 {
		ui.Row(c.Key("automation-history-pagination")).FillWidth().Padding(16, 0, 0, 0).
			AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			prevLabel := message(c, "automations.runs.prevPage", nil)
			prev := ui.ButtonBase(c.Key("automation-runs-prev")).Height(28).Radius(6).
				Padding(4, 8).AlignItems(ui.Center).Gap(Space6).Disabled(page <= 1).Label(prevLabel)
			prev.Children(func() {
				ui.Icon(c, icons.ArrowLeft).FontSize(12).TextColor(TextSubtle(t))
				ui.Text(c, prevLabel).FontSize(body).TextColor(TextSubtle(t))
			})
			if prev.Clicked() && page > 1 {
				f.RunsPage = page - 1
			}
			ui.Row(c).Gap(Space4).AlignItems(ui.Center).Children(func() {
				for _, item := range buildRunsPageItems(page, totalPages) {
					if item == 0 {
						ui.Text(c, "…").FontSize(body).TextColor(TextSubtle(t)).Width(28).Center()
						continue
					}
					active := item == page
					button := ui.ButtonBase(c.Key("automation-runs-page-" + itoa(item))).
						Width(28).Height(28).Radius(6).Center().Label(itoa(item)).
						AccessSelected(active)
					if active {
						button.Background(t.Surface)
					} else if button.Hovered() {
						button.Background(t.SurfaceHover)
					}
					button.Children(func() {
						ui.Text(c, itoa(item)).FontSize(body).TextColor(t.Text).SingleLine()
					})
					if button.Clicked() {
						f.RunsPage = item
					}
				}
			})
			nextLabel := message(c, "automations.runs.nextPage", nil)
			next := ui.ButtonBase(c.Key("automation-runs-next")).Height(28).Radius(6).
				Padding(4, 8).AlignItems(ui.Center).Gap(Space6).Disabled(page >= totalPages).Label(nextLabel)
			next.Children(func() {
				ui.Text(c, nextLabel).FontSize(body).TextColor(TextSubtle(t))
				ui.Icon(c, icons.ArrowRight).FontSize(12).TextColor(TextSubtle(t))
			})
			if next.Clicked() && page < totalPages {
				f.RunsPage = page + 1
			}
		})
	}
}

func automationHistoryTable(c *ui.Context, ctrl *AutomationsController, pageRuns []clientcore.AutomationRun) {
	t := c.Theme()
	body := automationBodyFont(c, DensityCompact)
	table := ui.Column(c.Key("automation-history-table")).FillWidth().Clip().Radius(8)
	table.Children(func() {
		// Header row, 30 high on surface.
		ui.Row(c.Key("automation-history-head")).FillWidth().Height(30).
			Background(t.Surface).Padding(0, 16).AlignItems(ui.Center).Gap(Space8).Children(func() {
			ui.Text(c, message(c, "automations.runs.col.triggered", nil)).FontSize(body).
				TextColor(TextSubtle(t)).Width(180)
			ui.Text(c, message(c, "automations.runs.col.trigger", nil)).FontSize(body).
				TextColor(TextSubtle(t)).Width(88)
			ui.Text(c, message(c, "automations.runs.col.status", nil)).FontSize(body).
				TextColor(TextSubtle(t)).Grow(1)
			ui.Text(c, message(c, "automations.runs.col.duration", nil)).FontSize(body).
				TextColor(TextSubtle(t)).Width(88)
			ui.Box(c).Width(24)
		})
		for _, run := range pageRuns {
			run := run
			row := ui.Row(c.Key("automation-run-"+run.RunID)).FillWidth().Height(46).
				BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Padding(0, 16).
				AlignItems(ui.Center).Gap(Space8)
			if row.Hovered() {
				row.Background(t.SurfaceHover)
			}
			row.Children(func() {
				at := automationRunScheduled(run)
				if at == 0 {
					at = run.Created
				}
				ui.Text(c, FormatDateTime(at)).FontSize(body).TextColor(TextSubtle(t)).Width(180).SingleLine()
				ui.Text(c, message(c, "automations.trigger."+automationRunTrigger(run), nil)).
					FontSize(body).TextColor(TextSubtle(t)).Width(88).SingleLine()
				status := AutomationRunStatus(automationRunDispatch(run), automationRunOutcome(run))
				dotColor, textColor := automationRunStatusColors(t, status)
				statusRow := ui.Row(c.Key("automation-run-status-" + run.RunID)).Grow(1).
					AlignItems(ui.Center).Gap(Space4).Children(func() {
					ui.Box(c).Width(20).Height(20).Center().Children(func() {
						ui.Box(c).Width(6).Height(6).Radius(3).Background(dotColor)
					})
					ui.Text(c, message(c, "automations.runs.status."+status, nil)).
						FontSize(body).TextColor(textColor).SingleLine()
				})
				if status == "failed" {
					errText := automationRunError(run)
					if strings.TrimSpace(errText) == "" {
						errText = message(c, "automations.runs.errorUnavailable", nil)
					}
					Tooltip(c, statusRow, errText)
				}
				ui.Text(c, FormatDuration(run.Created, run.Updated)).FontSize(body).
					TextColor(TextSubtle(t)).Width(88).SingleLine()
				automationRunMenu(c, ctrl, run, body)
			})
		}
	})
}

// automationHistoryMobile lays the run history out as compact two-line rows
// on a phone, where the desktop's fixed-width columns would push the row
// menu past the 16-DIP page margin and under the table's clip (LAY-07).
func automationHistoryMobile(c *ui.Context, ctrl *AutomationsController, pageRuns []clientcore.AutomationRun) {
	t := c.Theme()
	body := automationBodyFont(c, DensityCompact)
	small := automationSmallFont(c)
	list := ui.Column(c.Key("automation-history-table")).FillWidth().Radius(8).
		BorderWidth(1).BorderColor(t.Border)
	list.Children(func() {
		for i, run := range pageRuns {
			run := run
			row := ui.Column(c.Key("automation-run-"+run.RunID)).FillWidth().Padding(8, 12).Gap(4)
			if i+1 < len(pageRuns) {
				row.BorderWidth(0, 0, 1, 0).BorderColor(t.Border)
			}
			if row.Hovered() {
				row.Background(t.SurfaceHover)
			}
			row.Children(func() {
				at := automationRunScheduled(run)
				if at == 0 {
					at = run.Created
				}
				status := AutomationRunStatus(automationRunDispatch(run), automationRunOutcome(run))
				dotColor, textColor := automationRunStatusColors(t, status)
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(Space8).Children(func() {
					ui.Text(c, FormatDateTime(at)).FontSize(body).TextColor(t.Text).Grow(1).SingleLine()
					statusRow := ui.Row(c.Key("automation-run-status-" + run.RunID)).
						AlignItems(ui.Center).Gap(Space4).Children(func() {
						ui.Box(c).Width(8).Height(8).Radius(4).Background(dotColor)
						ui.Text(c, message(c, "automations.runs.status."+status, nil)).
							FontSize(small).TextColor(textColor).SingleLine()
					})
					if status == "failed" {
						errText := automationRunError(run)
						if strings.TrimSpace(errText) == "" {
							errText = message(c, "automations.runs.errorUnavailable", nil)
						}
						Tooltip(c, statusRow, errText)
					}
					automationRunMenu(c, ctrl, run, body)
				})
				trigger := message(c, "automations.trigger."+automationRunTrigger(run), nil)
				ui.Text(c, trigger+" · "+FormatDuration(run.Created, run.Updated)).
					FontSize(small).TextColor(TextSubtle(t)).SingleLine()
			})
		}
	})
}

func automationRunMenu(c *ui.Context, ctrl *AutomationsController, run clientcore.AutomationRun, body float32) {
	t := c.Theme()
	sessionID := automationRunSession(run)
	hasSession := sessionID != ""
	label := message(c, "automations.moreActions", nil)
	button := ui.ButtonBase(c.Key("automation-run-menu-" + run.RunID)).Width(24).Height(24).
		Radius(6).Center().Label(label)
	if button.Hovered() || button.Pressed() {
		button.Background(t.SurfaceHover)
	}
	button.Children(func() {
		ui.Icon(c, icons.Ellipsis).FontSize(16).TextColor(TextSubtle(t))
	})
	button.PopoverMenuButton(func(m *ui.Menu) {
		if hasSession {
			if m.Item(message(c, "automations.runs.openSession", nil)).Icon(icons.MenuExternalLink()).
				ID("run-open-" + run.RunID).Chosen() {
				ctrl.OpenSession(sessionID, string(run.WorkspaceID))
			}
			m.Separator()
		}
		if m.Item(message(c, "automations.runs.delete", nil)).Icon(icons.MenuTrash()).
			ID("run-delete-" + run.RunID).Danger().Chosen() {
			ctrl.DeleteRun(string(run.AutomationID), run.RunID)
		}
	}, automationMenuButtonOptions(t, 160))
	_ = body
}

func buildRunsPageItems(current, total int) []int {
	if total <= 7 {
		items := make([]int, total)
		for i := range items {
			items[i] = i + 1
		}
		return items
	}
	set := map[int]bool{1: true, 2: true, 3: true, total - 2: true, total - 1: true, total: true,
		current - 1: true, current: true, current + 1: true}
	var pages []int
	for page := 1; page <= total; page++ {
		if set[page] {
			pages = append(pages, page)
		}
	}
	var items []int
	previous := 0
	for _, page := range pages {
		if previous != 0 && page-previous > 1 {
			items = append(items, 0)
		}
		items = append(items, page)
		previous = page
	}
	return items
}
