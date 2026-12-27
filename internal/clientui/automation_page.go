package clientui

import (
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// AutomationsPage renders the scheduled-task page (list or create/edit) for
// its shell. The shell places it in the main content area and calls
// AutomationsDialogs at the root of its view for modals.
func AutomationsPage(c *ui.Context, ctrl *AutomationsController, o AutomationsPageOptions) ui.Element {
	ctrl.EnsureFresh()
	ctrl.applyPendingBaseline()
	snap := ctrl.snapshot()
	width := automationPageWidth(c, o)
	insetX := automationPageInsetX
	insetTop := automationPageInsetTop
	insetBottom := automationPageInsetBottom
	if o.Density == DensityComfortable {
		insetX = automationPageInsetXSmall
		insetTop = automationPageInsetTopMob
		insetBottom = Space24
	}
	scroll := ui.Scroll(c.Key("automations-scroll")).Grow(1).FillWidth().FillHeight()
	scroll.Children(func() {
		ui.Row(c.Key("automations-center")).FillWidth().Justify(ui.Center).Children(func() {
			page := ui.Column(c.Key("automations-column")).Width(width).AlignItems(ui.Start).
				Padding(insetTop, insetX, insetBottom, insetX)
			page.Children(func() {
				if snap.view == "edit" {
					automationEditPage(c, ctrl, snap, o)
				} else {
					automationListPage(c, ctrl, snap, o)
				}
			})
		})
	})
	return scroll
}

// AutomationsDialogs renders the page's modal dialogs over the shell.
func AutomationsDialogs(c *ui.Context, ctrl *AutomationsController) {
	snap := ctrl.snapshot()
	automationDeleteDialog(c, ctrl, snap)
	automationDiscardDialog(c, ctrl, snap)
	automationCustomRepeatDialog(c, ctrl)
}

func automationDeleteDialog(c *ui.Context, ctrl *AutomationsController, snap automationListSnapshot) {
	if !snap.deleteOpen {
		return
	}
	t := c.Theme()
	open := true
	title := message(c, "automations.delete.title", nil)
	bodyText := message(c, "automations.delete.description", map[string]any{"title": snap.deleteTitle})
	panel, dismissed := Modal(c, "automation-delete", open, func() {
		ui.Text(c, title).Bold().FontSize(15)
		ui.Text(c, bodyText).FontSize(13).TextColor(TextSubtle(t))
		ui.Row(c).Gap(Space8).Justify(ui.End).Children(func() {
			cancel := ui.Button(c, message(c, "common.cancel", nil)).AutoFocus()
			if cancel.Clicked() {
				ctrl.CancelDelete()
			}
			if ui.Button(c, message(c, "automations.delete", nil)).TextColor(t.Danger).Clicked() {
				ctrl.ConfirmDelete()
			}
		})
	})
	panel.Width(420).Label(title)
	if dismissed {
		ctrl.CancelDelete()
	}
}

func automationDiscardDialog(c *ui.Context, ctrl *AutomationsController, snap automationListSnapshot) {
	if !snap.discardOpen {
		return
	}
	t := c.Theme()
	open := true
	title := message(c, "automations.unsaved.title", nil)
	bodyText := message(c, "automations.unsaved.description", nil)
	panel, dismissed := Modal(c, "automation-discard", open, func() {
		ui.Text(c, title).Bold().FontSize(15)
		ui.Text(c, bodyText).FontSize(13).TextColor(TextSubtle(t))
		ui.Row(c).Gap(Space8).Justify(ui.End).Children(func() {
			cancel := ui.Button(c, message(c, "common.cancel", nil)).AutoFocus()
			if cancel.Clicked() {
				ctrl.CancelDiscard()
			}
			if ui.Button(c, message(c, "automations.unsaved.discard", nil)).TextColor(t.Danger).Clicked() {
				ctrl.ConfirmDiscard()
			}
		})
	})
	panel.Width(420).Label(title)
	if dismissed {
		ctrl.CancelDiscard()
	}
}

func openCustomRepeat(c *ui.Context, ctrl *AutomationsController, _ bool) {
	f := &ctrl.form
	f.CustomInterval = itoa(f.Builder.CustomInterval)
	f.CustomUnit = f.Builder.CustomUnit
	f.CustomWeekdays = append([]int(nil), f.Builder.CustomWeekdays...)
	if len(f.CustomWeekdays) == 0 {
		f.CustomWeekdays = []int{1}
	}
	f.CustomMonthDays = append([]int(nil), f.Builder.CustomMonthDays...)
	if len(f.CustomMonthDays) == 0 {
		f.CustomMonthDays = []int{1}
	}
	f.CustomMonthly = f.Builder.CustomMonthlyMode
	if f.CustomMonthly == "" {
		f.CustomMonthly = "date"
	}
	f.CustomMonth = f.Builder.CustomMonth
	if f.CustomMonth < 1 {
		f.CustomMonth = int(time.Now().Month())
	}
	f.CustomOpen = true
	f.CustomEnds = f.EndAt != nil
	f.CustomEndDate = toDateInputValue(f.EndAt)
	f.EndOpen = false
	date := parseDateInputValue(f.CustomEndDate)
	if date == nil {
		now := time.Now()
		date = &now
	}
	f.EndYear = date.Year()
	f.EndMonth = int(date.Month())
}

func automationCustomRepeatDialog(c *ui.Context, ctrl *AutomationsController) {
	f := &ctrl.form
	if !f.CustomOpen {
		return
	}
	t := c.Theme()
	body := automationBodyFont(c, DensityCompact)
	scale := automationDensityScale(c)
	title := message(c, "automations.customRepeat.title", nil)
	contentWidth := automationDialogWidth - 2*Space20
	open := true
	panel, dismissed := Modal(c, "automation-custom-repeat", open, func() {
		// Header.
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Text(c, title).FontSize(18 * scale).TextColor(t.Text)
			closeLabel := message(c, "common.close", nil)
			closeButton := ui.ButtonBase(c.Key("custom-repeat-close")).Width(24).Height(24).
				Radius(6).Center().Label(closeLabel)
			if closeButton.Hovered() {
				closeButton.Background(t.SurfaceHover)
			}
			closeButton.Children(func() {
				ui.Icon(c, icons.Close).FontSize(16).TextColor(t.Text)
			})
			if closeButton.Clicked() {
				f.CustomOpen = false
				f.EndOpen = false
			}
		})

		// Repetition frequency: interval with steppers + unit select.
		ui.Column(c).FillWidth().Gap(Space6).Children(func() {
			label := message(c, "automations.customRepeat.frequency", nil)
			ui.Text(c, label).FontSize(body).TextColor(t.Text)
			ui.Row(c).FillWidth().Gap(Space16).AlignItems(ui.Center).Children(func() {
				interval := intervalField(c, f, label, body)
				_ = interval
				unitPicker(c, f, label, body)
			})
		})

		switch f.CustomUnit {
		case "weekly":
			ui.Row(c).FillWidth().Gap(Space8).AlignItems(ui.Center).Children(func() {
				for _, day := range AutomationWeekdayOrder {
					day := day
					active := containsInt(f.CustomWeekdays, day)
					button := weekdayToggleButton(c, "custom-weekday-"+itoa(day), weekdayLabel(c, day),
						active, body)
					if button.Clicked() {
						if active && len(f.CustomWeekdays) == 1 {
							continue
						}
						if active {
							f.CustomWeekdays = removeInt(f.CustomWeekdays, day)
						} else {
							f.CustomWeekdays = append(f.CustomWeekdays, day)
						}
					}
				}
			})
		case "monthly":
			ui.Column(c).FillWidth().Gap(Space12).Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
					ui.Text(c, message(c, "automations.customRepeat.rule", nil)).
						FontSize(body).TextColor(t.Text)
					monthlyModePicker(c, f, body)
				})
				if f.CustomMonthly == "weekday" {
					ui.Row(c).FillWidth().Gap(Space8).AlignItems(ui.Center).Children(func() {
						for _, day := range AutomationWeekdayOrder {
							day := day
							active := len(f.CustomWeekdays) > 0 && f.CustomWeekdays[0] == day
							button := weekdayToggleButton(c, "custom-monthly-weekday-"+itoa(day),
								weekdayLabel(c, day), active, body)
							if button.Clicked() {
								f.CustomWeekdays = []int{day}
							}
						}
					})
				} else {
					cell := (contentWidth - 9*Space8) / 10
					ui.Row(c).FillWidth().Wrap().Gap(Space8).Children(func() {
						for day := 1; day <= 31; day++ {
							day := day
							active := containsInt(f.CustomMonthDays, day)
							button := ui.ButtonBase(c.Key("custom-month-day-" + itoa(day))).
								Width(cell).Height(28).Radius(8).BorderWidth(1).
								AlignItems(ui.Center).Justify(ui.Center).Label(itoa(day)).
								AccessSelected(active)
							if active {
								button.Background(t.Accent).BorderColor(t.Accent)
							} else {
								button.Background(InputSurface(t)).BorderColor(t.Border)
								if button.Hovered() {
									button.Background(t.SurfaceHover)
								}
							}
							button.Children(func() {
								color := t.Text
								if active {
									color = t.AccentText
								}
								ui.Text(c, itoa(day)).FontSize(12 * scale).TextColor(color).SingleLine()
							})
							if button.Clicked() {
								if active && len(f.CustomMonthDays) == 1 {
									continue
								}
								if active {
									f.CustomMonthDays = removeInt(f.CustomMonthDays, day)
								} else {
									f.CustomMonthDays = append(f.CustomMonthDays, day)
								}
							}
						}
					})
				}
			})
		}

		// Ends.
		ui.Column(c).FillWidth().Gap(Space6).Children(func() {
			ui.Text(c, message(c, "automations.customRepeat.ends", nil)).FontSize(body).TextColor(t.Text)
			ui.Row(c).FillWidth().Gap(Space16).AlignItems(ui.Center).Children(func() {
				automationRadioButton(c, "custom-ends-never",
					message(c, "automations.customRepeat.neverEnds", nil), !f.CustomEnds, body, func() {
						f.CustomEnds = false
						f.EndOpen = false
					})
				automationRadioButton(c, "custom-ends-date",
					message(c, "automations.customRepeat.endsOption", nil), f.CustomEnds, body, func() {
						f.CustomEnds = true
					})
			})
			automationEndDatePicker(c, f, body)
		})

		// Footer.
		ui.Row(c).FillWidth().Gap(Space12).Justify(ui.End).Children(func() {
			if automationSecondaryButton(c, "custom-repeat-cancel",
				message(c, "common.cancel", nil), false, nil).Clicked() {
				f.CustomOpen = false
				f.EndOpen = false
			}
			valid := validCustomInterval(f.CustomInterval)
			if f.CustomEnds && localDateEndTimestamp(f.CustomEndDate) == nil {
				valid = false
			}
			confirm := automationPrimaryButton(c, "custom-repeat-confirm",
				message(c, "common.confirm", nil), !valid)
			if confirm.Clicked() && valid {
				applyCustomRepeat(f)
			}
		})
	})
	panel.Width(automationDialogWidth).Label(title).Padding(Space20)
	if dismissed {
		f.CustomOpen = false
		f.EndOpen = false
	}
}

func validCustomInterval(value string) bool {
	if value == "" {
		return false
	}
	number := 0
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
		number = number*10 + int(r-'0')
		if number > 200 {
			return false
		}
	}
	return number >= 1
}

func intervalNumber(value string) int {
	number := 0
	for _, r := range value {
		if r < '0' || r > '9' {
			return 0
		}
		number = number*10 + int(r-'0')
	}
	return number
}

// designlint:allow raw-color: 黑 α 透明重置效果层，非调色板 token；2026-12-23 确认
func intervalField(c *ui.Context, f *AutomationForm, label string, body float32) ui.Element {
	t := c.Theme()
	row := ui.Row(c).Grow(1).Height(automationControlHeight).Radius(8).
		BorderWidth(1).BorderColor(t.Border).Background(InputSurface(t)).Clip()
	if !validCustomInterval(f.CustomInterval) {
		row.BorderColor(t.Danger)
	}
	row.Children(func() {
		ui.TextInputBase(c.Key("automation-custom-interval"), &f.CustomInterval).
			Height(automationControlHeight).Grow(1).BorderWidth(0).Padding(0, 12).
			Background(ui.RGBA(0, 0, 0, 0)).FontSize(body).TextColor(t.Text).Label(label)
		ui.Column(c).Width(32).Height(automationControlHeight).
			BorderWidth(0, 0, 0, 1).BorderColor(t.Border).Children(func() {
			current := intervalNumber(f.CustomInterval)
			up := ui.ButtonBase(c.Key("custom-interval-up")).Grow(1).Width(31).Center().
				Disabled(current >= 200).Label("+1")
			up.BorderWidth(0, 0, 1, 0).BorderColor(t.Border)
			if up.Hovered() {
				up.Background(t.SurfaceHover)
			}
			up.Children(func() { ui.Icon(c, icons.ChevronUp).FontSize(12).TextColor(TextSubtle(t)) })
			if up.Clicked() && current < 200 {
				f.CustomInterval = itoa(current + 1)
			}
			down := ui.ButtonBase(c.Key("custom-interval-down")).Grow(1).Width(31).Center().
				Disabled(f.CustomInterval == "" || current <= 0).Label("-1")
			if down.Hovered() {
				down.Background(t.SurfaceHover)
			}
			down.Children(func() { ui.Icon(c, icons.ChevronDown).FontSize(12).TextColor(TextSubtle(t)) })
			if down.Clicked() && f.CustomInterval != "" && current > 0 {
				f.CustomInterval = itoa(current - 1)
			}
		})
	})
	return row
}

func unitPicker(c *ui.Context, f *AutomationForm, label string, body float32) {
	t := c.Theme()
	trigger := ui.ButtonBase(c.Key("automation-custom-unit")).Grow(1).Height(automationControlHeight).
		Radius(8).BorderWidth(1).BorderColor(t.Border).Background(InputSurface(t)).
		Padding(0, 12).AlignItems(ui.Center).Justify(ui.SpaceBetween).
		Label(message(c, "automations.customRepeat.frequency", nil))
	if trigger.Hovered() {
		trigger.Background(t.SurfaceHover)
	}
	trigger.Children(func() {
		ui.Text(c, automationCustomUnitLabel(c, f.CustomUnit)).FontSize(body).TextColor(t.Text).SingleLine()
		ui.Icon(c, icons.ChevronDown).FontSize(14).TextColor(TextSubtle(t))
	})
	trigger.PopoverMenuButton(func(m *ui.Menu) {
		for _, unit := range []string{"minute", "hourly", "daily", "weekly", "monthly", "yearly"} {
			unit := unit
			itemLabel := message(c, "automations.customRepeat.unit."+mapUnitKey(unit), nil)
			if m.Item(itemLabel).ID("custom-unit-" + unit).Checked(unit == f.CustomUnit).Chosen() {
				f.CustomUnit = unit
				if unit == "yearly" {
					f.CustomMonthDays = []int{time.Now().Day()}
				}
			}
		}
	}, automationMenuButtonOptions(t, 160))
}

func mapUnitKey(unit string) string {
	switch unit {
	case "minute":
		return "minute"
	case "hourly":
		return "hour"
	case "daily":
		return "day"
	case "weekly":
		return "week"
	case "monthly":
		return "month"
	default:
		return "year"
	}
}

func weekdayToggleButton(c *ui.Context, key, label string, active bool, body float32) ui.Element {
	t := c.Theme()
	button := ui.ButtonBase(c.Key(key)).Height(36).Grow(1).Radius(6).BorderWidth(1).
		AlignItems(ui.Center).Justify(ui.Center).Label(label).AccessSelected(active)
	if active {
		button.Background(t.Accent).BorderColor(t.Accent)
	} else {
		button.Background(InputSurface(t)).BorderColor(t.Border)
		if button.Hovered() {
			button.Background(t.SurfaceHover)
		}
	}
	button.Children(func() {
		color := t.Text
		if active {
			color = t.AccentText
		}
		ui.Text(c, label).FontSize(body).TextColor(color).SingleLine()
	})
	return button
}

func monthlyModePicker(c *ui.Context, f *AutomationForm, body float32) {
	t := c.Theme()
	labelKey := "automations.customRepeat.byDate"
	if f.CustomMonthly == "weekday" {
		labelKey = "automations.customRepeat.byWeekday"
	}
	trigger := ui.ButtonBase(c.Key("custom-monthly-mode")).Width(128).Height(automationControlHeight).
		Radius(8).BorderWidth(1).BorderColor(t.Border).Background(InputSurface(t)).
		Padding(0, 12).AlignItems(ui.Center).Justify(ui.SpaceBetween).
		Label(message(c, "automations.customRepeat.rule", nil))
	if trigger.Hovered() {
		trigger.Background(t.SurfaceHover)
	}
	trigger.Children(func() {
		ui.Text(c, message(c, labelKey, nil)).FontSize(body).TextColor(t.Text).SingleLine()
		ui.Icon(c, icons.ChevronDown).FontSize(14).TextColor(TextSubtle(t))
	})
	trigger.PopoverMenuButton(func(m *ui.Menu) {
		if m.Item(message(c, "automations.customRepeat.byDate", nil)).ID("monthly-mode-date").
			Checked(f.CustomMonthly == "date").Chosen() {
			f.CustomMonthly = "date"
		}
		if m.Item(message(c, "automations.customRepeat.byWeekday", nil)).ID("monthly-mode-weekday").
			Checked(f.CustomMonthly == "weekday").Chosen() {
			f.CustomMonthly = "weekday"
		}
	}, automationMenuButtonOptions(t, 140))
}

func automationRadioButton(c *ui.Context, key, label string, selected bool, body float32, onSelect func()) {
	t := c.Theme()
	button := ui.ButtonBase(c.Key(key)).Height(36).Radius(8).Padding(4, 8).
		AlignItems(ui.Center).Gap(Space8).Label(label).AccessSelected(selected)
	if button.Hovered() {
		button.Background(t.SurfaceHover)
	}
	button.Children(func() {
		circle := ui.Box(c).Width(16).Height(16).Radius(8).BorderWidth(1.33).BorderColor(t.Border).Center()
		if selected {
			circle.BorderColor(t.Accent).Background(t.Accent)
		}
		circle.Children(func() {
			if selected {
				ui.Box(c).Width(6).Height(6).Radius(3).Background(t.AccentText)
			}
		})
		ui.Text(c, label).FontSize(body).TextColor(t.Text).SingleLine()
	})
	if button.Clicked() {
		onSelect()
	}
}

func automationEndDatePicker(c *ui.Context, f *AutomationForm, body float32) {
	t := c.Theme()
	scale := automationDensityScale(c)
	selected := parseDateInputValue(f.CustomEndDate)
	text := f.CustomEndDate
	if selected != nil {
		text = time.Date(selected.Year(), selected.Month(), selected.Day(), 0, 0, 0, 0, time.Local).
			Format("2006/01/02")
	}
	button := ui.ButtonBase(c.Key("custom-end-date")).Width(135).Height(36).Radius(8).
		BorderWidth(1).BorderColor(t.Border).Background(InputSurface(t)).
		Padding(0, 12).AlignItems(ui.Center).Justify(ui.Center).Gap(Space6).
		Disabled(!f.CustomEnds).Label(message(c, "automations.customRepeat.ends", nil))
	if !f.CustomEnds {
		button.Opacity(0.4)
	} else if button.Hovered() {
		button.Background(t.SurfaceHover)
	}
	button.Children(func() {
		ui.Icon(c, icons.CalendarClock).FontSize(20).TextColor(TextSubtle(t))
		ui.Text(c, text).FontSize(body).TextColor(t.Text).SingleLine()
	})
	if button.Clicked() && f.CustomEnds {
		f.EndOpen = !f.EndOpen
		if f.EndOpen && selected != nil {
			f.EndYear = selected.Year()
			f.EndMonth = int(selected.Month())
		}
	}
	if !f.CustomEnds || !f.EndOpen {
		return
	}
	// Calendar panel: 7 columns of 32-DIP cells with 4-DIP gaps.
	panel := ui.Column(c.Key("custom-end-calendar")).Width(288).Padding(12).Gap(Space8).
		BorderWidth(1).BorderColor(t.Border).Radius(8).Background(InputSurface(t))
	panel.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			label := message(c, "automations.customRepeat.monthLabel", map[string]any{
				"year": itoa(f.EndYear), "month": itoa(f.EndMonth),
			})
			ui.Text(c, label).FontSize(12 * scale).TextColor(t.Text)
			ui.Row(c).Gap(Space4).Children(func() {
				prevLabel := message(c, "automations.customRepeat.previousMonth", nil)
				prev := ui.ButtonBase(c.Key("custom-end-prev")).Width(28).Height(28).Radius(6).Center().Label(prevLabel)
				if prev.Hovered() {
					prev.Background(t.SurfaceHover)
				}
				prev.Children(func() { ui.Icon(c, icons.ChevronLeft).FontSize(16).TextColor(t.Text) })
				if prev.Clicked() {
					f.EndMonth--
					if f.EndMonth < 1 {
						f.EndMonth = 12
						f.EndYear--
					}
				}
				nextLabel := message(c, "automations.customRepeat.nextMonth", nil)
				next := ui.ButtonBase(c.Key("custom-end-next")).Width(28).Height(28).Radius(6).Center().Label(nextLabel)
				if next.Hovered() {
					next.Background(t.SurfaceHover)
				}
				next.Children(func() { ui.Icon(c, icons.ChevronRight).FontSize(16).TextColor(t.Text) })
				if next.Clicked() {
					f.EndMonth++
					if f.EndMonth > 12 {
						f.EndMonth = 1
						f.EndYear++
					}
				}
			})
		})
		ui.Row(c).FillWidth().Gap(Space4).Children(func() {
			for day := 0; day < 7; day++ {
				ui.Box(c).Width(32).Height(32).Center().Children(func() {
					ui.Text(c, message(c, "automations.weekday."+itoa(day), nil)).
						FontSize(12 * scale).TextColor(TextSubtle(t))
				})
			}
		})
		first := time.Date(f.EndYear, time.Month(f.EndMonth), 1, 0, 0, 0, 0, time.Local)
		days := time.Date(f.EndYear, time.Month(f.EndMonth)+1, 0, 0, 0, 0, 0, time.Local).Day()
		todayValue := toDateInputValue(nil)
		minDate := todayValue
		cellIndex := int(first.Weekday())
		var row []int
		flush := func() {
			ui.Row(c).FillWidth().Gap(Space4).Children(func() {
				for _, day := range row {
					if day == 0 {
						ui.Box(c).Width(32).Height(32)
						continue
					}
					dateValue := f.EndYear
					_ = dateValue
					value := formatDateParts(f.EndYear, f.EndMonth, day)
					isSelected := value == f.CustomEndDate
					unavailable := value < minDate
					dayButton := ui.ButtonBase(c.Key("custom-end-day-" + value)).Width(32).Height(32).
						Radius(8).Center().Label(itoa(day)).Disabled(unavailable).AccessSelected(isSelected)
					if isSelected {
						dayButton.Background(t.Accent)
					} else if dayButton.Hovered() && !unavailable {
						dayButton.Background(t.SurfaceHover)
					}
					if unavailable {
						dayButton.Opacity(0.35)
					}
					dayButton.Children(func() {
						color := t.Text
						if isSelected {
							color = t.AccentText
						}
						ui.Text(c, itoa(day)).FontSize(body).TextColor(color).SingleLine()
					})
					if dayButton.Clicked() && !unavailable {
						f.CustomEndDate = value
						f.EndOpen = false
					}
				}
			})
		}
		for day := 1; day <= days; day++ {
			if cellIndex == 0 && len(row) > 0 {
				flush()
				row = nil
			}
			for len(row) < cellIndex {
				row = append(row, 0)
			}
			row = append(row, day)
			// Re-derive the column from the cumulative count.
			cellIndex = len(row) % 7
			if len(row) == 7 {
				flush()
				row = nil
				cellIndex = 0
			}
		}
		if len(row) > 0 {
			for len(row) < 7 {
				row = append(row, 0)
			}
			flush()
		}
	})
}

func applyCustomRepeat(f *AutomationForm) {
	interval := intervalNumber(f.CustomInterval)
	if interval < 1 {
		interval = 1
	}
	weekdays := append([]int(nil), f.CustomWeekdays...)
	if len(weekdays) == 0 {
		weekdays = []int{1}
	}
	monthDays := append([]int(nil), f.CustomMonthDays...)
	if len(monthDays) == 0 {
		monthDays = []int{1}
	}
	if f.CustomUnit == "monthly" && f.CustomMonthly == "weekday" {
		weekdays = []int{weekdays[0]}
	}
	if f.CustomUnit == "yearly" {
		monthDays = []int{monthDays[0]}
	}
	f.Builder.Frequency = "custom"
	f.Builder.CustomInterval = interval
	f.Builder.CustomUnit = f.CustomUnit
	f.Builder.CustomWeekdays = weekdays
	f.Builder.CustomMonthDays = monthDays
	f.Builder.CustomMonthlyMode = f.CustomMonthly
	f.Builder.CustomMonth = f.CustomMonth
	if f.CustomEnds {
		f.EndAt = localDateEndTimestamp(f.CustomEndDate)
	} else {
		f.EndAt = nil
	}
	f.Removed = false
	f.ScheduleDirty = true
	delete(f.Validation, "schedule")
	f.CustomOpen = false
	f.EndOpen = false
}

func toDateInputValue(timestamp *int64) string {
	var date time.Time
	if timestamp != nil && *timestamp > 0 {
		date = time.UnixMilli(*timestamp)
	} else {
		date = time.Now().Add(24 * time.Hour)
	}
	return formatDateParts(date.Year(), int(date.Month()), date.Day())
}

func formatDateParts(year, month, day int) string {
	return itoa(year) + "-" + pad2(month) + "-" + pad2(day)
}

func parseDateInputValue(value string) *time.Time {
	parts := strings.Split(strings.TrimSpace(value), "-")
	if len(parts) != 3 {
		return nil
	}
	year, month, day := 0, 0, 0
	for _, r := range parts[0] {
		if r < '0' || r > '9' {
			return nil
		}
		year = year*10 + int(r-'0')
	}
	if len(parts[1]) != 2 || len(parts[2]) != 2 {
		return nil
	}
	month = intervalNumber(parts[1])
	day = intervalNumber(parts[2])
	if month < 1 || month > 12 || day < 1 || day > 31 {
		return nil
	}
	date := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.Local)
	if date.Year() != year || int(date.Month()) != month || date.Day() != day {
		return nil
	}
	return &date
}

func localDateEndTimestamp(value string) *int64 {
	date := parseDateInputValue(value)
	if date == nil {
		return nil
	}
	end := time.Date(date.Year(), date.Month(), date.Day(), 23, 59, 59, 999_000_000, time.Local).UnixMilli()
	return &end
}
