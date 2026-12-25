package clientui

import (
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clienttext"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// maxDismissedFailures bounds the dismissal memory a shell keeps: the newest
// failures stay dismissed when the user switches back to their session.
const maxDismissedFailures = 20

// FailureOptions describes one failed execution's banner above the composer.
type FailureOptions struct {
	// ExecutionID identifies the execution; a dismissal is keyed by it.
	ExecutionID string
	// Code and Message are the execution.failed facts.
	Code    string
	Message string
	// Density picks the form factor: compact keeps one row, comfortable
	// stacks the actions under a two-line reason for touch widths.
	Density Density
	// DetailsOpen is the shell-owned details dialog state.
	DetailsOpen *bool
	// Copied is the shell-owned copy confirmation state.
	Copied *bool
	// OnConfigure opens the model settings. Nil hides the action: the
	// mobile shell has no provider settings page.
	OnConfigure func()
	// OnDismiss records the dismissal and closes the details dialog.
	OnDismiss func()
	// OnCopy writes the failure text to the clipboard. The shell owns the
	// clipboard and the confirmation timer.
	OnCopy func(c *ui.Context, text string)
}

// FailureSummary says why an execution failed in the interface language. A
// known code carries a localized summary; an unknown code keeps the server's
// redacted message, which is more useful than a generic apology.
func FailureSummary(c *ui.Context, code, message string) string {
	if key := failureSummaryKey(code, message); key != "" {
		return clienttext.Msg(c, key, nil)
	}
	if message != "" {
		return message
	}
	return clienttext.Msg(c, "session.error.unknown", nil)
}

// failureSummaryKey maps a stable failure code to its catalog key. The few
// provider codes whose message narrows the cause are checked first.
func failureSummaryKey(code, message string) string {
	switch code {
	case "provider_unavailable":
		if strings.Contains(strings.ToLower(message), "credential") {
			return "session.error.providerCredential"
		}
		return "session.error.noProvider"
	case "model_unavailable", "model_config_missing":
		return "session.error.modelUnavailable"
	case "provider_auth":
		return "session.error.providerAuth"
	case "rate_limited":
		return "session.error.rateLimited"
	case "quota_exceeded":
		return "session.error.quota"
	case "context_overflow":
		return "session.error.contextOverflow"
	case "incomplete_stream", "provider_error":
		return "session.error.streamInterrupted"
	case "policy_denied":
		return "session.error.policy"
	case "internal_error", "panic":
		return "session.error.internal"
	}
	return ""
}

// FailureNeedsConfig reports whether the failure is a model or provider
// configuration gap. Such a banner offers the settings action instead of
// details and copy, as the reference does for a missing model: the raw
// provider message is not the next step there.
func FailureNeedsConfig(code string) bool {
	switch code {
	case "provider_unavailable", "model_unavailable", "model_config_missing":
		return true
	}
	return false
}

// FailureKey names one failure for dismissal. The execution ID alone is
// unique; the code and message keep a replayed projection from inheriting a
// dismissal recorded for a different fact.
func FailureKey(sessionID string, o FailureOptions) string {
	return strings.Join([]string{sessionID, o.ExecutionID, o.Code, o.Message}, "\x00")
}

// DismissFailureKey records key in the bounded dismissal memory.
func DismissFailureKey(dismissed []string, key string) []string {
	if slices.Contains(dismissed, key) {
		return dismissed
	}
	dismissed = append(dismissed, key)
	if len(dismissed) > maxDismissedFailures {
		dismissed = dismissed[len(dismissed)-maxDismissedFailures:]
	}
	return dismissed
}

// FailureCopyText builds the full error text the copy action writes: the
// localized summary, the typed code, the server's message, and the
// execution ID. The labels come from the catalog, so the copied block reads
// in the interface language.
func FailureCopyText(c *ui.Context, o FailureOptions) string {
	lines := []string{
		clienttext.Msg(c, "session.error.copyIntro", nil),
		clienttext.Msg(c, "session.error.copySummary", map[string]any{
			"summary": FailureSummary(c, o.Code, o.Message),
		}),
	}
	if o.Code != "" {
		lines = append(lines, clienttext.Msg(c, "session.error.copyCode", map[string]any{"code": o.Code}))
	}
	if o.Message != "" {
		lines = append(lines, clienttext.Msg(c, "session.error.copyMessage", map[string]any{"message": o.Message}))
	}
	if o.ExecutionID != "" {
		lines = append(lines, clienttext.Msg(c, "session.error.copyExecution", map[string]any{"id": o.ExecutionID}))
	}
	return strings.Join(lines, "\n")
}

// FailureBanner shows the open session's failed execution above the
// composer: a neutral surface with the reason on one line and the actions
// that can resolve it. It renders the details dialog too, so both shells
// share one layout and one behavior. The caller decides whether the failure
// is visible (a stale projection never is) and owns the dismissal memory.
func FailureBanner(c *ui.Context, o FailureOptions) {
	t := c.Theme()
	summary := FailureSummary(c, o.Code, o.Message)
	if o.Density == DensityComfortable {
		// The phone stacks the actions under a two-line reason: one row
		// would squeeze the reason to a few characters at 390 DIP.
		container := ui.Column(c.Key("session-failure")).FillWidth().Gap(8).
			Padding(8, 8).PaddingLeft(12).Radius(12).
			Background(t.Surface).BorderWidth(1).BorderColor(t.Border)
		container.Children(func() {
			failureMessage(c, o, summary).FillWidth()
			ui.Row(c).Gap(8).AlignItems(ui.Center).Justify(ui.End).FillWidth().
				Children(func() { failureActions(c, o) })
		})
	} else {
		// The desktop keeps one row, as the reference does: the reason
		// shrinks, the actions keep their names.
		container := ui.Row(c.Key("session-failure")).FillWidth().Gap(8).AlignItems(ui.Center).
			Padding(8, 8).PaddingLeft(12).Radius(12).
			Background(t.Surface).BorderWidth(1).BorderColor(t.Border)
		container.Children(func() {
			failureMessage(c, o, summary).Grow(1)
			failureActions(c, o)
		})
	}
	if o.DetailsOpen != nil && *o.DetailsOpen {
		failureDetails(c, o, summary)
	}
}

// failureMessage is the reason line: the information icon and the summary,
// labelled as the alert it is.
func failureMessage(c *ui.Context, o FailureOptions, summary string) ui.Element {
	t := c.Theme()
	line := ui.Row(c).Gap(8).AlignItems(ui.Center).Role(ui.RoleAlert).Label(summary)
	line.Children(func() {
		ui.Icon(c, icons.Info).FontSize(16).TextColor(t.Text)
		text := ui.Text(c, summary).FontWeight(500)
		if o.Density == DensityComfortable {
			text.FontSize(16 * textScale(c)).MaxLines(2)
		} else {
			text.FontSize(13).SingleLine().Grow(1)
		}
	})
	return line
}

// failureActions builds the banner's action set. A configuration gap offers
// the settings path; every other failure offers the full reason and a copy.
func failureActions(c *ui.Context, o FailureOptions) {
	if FailureNeedsConfig(o.Code) {
		// A configuration gap points at settings. A shell without a
		// provider settings page (the phone) leaves the guidance in the
		// summary and keeps only the dismiss action.
		if o.OnConfigure != nil {
			if failureButton(c, o, "session-failure-configure",
				clienttext.Msg(c, "session.error.configure", nil)).Clicked() {
				o.OnConfigure()
			}
		}
	} else {
		if o.DetailsOpen != nil && (o.Message != "" || o.Code != "") {
			if failureButton(c, o, "session-failure-details",
				clienttext.Msg(c, "session.error.details", nil)).Clicked() {
				*o.DetailsOpen = true
			}
		}
		if o.OnCopy != nil && (o.Message != "" || o.Code != "") {
			label := clienttext.Msg(c, "session.error.copy", nil)
			if o.Copied != nil && *o.Copied {
				label = clienttext.Msg(c, "session.error.copied", nil)
			}
			if failureButton(c, o, "session-failure-copy", label).Clicked() {
				o.OnCopy(c, FailureCopyText(c, o))
			}
		}
	}
	if o.OnDismiss == nil {
		return
	}
	dismiss := clienttext.Msg(c, "session.error.dismiss", nil)
	options := QuietIconOptions{Density: o.Density}
	if QuietIcon(c, "session-failure-dismiss", dismiss, dismiss, icons.Close, options).Clicked() {
		o.OnDismiss()
	}
}

// failureButton is one banner action. The phone raises it to the minimum
// touch target; the desktop keeps the standard control height.
func failureButton(c *ui.Context, o FailureOptions, key, label string) ui.Element {
	button := ui.Button(c.Key(key), label)
	if o.Density == DensityComfortable {
		button.Height(44)
	}
	return button
}

// failureDetails shows the raw failure facts in a dialog: the localized
// summary, the server's message, the typed code, and the execution ID. The
// server's message stays verbatim here; the banner's summary may localize
// the same fact.
func failureDetails(c *ui.Context, o FailureOptions, summary string) {
	t := c.Theme()
	dialog, dismissed := Modal(c, "failure-details", o.DetailsOpen != nil && *o.DetailsOpen, func() {
		ui.Row(c).AlignItems(ui.Center).FillWidth().Children(func() {
			ui.Text(c, summary).FontSize(15).FontWeight(500).Grow(1).SingleLine()
			closeLabel := clienttext.Msg(c, "common.close", nil)
			if QuietIcon(c, "session-failure-details-close", closeLabel, closeLabel,
				icons.Close, QuietIconOptions{Density: o.Density}).Clicked() {
				*o.DetailsOpen = false
			}
		})
		ui.Text(c, clienttext.Msg(c, "session.error.detailsTitle", nil)).
			FontSize(12).TextColor(t.TextMuted)
		ui.Scroll(c).MaxHeight(320).FillWidth().Children(func() {
			ui.Column(c).Gap(8).FillWidth().Children(func() {
				if o.Message != "" {
					ui.Text(c, o.Message).FontSize(12).TextColor(t.TextMuted)
				}
				if o.Code != "" {
					ui.Text(c, clienttext.Msg(c, "session.error.code", map[string]any{"code": o.Code})).
						FontSize(11).TextColor(t.TextMuted)
				}
				if o.ExecutionID != "" {
					ui.Text(c, clienttext.Msg(c, "session.error.execution",
						map[string]any{"id": o.ExecutionID})).
						FontSize(11).TextColor(t.TextMuted).SingleLine().TruncateMiddle()
				}
			})
		})
	})
	dialog.Width(560).Label(summary)
	if dismissed && o.DetailsOpen != nil {
		*o.DetailsOpen = false
	}
}
