package ui

import (
	"log"
	"slices"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// failureCopyNotice is how long the copy action says it copied before the
// label returns to Copy.
const failureCopyNotice = 2 * time.Second

// visibleFailure is the open session's failed execution, when the shell may
// explain it. A stale projection is never trusted, and a running or
// successful execution has nothing to explain.
func (d *Desktop) visibleFailure() (string, clientcore.ExecutionFailure, bool) {
	_, proj, ok := d.activeSession()
	if !ok || proj.Stale {
		return "", clientcore.ExecutionFailure{}, false
	}
	failure, ok := proj.LastFailure()
	return string(proj.Session.ID), failure, ok
}

// failureBannerVisible reports whether the banner shows, the composer's todo
// capsule hides under the same gate, as the reference's status row hides
// under visibleError (ConversationComposer.tsx:3094).
func (d *Desktop) failureBannerVisible() bool {
	sessionID, failure, ok := d.visibleFailure()
	if !ok {
		return false
	}
	key := clientui.FailureKey(sessionID, clientui.FailureOptions{
		ExecutionID: failure.ExecutionID,
		Code:        failure.Code,
		Message:     failure.Message,
	})
	return !slices.Contains(d.failureDismissed, key)
}

// failureBanner shows why the open session's last execution failed, directly
// above the composer as an independent surface. The banner is not part of
// the transcript: a long history cannot scroll the reason away, and the
// empty assistant message a failed turn leaves is not shown as a reply.
func (d *Desktop) failureBanner(c *ui.Context) {
	sessionID, failure, ok := d.visibleFailure()
	if !ok {
		d.failureDetails = false
		return
	}
	options := clientui.FailureOptions{
		ExecutionID: failure.ExecutionID,
		Code:        failure.Code,
		Message:     failure.Message,
		Density:     clientui.DensityCompact,
	}
	key := clientui.FailureKey(sessionID, options)
	if key != d.failureKey {
		// A new failure is a new explanation: close the old details and
		// drop the old copy confirmation.
		d.failureKey = key
		d.failureDetails = false
		d.failureCopied = false
	}
	if slices.Contains(d.failureDismissed, key) {
		return
	}
	options.DetailsOpen = &d.failureDetails
	options.Copied = &d.failureCopied
	options.OnConfigure = func() {
		d.mu.Lock()
		d.settingsNav = settingsPage("providers")
		d.mu.Unlock()
		d.openSettings()
	}
	options.OnDismiss = func() {
		d.failureDismissed = clientui.DismissFailureKey(d.failureDismissed, key)
		d.failureDetails = false
	}
	options.OnCopy = d.copyFailure
	// The slot keeps the banner's independent surface off the composer card
	// by the reference's 24 DIP gap: 12 here plus the composer's own 12. Its
	// column shares the composer's gutter and max-w-6xl cap.
	slot := ui.Column(c.Key("session-failure-slot")).FillWidth().
		Padding(0, d.transcript.inset).PaddingBottom(clientui.Space12)
	slot.Children(func() {
		col := ui.Column(c).FillWidth().MaxWidth(clientui.TranscriptMaxWidth).
			AlignSelf(ui.Center)
		col.Children(func() {
			clientui.FailureBanner(c, options)
		})
	})
}

// copyFailure writes one failure's full text and confirms it in the banner's
// copy label. The clipboard callback runs off the UI thread, so the state
// change hops back to the main one.
func (d *Desktop) copyFailure(c *ui.Context, text string) {
	c.WriteClipboardThen(text, func(err error) {
		d.onMain(func() {
			if err != nil {
				log.Printf("ui: copy the failure: %v", err)
				return
			}
			d.failureCopied = true
			d.failureCopySeq++
			seq := d.failureCopySeq
			time.AfterFunc(failureCopyNotice, func() {
				d.onMain(func() {
					if d.failureCopySeq == seq {
						d.failureCopied = false
					}
				})
			})
		})
	})
}

// transcriptCopyNotice is how long a copied transcript row shows its
// confirmation.
const transcriptCopyNotice = 2 * time.Second

// copyTranscript writes one transcript row's text and confirms it on that
// row's copy button. The clipboard callback runs off the UI thread, so the
// state change hops back to the main one.
func (d *Desktop) copyTranscript(c *ui.Context, id, text string) {
	c.WriteClipboardThen(text, func(err error) {
		d.onMain(func() {
			if err != nil {
				log.Printf("ui: copy the transcript row: %v", err)
				return
			}
			if d.transcriptCopied == nil {
				d.transcriptCopied = map[string]bool{}
			}
			d.transcriptCopied[id] = true
			d.transcriptCopySeq++
			seq := d.transcriptCopySeq
			time.AfterFunc(transcriptCopyNotice, func() {
				d.onMain(func() {
					if d.transcriptCopySeq == seq {
						d.transcriptCopied = nil
					}
				})
			})
		})
	})
}
