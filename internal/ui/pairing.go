package ui

import (
	"log"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

// pairDialogWidth is the pairing confirmation modal's width. Long values
// (endpoints, fingerprints) middle-truncate inside it with the full value
// in their tooltip.
const pairDialogWidth = 520

// The artemis://pair deep link. The payload is validated before any network
// call, and it lands on a modal confirmation dialog over the main window:
// the endpoint and fingerprint it carries show first, a probe over the
// pinned certificate brings the server's identity, and only a confirmed
// pairing is claimed and stored. Nothing touches the registry or the secret
// store before that.

// probeState is where the confirmation's probe stands.
type probeState uint8

const (
	probeNone     probeState = iota
	probeProbing             // the probe is on its way
	probeVerified            // the certificate matched the link's fingerprint
	probeMismatch            // the certificate did not match, or the protocol did not
)

// pairConfirm is the confirmation screen's state: the validated payload,
// the probe, and the claim. The view reads it under the shell's lock; the
// probe and the claim run off the UI thread.
type pairConfirm struct {
	payload *clientkit.PairingPayload

	probed   probeState
	probeErr string
	// identity is what the probe answered: the server's version and the
	// protocol it speaks.
	serverVersion   string
	protocolVersion string

	claiming bool
	claimed  string
	err      string
}

// handleDeepLink validates one artemis:// link and opens the confirmation
// modal dialog. A malformed link is refused before any network call: nothing
// is shown but the log, nothing is stored.
func (d *Desktop) handleDeepLink(link string) {
	if d.cfg.OnDeepLink != nil {
		d.cfg.OnDeepLink(link)
		return
	}
	payload, err := clientkit.ParsePairLink(link)
	if err != nil {
		// The link is not ours to act on. It carries nothing to show: the
		// refusal is the log line, and the app carries on.
		log.Printf("ui: refuse a pairing link: %v", err)
		return
	}
	d.mu.Lock()
	d.pairConfirm = &pairConfirm{payload: &payload}
	d.mu.Unlock()
	// Reveal and focus the main window so the modal is visible even when the
	// window was hidden to the tray, minimized, or covered by Settings.
	d.onMain(func() {
		if d.win != nil {
			if d.win.IsMinimized() {
				d.win.Restore()
			}
			d.win.Show()
			d.win.Focus()
		}
	})
	// The probe runs as part of landing: the dialog shows the probed
	// identity, and the claim waits for the user's confirm.
	go d.probePair()
}

// dismissPair drops the confirmation: nothing was claimed, nothing stored.
// The main window's next frame stops building the modal.
func (d *Desktop) dismissPair() {
	d.mu.Lock()
	d.pairConfirm = nil
	d.mu.Unlock()
}

// pairConfirmLocked copies the confirmation's state under the shell's lock.
func (d *Desktop) pairConfirmLocked() pairConfirm {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pairConfirm == nil {
		return pairConfirm{}
	}
	return *d.pairConfirm
}

// repaintPairConfirm redraws the main window after an async probe or claim
// changes pairConfirm.
func (d *Desktop) repaintPairConfirm() {
	d.onMain(func() {})
}

// probePair asks the payload's endpoint who it is, over TLS pinned to the
// payload's fingerprint. It runs off the UI thread; the answer lands under
// the shell's lock and the view repaints it.
func (d *Desktop) probePair() {
	d.mu.Lock()
	confirm := d.pairConfirm
	if confirm == nil || confirm.probed == probeProbing || confirm.probed == probeVerified {
		d.mu.Unlock()
		return
	}
	payload := *confirm.payload
	confirm.probed = probeProbing
	confirm.probeErr = ""
	d.mu.Unlock()
	d.repaintPairConfirm()

	go func() {
		probe, err := clientkit.ProbePairIdentity(payload)
		d.mu.Lock()
		confirm := d.pairConfirm
		if confirm == nil || confirm.payload == nil || *confirm.payload != payload {
			d.mu.Unlock()
			return // the screen was dismissed while the probe ran
		}
		switch {
		case err == nil:
			confirm.probed = probeVerified
			confirm.serverVersion = probe.ServerVersion
			confirm.protocolVersion = probe.ProtocolVersion
		case isPinMismatch(err):
			confirm.probed = probeMismatch
			confirm.probeErr = msgNow("pair.mismatch", nil)
		default:
			confirm.probed = probeNone
			confirm.probeErr = err.Error()
		}
		d.mu.Unlock()
		d.repaintPairConfirm()
	}()
}

// isPinMismatch reports whether err is the pinned client's certificate
// refusal.
func isPinMismatch(err error) bool {
	return clientkit.IsPinMismatch(err)
}

// confirmPair claims the pairing code once the probe verified the server:
// the token it returns reaches the registry and the secret store, and the
// server attaches. It runs off the UI thread.
func (d *Desktop) confirmPair() {
	d.mu.Lock()
	confirm := d.pairConfirm
	if confirm == nil || confirm.probed != probeVerified || confirm.claiming {
		d.mu.Unlock()
		return
	}
	payload := *confirm.payload
	confirm.claiming = true
	d.mu.Unlock()
	d.repaintPairConfirm()

	go func() {
		claim, err := clientkit.ClaimPair(payload, clientkit.LocalDeviceInfo(clientkit.KindDesktop))
		if err != nil {
			d.mu.Lock()
			if confirm := d.pairConfirm; confirm != nil && confirm.payload != nil && *confirm.payload == payload {
				confirm.claiming = false
				confirm.err = err.Error()
			}
			d.mu.Unlock()
			d.repaintPairConfirm()
			return
		}
		// The pairing is real: store it. The pin is the payload's
		// fingerprint — the certificate the probe verified — and the link
		// kind is what the claim fixed. The claim's mark lands only once
		// the token is in the store and the registry entry is durable.
		_, addErr := d.AddServer(pairedSpec(payload, claim))
		d.mu.Lock()
		if confirm := d.pairConfirm; confirm != nil && confirm.payload != nil && *confirm.payload == payload {
			confirm.claiming = false
			switch {
			case addErr != nil:
				log.Printf("ui: store the paired server: %v", addErr)
				confirm.err = addErr.Error()
			default:
				confirm.claimed = claim.DeviceName
				confirm.err = ""
			}
		}
		d.mu.Unlock()
		d.repaintPairConfirm()
	}()
}

// pairConfirmDialog is the pairing confirmation's desktop modal: the
// payload it carries, the probe's answer, and the actions. Escape or the
// backdrop dismisses it the way Cancel does.
func (d *Desktop) pairConfirmDialog(c *ui.Context) {
	open := d.pairConfirmLocked().payload != nil
	if !open {
		return
	}
	t := c.Theme()
	title := msg(c, "pair.title", nil)
	dialog, dismissed := clientui.Modal(c, "pair-confirm", &open, func() {
		d.mu.Lock()
		// The state is copied under the lock: the probe and the claim mutate
		// the fields off the UI thread.
		var confirm pairConfirm
		pending := d.pairConfirm != nil
		if pending {
			confirm = *d.pairConfirm
		}
		d.mu.Unlock()
		if !pending {
			return
		}
		ui.Text(c, title).Bold().FontSize(15).Role(ui.RoleHeading).Level(2)
		ui.Row(c).Gap(8).Children(func() {
			// A relay payload pairs through the relay: the dialog names
			// the connection path it will dial.
			label, endpoint := msg(c, "pair.endpoint", nil), confirm.payload.Endpoint
			if confirm.payload.OverRelay() {
				label, endpoint = msg(c, "pair.relay", nil), confirm.payload.RelayURL
			}
			ui.Text(c, label).TextColor(t.TextMuted)
			ep := ui.Text(c, endpoint).Grow(1).SingleLine().TruncateMiddle()
			clientui.Tooltip(c, ep, endpoint)
		})
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, msg(c, "pair.fingerprint", nil)).TextColor(t.TextMuted)
			fp := ui.Text(c, confirm.payload.Fingerprint).Grow(1).SingleLine().TruncateMiddle().FontSize(12)
			clientui.Tooltip(c, fp, confirm.payload.Fingerprint)
		})
		ui.Row(c).Gap(8).Children(func() {
			ui.Text(c, msg(c, "pair.code", nil)).TextColor(t.TextMuted)
			ui.Text(c, shortID(confirm.payload.Code)).FontSize(12)
		})

		// The probe's answer, announced as it changes.
		switch confirm.probed {
		case probeProbing:
			ui.Text(c, msg(c, "pair.probing", nil)).TextColor(t.TextMuted).
				Role(ui.RoleStatus).Label(msg(c, "pair.probing", nil))
		case probeVerified:
			ui.Text(c, msg(c, "pair.identity", map[string]any{
				"server": confirm.serverVersion, "protocol": confirm.protocolVersion,
			})).Role(ui.RoleStatus).Label(msg(c, "pair.identity", map[string]any{
				"server": confirm.serverVersion, "protocol": confirm.protocolVersion,
			}))
		case probeMismatch:
			ui.Text(c, confirm.probeErr).TextColor(t.Danger).
				Role(ui.RoleAlert).Label(confirm.probeErr)
		}
		if confirm.err != "" {
			ui.Text(c, confirm.err).TextColor(t.Danger).
				Role(ui.RoleAlert).Label(confirm.err)
		}
		if confirm.claimed != "" {
			ui.Text(c, msg(c, "pair.done", nil)).TextColor(t.Success)
		}

		ui.Row(c).Gap(8).AlignItems(ui.Center).Justify(ui.End).Children(func() {
			if ui.Button(c, msg(c, "pair.cancel", nil)).Clicked() {
				d.dismissPair()
			}
			if confirm.claimed != "" {
				if ui.PrimaryButton(c, msg(c, "pair.close", nil)).Clicked() {
					d.dismissPair()
				}
				return
			}
			pair := ui.PrimaryButton(c, msg(c, "pair.confirm", nil))
			// A mismatch is terminal for the link: the fingerprint it
			// carries is the identity, and the certificate refused it.
			// A failed network probe can be pressed again.
			busy := confirm.probed == probeProbing || confirm.claiming
			terminal := confirm.probed == probeMismatch
			if busy || terminal {
				pair.Disabled(true)
			}
			if pair.Clicked() && !busy && !terminal {
				if confirm.probed == probeVerified {
					d.confirmPair()
				} else {
					d.probePair()
				}
			}
		})
	})
	dialog.Width(pairDialogWidth).Label(title)
	if dismissed {
		d.dismissPair()
	}
}

// pairedSpec shapes one claimed pairing into the server the shell stores:
// the pin is the payload's fingerprint, and the link kind is what the
// claim fixed — a direct payload stores the server's endpoint, a relay
// payload the relay's connection path with the relay ticket beside the
// device token.
func pairedSpec(payload clientkit.PairingPayload, claim clientkit.PairClaim) AddServerSpec {
	spec := AddServerSpec{
		Name:     clientkit.PairedServerName(payload, claim),
		Pin:      payload.Fingerprint,
		Token:    claim.Token,
		DeviceID: claim.DeviceID,
	}
	if payload.OverRelay() {
		spec.Endpoint = clientkit.TrimEndpoint(payload.RelayURL)
		spec.Link = clientcore.LinkRelay
		spec.RelayID = payload.RelayID
		spec.RelayTicket = claim.RelayTicket
		return spec
	}
	spec.Endpoint = clientkit.TrimEndpoint(payload.Endpoint)
	spec.Link = clientcore.LinkDirect
	return spec
}
