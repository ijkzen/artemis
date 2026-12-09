package ui

import (
	"runtime"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientkit"
)

func sidebarRelativeTime(c *ui.Context, at int64) string {
	if at <= 0 {
		return "—"
	}
	delta := time.Since(time.UnixMilli(at))
	switch {
	case delta < time.Minute:
		return msg(c, "sidebar.time.justNow", nil)
	case delta < time.Hour:
		return msg(c, "sidebar.time.minutesAgo", map[string]any{"count": itoa(int(delta.Minutes()))})
	case delta < 24*time.Hour:
		return msg(c, "sidebar.time.hoursAgo", map[string]any{"count": itoa(int(delta.Hours()))})
	default:
		return msg(c, "sidebar.time.daysAgo", map[string]any{"count": itoa(int(delta.Hours() / 24))})
	}
}

func sidebarNewSessionShortcut() string {
	if runtime.GOOS == "darwin" {
		return "⌘N"
	}
	return "Ctrl+N"
}

func serverConnectionText(c *ui.Context, state clientkit.State) string {
	switch state {
	case clientkit.StateLive:
		return msg(c, "sidebar.connection.live", nil)
	case clientkit.StateConnecting, clientkit.StateAuthenticating, clientkit.StateSyncing:
		return msg(c, "sidebar.connection.connecting", nil)
	case clientkit.StateDegraded:
		return msg(c, "sidebar.connection.degraded", nil)
	case clientkit.StateUnreachable, clientkit.StateServerOffline:
		return msg(c, "sidebar.connection.offline", nil)
	case clientkit.StateUnauthorized, clientkit.StateIncompatible, clientkit.StateTLSMismatch:
		return msg(c, "sidebar.connection.attention", nil)
	default:
		return msg(c, "sidebar.connection.disconnected", nil)
	}
}

func (d *Desktop) copySidebarText(c *ui.Context, text string) {
	if text == "" {
		return
	}
	success := msg(c, "sidebar.copied", nil)
	c.WriteClipboardThen(text, func(err error) {
		d.onMain(func() {
			if err != nil {
				d.sidebarNotice = ""
				d.sidebarError = msgNow("sidebar.copyFailed", map[string]any{"error": err.Error()})
				return
			}
			d.sidebarError = ""
			d.sidebarNotice = success
			d.sidebarNoticeSeq++
			seq := d.sidebarNoticeSeq
			time.AfterFunc(2*time.Second, func() {
				d.onMain(func() {
					if d.sidebarNoticeSeq == seq {
						d.sidebarNotice = ""
					}
				})
			})
		})
	})
}
