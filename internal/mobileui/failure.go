package mobileui

import (
	"log"
	"slices"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// failureCopyNotice is how long the copy action says it copied before the
// label returns to Copy.
const failureCopyNotice = 2 * time.Second

// failureBanner shows why the open session's last execution failed, directly
// above the composer. The phone has no provider settings page yet, so the
// banner offers details, copy, and dismiss; the configuration path stays on
// the desktop.
func (m *Mobile) failureBanner(c *ui.Context) {
	_, proj, ok := m.activeSession()
	if !ok || proj.Stale {
		m.failureDetails = false
		return
	}
	failure, ok := proj.LastFailure()
	if !ok {
		m.failureDetails = false
		return
	}
	options := clientui.FailureOptions{
		ExecutionID: failure.ExecutionID,
		Code:        failure.Code,
		Message:     failure.Message,
		Density:     clientui.DensityComfortable,
	}
	key := clientui.FailureKey(string(proj.Session.ID), options)
	if key != m.failureKey {
		m.failureKey = key
		m.failureDetails = false
		m.failureCopied = false
	}
	if slices.Contains(m.failureDismissed, key) {
		return
	}
	options.DetailsOpen = &m.failureDetails
	options.Copied = &m.failureCopied
	options.OnDismiss = func() {
		m.failureDismissed = clientui.DismissFailureKey(m.failureDismissed, key)
		m.failureDetails = false
	}
	options.OnCopy = m.copyFailure
	ui.Column(c.Key("session-failure-slot")).FillWidth().Padding(0, 16).PaddingBottom(16).
		Children(func() {
			clientui.FailureBanner(c, options)
		})
}

// failureBannerVisible reports whether the failure banner shows, the
// composer's status capsules hide under the same gate.
func (m *Mobile) failureBannerVisible() bool {
	_, proj, ok := m.activeSession()
	if !ok || proj.Stale {
		return false
	}
	failure, ok := proj.LastFailure()
	if !ok {
		return false
	}
	key := clientui.FailureKey(string(proj.Session.ID), clientui.FailureOptions{
		ExecutionID: failure.ExecutionID,
		Code:        failure.Code,
		Message:     failure.Message,
		Density:     clientui.DensityComfortable,
	})
	return !slices.Contains(m.failureDismissed, key)
}

// copyFailure writes one failure's full text and confirms it in the banner's
// copy label. The clipboard callback runs off the UI thread, so the state
// change hops back to the main one.
func (m *Mobile) copyFailure(c *ui.Context, text string) {
	c.WriteClipboardThen(text, func(err error) {
		m.onMain(func() {
			if err != nil {
				log.Printf("mobileui: copy the failure: %v", err)
				return
			}
			m.failureCopied = true
			m.failureCopySeq++
			seq := m.failureCopySeq
			time.AfterFunc(failureCopyNotice, func() {
				m.onMain(func() {
					if m.failureCopySeq == seq {
						m.failureCopied = false
					}
				})
			})
		})
	})
}
