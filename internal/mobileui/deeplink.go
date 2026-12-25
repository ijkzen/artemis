package mobileui

import (
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
)

// The artemis://pair deep link on mobile. mygo.json's urlSchemes entry puts
// the VIEW intent-filter in the Android manifest, and MyGo delivers both
// cold-start and warm-start VIEW intents to App.OnOpenURL, which Run wires
// to handlePairDeepLink. A link is parsed strictly before any network work
// and opens the shared probe/confirm sheet at the root of the shell.

const pairLinkRedeliverWindow = 15 * time.Second

func (m *Mobile) handlePairDeepLink(link string) {
	link = strings.TrimSpace(link)
	payload, err := clientkit.ParsePairLink(link)
	if err != nil {
		logf("refuse the pairing link: %v", err)
		return
	}
	m.mu.Lock()
	// Android may re-deliver the same Activity intent on recreation. A link
	// already being probed, confirmed, or claimed is never restarted; a
	// recently handled link within the window is idempotent too.
	if m.pasteOpen && m.pasteLink == link &&
		(m.pasteStage == "probing" || m.pasteStage == "ready" || m.pasteStage == "claiming") {
		m.mu.Unlock()
		if m.win != nil {
			m.win.Show()
		}
		return
	}
	if link == m.lastPairLink && time.Since(m.lastPairAt) < pairLinkRedeliverWindow && m.pasteStage == "done" {
		m.mu.Unlock()
		if m.win != nil {
			m.win.Show()
		}
		return
	}
	m.lastPairLink = link
	m.lastPairAt = time.Now()
	m.mu.Unlock()
	if m.win != nil {
		m.win.Show()
	}
	m.beginPairLinkConfirmation(link, payload)
}

// beginPairLinkConfirmation opens the shared probe/confirm sheet on a
// validated pair link, discarding any earlier dismissed sheet's leftovers.
// Both deep links and the QR scanner enter the claim pipeline here; deep-link
// re-delivery dedup stays with handlePairDeepLink.
func (m *Mobile) beginPairLinkConfirmation(link string, payload clientkit.PairingPayload) {
	m.mu.Lock()
	m.pasteLink = link
	m.pasteClaimed = ""
	m.pasteErr = ""
	m.pasteStage = ""
	m.pastePayload = clientkit.PairingPayload{}
	m.pasteProbe = clientkit.PairProbe{}
	m.pasteOpen = true
	m.mu.Unlock()
	m.probePaste(payload)
}
