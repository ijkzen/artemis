package clientui

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// automationListPage renders the scheduled-task list: header, actions,
// status filter, cards, and the empty or loading states.
func automationListPage(c *ui.Context, ctrl *AutomationsController, snap automationListSnapshot, o AutomationsPageOptions) {
	t := c.Theme()
	if !snap.loaded && !snap.loading && !snap.refreshing && snap.loadErr == "" {
		ctrl.Refresh()
	}
	scale := automationDensityScale(c)
	body := automationBodyFont(c, o.Density)
	titleFont := automationTitleFont(c, o.Density)

	if o.ShowListBack {
		back := ui.ButtonBase(c.Key("automations-list-back")).Height(44).Radius(8).
			Padding(4, 8).AlignItems(ui.Center).Gap(8).
			Label(o.BackLabel)
		back.Children(func() {
			ui.Icon(c, icons.ArrowLeft).FontSize(18).TextColor(t.Text)
			ui.Text(c, o.BackLabel).FontSize(body).TextColor(t.Text).SingleLine()
		})
		if back.Clicked() && ctrl.onClose != nil {
			ctrl.mu.Lock()
			onClose := ctrl.onClose
			ctrl.mu.Unlock()
			onClose()
		}
	}

	// Header: 30-DIP title and one muted description line, 12 apart.
	ui.Column(c.Key("automations-header")).FillWidth().Gap(Space12).Children(func() {
		ui.Text(c, message(c, "automations.list.title", nil)).FontSize(titleFont).
			TextColor(t.Text).Role(ui.RoleHeading).Level(2).SingleLine()
		ui.Text(c, message(c, "automations.description.populated", nil)).
			FontSize(body).TextColor(TextSubtle(t))
	})

	// Top-right actions row, 32 below the header.
	ui.Row(c.Key("automations-actions")).FillWidth().Padding(Space32, 0, 0, 0).
		Justify(ui.End).AlignItems(ui.Center).Gap(Space12).Children(func() {
		refreshLabel := message(c, "automations.refresh", nil)
		if snap.refreshing {
			refreshLabel = message(c, "automations.refreshing", nil)
		}
		refresh := automationIconButton(c, "automations-refresh", refreshLabel, icons.RefreshCw, snap.refreshing)
		if refresh.Clicked() {
			ctrl.Refresh()
		}
		Tooltip(c, refresh, refreshLabel)
		addLabel := message(c, "automations.createManually", nil)
		add := automationPrimaryButton(c, "automations-add", addLabel, false)
		if add.Clicked() {
			ctrl.OpenCreate(o.DefaultWorkspace, message(c, "automations.edit.titlePlaceholder", nil))
		}
	})

	if snap.notice != "" {
		automationNotice(c, snap.notice, snap.noticeErr)
	}
	if snap.loadErr != "" {
		automationNotice(c, snap.loadErr, true)
	}

	// Status filters only show once the task list has entries.
	hasTasks := len(snap.automations) > 0
	if hasTasks {
		ui.Row(c.Key("automations-filters")).FillWidth().Padding(Space12, 0, 0, 0).
			Gap(Space6).AlignItems(ui.Center).Wrap().Children(func() {
			for _, key := range AutomationStatusFilters {
				key := key
				active := snap.statusFilter == key
				pill := ui.ButtonBase(c.Key("automations-filter-"+key)).Height(24).Radius(12).
					Padding(2, 10).AlignItems(ui.Center).Label(message(c, "automations.statusFilter."+key, nil)).
					AccessSelected(active)
				if active {
					pill.Background(t.SurfacePressed)
				} else if pill.Pressed() {
					pill.Background(t.SurfacePressed)
				} else if pill.Hovered() {
					pill.Background(t.SurfaceHover)
				}
				pill.Children(func() {
					textColor := TextSubtle(t)
					if active {
						textColor = t.Text
					}
					ui.Text(c, message(c, "automations.statusFilter."+key, nil)).
						FontSize(12 * scale).TextColor(textColor).SingleLine()
				})
				if pill.Clicked() {
					selected := key
					ctrl.mu.Lock()
					ctrl.statusFilter = selected
					ctrl.mu.Unlock()
				}
			}
		})
	}

	// Body starts 20 below the filter/actions when tasks exist, 32 from the
	// header when empty.
	topGap := float32(Space32)
	if hasTasks {
		topGap = 20
	}
	ui.Column(c.Key("automations-body")).FillWidth().Padding(topGap, 0, 0, 0).Children(func() {
		switch {
		case snap.loading && len(snap.automations) == 0:
			loading := ui.Row(c.Key("automations-loading")).FillWidth().Height(160).
				Center().Children(func() {
				ui.Spinner(c).Label(message(c, "automations.loading", nil))
			})
			_ = loading
		case !hasTasks && snap.loadErr == "":
			ui.Column(c.Key("automations-empty")).FillWidth().Height(automationEmptyHeight).
				AlignItems(ui.Center).Justify(ui.Center).Padding(Space16, 0).
				BorderWidth(1).BorderColor(t.Border).Radius(16).Background(t.Background).
				Children(func() {
					ui.Column(c).AlignItems(ui.Center).Gap(Space12).Padding(Space8, 0, 0, 0).Children(func() {
						ui.Text(c, message(c, "automations.empty.title", nil)).FontSize(body).
							TextColor(TextSubtle(t)).SingleLine()
						ui.Text(c, message(c, "automations.empty.description", nil)).FontSize(body).
							TextColor(TextSubtle(t))
					})
				})
		case hasTasks:
			filtered := filterAutomations(snap.automations, snap.statusFilter)
			if len(filtered) == 0 {
				ui.Row(c.Key("automations-filter-empty")).FillWidth().Padding(Space12, Space12).
					Radius(10).BorderWidth(1).BorderColor(t.Border).Children(func() {
					ui.Text(c, message(c, "automations.statusFilter.empty", nil)).
						FontSize(body).TextColor(TextSubtle(t))
				})
				return
			}
			innerWidth := o.Width - 2*automationPageInsetX
			if o.Density == DensityComfortable {
				innerWidth = o.Width - 2*automationPageInsetXSmall
			}
			if innerWidth <= 0 {
				innerWidth, _ = c.Size()
				if o.Density == DensityComfortable {
					innerWidth -= 2 * automationPageInsetXSmall
				} else {
					innerWidth -= 2 * automationPageInsetX
				}
			}
			if innerWidth > automationPageMaxWidth {
				innerWidth = automationPageMaxWidth
			}
			twoColumns := innerWidth >= 640
			cardWidth := innerWidth
			if twoColumns {
				cardWidth = (innerWidth - automationCardGap) / 2
			}
			if len(filtered) > 8 {
				maxH := automationCardGridMaxH
				if !twoColumns {
					maxH = automationCardGridMaxHSlim
				}
				ui.Scroll(c.Key("automations-grid-scroll")).FillWidth().MaxHeight(maxH).
					Children(func() {
						automationGridRows(c, ctrl, filtered, twoColumns, cardWidth, o.Density)
					})
			} else {
				automationGridRows(c, ctrl, filtered, twoColumns, cardWidth, o.Density)
			}
		}
	})
}

func automationGridRows(c *ui.Context, ctrl *AutomationsController, tasks []clientcore.Automation, twoColumns bool, cardWidth float32, density Density) {
	grid := ui.Column(c.Key("automations-grid")).FillWidth().Gap(automationCardGap)
	grid.Children(func() {
		for i := 0; i < len(tasks); {
			if !twoColumns {
				automationCard(c, ctrl, tasks[i], cardWidth, density)
				i++
				continue
			}
			end := i + 2
			if end > len(tasks) {
				end = len(tasks)
			}
			ui.Row(c).FillWidth().Gap(automationCardGap).Children(func() {
				for _, task := range tasks[i:end] {
					automationCard(c, ctrl, task, cardWidth, density)
				}
			})
			i = end
		}
	})
}

func filterAutomations(tasks []clientcore.Automation, filter string) []clientcore.Automation {
	if filter == "" || filter == "all" {
		return tasks
	}
	out := make([]clientcore.Automation, 0, len(tasks))
	for _, task := range tasks {
		lifecycle := automationLifecycle(task)
		failed := AutomationHasFailure(lifecycle, automationDispatch(task), automationLastError(task))
		kind := "inProgress"
		if failed {
			kind = "failed"
		} else if AutomationStatus(lifecycle, task.Enabled) == "completed" {
			kind = "completed"
		}
		if kind == filter {
			out = append(out, task)
		}
	}
	return out
}

func automationCard(c *ui.Context, ctrl *AutomationsController, task clientcore.Automation, width float32, density Density) {
	t := c.Theme()
	scale := automationDensityScale(c)
	body := automationBodyFont(c, density)
	id := automationID(task)
	lifecycle := automationLifecycle(task)
	dispatch := automationDispatch(task)
	lastError := automationLastError(task)
	status := AutomationStatus(lifecycle, task.Enabled)
	hasFailure := AutomationHasFailure(lifecycle, dispatch, lastError)
	busy := ctrl.Busy(id)

	card := ui.ButtonBase(c.Key("automation-card-" + id)).Width(width).Height(automationCardHeight).
		Radius(automationCardRadius).Padding(automationCardPadding).
		BorderWidth(1).BorderColor(t.Border).Background(t.Background).
		AlignItems(ui.Start).Justify(ui.Start).Label(task.Title)
	if status == "completed" {
		card.Opacity(0.6)
	} else if card.Hovered() {
		card.Background(t.SurfaceHover)
	}
	card.Children(func() {
		ui.Column(c).FillWidth().FillHeight().Justify(ui.SpaceBetween).Children(func() {
			// Top group: title row and prompt summary, 12 apart.
			ui.Column(c).FillWidth().Gap(Space12).Children(func() {
				// Header: title + overflow menu, 24 high.
				ui.Row(c).FillWidth().Height(24).AlignItems(ui.Center).Gap(Space8).Children(func() {
					title := ui.Text(c, task.Title).FontSize(body).TextColor(t.Text).
						SingleLine().Grow(1).TruncateMiddle()
					_ = title
					if busy {
						ui.Spinner(c).Label(message(c, "common.loading", nil))
					}
					menuLabel := message(c, "automations.moreActions", nil)
					menuButton := ui.ButtonBase(c.Key("automation-card-menu-" + id)).
						Width(24).Height(24).Radius(6).Center().Label(menuLabel).Disabled(busy)
					if menuButton.Hovered() {
						menuButton.Background(t.SurfaceHover)
					}
					menuButton.Children(func() {
						ui.Icon(c, icons.Ellipsis).FontSize(16).TextColor(TextSubtle(t))
					})
					menuButton.PopoverMenuButton(func(m *ui.Menu) {
						if m.Item(message(c, "automations.runNow", nil)).Icon(icons.MenuPlay()).
							ID("run-now-" + id).Disabled(busy).Chosen() {
							ctrl.RunNow(task)
						}
						if AutomationCanRestart(lifecycle) {
							if m.Item(message(c, "automations.restart", nil)).Icon(icons.MenuRotateCcw()).
								ID("restart-" + id).Disabled(busy).Chosen() {
								ctrl.Restart(task)
							}
						}
						if AutomationCanToggle(lifecycle) {
							label := message(c, "automations.pause", nil)
							icon := icons.CircleStop
							if !task.Enabled {
								label = message(c, "automations.resume", nil)
								icon = icons.CirclePlay
							}
							if m.Item(label).Icon(menuIconFor(icon)).ID("toggle-" + id).Disabled(busy).Chosen() {
								ctrl.Toggle(task)
							}
						}
						if m.Item(message(c, "automations.form.editTitle", nil)).Icon(icons.MenuPencil()).
							ID("edit-" + id).Disabled(busy).Chosen() {
							ctrl.OpenEdit(task)
						}
						m.Separator()
						if m.Item(message(c, "automations.delete", nil)).Icon(icons.MenuTrash()).
							ID("delete-" + id).Disabled(busy).Danger().Chosen() {
							ctrl.RequestDelete(task)
						}
					}, automationMenuButtonOptions(t, 190))
				})
				// Prompt summary: two lines.
				ui.Text(c, trimmedPrompt(task.Prompt)).FontSize(body).TextColor(TextSubtle(t)).
					MaxLines(2).Height(36 * scale / 1).Grow(0)
			})
			// Bottom row: status, schedule badge, run count; pushed to the
			// card's bottom padding without squeezing the card's content.
			ui.Row(c).FillWidth().Height(24).AlignItems(ui.Center).Gap(Space8).Children(func() {
				ui.Row(c).Grow(1).Clip().AlignItems(ui.Center).Gap(Space8).Children(func() {
					scheduleText := DescribeAutomationCardSchedule(c, task.CronExpr, automationRuleOf(task),
						task.Recurring, optOrZero(task.MaxRuns))
					now := clientcore.AutomationNow()
					nextText := AutomationNextRunText(c, automationNextRun(task), now)
					scheduleCardText := scheduleText
					if status == "active" && !hasFailure && nextText != "" {
						scheduleCardText = scheduleText + " · " + message(c, "automations.nextRun",
							map[string]any{"when": nextText})
					}
					if hasFailure {
						automationStatusLabel(c, "failed", message(c, "automations.lifecycle.failed", nil),
							icons.TriangleAlert, t.Danger, false)
						automationScheduleBadge(c, scheduleCardText, icons.Clock, true)
					} else {
						switch status {
						case "active":
							automationScheduleBadge(c, scheduleCardText, icons.Clock, false)
						case "paused":
							automationStatusLabel(c, "paused", message(c, "automations.lifecycle.paused", nil),
								icons.CircleStop, TextSubtle(t), false)
							automationScheduleBadge(c, scheduleCardText, icons.Clock, true)
						case "completed":
							automationStatusLabel(c, "completed", message(c, "automations.lifecycle.completed", nil),
								icons.CheckCircle, TextSubtle(t), false)
							automationScheduleBadge(c, scheduleCardText, icons.Clock, true)
						}
					}
				})
				runCount := message(c, "automations.runCount",
					map[string]any{"count": itoa64(automationRunCount(task))})
				runBadge := ui.Row(c).Height(22).Radius(6).Padding(2, 6).
					AlignItems(ui.Center).Background(t.Surface).Children(func() {
					ui.Text(c, runCount).FontSize(body).TextColor(TextSubtle(t)).SingleLine()
				})
				if hasFailure || status == "paused" {
					runBadge.Opacity(0.4)
				}
			})
		})
	})
	if card.Clicked() {
		ctrl.OpenEdit(task)
	}
}

func optOrZero(opt interface{ Get() (int64, bool) }) int64 {
	if value, ok := opt.Get(); ok {
		return value
	}
	return 0
}

func automationStatusLabel(c *ui.Context, kind, label string, icon *ui.SVG, color ui.Color, dim bool) {
	t := c.Theme()
	row := ui.Row(c.Key("automation-status-" + kind)).Height(24).AlignItems(ui.Center).Gap(Space4).
		Children(func() {
			ui.Box(c).Width(20).Height(20).Center().Children(func() {
				ui.Icon(c, icon).FontSize(16).TextColor(color)
			})
			text := ui.Text(c, label).FontSize(automationBodyFont(c, DensityCompact)).TextColor(color).SingleLine()
			if dim {
				text.Opacity(0.4)
			}
		})
	if dim {
		row.Opacity(0.4)
	}
	_ = t
}

func automationScheduleBadge(c *ui.Context, text string, icon *ui.SVG, dim bool) {
	t := c.Theme()
	badge := ui.Row(c.Key("automation-schedule")).Height(24).Radius(8).Padding(2, 8, 2, 4).
		Gap(Space2).AlignItems(ui.Center).Background(t.Success.Alpha(0.1)).Children(func() {
		ui.Box(c).Width(20).Height(20).Center().Children(func() {
			ui.Icon(c, icon).FontSize(16).TextColor(t.Success)
		})
		ui.Text(c, strings.TrimSpace(text)).FontSize(automationBodyFont(c, DensityCompact)).
			TextColor(t.Success).SingleLine()
	})
	if dim {
		badge.Opacity(0.4)
	}
}

func automationNotice(c *ui.Context, text string, isError bool) {
	t := c.Theme()
	color := t.Text
	role := ui.RoleStatus
	if isError {
		color = t.Danger
		role = ui.RoleAlert
	}
	ui.Row(c.Key("automations-notice")).FillWidth().Padding(Space12, 0, 0, 0).Children(func() {
		ui.Text(c, text).FontSize(13 * automationDensityScale(c)).TextColor(color).
			Role(role).Label(text)
	})
}
