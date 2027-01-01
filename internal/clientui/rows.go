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
	Key  string
	Name string
	Root string
	// Roots lists all project roots in order; when non-empty the folder icon
	// shows Folder for one root and Folders for multiple, and tooltip lists
	// every root path.
	Roots []string
	// PrimaryMissing dims the project title while leaving the row clickable.
	PrimaryMissing    bool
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
		tooltipText := o.Root
		if len(o.Roots) > 0 {
			tooltipText = strings.Join(o.Roots, "\n")
		}
		if tooltipText != "" {
			Tooltip(c, header, tooltipText)
		}
		header.Children(func() {
			folderIcon := icons.Folder
			if len(o.Roots) > 1 {
				folderIcon = icons.Folders
			}
			ui.Icon(c, folderIcon).FontSize(iconSize).TextColor(t.TextMuted)
			name := ui.Text(c, o.Name).TextColor(t.TextMuted).Grow(1).SingleLine()
			if o.PrimaryMissing {
				name.Opacity(0.65)
			}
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
	// RunningRing shows a compact row's running state as an arc ring instead
	// of the wheel spinner. Touch rows always use the ring, which rests under
	// ReduceMotion.
	RunningRing bool
	// Unread reports the session carries an unread marker. It rides the row's
	// status slot below any waiting-on-you state and above the running ring,
	// the reference shell's error > unread > running order, and it never
	// trades away the row's relative time.
	Unread bool
	// Worktree shows a small branch icon for sessions running in a managed worktree.
	Worktree bool
	// TrailingStatus places a touch row's status indicator at the trailing
	// edge so the title and metadata start at the row's leading edge without
	// a leading status indent; idle rows omit the trailing slot.
	TrailingStatus bool
	Actions        func()
	OnOpen         func()
	OnRename       func()
	// OnLongPress is the touch long-press action on the row's main target
	// (LIST-04, LIST-05); touch callers point it at the row's action sheet.
	OnLongPress func()
}

// SessionRow renders one adaptive session row. Compact rows are 32 DIPs high;
// comfortable rows are at least 56 DIPs high (LIST-01's 52–64 band at default
// text), grow rather than overlap at 200% text (A11Y-06), and keep their main
// target and actions touch-accessible.
func SessionRow(c *ui.Context, o SessionRowOptions) ui.Element {
	title := strings.TrimSpace(o.Title)
	if title == "" {
		title = clienttext.Msg(c, "shell.untitled", nil)
	}
	if o.Density == DensityComfortable {
		return sessionRowComfortable(c, o, title)
	}
	return sessionRowCompact(c, o, title)
}

// sessionRowComfortable lays out one touch session row (LIST-01..05): a single
// quiet background signal on the shell (COL-07, SHP-01), a 20-DIP status slot
// that stays empty when idle at the leading edge (§5.2) or moves to the
// trailing edge with TrailingStatus and is omitted when idle, distinguishes
// running, waiting, and failed by shape as well as color (COL-06, ICO-03), a
// single-line title and one metadata line, and the caller's touch actions
// outside the main button. Pending is stated in words in the metadata rather
// than repeated in a second trailing pill.
func sessionRowComfortable(c *ui.Context, o SessionRowOptions, title string) ui.Element {
	t := c.Theme()
	scale := textScale(c)
	iconSize := float32(20)
	minHeight := float32(Space56)
	if scale > 1.25 {
		minHeight = Space64
	}
	leftPad := Space12 + float32(o.Depth)*Space16
	row := ui.Row(c.Key("ses-shell-" + o.Key)).AlignItems(ui.Center).Gap(Space4).
		Radius(8).FillWidth().MinHeight(minHeight)
	actionsVisible := o.Actions != nil && (o.AlwaysShowActions || o.Active || row.Hovered() || row.FocusWithin())
	var main ui.Element
	row.Children(func() {
		main = ui.ButtonBase(c.Key("ses-row-"+o.Key)).Justify(ui.Start).
			AlignItems(ui.Center).Gap(Space8).MinHeight(minHeight).Radius(8).
			Padding(Space8, Space12, Space8, leftPad).Grow(1).Basis(0).MinWidth(0).
			Label(clienttext.Msg(c, "sidebar.sessionRow", map[string]any{"title": title})).
			AccessSelected(o.Selected)
		Tooltip(c, main, title)
		metadata := sessionRowMetaText(c, o)
		if metadata != "" {
			// main carries an explicit Label, which folds its child texts into
			// one leaf button for assistive technology; carry the status and
			// pending words in its description so a screen reader reads them
			// too, while the hover tooltip still shows the full title.
			main.Description(metadata)
		}
		main.Children(func() {
			if !o.TrailingStatus {
				sessionRowStatusSlot(c, o, iconSize, true)
			}
			ui.Column(c).Gap(Space2).Grow(1).Basis(0).MinWidth(0).Children(func() {
				ui.Text(c, title).FontSize(16 * scale).TextColor(t.Text).SingleLine()
				if metadata != "" {
					ui.Text(c, metadata).FontSize(13 * scale).TextColor(t.TextMuted).SingleLine()
				}
			})
			if o.Worktree {
				ui.Icon(c, icons.GitBranch).FontSize(16).TextColor(t.TextMuted)
			}
			if o.TrailingStatus {
				sessionRowStatusSlot(c, o, iconSize, false)
			}
		})
		longPressed := main.LongPressed()
		if o.OnRename != nil && main.DoubleClicked() {
			o.OnRename()
		} else if main.Clicked() && o.OnOpen != nil {
			o.OnOpen()
		}
		if longPressed && o.OnLongPress != nil {
			o.OnLongPress()
		}
		if actionsVisible {
			o.Actions()
		}
	})
	switch {
	case o.Selected || o.Active || main.Pressed():
		row.Background(t.SurfacePressed)
	case row.Hovered():
		row.Background(t.SurfaceHover)
	}
	return row
}

// sessionRowStatusSlot renders the touch row's 20-DIP status indicator by
// shape and color (COL-06, ICO-03). A leading slot keeps its width when idle
// so titles stay aligned; a trailing slot is omitted when idle so it leaves
// no empty gap after the text. The states are one mutually exclusive
// priority: a failed session outranks the waiting-on-you states, which
// outrank the unread dot, which outranks the running ring.
func sessionRowStatusSlot(c *ui.Context, o SessionRowOptions, size float32, leading bool) {
	t := c.Theme()
	hasStatus := o.Pending > 0 ||
		o.Status == "busy" || o.Status == "failed" || o.Status == "error" ||
		o.Status == "waiting" || o.Status == "needs_approval" || o.Unread
	if !leading && !hasStatus {
		return
	}
	ui.Box(c).Width(size).Height(size).Shrink(0).Center().Children(func() {
		switch {
		case o.Status == "failed" || o.Status == "error":
			ui.Icon(c, icons.CircleAlert).FontSize(size).TextColor(t.Danger)
		case o.Pending > 0, o.Status == "waiting", o.Status == "needs_approval":
			ui.Icon(c, icons.CircleHelp).FontSize(size).TextColor(t.Warning)
		case o.Unread:
			unreadDot(c, t.Accent, SessionStatusText(c, "unread"))
		case o.Status == "busy":
			runningRing(c, Space16, SessionStatusText(c, o.Status))
		}
	})
}

// unreadDot is the shared unread marker: a small accent dot that names itself
// for assistive technology, the shape the reference shell paints for an
// unread task.
func unreadDot(c *ui.Context, color ui.Color, label string) {
	ui.Box(c).Width(8).Height(8).Radius(4).Background(color).
		Role(ui.RoleStatus).Label(label)
}

// sessionRowMetaText composes one single-line metadata string from catalog
// templates (never concatenated sentence fragments, CPY-06). An
// awaiting-user state — pending asks, waiting, needs approval — replaces the
// relative time entirely, the way the reference shell hides the time behind
// its awaiting-approval pill; running and failed rows keep both, since they
// still show when the session last moved.
func sessionRowMetaText(c *ui.Context, o SessionRowOptions) string {
	statusText := ""
	switch {
	case o.Pending > 0 && o.Status == "busy":
		statusText = busyPendingText(c, o.Pending)
	case o.Pending > 0:
		statusText = PendingLabel(c, o.Pending)
	case o.Status != "" && o.Status != "idle":
		statusText = SessionStatusText(c, o.Status)
	}
	switch {
	case statusText == "":
		return o.RelativeTime
	case o.RelativeTime == "" || awaitingUser(o):
		return statusText
	}
	return clienttext.Msg(c, "mobile.sessions.rowMeta", map[string]any{"status": statusText, "time": o.RelativeTime})
}

// awaitingUser reports whether the row's state waits on the user — the class
// of status whose badge trades away the row's relative time.
func awaitingUser(o SessionRowOptions) bool {
	return o.Pending > 0 || o.Status == "waiting" || o.Status == "needs_approval"
}

// busyPendingText names the combined running-plus-pending state. The touch
// row's single metadata line has no second slot to split the two into, so
// one template carries both; the status slot still shows what is running.
func busyPendingText(c *ui.Context, count int) string {
	if count <= 1 {
		return clienttext.Msg(c, "mobile.sessions.statusBusyPendingTag", nil)
	}
	return clienttext.Msg(c, "mobile.sessions.statusBusyPendingCount", map[string]any{"count": count})
}

// sessionRowCompact is the desktop pointer-and-keyboard row: 32 DIP high,
// hover-only actions or trailing relative time, and the pending pill.
func sessionRowCompact(c *ui.Context, o SessionRowOptions, title string) ui.Element {
	t := c.Theme()
	scale := textScale(c)
	height, horizontal, iconSize := float32(32), float32(8), float32(16)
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
				// One mutually exclusive priority: failed, then the
				// waiting-on-you states, then the unread dot, then running.
				switch {
				case o.Status == "failed" || o.Status == "error" ||
					o.Status == "waiting" || o.Status == "needs_approval":
					ui.Box(c).Width(6).Height(6).Radius(3).Background(SessionStatusColor(t, o.Status)).
						Role(ui.RoleStatus).Label(SessionStatusText(c, o.Status))
				case o.Unread:
					unreadDot(c, t.Accent, SessionStatusText(c, "unread"))
				case o.Status == "busy":
					if o.RunningRing {
						runningRing(c, iconSize, SessionStatusText(c, o.Status))
					} else {
						ui.Spinner(c).FontSize(iconSize - 2).TextColor(t.TextMuted).
							Label(SessionStatusText(c, o.Status))
					}
				}
			})
			ui.Text(c, title).Grow(1).SingleLine()
			if o.Worktree {
				ui.Icon(c, icons.GitBranch).FontSize(12).TextColor(t.TextMuted)
			}
		})
		if o.OnRename != nil && button.DoubleClicked() {
			o.OnRename()
		} else if button.Clicked() && o.OnOpen != nil {
			o.OnOpen()
		}
		// One trailing priority, the way the reference shell trades the row's
		// tail: an awaiting-ask pill replaces both the relative time and the
		// hover actions, hover actions replace the time, and a quiet row
		// shows the time alone.
		switch {
		case o.Pending > 0:
			pendingBadge(c, o.Pending)
		case actionsVisible:
			o.Actions()
		case o.RelativeTime != "":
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
	label := PendingLabel(c, count)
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
// Unrecognized values return "" rather than leaking raw wire identifiers.
func SessionStatusText(c *ui.Context, status string) string {
	switch status {
	case "busy":
		return clienttext.Msg(c, "shell.status.running", nil)
	case "idle":
		return clienttext.Msg(c, "shell.status.idle", nil)
	case "failed", "error":
		return clienttext.Msg(c, "shell.status.failed", nil)
	case "waiting", "needs_approval":
		return clienttext.Msg(c, "shell.status.needsApproval", nil)
	case "unread":
		return clienttext.Msg(c, "shell.status.unread", nil)
	}
	return ""
}
