package clientui

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clienttext"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// ProjectRowOptions describes a project row without exposing its visual
// implementation. Actions builds the platform's row actions.
type ProjectRowOptions struct {
	Key               string
	Name              string
	Root              string
	Active            bool
	Pending           int
	Density           Density
	AlwaysShowActions bool
	Actions           func()
	OnToggle          func()
}

// ProjectRow renders one adaptive project row. The returned shell is where a
// desktop caller attaches its context menu.
func ProjectRow(c *ui.Context, o ProjectRowOptions) ui.Element {
	t := c.Theme()
	comfortable := o.Density == DensityComfortable
	scale := textScale(c)
	height, padding, iconSize := float32(32), float32(8), float32(16)
	if comfortable {
		height, padding, iconSize = 56, 12, 20
		if scale > 1.25 {
			height = 64
		}
	}
	row := ui.Row(c.Key("ws-shell-" + o.Key)).Gap(4).AlignItems(ui.Center).Radius(8).FillWidth().
		Label(clienttext.Msg(c, "sidebar.projectRow", map[string]any{"name": o.Name}))
	actionsVisible := o.Actions != nil && (o.AlwaysShowActions || o.Active || row.Hovered() || row.FocusWithin())
	if o.Active {
		row.Background(t.SurfacePressed)
	} else if row.Hovered() {
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		header := ui.ButtonBase(c.Key("ws-row-"+o.Key)).Justify(ui.Start).
			AlignItems(ui.Center).Gap(8).Height(height).Radius(8).
			Padding(0, padding).Grow(1)
		if o.Root != "" {
			Tooltip(c, header, o.Root)
		}
		header.Children(func() {
			ui.Icon(c, icons.Folder).FontSize(iconSize).TextColor(t.TextMuted)
			name := ui.Text(c, o.Name).TextColor(t.TextMuted).Grow(1).SingleLine()
			if comfortable {
				name.FontSize(16 * scale)
			}
		})
		if header.Clicked() && o.OnToggle != nil {
			o.OnToggle()
		}
		if o.Pending > 0 {
			pendingBadge(c, o.Pending)
		}
		if actionsVisible {
			o.Actions()
		}
	})
	return row
}

// SessionRowOptions describes a session row and its semantic events. RelativeTime
// is trailing metadata on desktop and part of the subtitle on touch layouts.
type SessionRowOptions struct {
	Key               string
	Title             string
	Status            string
	RelativeTime      string
	Depth             int
	Selected          bool
	Active            bool
	Pending           int
	Density           Density
	AlwaysShowActions bool
	// RunningRing shows the running state as an arc ring instead of the
	// wheel spinner, as the desktop's denser rows ask for.
	RunningRing bool
	Actions     func()
	OnOpen      func()
	OnRename    func()
}

// SessionRow renders one adaptive session row. Compact rows are 32 DIPs high;
// comfortable rows are 56 DIPs high and keep all actions touch-accessible.
func SessionRow(c *ui.Context, o SessionRowOptions) ui.Element {
	t := c.Theme()
	comfortable := o.Density == DensityComfortable
	scale := textScale(c)
	height, horizontal, iconSize := float32(32), float32(8), float32(16)
	if comfortable {
		height, horizontal, iconSize = 56, 12, 20
		if scale > 1.25 {
			height = 64
		}
	}
	title := strings.TrimSpace(o.Title)
	if title == "" {
		title = clienttext.Msg(c, "shell.untitled", nil)
	}
	row := ui.Row(c.Key("ses-shell-" + o.Key)).Gap(4).AlignItems(ui.Center).Radius(8).FillWidth().
		Label(clienttext.Msg(c, "sidebar.sessionRow", map[string]any{"title": title})).
		AccessSelected(o.Selected)
	actionsVisible := o.Actions != nil && (o.AlwaysShowActions || o.Active || row.Hovered() || row.FocusWithin())
	switch {
	case o.Selected || o.Active:
		row.Background(t.SurfacePressed)
	case row.Hovered():
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		button := ui.ButtonBase(c.Key("ses-row-"+o.Key)).Justify(ui.Start).
			AlignItems(ui.Center).Gap(8).Height(height).Radius(8).
			Padding(0, horizontal, 0, horizontal+float32(o.Depth)*16).Grow(1)
		Tooltip(c, button, title)
		button.Children(func() {
			ui.Box(c).Width(iconSize).Height(iconSize).Center().Children(func() {
				switch o.Status {
				case "busy":
					if o.RunningRing {
						runningRing(c, iconSize, SessionStatusText(c, o.Status))
					} else {
						ui.Spinner(c).FontSize(iconSize - 2).TextColor(t.TextMuted).
							Label(SessionStatusText(c, o.Status))
					}
				case "failed", "error", "waiting", "needs_approval":
					ui.Box(c).Width(6).Height(6).Radius(3).Background(SessionStatusColor(t, o.Status)).
						Role(ui.RoleStatus).Label(SessionStatusText(c, o.Status))
				}
			})
			if comfortable {
				ui.Column(c).Gap(2).Grow(1).Children(func() {
					ui.Text(c, title).FontSize(16 * scale).Grow(1).SingleLine()
					metadata := o.RelativeTime
					if o.Status != "" && o.Status != "idle" {
						status := SessionStatusText(c, o.Status)
						if metadata != "" {
							metadata += " · "
						}
						metadata += status
					}
					if metadata != "" {
						ui.Text(c, metadata).FontSize(12 * scale).TextColor(t.TextMuted).SingleLine()
					}
				})
			} else {
				ui.Text(c, title).Grow(1).SingleLine()
			}
		})
		if o.OnRename != nil && button.DoubleClicked() {
			o.OnRename()
		} else if button.Clicked() && o.OnOpen != nil {
			o.OnOpen()
		}
		if o.Pending > 0 {
			pendingBadge(c, o.Pending)
		}
		if actionsVisible {
			o.Actions()
		} else if !comfortable && o.RelativeTime != "" {
			ui.Text(c, o.RelativeTime).FontSize(12*scale).
				TextColor(t.TextMuted).SingleLine().Padding(0, 8, 0, 0)
		}
	})
	if o.OnRename != nil && row.DoubleClicked() {
		o.OnRename()
	}
	return row
}

func pendingBadge(c *ui.Context, count int) {
	t := c.Theme()
	scale := textScale(c)
	label := clienttext.Msg(c, "mobile.pending", map[string]any{"count": count})
	ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(2, 8).Background(t.SurfacePressed).Radius(10).
		Role(ui.RoleStatus).Label(label).Children(func() {
		ui.Box(c).Width(6).Height(6).Radius(3).Background(t.Warning)
		ui.Text(c, label).FontSize(12 * scale)
	})
}

// SessionStatusColor maps a session state to its shared visual semantic.
func SessionStatusColor(t *ui.Theme, status string) ui.Color {
	switch status {
	case "busy":
		return t.Accent
	case "waiting", "needs_approval":
		return t.Warning
	case "failed", "error":
		return t.Danger
	}
	return t.TextMuted
}

// SessionStatusText maps a session state to the shared user-facing wording.
func SessionStatusText(c *ui.Context, status string) string {
	switch status {
	case "busy":
		return clienttext.Msg(c, "shell.status.running", nil)
	case "idle":
		return clienttext.Msg(c, "shell.status.idle", nil)
	}
	return status
}
