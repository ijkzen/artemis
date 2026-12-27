package mobileui

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

// mobileServerStateDot draws one tile's state dot: filled while the server
// is live and a hollow ring while it is not, so the state reads by shape
// as well as by color.
func mobileServerStateDot(c *ui.Context, state clientkit.State) {
	t := c.Theme()
	dot := ui.Box(c).Width(6).Height(6).Radius(3)
	if state == clientkit.StateLive {
		dot.Background(stateDotColor(t, state))
		return
	}
	dot.BorderWidth(1).BorderColor(stateDotColor(t, state))
}

// mobileServerConnectionText names a connection state for the tile's meta
// line, with the same keys the switcher uses.
func mobileServerConnectionText(c *ui.Context, state clientkit.State) string {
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

// copyText puts one value on the clipboard: a pairing link, or the code
// beside it.
func copyText(text string) {
	_ = mygo.Clipboard.Write(transfer.New(transfer.NewItem(
		transfer.Bytes(transfer.Text, []byte(text)),
	)))
}

// The Servers settings' working half: the saved servers and the active
// server's paired devices, each a horizontal tile list with its menu, and
// the sheets behind them — the manual add, the paste-link draft, the
// invite, the rename, and the two removal confirmations. The view shapes
// the tiles; the workers here run off the UI thread like the shell's other
// calls.

// relayTokenMask stands in for the write-only token in the read-only sheet.
const relayTokenMask = "••••••••"

// mobileRelayForm is the relay sheet's edit draft: token holds only what the
// user types in edit state and stays empty outside edit.
type mobileRelayForm struct {
	url     string
	relayID string
	token   string
}

// ready reports whether edit state has enough to submit; an already
// configured relay keeps its stored token when token is left blank.
func (f *mobileRelayForm) ready(configured bool) bool {
	return strings.TrimSpace(f.url) != "" &&
		strings.TrimSpace(f.relayID) != "" &&
		(configured || strings.TrimSpace(f.token) != "")
}

// mobileAddServerForm is the manual add's draft. Memory-only: the token
// reaches only the secret store, through AddServer.
type mobileAddServerForm struct {
	name     string
	endpoint string
	pin      string
	token    string
}

// complete reports whether the form has everything AddServer asks for.
func (f *mobileAddServerForm) complete() bool {
	return strings.TrimSpace(f.name) != "" &&
		strings.TrimSpace(f.endpoint) != "" &&
		strings.TrimSpace(f.pin) != "" &&
		strings.TrimSpace(f.token) != ""
}

// serverDeviceRow is one paired device for the clients card.
type serverDeviceRow struct {
	id         clientcore.ID
	name       string
	revoked    int64
	os         string
	osVersion  string
	hostname   string
	appVersion string
	clientKind string
}

// platformLine renders the platform facts a device reported, the way the
// desktop's tiles do. The client line is built in the view, where the kind
// label reads in the page's language.
func (r serverDeviceRow) platformLine() string {
	return clientui.DevicePlatformLine(r.os, r.osVersion, r.hostname)
}

// refreshDevices fetches the active server's paired devices through a
// single-flight gate on server.DevicesStamp (mirrors the desktop page):
// initial build fetches, then every devices.changed feed event or feed
// reconnect silently refetches and swaps rows in place.
func (m *Mobile) refreshDevices(server *clientcore.ServerCore) {
	serverID := server.ID()
	stamp := server.DevicesStamp()
	m.mu.Lock()
	tok, start := clientcore.BeginFetchGate(&m.devicesTried, serverID, stamp)
	m.mu.Unlock()
	if !start {
		return
	}
	go func() {
		list, err := server.Connection().Devices(context.Background())
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if !clientcore.DoneFetchGate(&m.devicesTried, serverID, tok) {
				return
			}
			if err != nil {
				m.devicesErr = err.Error()
				return
			}
			m.devicesErr = ""
			if m.serverDevices == nil {
				m.serverDevices = map[string][]serverDeviceRow{}
			}
			rows := make([]serverDeviceRow, 0, len(list.Items))
			for _, device := range list.Items {
				metadata := clientcore.DeviceMetadataFromWire(device.Metadata)
				rows = append(rows, serverDeviceRow{
					id:         device.ID,
					name:       device.Name,
					revoked:    device.RevokedAt.Or(0),
					os:         metadata.Os,
					osVersion:  metadata.OsVersion,
					hostname:   metadata.Hostname,
					appVersion: metadata.AppVersion,
					clientKind: metadata.ClientKind,
				})
			}
			m.serverDevices[serverID] = rows
		})
	}()
}

// mobileAddSpec is one server the user adds, the desktop's spec shape: a
// named link to an endpoint, pinned, authorized by a device token, with the
// relay link's connection path when the pairing rode the relay.
type mobileAddSpec struct {
	Name        string
	Endpoint    string
	Pin         string
	Token       string
	DeviceID    string
	Link        clientcore.ServerLinkKind
	RelayID     string
	RelayTicket string
}

// AddServer adds a server to the registry and attaches to it, the
// desktop's path: the stable ID is the pin, the token reaches the secret
// store alone, and the entry's device ID feeds the facts this client
// reports.
func (m *Mobile) AddServer(spec mobileAddSpec) (string, error) {
	if spec.Token == "" {
		return "", errors.New("mobileui: a device token is required")
	}
	if _, err := clientcore.ParsePin(spec.Pin); err != nil {
		return "", err
	}
	link := spec.Link
	if link == "" {
		link = clientcore.LinkDirect
	}
	entry := clientcore.ServerEntry{
		ID:       spec.Pin,
		Name:     spec.Name,
		Endpoint: spec.Endpoint,
		Pin:      spec.Pin,
		DeviceID: clientcore.ParseDeviceID(spec.DeviceID),
		Link:     link,
		RelayID:  spec.RelayID,
	}
	if err := m.registry.Put(entry); err != nil {
		return "", err
	}
	if err := m.secrets().Put(entry.ID, spec.Token); err != nil {
		return "", fmt.Errorf("mobileui: store the device token: %w", err)
	}
	if spec.RelayTicket != "" {
		if err := clientcore.StoreRelayTicket(m.secrets(), entry.ID, spec.RelayTicket); err != nil {
			return "", fmt.Errorf("mobileui: store the relay ticket: %w", err)
		}
	}
	if _, err := m.core.Server(entry.ID); err == nil {
		m.core.Detach(entry.ID)
	}
	if _, err := m.attachEntry(entry); err != nil {
		return "", err
	}
	m.setServerName(entry.ID, entry.Name)
	m.mu.Lock()
	selectActive := m.activeServerID == ""
	if selectActive {
		m.activeServerID = entry.ID
	}
	m.mu.Unlock()
	if selectActive {
		m.saveNavigation()
	}
	return entry.ID, nil
}

// RenameServer renames one registry entry: the stable ID stays, the
// display name changes everywhere the shell shows it.
func (m *Mobile) RenameServer(serverID, name string) error {
	entry, ok := m.registry.Get(serverID)
	if !ok {
		return fmt.Errorf("mobileui: unknown server %s", shortID(serverID))
	}
	entry.Name = name
	if err := m.registry.Put(entry); err != nil {
		return err
	}
	m.setServerName(serverID, name)
	return nil
}

// RemoveServer removes one registry entry: the device leaves the server
// while its token still works, then the attach drops, the entry goes, and
// its device token and relay ticket go with it. The revoke is best
// effort, like the desktop's.
func (m *Mobile) RemoveServer(serverID string) {
	go func() {
		if entry, ok := m.registry.Get(serverID); ok && entry.DeviceID != "" {
			if server, err := m.core.Server(serverID); err == nil {
				state := server.State()
				if state == clientkit.StateLive || state == clientkit.StateDegraded {
					_ = server.Connection().RevokeDevice(context.Background(), string(entry.DeviceID))
				}
			}
		}
		m.core.Detach(serverID)
		removeErr := m.registry.Remove(serverID)
		secretErr := m.secrets().Delete(serverID)
		ticketErr := clientcore.DeleteRelayTicket(m.secrets(), serverID)
		if removeErr != nil || secretErr != nil || ticketErr != nil {
			log.Printf("mobileui: remove the server %s: %v / %v / %v", shortID(serverID), removeErr, secretErr, ticketErr)
		}
		m.onMain(func() { m.queueSessionsNav("finish-remove-server", serverID) })
	}()
}

// submitAddServer adds the add sheet's server off the UI thread. The
// worker records its outcome under mu; the view applies it on the next
// build.
func (m *Mobile) submitAddServer() {
	m.mu.Lock()
	form := m.addServer
	m.addServerDone = false
	m.addServerErr = ""
	m.mu.Unlock()
	go func() {
		spec := mobileAddSpec{
			Name:     strings.TrimSpace(form.name),
			Endpoint: strings.TrimSpace(form.endpoint),
			Pin:      strings.TrimSpace(form.pin),
			Token:    strings.TrimSpace(form.token),
		}
		_, err := m.AddServer(spec)
		m.mu.Lock()
		if err != nil {
			m.addServerErr = err.Error()
			m.mu.Unlock()
			m.onMain(func() {})
			return
		}
		m.addServerDone = true
		m.mu.Unlock()
		m.onMain(func() {})
	}()
}

// openRename targets one rename: a server entry, or a device on a server.
func (m *Mobile) openRename(current, serverID, deviceID string) {
	m.mu.Lock()
	m.renameOpen = true
	m.renameErr = ""
	m.renameBusy = false
	m.renameValue = current
	m.renameServerID = serverID
	m.renameDeviceID = deviceID
	m.mu.Unlock()
}

// closeRename drops the rename sheet and its draft state, whatever closed
// it: the cancel button, or Escape in the field.
func (m *Mobile) closeRename() {
	m.mu.Lock()
	m.renameOpen = false
	m.renameErr = ""
	m.renameBusy = false
	m.mu.Unlock()
}

// submitRename applies the rename off the UI thread and refetches the
// devices on a device rename. The busy mark keeps a slow link from
// double-firing the write while the sheet's field and save sit disabled.
func (m *Mobile) submitRename() {
	m.mu.Lock()
	if m.renameBusy || strings.TrimSpace(m.renameValue) == "" {
		m.mu.Unlock()
		return
	}
	name := strings.TrimSpace(m.renameValue)
	serverID := m.renameServerID
	deviceID := m.renameDeviceID
	m.renameBusy = true
	m.renameErr = ""
	m.mu.Unlock()
	go func() {
		var err error
		switch {
		case deviceID != "":
			server, serverErr := m.core.Server(serverID)
			if serverErr != nil {
				err = serverErr
				break
			}
			_, err = server.Connection().RenameDevice(context.Background(), deviceID, name)
			if err == nil {
				m.onMain(func() {
					if server, serverErr := m.core.Server(serverID); serverErr == nil {
						m.mu.Lock()
						delete(m.serverDevices, server.ID())
						clientcore.ResetFetchGate(&m.devicesTried, server.ID())
						m.mu.Unlock()
						m.refreshDevices(server)
					}
				})
			}
		default:
			err = m.RenameServer(serverID, name)
		}
		m.mu.Lock()
		m.renameBusy = false
		if err != nil {
			m.renameErr = err.Error()
			m.mu.Unlock()
			m.onMain(func() {})
			return
		}
		m.renameOpen = false
		m.renameErr = ""
		m.mu.Unlock()
		m.onMain(func() {})
	}()
}

// mintPairing mints one direct pairing code and its link, then opens the
// invite sheet.
func (m *Mobile) mintPairing(server *clientcore.ServerCore, kind string) {
	serverID := server.ID()
	m.mu.Lock()
	m.pairBusy = true
	m.pairErr = ""
	m.inviteOpen = true
	m.mu.Unlock()
	go func() {
		grant, err := server.Connection().PairWithKind(context.Background(), kind)
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.pairBusy = false
			if err != nil {
				m.pairErr = err.Error()
				return
			}
			if m.pairLinks == nil {
				m.pairLinks = map[string]string{}
			}
			if m.pairCodes == nil {
				m.pairCodes = map[string]string{}
			}
			m.pairLinks[serverID] = grant.PairLink.Or("")
			m.pairCodes[serverID] = grant.Code
			if grant.PairLink.Or("") == "" {
				m.pairErr = msgNow("settings.servers.noLink", nil)
			}
		})
	}()
}

// revokeDevice revokes one paired device and refetches the list.
func (m *Mobile) revokeDevice(server *clientcore.ServerCore, device string) {
	serverID := server.ID()
	go func() {
		err := server.Connection().RevokeDevice(context.Background(), device)
		m.onMain(func() {
			m.mu.Lock()
			if err != nil {
				m.devicesErr = err.Error()
				m.mu.Unlock()
				return
			}
			m.devicesErr = ""
			delete(m.serverDevices, serverID)
			clientcore.ResetFetchGate(&m.devicesTried, serverID)
			m.mu.Unlock()
			if server, err := m.core.Server(serverID); err == nil {
				m.refreshDevices(server)
			}
		})
	}()
}

// probePaste checks a pasted pairing link's server before anything is
// stored: the probe runs off the UI thread, and the sheet shows the
// identity it verified.
func (m *Mobile) probePaste(payload clientkit.PairingPayload) {
	m.mu.Lock()
	m.pastePayload = payload
	m.pasteStage = "probing"
	m.pasteErr = ""
	m.mu.Unlock()
	// No synchronous m.onMain here: UI button callers run inside the build
	// pass (click schedules its own repaint and a nested headless onMain
	// would deadlock on viewMu), and the worker below repaints on landing.
	go func() {
		probe, err := clientkit.ProbePairIdentity(payload)
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			switch {
			case err != nil:
				m.pasteStage = ""
				m.pasteErr = err.Error()
			default:
				m.pasteStage = "ready"
				m.pasteProbe = probe
			}
		})
	}()
}

// claimPaste redeems the probed payload and stores the server: a direct
// payload pairs direct, a relay payload stores the relay's connection path
// with the relay ticket beside the device token.
func (m *Mobile) claimPaste() {
	m.mu.Lock()
	payload := m.pastePayload
	if m.pasteStage != "ready" {
		m.mu.Unlock()
		return
	}
	m.pasteStage = "claiming"
	m.mu.Unlock()
	// Same no-synchronous-onMain rule as probePaste (safe from button build
	// callbacks); worker outcome frames below repaint via m.onMain.
	go func() {
		claim, err := clientkit.ClaimPair(payload, clientkit.LocalDeviceInfo(clientkit.KindMobile))
		if err != nil {
			m.onMain(func() {
				m.mu.Lock()
				m.pasteStage = "ready"
				m.pasteErr = err.Error()
				m.mu.Unlock()
			})
			return
		}
		spec := mobileAddSpec{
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
		} else {
			spec.Endpoint = clientkit.TrimEndpoint(payload.Endpoint)
			spec.Link = clientcore.LinkDirect
		}
		_, addErr := m.AddServer(spec)
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			switch {
			case addErr != nil:
				log.Printf("mobileui: store the paired server: %v", addErr)
				m.pasteStage = "ready"
				m.pasteErr = addErr.Error()
			default:
				m.pasteStage = "done"
				m.pasteClaimed = claim.DeviceName
				m.pasteErr = ""
			}
		})
	}()
}

// relayPairLinkText names one pair_link selection for read-only display.
func relayPairLinkText(c *ui.Context, mode string) string {
	switch mode {
	case "relay":
		return msg(c, "settings.servers.relayPairRelay", nil)
	case "direct":
		return msg(c, "settings.servers.relayPairDirect", nil)
	default:
		return msg(c, "settings.servers.relayPairAuto", nil)
	}
}

// relaySheet is the relay setting, the touch shape of the desktop's dialog:
// read-only label/value rows with Clear and Edit when configured, three
// labelled fields with Cancel and Apply in edit, and a two-button inline
// confirmation before clearing.
func (m *Mobile) relaySheet(c *ui.Context) {
	if m.relayOpen {
		m.buildRelaySheet(c)
		return
	}
	m.mu.Lock()
	m.relayClearAsk = false
	m.relayErr = ""
	m.relayNote = ""
	m.relayLoadSeq++
	m.mu.Unlock()
}

func (m *Mobile) buildRelaySheet(c *ui.Context) {
	server, _, ok := m.activeServer()
	if !ok {
		m.closeRelay()
		return
	}
	t := c.Theme()
	m.mu.Lock()
	loading := m.relayLoading
	loaded := m.relayLoaded
	editing := m.relayEditing
	clearAsk := m.relayClearAsk
	saved := m.relaySaved
	busy := m.relayBusy
	relayErr := m.relayErr
	note := m.relayNote
	ready := m.relayForm.ready(saved.Configured)
	m.mu.Unlock()

	editMode := editing
	textSize := 13 * clientui.TextScale(c)
	m.settingsSheet(c, &m.relayOpen, msg(c, "settings.servers.relayTitle", nil), func() {
		switch {
		case clearAsk:
			ui.Text(c, msg(c, "settings.servers.relayClearHint", nil)).
				FontSize(textSize).TextColor(t.TextMuted).LineHeight(1.5)
			if relayErr != "" {
				ui.Text(c, relayErr).FontSize(textSize).TextColor(t.Danger).
					LineHeight(1.5).Role(ui.RoleAlert)
			}
			settingsButtons(c, settingsActions{
				cancelKey: "relay-cancel", cancelLabel: msg(c, "common.cancel", nil),
				cancelDisabled: busy,
				onCancel: func() {
					m.mu.Lock()
					m.relayClearAsk = false
					m.mu.Unlock()
				},
				actionKey: "relay-clear-confirm", actionLabel: msg(c, "settings.servers.relayClearConfirm", nil),
				actionDisabled: busy, actionDanger: true,
				onAction: func() { m.clearRelay(server) },
			})

		case editMode:
			urlLabel := msg(c, "settings.servers.relayFieldURL", nil)
			idLabel := msg(c, "settings.servers.relayFieldID", nil)
			tokenLabel := msg(c, "settings.servers.relayFieldToken", nil)
			clientui.SettingsField(c, urlLabel, func() {
				settingsInput(c, "relay-url", &m.relayForm.url, urlLabel,
					msg(c, "settings.servers.relayExampleURL", nil)).FillWidth().Disabled(busy)
			})
			clientui.SettingsField(c, idLabel, func() {
				settingsInput(c, "relay-id", &m.relayForm.relayID, idLabel,
					msg(c, "settings.servers.relayExampleID", nil)).FillWidth().Disabled(busy)
			})
			tokenPlaceholder := ""
			if saved.Configured {
				tokenPlaceholder = msg(c, "settings.servers.relayTokenKeep", nil)
			}
			clientui.SettingsField(c, tokenLabel, func() {
				settingsInput(c, "relay-token", &m.relayForm.token, tokenLabel, tokenPlaceholder).
					FillWidth().Password().Disabled(busy)
			})
			if relayErr != "" {
				if !loaded {
					ui.Row(c).FillWidth().Gap(clientui.Space8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, relayErr).Grow(1).FontSize(textSize).TextColor(t.Danger).Role(ui.RoleAlert)
						btn := clientui.TouchButton(c, clientui.TouchButtonOptions{
							Key: "relay-retry", Label: msg(c, "settings.servers.relayRetry", nil), Disabled: busy,
						})
						if btn.Clicked() {
							m.retryRelaySheetLoad(server)
						}
					})
				} else {
					ui.Text(c, relayErr).FontSize(textSize).TextColor(t.Danger).
						LineHeight(1.5).Role(ui.RoleAlert)
				}
			}
			if note != "" {
				ui.Text(c, note).FontSize(textSize).TextColor(t.TextMuted)
			}
			settingsButtons(c, settingsActions{
				cancelKey: "relay-cancel", cancelLabel: msg(c, "common.cancel", nil),
				cancelDisabled: busy, onCancel: m.cancelRelayEdit,
				actionKey: "relay-set", actionLabel: msg(c, "settings.servers.relaySet", nil),
				actionDisabled: busy || !ready,
				onAction:       func() { m.submitRelay(server) },
			})

		default:
			ui.Column(c).FillWidth().Gap(clientui.Space8).Children(func() {
				clientui.KeyValueRow(c, msg(c, "settings.servers.relayFieldURL", nil),
					m.relayForm.url, textSize)
				clientui.KeyValueRow(c, msg(c, "settings.servers.relayFieldID", nil),
					m.relayForm.relayID, textSize)
				clientui.KeyValueRow(c, msg(c, "settings.servers.relayFieldToken", nil),
					relayTokenMask, textSize)
				clientui.KeyValueRow(c, msg(c, "settings.servers.relayPairLinkLabel", nil),
					relayPairLinkText(c, saved.PairLink), textSize)
			})
			if relayErr != "" {
				ui.Text(c, relayErr).FontSize(textSize).TextColor(t.Danger).
					LineHeight(1.5).Role(ui.RoleAlert)
			}
			if note != "" {
				ui.Text(c, note).FontSize(textSize).TextColor(t.TextMuted)
			}
			onClear := func() {
				m.mu.Lock()
				m.relayClearAsk = true
				m.relayNote = ""
				m.relayErr = ""
				m.mu.Unlock()
			}
			clearSpec := clientui.TouchButtonOptions{
				Key: "relay-clear", Label: msg(c, "settings.servers.relayClearAction", nil),
				Destructive: true, Disabled: loading || busy || !saved.Configured,
			}
			editSpec := clientui.TouchButtonOptions{
				Key: "relay-edit", Label: msg(c, "settings.servers.relayEdit", nil),
				Primary: true, Disabled: loading || busy,
			}
			if clientui.TextScale(c) > 1.25 {
				ui.Column(c).FillWidth().Gap(clientui.Space8).Children(func() {
					if clientui.TouchButton(c, clearSpec).FillWidth().Clicked() {
						onClear()
					}
					if clientui.TouchButton(c, editSpec).FillWidth().Clicked() {
						m.beginRelayEdit()
					}
				})
				return
			}
			ui.Row(c).FillWidth().Justify(ui.SpaceBetween).Children(func() {
				if clientui.TouchButton(c, clearSpec).Clicked() {
					onClear()
				}
				if clientui.TouchButton(c, editSpec).Clicked() {
					m.beginRelayEdit()
				}
			})
		}
	})
}

// openRelaySheet opens the relay sheet and loads the current stanza off
// the UI thread.
func (m *Mobile) openRelaySheet(server *clientcore.ServerCore) {
	m.mu.Lock()
	m.relayLoadSeq++
	seq := m.relayLoadSeq
	m.relayOpen = true
	m.relayLoading = true
	m.relayLoaded = false
	m.relayEditing = false
	m.relayClearAsk = false
	m.relayBusy = false
	m.relayErr = ""
	m.relayNote = ""
	m.relaySaved = clientkit.RelayStanzaInfo{PairLink: "auto"}
	m.relayForm = mobileRelayForm{}
	m.mu.Unlock()
	m.loadRelaySheetSettings(server, seq)
}

func (m *Mobile) retryRelaySheetLoad(server *clientcore.ServerCore) {
	m.mu.Lock()
	m.relayLoadSeq++
	seq := m.relayLoadSeq
	m.relayLoading = true
	m.relayErr = ""
	m.mu.Unlock()
	m.loadRelaySheetSettings(server, seq)
}

func (m *Mobile) loadRelaySheetSettings(server *clientcore.ServerCore, seq uint64) {
	go func() {
		info, err := server.Connection().GetRelayConfig(context.Background())
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if !m.relayOpen || seq != m.relayLoadSeq {
				return
			}
			m.relayLoading = false
			if err != nil {
				m.relayLoaded = false
				m.relayEditing = true
				m.relayErr = err.Error()
				return
			}
			m.relayLoaded = true
			m.relayErr = ""
			m.applyRelayInfoLocked(info)
		})
	}()
}

// applyRelayInfoLocked installs a confirmed stanza and selects the
// matching default state: read-only when configured, edit when empty.
func (m *Mobile) applyRelayInfoLocked(info *clientkit.RelayStanzaInfo) {
	pairLink := info.PairLink
	if pairLink == "" {
		pairLink = "auto"
	}
	m.relaySaved = clientkit.RelayStanzaInfo{
		Configured: info.Configured,
		URL:        info.URL,
		RelayID:    info.RelayID,
		Name:       info.Name,
		PairLink:   pairLink,
	}
	m.relayForm.url = info.URL
	m.relayForm.relayID = info.RelayID
	m.relayForm.token = ""
	m.relayClearAsk = false
	m.relayEditing = !info.Configured
}

func (m *Mobile) beginRelayEdit() {
	m.mu.Lock()
	m.relayEditing = true
	m.relayClearAsk = false
	m.relayErr = ""
	m.relayNote = ""
	m.relayForm.url = m.relaySaved.URL
	m.relayForm.relayID = m.relaySaved.RelayID
	m.relayForm.token = ""
	m.mu.Unlock()
}

func (m *Mobile) cancelRelayEdit() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.relaySaved.Configured {
		m.relayOpen = false
		m.relayLoadSeq++
		m.relayErr = ""
		m.relayNote = ""
		return
	}
	m.applyRelayInfoLocked(&m.relaySaved)
	m.relayErr = ""
	m.relayNote = ""
}

// closeRelay drops the relay sheet and its feedback, whatever closed it.
func (m *Mobile) closeRelay() {
	m.mu.Lock()
	m.relayOpen = false
	m.relayLoadSeq++
	m.relayLoading = false
	m.relayClearAsk = false
	m.relayErr = ""
	m.relayNote = ""
	m.mu.Unlock()
}

// submitRelay writes the stanza off the UI thread and, on success, swaps
// the open sheet back to read-only with the saved values and a masked token.
func (m *Mobile) submitRelay(server *clientcore.ServerCore) {
	m.mu.Lock()
	if m.relayBusy {
		m.mu.Unlock()
		return
	}
	in := clientkit.RelayUpdateInput{
		URL:      strings.TrimSpace(m.relayForm.url),
		RelayID:  strings.TrimSpace(m.relayForm.relayID),
		Token:    strings.TrimSpace(m.relayForm.token),
		Name:     m.relaySaved.Name,
		PairLink: m.relaySaved.PairLink,
	}
	if in.PairLink == "" {
		in.PairLink = "auto"
	}
	m.relayBusy = true
	m.relayErr = ""
	m.relayNote = ""
	m.mu.Unlock()
	go func() {
		status, err := server.Connection().SetRelayConfig(context.Background(), in)
		if err == nil {
			m.refreshRelayMeta(server)
		}
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.relayBusy = false
			if err != nil {
				m.relayErr = err.Error()
				return
			}
			url, relayID := in.URL, in.RelayID
			if status != nil {
				if u := status.URL.Or(""); u != "" {
					url = u
				}
				if id := status.RelayId.Or(""); id != "" {
					relayID = id
				}
			}
			m.applyRelayInfoLocked(&clientkit.RelayStanzaInfo{
				Configured: true, URL: url, RelayID: relayID, Name: in.Name, PairLink: in.PairLink,
			})
			m.relayNote = msgNow("settings.servers.relayDone", nil)
		})
	}()
}

// clearRelay removes the stanza off the UI thread, restoring direct pairing.
func (m *Mobile) clearRelay(server *clientcore.ServerCore) {
	m.mu.Lock()
	if m.relayBusy {
		m.mu.Unlock()
		return
	}
	m.relayBusy = true
	m.relayErr = ""
	m.relayNote = ""
	m.mu.Unlock()
	go func() {
		_, err := server.Connection().ClearRelayConfig(context.Background())
		if err == nil {
			m.refreshRelayMeta(server)
		}
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.relayBusy = false
			if err != nil {
				m.relayClearAsk = false
				m.relayErr = err.Error()
				return
			}
			m.applyRelayInfoLocked(&clientkit.RelayStanzaInfo{Configured: false, PairLink: "auto"})
			m.relayNote = msgNow("settings.servers.relayCleared", nil)
		})
	}()
}

func (m *Mobile) refreshRelayMeta(server *clientcore.ServerCore) {
	server.Connection().Suspend()
	// The reconnect is best effort: a refusal waits for the connection's
	// own retry schedule.
	_ = server.Connection().Connect()
}
