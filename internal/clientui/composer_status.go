package clientui

import (
	"fmt"
	"sort"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The composer's status row: capsules above the composer card, shared by the
// desktop and mobile shells. The todo capsule opens the authoritative list;
// the activity capsule aggregates background shell jobs and subagent child
// sessions. Both follow the reference's ConversationStatusPanel geometry: a
// 32-high pill no wider than 256, padded 8 left and 10 right around a 16px
// icon slot, opening a 320-wide detail panel padded 8.
const (
	StatusCapsuleHeight    float32 = 32  // h-8
	StatusCapsuleMaxWidth  float32 = 256 // max-w-64
	StatusPopoverWidth     float32 = 320 // w-80
	StatusPopoverMaxHeight float32 = 360
	StatusRowGap           float32 = Space8
	StatusRowGapNarrow     float32 = Space4
	statusRowNarrowWidth   float32 = 640
)

// ComposerStatusRow wraps the capsules in the left-aligned row that rides
// above the composer card, with no extra horizontal inset so the first
// capsule's left edge meets the composer card's left edge on both shells.
func ComposerStatusRow(c *ui.Context, children func()) ui.Element {
	width, _ := c.Size()
	gap := StatusRowGap
	if width > 0 && width < statusRowNarrowWidth {
		gap = StatusRowGapNarrow
	}
	row := ui.Row(c).Justify(ui.Start).Gap(gap).PaddingBottom(Space16).Wrap()
	row.Children(children)
	return row
}

// statusCapsule builds one pill-and-popover trigger button with the shared
// resting, hover, and open visual states.
// designlint:allow raw-color: 黑 α 胶囊底色效果层，非调色板 token；2026-12-23 确认
func statusCapsule(c *ui.Context, key, aria string, open bool, onOpen func(), content func()) ui.Element {
	t := c.Theme()
	capsule := ui.ButtonBase(c.Key(key)).Label(aria).
		MinHeight(StatusCapsuleHeight).Radius(16).
		MaxWidth(StatusCapsuleMaxWidth*textScale(c)).
		Padding(0, Space10, 0, Space8). // pl-2 pr-2.5
		Background(InputSurface(t)).BorderWidth(0.5).BorderColor(t.Border)
	if !t.Dark {
		// The reference's shadow-composer-soft, empty in the dark theme.
		capsule.Shadow(0, 1, 3, 0, ui.RGBA(0, 0, 0, 0.04)).
			Shadow(0, 6, 18, 0, ui.RGBA(0, 0, 0, 0.04))
	}
	if open || capsule.Hovered() {
		// Hover and open step the fill to bg-input/50 and the hairline to
		// border-hover (button.tsx:34).
		capsule.Background(InputSurface(t).Alpha(0.5)).BorderColor(InputBorderHover(t))
	}
	capsule.Children(content)
	if capsule.Clicked() && onOpen != nil {
		onOpen()
	}
	return capsule
}

// TodoCapsuleState names the todo capsule's state, the reference's
// derivation: any in-progress item runs, all completed items complete,
// anything else pends. An empty list never reaches a capsule.
func TodoCapsuleState(todos []clientcore.TodoItem) string {
	done, running := 0, false
	for _, item := range todos {
		switch string(item.Status) {
		case "completed":
			done++
		case "in_progress":
			running = true
		}
	}
	switch {
	case len(todos) == 0:
		return "pending"
	case running:
		return "inProgress"
	case done == len(todos):
		return "completed"
	default:
		return "pending"
	}
}

// TodoCapsuleCounts pairs the completed count with the list's length.
func TodoCapsuleCounts(todos []clientcore.TodoItem) (done, total int) {
	for _, item := range todos {
		if string(item.Status) == "completed" {
			done++
		}
	}
	return done, len(todos)
}

// TodoCapsuleOptions configures the todo capsule.
type TodoCapsuleOptions struct {
	Todos    []clientcore.TodoItem
	Open     bool
	OnToggle func()
}

// TodoCapsule builds the todo capsule. An empty list renders nothing.
func TodoCapsule(c *ui.Context, o TodoCapsuleOptions) (ui.Element, bool) {
	if len(o.Todos) == 0 {
		return ui.Element{}, false
	}
	t := c.Theme()
	font := 14 * textScale(c)
	small := 12 * textScale(c)
	state := TodoCapsuleState(o.Todos)
	done, total := TodoCapsuleCounts(o.Todos)
	label := msg(c, "composer.todo."+state, nil)
	count := fmt.Sprintf("%d/%d", done, total)
	aria := msg(c, "composer.todo", map[string]any{"state": label})
	capsule := statusCapsule(c, "todo-capsule", aria, o.Open, o.OnToggle, func() {
		ui.Row(c).Gap(Space6).AlignItems(ui.Center).Children(func() {
			if state == "completed" {
				ui.Icon(c, icons.CheckCircle).FontSize(16).TextColor(t.Success)
			} else {
				ui.Icon(c, icons.ListChecks).FontSize(16).TextColor(t.Text)
			}
			ui.Text(c, label).FontSize(font).SingleLine().TextColor(t.Text)
			ui.Text(c, count).FontSize(small).SingleLine().Shrink(0).TextColor(t.TextMuted)
		})
	})
	return capsule, true
}

// TodoPopoverOptions configures the todo capsule's detail panel.
type TodoPopoverOptions struct {
	Todos        []clientcore.TodoItem
	RevealActive bool
	OnDismiss    func()
}

// TodoPopoverOverlay floats the authoritative todo list above the capsule.
func TodoPopoverOverlay(c *ui.Context, capsule ui.Element, o TodoPopoverOptions) {
	ui.Overlay(c, func() {
		panel := statusPopoverPanel(c, "todo-popover", capsule, o.OnDismiss)
		panel.Children(func() {
			TodoListRows(c, o.Todos, o.RevealActive)
		})
	})
}

// TodoListRows renders the todo items, one row per item, in a scroll capped
// at StatusPopoverMaxHeight. The desktop's anchored popover and the mobile
// shell's bottom sheet share the rows.
func TodoListRows(c *ui.Context, todos []clientcore.TodoItem, reveal bool) {
	t := c.Theme()
	ui.Column(c).Children(func() {
		list := ui.Scroll(c).MaxHeight(StatusPopoverMaxHeight * textScale(c))
		list.Children(func() {
			for _, item := range todos {
				todoPopoverRow(c, t, item, reveal)
			}
		})
	})
}

// statusPopoverPanel builds the shared floating status detail panel above
// its capsule.
// designlint:allow raw-color: 黑 α 面板效果层，非调色板 token；2026-12-23 确认
func statusPopoverPanel(c *ui.Context, key string, capsule ui.Element, onDismiss func()) ui.Element {
	t := c.Theme()
	width := StatusPopoverWidth
	if w, _ := c.Size(); w > 0 && width > w-Space24 {
		width = w - Space24
	}
	panel := ui.Column(c.Key(key)).Width(width).Padding(Space8).Radius(12).
		Background(InputSurface(t)).BorderWidth(1).BorderColor(t.Border).
		Shadow(0, 4, 20, 0, ui.RGBA(0, 0, 0, 0.08)) // --shadow-status-panel
	AnimateMenuAbovePanel(panel)
	panel.AttachTo(capsule, ui.AnchorTop, ui.AnchorBottom).Margin(0, 0, Space4, 0)
	if panel.PressedOutside() && onDismiss != nil {
		onDismiss()
	}
	return panel
}

// todoPopoverRow is one todo item: the 14 status icon 2 down from the row's
// top, the 14px text wrapping, completed ones struck through in the subtlest
// text. A cancelled item takes the pending look.
func todoPopoverRow(c *ui.Context, t *ui.Theme, item clientcore.TodoItem, reveal bool) {
	font := 14 * textScale(c)
	row := ui.Row(c.Key("todo-row-"+string(item.ID))).MinHeight(Space32).
		Gap(Space8).Padding(Space6, Space8).Radius(8).AlignItems(ui.Start).
		Role(ui.RoleListItem).Label(item.Content)
	if row.Hovered() {
		row.Background(HoverFill(t))
	}
	row.Children(func() {
		status := string(item.Status)
		textColor := t.Text
		var icon *ui.SVG
		var iconColor ui.Color
		switch status {
		case "completed":
			icon, iconColor = icons.CheckCircle, t.Success
		case "in_progress":
			icon, iconColor = icons.ArrowRight, t.Text
		default:
			icon, iconColor, textColor = icons.Circle, TextSubtlest(t), t.Text
		}
		ui.Icon(c, icon).FontSize(14).TextColor(iconColor).Shrink(0).
			Margin(2, 0, 0, 0) // mt-0.5
		text := ui.Text(c, item.Content).FontSize(font).
			FixedLineHeight(20 * textScale(c)).Grow(1).
			TextColor(textColor)
		Tooltip(c, text, item.Content)
		if status == "completed" {
			text.Strikethrough().TextColor(TextSubtlest(t))
		}
		if status == "in_progress" && reveal {
			row.ScrollIntoView()
		}
	})
}

// ActivityView splits a session's activity batch into running and visible
// ended rows. Ended rows hidden by the user-message boundary are omitted.
type ActivityView struct {
	RunningJobs        []clientcore.ActivityJob
	RunningSubagents   []clientcore.ActivitySubagent
	EndedJobs          []clientcore.ActivityJob
	EndedSubagents     []clientcore.ActivitySubagent
	Running            int
	Success            int
	Failed             int
	Stopped            int
	HasVisibleActivity bool
}

// DeriveActivity derives the capsule's visible rows and counts.
func DeriveActivity(a clientcore.SessionActivity) ActivityView {
	var view ActivityView
	hidden := func(endedAt int64) bool {
		return a.SummaryDismissedAt > 0 && endedAt <= a.SummaryDismissedAt
	}
	for _, job := range a.Jobs {
		if job.Status == clientcore.ActivityRunning {
			view.RunningJobs = append(view.RunningJobs, job)
			continue
		}
		if hidden(job.EndedAt) {
			continue
		}
		view.EndedJobs = append(view.EndedJobs, job)
		switch job.Status {
		case clientcore.ActivityCompleted:
			view.Success++
		case clientcore.ActivityFailed:
			view.Failed++
		default:
			view.Stopped++
		}
	}
	for _, agent := range a.Subagents {
		if agent.Status == clientcore.ActivityRunning {
			view.RunningSubagents = append(view.RunningSubagents, agent)
			continue
		}
		if hidden(agent.EndedAt) {
			continue
		}
		view.EndedSubagents = append(view.EndedSubagents, agent)
		switch agent.Status {
		case clientcore.ActivityCompleted:
			view.Success++
		case clientcore.ActivityFailed:
			view.Failed++
		default:
			view.Stopped++
		}
	}
	view.Running = len(view.RunningJobs) + len(view.RunningSubagents)
	view.HasVisibleActivity = view.Running > 0 ||
		len(view.EndedJobs)+len(view.EndedSubagents) > 0
	return view
}

// ActivityCapsuleOptions configures the activity capsule.
type ActivityCapsuleOptions struct {
	Activity clientcore.SessionActivity
	Open     bool
	OnToggle func()
}

// activitySummaryText is the capsule's primary label and count, plus the
// failure suffix when the batch carries failures: "Active 1" or
// "Finished 2 · Failed 1". The count accompanies the finished label only
// when a success or failure is known; stopped items grant no count.
func activitySummaryText(c *ui.Context, view ActivityView) (primary string, count string, failed int) {
	failed = view.Failed
	if view.Running > 0 {
		primary = msg(c, "composer.activity.running", nil)
		count = fmt.Sprintf("%d", view.Running)
	} else {
		primary = msg(c, "composer.activity.finished", nil)
		if total := view.Success + view.Failed; total > 0 {
			count = fmt.Sprintf("%d", total)
		}
	}
	return primary, count, failed
}

// activityAria is the capsule's full accessible summary.
func activityAria(c *ui.Context, primary, count string, failed int) string {
	summary := primary
	if count != "" {
		summary += " " + count
	}
	if failed > 0 {
		summary += " · " + msg(c, "composer.activity.failed", nil) + " " + fmt.Sprintf("%d", failed)
	}
	return msg(c, "composer.activity", map[string]any{"summary": summary})
}

// ActivityCapsule builds the aggregated activity capsule.
func ActivityCapsule(c *ui.Context, o ActivityCapsuleOptions) (ui.Element, bool) {
	view := DeriveActivity(o.Activity)
	if !view.HasVisibleActivity {
		return ui.Element{}, false
	}
	t := c.Theme()
	font := 14 * textScale(c)
	small := 12 * textScale(c)
	primary, count, failed := activitySummaryText(c, view)
	aria := activityAria(c, primary, count, failed)
	capsule := statusCapsule(c, "activity-capsule", aria, o.Open, o.OnToggle, func() {
		ui.Row(c).Gap(Space6).AlignItems(ui.Center).Children(func() {
			activityCapsuleIcon(c, t, view)
			ui.Row(c).Gap(Space4).AlignItems(ui.Center).Children(func() {
				ui.Text(c, primary).FontSize(font).SingleLine().TextColor(t.Text)
				if count != "" {
					ui.Text(c, count).FontSize(small).SingleLine().Shrink(0).TextColor(t.TextMuted)
				}
				if failed > 0 {
					ui.Text(c, "·").FontSize(font).SingleLine().Shrink(0).TextColor(TextSubtlest(t))
					ui.Icon(c, icons.CircleAlert).FontSize(12).TextColor(t.Danger).Shrink(0)
					ui.Text(c, fmt.Sprintf("%d", failed)).FontSize(small).SingleLine().Shrink(0).
						TextColor(t.TextMuted)
				}
			})
		})
	})
	return capsule, true
}

// activityCapsuleIcon renders up to three stacked subagent avatars when the
// batch has subagents, and the monitor activity glyph otherwise. Selected
// avatars show completed ones left of running ones, as the reference does.
func activityCapsuleIcon(c *ui.Context, t *ui.Theme, view ActivityView) {
	type avatar struct {
		id      string
		running bool
	}
	var selected []avatar
	for _, agent := range view.RunningSubagents {
		if len(selected) < 3 {
			selected = append(selected, avatar{id: agent.ChildSessionID, running: true})
		}
	}
	for _, agent := range view.EndedSubagents {
		if len(selected) < 3 && agent.Status == clientcore.ActivityCompleted {
			selected = append(selected, avatar{id: agent.ChildSessionID})
		}
	}
	if len(selected) == 0 {
		ui.Icon(c, icons.MonitorActivity).FontSize(16).TextColor(t.Text).Shrink(0)
		return
	}
	sort.SliceStable(selected, func(i, j int) bool {
		return !selected[i].running && selected[j].running
	})
	overlap := float32(10)
	holder := ui.Box(c).Width(16 + overlap*float32(len(selected)-1)).Height(16).Shrink(0)
	holder.Children(func() {
		for i, item := range selected {
			avatarBox := ui.Row(c.Key("activity-avatar-" + item.id)).Width(16).Height(16).Radius(8).
				Absolute().Left(overlap * float32(i)).Top(0).ZIndex(i + 1).
				Justify(ui.Center).AlignItems(ui.Center).
				Background(InputSurface(t)).BorderWidth(1).BorderColor(t.Border)
			avatarBox.Children(func() {
				ui.Icon(c, icons.Bot).FontSize(11).TextColor(t.TextMuted)
			})
		}
	})
}

// ActivityActions are the shell effects the activity capsule's rows invoke.
type ActivityActions struct {
	OnCancelJob      func(job clientcore.ActivityJob)
	OnOpenJob        func(job clientcore.ActivityJob)
	OnCancelSubagent func(agent clientcore.ActivitySubagent)
	OnOpenSubagent   func(agent clientcore.ActivitySubagent)
}

// ActivityPopoverOptions configures the activity capsule's detail panel and
// its row interactions.
type ActivityPopoverOptions struct {
	Activity             clientcore.SessionActivity
	Now                  time.Time
	PendingJobStops      map[string]bool
	PendingSubagentStops map[string]bool
	OnDismiss            func()
	OnCancelJob          func(job clientcore.ActivityJob)
	OnOpenJob            func(job clientcore.ActivityJob)
	OnCancelSubagent     func(agent clientcore.ActivitySubagent)
	OnOpenSubagent       func(agent clientcore.ActivitySubagent)
}

// ActivityPopoverOverlay floats the aggregated running and ended rows above
// the activity capsule.
func ActivityPopoverOverlay(c *ui.Context, capsule ui.Element, o ActivityPopoverOptions) {
	t := c.Theme()
	view := DeriveActivity(o.Activity)
	now := o.Now
	if now.IsZero() {
		now = time.Now()
	}
	ui.Overlay(c, func() {
		panel := statusPopoverPanel(c, "activity-popover", capsule, o.OnDismiss)
		panel.Children(func() {
			ui.Column(c).Children(func() {
				list := ui.Scroll(c).MaxHeight(StatusPopoverMaxHeight * textScale(c))
				list.Children(func() {
					// Top-level running rows share one start-order list, the
					// reference's stable activities sort; a missing start
					// keeps its position after the timed rows.
					type runningRow struct {
						started int64
						id      string
						job     *clientcore.ActivityJob
						agent   *clientcore.ActivitySubagent
					}
					rows := make([]runningRow, 0, len(view.RunningJobs)+len(view.RunningSubagents))
					for i := range view.RunningJobs {
						job := view.RunningJobs[i]
						rows = append(rows, runningRow{started: job.StartedAt, id: "job:" + job.ID, job: &job})
					}
					for i := range view.RunningSubagents {
						agent := view.RunningSubagents[i]
						rows = append(rows, runningRow{
							started: agent.StartedAt, id: "agent:" + agent.ChildSessionID, agent: &agent,
						})
					}
					sort.SliceStable(rows, func(i, j int) bool {
						if rows[i].started != rows[j].started {
							return rows[i].started < rows[j].started
						}
						return rows[i].id < rows[j].id
					})
					for _, row := range rows {
						if row.job != nil {
							runningJobRow(c, t, *row.job, now, o)
						} else {
							runningSubagentRow(c, t, *row.agent, now, o)
						}
					}
					for _, job := range view.EndedJobs {
						endedJobRow(c, t, job, o)
					}
					for _, agent := range view.EndedSubagents {
						endedSubagentRow(c, t, agent, o)
					}
				})
			})
		})
	})
}

// activityTitle lays one row's title in the shared two-line, 20-high
// leading style.
func activityTitle(c *ui.Context, t *ui.Theme, title string) ui.Element {
	return ui.Text(c, title).FontSize(14 * textScale(c)).MaxLines(2).
		FixedLineHeight(20 * textScale(c)).TextColor(t.Text).Grow(1).PassThrough()
}

// activityMetaLine is the row's second line: muted elapsed or result text.
func activityMetaLine(c *ui.Context, t *ui.Theme, text string) ui.Element {
	return ui.Text(c, text).FontSize(12 * textScale(c)).SingleLine().
		TextColor(t.TextMuted).Shrink(0).PassThrough()
}

// statusElapsedLabel is the reference's running-row duration wording, e.g.
// "Running for 5s" / "已运行 1 分 5 秒".
func statusElapsedLabel(c *ui.Context, ms int64) string {
	total := ms / 1000
	if total < 1 {
		total = 1
	}
	minutes := total / 60
	seconds := total % 60
	if minutes > 0 {
		return msg(c, "composer.activity.elapsedMinutesSeconds", map[string]any{
			"minutes": fmt.Sprintf("%d", minutes),
			"seconds": fmt.Sprintf("%d", seconds),
		})
	}
	return msg(c, "composer.activity.elapsedSeconds", map[string]any{"seconds": fmt.Sprintf("%d", total)})
}

// activityResultLabel names one ended item's result in the user's words.
func activityResultLabel(c *ui.Context, result clientcore.ActivityResult) string {
	switch result {
	case clientcore.ActivityCompleted:
		return msg(c, "composer.activity.completed", nil)
	case clientcore.ActivityFailed:
		return msg(c, "composer.activity.failed", nil)
	default:
		return msg(c, "composer.activity.stopped", nil)
	}
}

// activityStopButton is the row's stop action: a ghost, 24-high button with
// the circle-stop glyph and the localized short verb.
// designlint:allow raw-color: 黑 α 透明重置效果层，非调色板 token；2026-12-23 确认
func activityStopButton(c *ui.Context, t *ui.Theme, key, hint string, pending bool, stop func()) ui.Element {
	button := ui.ButtonBase(c.Key(key)).Label(hint).MinHeight(24).Height(24).
		Padding(0, Space6).Radius(8).Gap(Space4).AlignItems(ui.Center).
		Background(ui.RGBA(0, 0, 0, 0)).Disabled(pending).ZIndex(2)
	if !pending && button.Hovered() {
		button.Background(HoverFill(t))
	}
	button.Children(func() {
		ui.Icon(c, icons.CircleStop).FontSize(12).TextColor(t.Text).Shrink(0)
		ui.Text(c, msg(c, "composer.activity.stop", nil)).FontSize(14 * textScale(c)).
			SingleLine().TextColor(t.Text)
	})
	if button.Clicked() && !pending && stop != nil {
		stop()
	}
	return button
}

// activityIconSlot is the row's 16-wide icon column, centered on the first
// title line's height.
func activityIconSlot(c *ui.Context, icon *ui.SVG, color ui.Color) ui.Element {
	return ui.Row(c).Width(16).Height(20).Shrink(0).Justify(ui.Center).AlignItems(ui.Center).
		PassThrough().Children(func() {
		ui.Icon(c, icon).FontSize(16).TextColor(color).PassThrough()
	})
}

// activityAvatarSlot is the row's subagent icon column.
func activityAvatarSlot(c *ui.Context, t *ui.Theme, key string) ui.Element {
	return ui.Row(c.Key(key)).Width(16).Height(20).Shrink(0).
		Justify(ui.Center).AlignItems(ui.Center).PassThrough().Children(func() {
		ui.Row(c).Width(16).Height(16).Radius(8).Background(InputSurface(t)).PassThrough().
			Justify(ui.Center).AlignItems(ui.Center).
			BorderWidth(0.5).BorderColor(t.Border).Children(func() {
			ui.Icon(c, icons.Bot).FontSize(11).TextColor(t.TextMuted).PassThrough()
		})
	})
}

// activityOpenButton is the transparent sibling covering a clickable row,
// layered under the row's own stop control.
// designlint:allow raw-color: 黑 α 透明重置效果层，非调色板 token；2026-12-23 确认
func activityOpenButton(c *ui.Context, key, label string, open func()) ui.Element {
	button := ui.ButtonBase(c.Key(key)).Label(label).Absolute().Left(0).Top(0).Right(0).Bottom(0).
		Radius(8).Background(ui.RGBA(0, 0, 0, 0)).ZIndex(0)
	if button.Clicked() && open != nil {
		open()
	}
	return button
}

func runningJobRow(c *ui.Context, t *ui.Theme, job clientcore.ActivityJob, now time.Time,
	o ActivityPopoverOptions) {
	openLabel := msg(c, "composer.activity.openJob", map[string]any{"title": job.Command})
	var open func()
	if o.OnOpenJob != nil {
		open = func() { o.OnOpenJob(job) }
	}
	row := ui.Row(c.Key("activity-job-" + job.ID)).FillWidth().Gap(Space8).
		Padding(Space8).Radius(8).AlignItems(ui.Start).
		Role(ui.RoleListItem).Label(job.Command)
	if row.Hovered() {
		row.Background(HoverFill(t))
	}
	row.Children(func() {
		if open != nil {
			activityOpenButton(c, "activity-job-open-"+job.ID, openLabel, open)
		}
		activityIconSlot(c, icons.Terminal, t.TextMuted)
		ui.Column(c).Grow(1).Gap(Space6).ZIndex(1).PassThrough().Children(func() {
			activityTitle(c, t, job.Command)
			ui.Row(c).Gap(Space8).AlignItems(ui.Center).Wrap().PassThrough().Children(func() {
				activityMetaLine(c, t, statusElapsedLabel(c, now.UnixMilli()-job.StartedAt))
				ui.Spacer(c).PassThrough()
				if o.OnCancelJob != nil {
					job := job
					activityStopButton(c, t, "activity-job-stop-"+job.ID,
						msg(c, "composer.activity.stopJobHint", nil),
						o.PendingJobStops[job.ID], func() { o.OnCancelJob(job) })
				}
			})
		})
	})
}

func runningSubagentRow(c *ui.Context, t *ui.Theme, agent clientcore.ActivitySubagent, now time.Time,
	o ActivityPopoverOptions) {
	title := agent.Title
	if title == "" {
		title = msg(c, "composer.activity.untitledAgent", nil)
	}
	openLabel := msg(c, "composer.activity.openSubagent", nil)
	var open func()
	if o.OnOpenSubagent != nil {
		open = func() { o.OnOpenSubagent(agent) }
	}
	row := ui.Row(c.Key("activity-agent-" + agent.ChildSessionID)).FillWidth().Gap(Space8).
		Padding(Space8).Radius(8).AlignItems(ui.Start).
		Role(ui.RoleListItem).Label(title)
	if row.Hovered() {
		row.Background(HoverFill(t))
	}
	row.Children(func() {
		if open != nil {
			activityOpenButton(c, "activity-agent-open-"+agent.ChildSessionID, openLabel, open)
		}
		activityAvatarSlot(c, t, "activity-agent-icon-"+agent.ChildSessionID)
		ui.Column(c).Grow(1).Gap(Space6).ZIndex(1).PassThrough().Children(func() {
			activityTitle(c, t, title)
			ui.Row(c).Gap(Space8).AlignItems(ui.Center).Wrap().PassThrough().Children(func() {
				activityMetaLine(c, t, statusElapsedLabel(c, now.UnixMilli()-agent.StartedAt))
				ui.Spacer(c).PassThrough()
				if o.OnCancelSubagent != nil {
					agent := agent
					activityStopButton(c, t, "activity-agent-stop-"+agent.ChildSessionID,
						msg(c, "composer.activity.stopSubagentHint", nil),
						o.PendingSubagentStops[agent.ChildSessionID], func() { o.OnCancelSubagent(agent) })
				}
			})
		})
	})
}

// endedMetaLine renders an ended row's result word and, when both ends are
// known, the frozen duration.
func endedMetaLine(c *ui.Context, t *ui.Theme, status clientcore.ActivityResult, startedAt, endedAt int64) string {
	line := activityResultLabel(c, status)
	if startedAt > 0 && endedAt > 0 {
		line += " · " + transcriptDuration(c, endedAt-startedAt)
	}
	return line
}

func endedJobRow(c *ui.Context, t *ui.Theme, job clientcore.ActivityJob, o ActivityPopoverOptions) {
	openLabel := msg(c, "composer.activity.openJob", map[string]any{"title": job.Command})
	var open func()
	if o.OnOpenJob != nil {
		open = func() { o.OnOpenJob(job) }
	}
	row := ui.Row(c.Key("activity-ended-job-" + job.ID)).FillWidth().Gap(Space8).
		Padding(Space8).Radius(8).AlignItems(ui.Start).
		Role(ui.RoleListItem).Label(job.Command)
	if row.Hovered() {
		row.Background(HoverFill(t))
	}
	row.Children(func() {
		if open != nil {
			activityOpenButton(c, "activity-ended-job-open-"+job.ID, openLabel, open)
		}
		activityIconSlot(c, icons.Terminal, t.TextMuted)
		ui.Column(c).Grow(1).Gap(Space6).ZIndex(1).PassThrough().Children(func() {
			activityTitle(c, t, job.Command)
			activityMetaLine(c, t, endedMetaLine(c, t, job.Status, job.StartedAt, job.EndedAt))
		})
	})
}

func endedSubagentRow(c *ui.Context, t *ui.Theme, agent clientcore.ActivitySubagent, o ActivityPopoverOptions) {
	title := agent.Title
	if title == "" {
		title = msg(c, "composer.activity.untitledAgent", nil)
	}
	openLabel := msg(c, "composer.activity.openSubagent", nil)
	var open func()
	if o.OnOpenSubagent != nil {
		open = func() { o.OnOpenSubagent(agent) }
	}
	row := ui.Row(c.Key("activity-ended-agent-" + agent.ChildSessionID)).FillWidth().Gap(Space8).
		Padding(Space8).Radius(8).AlignItems(ui.Start).
		Role(ui.RoleListItem).Label(title)
	if row.Hovered() {
		row.Background(HoverFill(t))
	}
	row.Children(func() {
		if open != nil {
			activityOpenButton(c, "activity-ended-agent-open-"+agent.ChildSessionID, openLabel, open)
		}
		activityAvatarSlot(c, t, "activity-ended-agent-icon-"+agent.ChildSessionID)
		ui.Column(c).Grow(1).Gap(Space6).ZIndex(1).PassThrough().Children(func() {
			activityTitle(c, t, title)
			activityMetaLine(c, t, endedMetaLine(c, t, agent.Status, agent.StartedAt, agent.EndedAt))
		})
	})
}

// JobOutputDialogOptions configures the shared job-output modal opened from
// a bash activity row.
type JobOutputDialogOptions struct {
	Command       string
	Status        clientcore.ActivityResult
	StartedAt     int64
	EndedAt       int64
	Output        string
	Loaded        bool
	Loading       bool
	Error         string
	Truncated     bool
	PendingCancel bool
	OnCancel      func()
	OnClose       func()
}

// JobOutputDialog shows one background job's bounded output and its cancel
// control in the shared modal, returning whether the user dismissed it.
func JobOutputDialog(c *ui.Context, key string, open *bool,
	o JobOutputDialogOptions) (dismissed bool) {
	t := c.Theme()
	isOpen := open != nil && *open
	panel, dismissed := Modal(c, key, isOpen, func() {
		ui.Row(c).Gap(Space8).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, icons.Terminal).FontSize(16).TextColor(t.TextMuted).Shrink(0)
			ui.Text(c, msg(c, "composer.activity.jobOutputTitle", nil)).
				FontSize(15).TextColor(t.Text)
			ui.Spacer(c).PassThrough()
			if ui.Button(c, "").Label(msg(c, "common.close", nil)).Children(func() {
				ui.Icon(c, icons.Close).FontSize(16)
			}).Clicked() {
				*open = false
			}
		})
		ui.Text(c, o.Command).FontSize(13 * textScale(c)).TextColor(t.Text)
		ui.Row(c).Gap(Space8).AlignItems(ui.Center).Children(func() {
			status := activityResultLabel(c, o.Status)
			if o.Status == clientcore.ActivityRunning {
				status = msg(c, "composer.activity.status.running", nil)
			}
			meta := status
			if o.StartedAt > 0 && o.EndedAt > 0 {
				meta += " · " + transcriptDuration(c, o.EndedAt-o.StartedAt)
			}
			ui.Text(c, meta).FontSize(12 * textScale(c)).TextColor(t.TextMuted)
			ui.Spacer(c).PassThrough()
			if o.Status == clientcore.ActivityRunning && o.OnCancel != nil {
				activityStopButton(c, t, "job-output-cancel",
					msg(c, "composer.activity.cancelJobHint", nil), o.PendingCancel, o.OnCancel)
			}
		})
		switch {
		case o.Error != "":
			ui.Text(c, o.Error).FontSize(13).TextColor(t.Danger)
		case o.Loading || !o.Loaded:
			ui.Text(c, msg(c, "composer.activity.loadingOutput", nil)).
				FontSize(13).TextColor(t.TextMuted)
		case o.Output == "":
			ui.Text(c, msg(c, "composer.activity.noOutput", nil)).
				FontSize(13).TextColor(t.TextMuted)
		default:
			if o.Truncated {
				ui.Text(c, msg(c, "composer.activity.outputBounded", nil)).
					FontSize(12).TextColor(t.TextMuted)
			}
			scroll := ui.ScrollBoth(c.Key(key+"-output")).MaxHeight(320).FillWidth().
				Background(t.Surface).Radius(8).Padding(Space8, Space12)
			scroll.Children(func() {
				ui.Text(c, o.Output).Font("monospace").FontSize(12).
					TextColor(t.Text).Wrap()
			})
		}
	})
	width := float32(560)
	if w, _ := c.Size(); w > 0 && width > w-Space32 {
		width = w - Space32
	}
	panel.Width(width)
	if dismissed && open != nil {
		*open = false
	}
	if dismissed && o.OnClose != nil {
		o.OnClose()
	}
	return dismissed
}
