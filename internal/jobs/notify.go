package jobs

import (
	"fmt"
	"strings"

	"github.com/ijkzen/artemis/internal/state"
)

// BackgroundResult maps a finished job's snapshot and bounded tail onto the
// persisted recoverable notification status and fields. StatusFailed maps to
// OpenCode V2's error status.
func BackgroundResult(snap Snapshot, tail string) (status state.BackgroundStatus, output, errText string) {
	body := completionBody(snap, tail)
	switch snap.Status {
	case StatusCompleted:
		return state.BackgroundStatusCompleted, body, ""
	case StatusCancelled:
		return state.BackgroundStatusCancelled, body, ""
	default:
		return state.BackgroundStatusError, "", body
	}
}

func completionBody(snap Snapshot, tail string) string {
	var b strings.Builder
	if tail != "" {
		b.WriteString(tail)
		if !strings.HasSuffix(tail, "\n") {
			b.WriteString("\n")
		}
	}
	switch {
	case snap.TimedOut:
		b.WriteString("Timed out.")
	case snap.Signal != "":
		fmt.Fprintf(&b, "Killed by %s", snap.Signal)
	case snap.ExitCode != nil && *snap.ExitCode != 0:
		fmt.Fprintf(&b, "Exited with code %d", *snap.ExitCode)
	}
	return strings.TrimSpace(b.String())
}

// NotificationText renders the <shell> completion note shared by live
// delivery of a persisted job and restart recovery of its marker. Fallbacks
// follow OpenCode V2's restart.ts recoverShell.
func NotificationText(jobID, command string, status state.BackgroundStatus, output, errText string) string {
	var text string
	switch status {
	case state.BackgroundStatusCompleted:
		text = output
		if text == "" {
			text = "Command completed"
		}
	case state.BackgroundStatusError:
		text = errText
		if text == "" {
			text = "Command failed"
		}
	default:
		text = output
		if text == "" {
			text = "Command cancelled"
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<shell id=\"%s\" state=\"%s\" command=\"%s\">\n",
		escapeAttr(jobID), escapeAttr(string(status)), escapeAttr(command))
	b.WriteString(text)
	b.WriteString("\n</shell>\n")
	return b.String()
}

// RestartCancelledShellText is the notification body for a background shell
// whose persisted status was still running when the previous process died.
const RestartCancelledShellText = "Command cancelled because the server restarted"

func escapeAttr(value string) string {
	return strings.NewReplacer(
		"&", "&amp;",
		"\"", "&quot;",
		"<", "&lt;",
		">", "&gt;",
	).Replace(value)
}
