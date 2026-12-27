//go:build e2e

package e2e_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
)

// TestMobilePairViaPasteLinkAndFirstPrompt drives the real pairing sheet
// (probe -> confirm -> claim) and the draft-to-session loop against a
// standalone daemon.
func TestMobilePairViaPasteLinkAndFirstPrompt(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		unpaired:       true,
		stub:           []stubTurn{{Text: []string{"Hello ", "from mobile."}}},
		workspaceFiles: map[string]string{"README.md": "# mobile e2e\n"},
	})
	mf.waitTree(15*time.Second, "the unpaired workspace root", func(s *treeSnapshot) bool {
		return s.byKey("workspaces-more") != nil && s.byKey("workspaces-add") == nil && s.hasText("No server attached")
	})
	// Without a server the More menu offers only Scan, never Switch server
	// or Add project.
	mf.press("workspaces-more")
	mf.waitTree(5*time.Second, "the unconnected More menu with Scan", func(s *treeSnapshot) bool {
		return nearestMenuItem(s, 0, 0, "Scan") != nil
	})
	unconnectedMenu := mf.client.tree(mf.winID)
	if nearestMenuItem(unconnectedMenu, 0, 0, "Switch server") != nil ||
		nearestMenuItem(unconnectedMenu, 0, 0, "Add project") != nil {
		t.Fatalf("unconnected More menu still lists Switch server or Add project")
	}
	mf.pressEscape()
	mf.waitTree(5*time.Second, "the unconnected More menu to close on Escape", func(s *treeSnapshot) bool {
		return nearestMenuItem(s, 0, 0, "Scan") == nil
	})
	mf.pairViaUI(mintDirectPairLink(t, mf.primary.api))

	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	mf.sendPrompt("Say hello from mobile")
	mf.waitTree(30*time.Second, "the scripted mobile reply", func(s *treeSnapshot) bool {
		return s.hasText("from mobile") && composerIdle(s)
	})
}

// TestMobilePairPasteValidationAndCancelBeforeClaim protects the paste
// sheet's local validation and cancel path: a non-pair string errors
// inline, and cancelling after a successful probe claims no device on the
// server.
func TestMobilePairPasteValidationAndCancelBeforeClaim(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{unpaired: true})
	mf.openSettingsCategory("servers")

	for i := 0; i < 2; i++ {
		mf.pressMenuButton("servers-add", "Paste a pairing link")
		mf.waitTree(10*time.Second, "the paste sheet", func(s *treeSnapshot) bool {
			return s.byKey("paste-link") != nil
		})
		if i == 0 {
			mf.setField("paste-link", "https://example.com/not-a-pair")
			mf.press("paste-connect")
			mf.waitTree(5*time.Second, "the invalid-link error", func(s *treeSnapshot) bool {
				return s.hasText("That is not an artemis://pair link.") && s.byKey("paste-link") != nil
			})
			mf.press("paste-cancel")
		} else {
			mf.setField("paste-link", mintDirectPairLink(t, mf.primary.api))
			mf.press("paste-connect")
			mf.waitTree(15*time.Second, "the probed server confirm step", func(s *treeSnapshot) bool {
				return s.byKey("paste-confirm") != nil
			})
			mf.press("paste-cancel")
		}
		mf.waitTree(5*time.Second, "the paste sheet to close", func(s *treeSnapshot) bool {
			return s.byKey("paste-link") == nil
		})
	}

	var devices struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := mf.primary.api.do("GET", "/api/v1/devices", nil, &devices); err != nil {
		t.Fatalf("list devices: %v", err)
	}
	if len(devices.Items) != 0 {
		t.Errorf("cancelled pairing claimed %d devices, want 0", len(devices.Items))
	}
	mf.goSessionsRoot()
	mf.waitTree(5*time.Second, "still unpaired on the root", func(s *treeSnapshot) bool {
		return s.hasText("No server attached")
	})
}

// The phone's add menu has no manual entry. It opens a real SSH bootstrap
// sheet (with its own host/port/auth fields, disabled until complete) and
// keeps the paste-link sheet reachable; neither claims without confirmation.
func TestMobileServerAddMenuHasPasteAndSSHWithoutManual(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{unpaired: true})
	mf.openSettingsCategory("servers")
	mf.press("servers-add")
	mf.settle()
	s := mf.client.tree(mf.winID)
	trigger := s.byKey("servers-add")
	if trigger == nil {
		t.Fatalf("servers-add trigger missing: %s", s.summarize(80))
	}
	sawManual, sawPaste, sawSSH := false, false, false
	for _, n := range s.Nodes {
		if !strings.HasPrefix(n.Role, "menuItem") {
			continue
		}
		switch n.Label {
		case "Enter manually":
			sawManual = true
		case "Paste a pairing link":
			sawPaste = true
		case "Add via SSH":
			sawSSH = true
		}
	}
	if sawManual || !sawPaste || !sawSSH {
		t.Fatalf("mobile add menu: manual=%v paste=%v ssh=%v\n%s", sawManual, sawPaste, sawSSH, s.summarize(80))
	}
	mf.chooseMenuNearAt(trigger.Bounds.X+trigger.Bounds.Width/2, trigger.Bounds.Y+trigger.Bounds.Height/2, "Add via SSH")
	mf.waitTree(10*time.Second, "the SSH add sheet", func(s *treeSnapshot) bool {
		return s.byKey("ssh-submit") != nil
	})
	if submit := mf.client.tree(mf.winID).byKey("ssh-submit"); !submit.Disabled() {
		t.Error("ssh-submit enabled with an empty host/password")
	}
	if mf.client.tree(mf.winID).byKey("add-pin") != nil {
		t.Error("manual pin field still rendered")
	}
	mf.setField("ssh-host", "192.0.2.30")
	mf.setField("ssh-user", "ubuntu")
	mf.setField("ssh-password", "memory-only-pw")
	mf.waitTree(5*time.Second, "ssh-submit to enable once complete", func(s *treeSnapshot) bool {
		n := s.byKey("ssh-submit")
		return n != nil && !n.Disabled()
	})
	mf.press("ssh-cancel")
	mf.waitTree(5*time.Second, "the SSH sheet to close on Cancel", func(s *treeSnapshot) bool {
		return s.byKey("ssh-submit") == nil
	})

	mf.pressMenuButton("servers-add", "Paste a pairing link")
	mf.waitTree(10*time.Second, "the paste sheet to open from menu", func(s *treeSnapshot) bool {
		return s.byKey("paste-link") != nil
	})
	mf.press("paste-cancel")
	mf.waitTree(5*time.Second, "the paste sheet to close on cancel", func(s *treeSnapshot) bool {
		return s.byKey("paste-link") == nil
	})

	var devices struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := mf.primary.api.do("GET", "/api/v1/devices", nil, &devices); err != nil {
		t.Fatalf("list devices: %v", err)
	}
	if len(devices.Items) != 0 {
		t.Errorf("opening forms enrolled %d devices, want 0", len(devices.Items))
	}
}

// TestMobileMultiServerSwitcherAndWorkspaceIsolation pairs a second
// daemon through the UI and switches between them from the server
// switcher, each showing only its own workspaces and sessions.
func TestMobileMultiServerSwitcherAndWorkspaceIsolation(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		workspaceFiles: map[string]string{"README.md": "# alpha\n"},
	})
	mf.primary.api.createSession(mf.primary.workspace.ID, "Alpha Session")
	peerDir := mf.dir + "/peer-workspace"
	if err := writeFiles(peerDir, map[string]string{"README.md": "# beta\n"}); err != nil {
		t.Fatal(err)
	}
	peer := mf.peerDaemon(nil)
	peer.workspace = peer.api.createWorkspace(peerDir)

	peerLink := mintDirectPairLink(t, peer.api)
	peerPayload, err := clientkit.ParsePairLink(peerLink)
	if err != nil {
		t.Fatal(err)
	}
	mf.pairViaUI(peerLink)

	switchTo := func(serverID string) {
		mf.goSessionsRoot()
		mf.pressMenuButton("workspaces-more", "Switch server")
		mf.waitTree(10*time.Second, "the server switcher sheet", func(s *treeSnapshot) bool {
			row := s.byKey("switch-" + serverID)
			return row != nil && strings.Contains(row.Label, "direct ·")
		})
		mf.press("switch-" + serverID)
		mf.waitTree(15*time.Second, "switcher sheet to close on server "+serverID, func(s *treeSnapshot) bool {
			return s.byKey("switch-"+serverID) == nil
		})
	}

	switchTo(peerPayload.Fingerprint)
	mf.waitTree(15*time.Second, "only the peer's workspace on the root", func(s *treeSnapshot) bool {
		return s.byLabel("Workspace "+peer.workspace.Name) != nil &&
			s.byLabel("Workspace "+mf.primary.workspace.Name) == nil
	})
	mf.openWorkspaceByName(peer.workspace.Name)
	peer.api.createSession(peer.workspace.ID, "Beta Session")
	mf.waitTree(10*time.Second, "the peer's session row", func(s *treeSnapshot) bool {
		return s.byLabel("Session Beta Session") != nil
	})

	switchTo(mf.primaryServerID)
	mf.waitTree(15*time.Second, "the primary's workspace back on the root", func(s *treeSnapshot) bool {
		return s.byLabel("Workspace "+mf.primary.workspace.Name) != nil &&
			s.byLabel("Workspace "+peer.workspace.Name) == nil
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.waitTree(10*time.Second, "the primary's session row", func(s *treeSnapshot) bool {
		return s.byLabel("Session Alpha Session") != nil
	})
}

// TestMobileServerOfflineBannerAndReconnectAfterDaemonRestart stops the
// daemon under an open session list, checks the offline banner, restarts
// the same daemon on its fixed port, and presses Reconnect to return to
// the live state.
func TestMobileServerOfflineBannerAndReconnectAfterDaemonRestart(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		workspaceFiles: map[string]string{"README.md": "# reconnect\n"},
	})
	mf.primary.api.createSession(mf.primary.workspace.ID, "Cached Row")
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.waitTree(15*time.Second, "the session row before disconnect", func(s *treeSnapshot) bool {
		return s.byLabel("Session Cached Row") != nil
	})

	mf.primary.stopGraceful()
	mf.waitTree(25*time.Second, "the offline banner with cached rows kept", func(s *treeSnapshot) bool {
		return s.byKey("sessions-conn-banner") != nil && s.byLabel("Session Cached Row") != nil
	})

	mf.primary.launch(t)
	mf.waitTreeOk(5*time.Second, func(s *treeSnapshot) bool {
		return s.byKey("sessions-conn-action") != nil
	})
	if s := mf.client.tree(mf.winID); s.byKey("sessions-conn-action") != nil {
		mf.press("sessions-conn-action")
	}
	mf.waitTree(25*time.Second, "the connection banner to clear after reconnect", func(s *treeSnapshot) bool {
		return s.byKey("sessions-conn-banner") == nil
	})
}

// TestMobileSettingsInviteCopiesPairLink mints a direct invite from the
// Servers page and copies the real link to the system clipboard.
func TestMobileSettingsInviteCopiesPairLink(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{})
	mf.openSettingsCategory("servers")
	mf.pressMenuButton("devices-invite", "Direct")
	mf.waitTree(15*time.Second, "the invite sheet with a minted link", func(s *treeSnapshot) bool {
		return s.hasText("artemis://pair") && s.byRole("button", "Copy link") != nil
	})

	clipboardMu.Lock()
	defer clipboardMu.Unlock()
	copyBtn := mf.client.tree(mf.winID).byRole("button", "Copy link")
	mf.pressNode(copyBtn)
	deadline := time.Now().Add(5 * time.Second)
	copied := ""
	for time.Now().Before(deadline) {
		copied = pbpaste(t)
		if strings.HasPrefix(copied, "artemis://pair") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := clientkit.ParsePairLink(copied); err != nil {
		t.Fatalf("clipboard after Copy link is not a pair link: %q (%v)", copied, err)
	}
	mf.press("invite-close")
	mf.waitTree(5*time.Second, "the invite sheet to close", func(s *treeSnapshot) bool {
		return s.byKey("invite-close") == nil
	})
}

// TestMobileSettingsRenameAndRevokeDeviceAndDeleteRenamedServer covers
// server tile rename (persisted to registry.json), device tile rename via
// the PATCH route, device revocation, and a revoked device's row deletion.
func TestMobileSettingsRenameAndRevokeDeviceAndDeleteRenamedServer(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{})
	// Enroll a second device directly on the daemon to act on its tile.
	peerPayload, err := clientkit.ParsePairLink(mintDirectPairLink(t, mf.primary.api))
	if err != nil {
		t.Fatal(err)
	}
	otherClaim, err := clientkit.ClaimPair(peerPayload, clientkit.LocalDeviceInfo(clientkit.KindMobile))
	if err != nil {
		t.Fatal(err)
	}
	otherID := otherClaim.DeviceID

	mf.openSettingsCategory("servers")

	// Rename the server entry.
	mf.openMenuKey("server-tile-" + mf.primaryServerID)
	mf.chooseAction("Rename")
	mf.waitTree(5*time.Second, "the server rename sheet", func(s *treeSnapshot) bool {
		return s.byKey("rename-input") != nil
	})
	mf.setField("rename-input", "   ")
	mf.waitTree(5*time.Second, "whitespace-only name disables rename save", func(s *treeSnapshot) bool {
		b := s.byKey("rename-save")
		return b != nil && b.Disabled()
	})
	mf.setField("rename-input", "Studio Box")
	pressAndWaitM(mf, "the server rename sheet to save and close", 12*time.Second, func(s *treeSnapshot) bool {
		return s.byKey("rename-input") == nil && s.byLabel("Studio Box") != nil
	}, func() {
		if b := mf.client.tree(mf.winID).byKey("rename-save"); b != nil {
			mf.tapNode(b)
		}
	})
	mf.waitTree(10*time.Second, "the renamed server tile", func(s *treeSnapshot) bool {
		return s.byLabel("Studio Box") != nil
	})
	if entry, ok := readMobileRegistry(t, mf.mobileDataDir).Get(mf.primaryServerID); !ok || entry.Name != "Studio Box" {
		t.Errorf("registry server name after rename = %+v/%v, want Studio Box", entry, ok)
	}

	// Rename the second device through its sheet.
	mf.openMenuKey("device-tile-" + otherID)
	mf.chooseAction("Rename")
	mf.waitTree(5*time.Second, "the device rename sheet", func(s *treeSnapshot) bool {
		return s.byKey("rename-input") != nil
	})
	mf.setField("rename-input", "Renamed Tablet")
	pressAndWaitM(mf, "the device rename sheet to save", 12*time.Second, func(s *treeSnapshot) bool {
		return s.byKey("rename-input") == nil
	}, func() {
		if b := mf.client.tree(mf.winID).byKey("rename-save"); b != nil {
			mf.tapNode(b)
		}
	})
	mf.waitTree(10*time.Second, "the renamed device tile", func(s *treeSnapshot) bool {
		return s.byLabel("Renamed Tablet") != nil
	})

	// Revoke it; its row stays with the revoked marker and offers delete.
	mf.openMenuLabel("Renamed Tablet")
	mf.chooseAction("Revoke")
	mf.press("devices-remove-action")
	mf.waitTree(10*time.Second, "the device to report revoked on the server", func(s *treeSnapshot) bool {
		return deviceRevoked(t, mf.primary.api, otherID)
	})
	// Reopen the sheet only after refreshDevices repopulates the row.
	mf.press("settings-back")
	mf.openSettingsCategory("servers")
	mf.waitTree(10*time.Second, "the device tile after refresh", func(s *treeSnapshot) bool {
		return s.byKey("device-tile-"+otherID) != nil
	})
	mf.openMenuKey("device-tile-" + otherID)
	mf.chooseAction("Delete the revoked device")
	mf.press("devices-remove-action")
	mf.waitTree(10*time.Second, "the deleted device to leave the server list", func(s *treeSnapshot) bool {
		return !deviceListed(t, mf.primary.api, otherID)
	})
}

// TestMobileRemoveServerRevokesAndClearsRegistry deletes the active
// server from Settings, revoking its device on the daemon and emptying the
// local registry.
func TestMobileRemoveServerRevokesAndClearsRegistry(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{})
	mf.openSettingsCategory("servers")
	mf.openMenuKey("server-tile-" + mf.primaryServerID)
	mf.chooseAction("Delete")
	mf.waitTree(5*time.Second, "the remove-server confirmation", func(s *treeSnapshot) bool {
		return s.byKey("servers-remove-action") != nil
	})
	mf.press("servers-remove-action")
	mf.waitTree(15*time.Second, "the removed server to vanish from the tiles", func(s *treeSnapshot) bool {
		return s.byKey("server-tile-"+mf.primaryServerID) == nil
	})
	if got := readMobileRegistry(t, mf.mobileDataDir).Servers(); len(got) != 0 {
		t.Errorf("registry still holds %d servers after removal", len(got))
	}
	mf.goSessionsRoot()
	mf.waitTree(5*time.Second, "the unpaired workspace root after removal", func(s *treeSnapshot) bool {
		return s.hasText("No server attached")
	})
}

func readMobileRegistry(t *testing.T, dir string) *clientcore.Registry {
	t.Helper()
	r, err := clientcore.OpenRegistry(dir + "/registry.json")
	if err != nil {
		t.Fatalf("read mobile registry: %v", err)
	}
	return r
}

type deviceInfoRow struct {
	ID      string
	Revoked bool
}

func deviceRevoked(t *testing.T, api *daemonAPI, id string) bool {
	t.Helper()
	for _, d := range listDaemonDevices(t, api) {
		if d.ID == id {
			return d.Revoked
		}
	}
	return false
}

func deviceListed(t *testing.T, api *daemonAPI, id string) bool {
	t.Helper()
	for _, d := range listDaemonDevices(t, api) {
		if d.ID == id {
			return true
		}
	}
	return false
}

func listDaemonDevices(t *testing.T, api *daemonAPI) []deviceInfoRow {
	t.Helper()
	var raw struct {
		Items []struct {
			ID        string          `json:"id"`
			RevokedAt json.RawMessage `json:"revokedAt"`
		} `json:"items"`
	}
	if err := api.do("GET", "/api/v1/devices", nil, &raw); err != nil {
		return nil
	}
	out := make([]deviceInfoRow, 0, len(raw.Items))
	for _, item := range raw.Items {
		row := deviceInfoRow{ID: item.ID}
		if len(item.RevokedAt) > 0 && string(item.RevokedAt) != "null" {
			var ts int64
			if json.Unmarshal(item.RevokedAt, &ts) == nil && ts > 0 {
				row.Revoked = true
			}
		}
		out = append(out, row)
	}
	return out
}

// TestMobileScanMenuFallbackAndRealPairing drives the home More -> Scan menu
// item on a real window. On the macOS test window the camera plugin reports
// unsupported, so the scanner offers a clear paste-link fallback and Cancel;
// following the fallback pairs a second live daemon and switches to it.
func TestMobileScanMenuFallbackAndRealPairing(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{})
	mf.goSessionsRoot()

	// Cancel path: scanner opens and closes without touching the paste sheet.
	mf.pressMenuButton("workspaces-more", "Scan")
	mf.waitTree(10*time.Second, "the scanner overlay", func(s *treeSnapshot) bool {
		return s.byKey("server-scanner-panel") != nil
	})
	mf.waitTree(10*time.Second, "the camera fallback actions", func(s *treeSnapshot) bool {
		return s.byKey("scan-paste-link") != nil && s.byKey("scan-cancel") != nil &&
			s.hasText("cannot use the camera")
	})
	mf.press("scan-cancel")
	mf.waitTree(5*time.Second, "the scanner overlay to close on Cancel", func(s *treeSnapshot) bool {
		return s.byKey("server-scanner-panel") == nil
	})
	if s := mf.client.tree(mf.winID); s.byKey("paste-link") != nil {
		t.Fatal("plain Cancel on scanner opened the paste-link sheet")
	}

	// Fallback path: scanner -> Paste a pairing link -> real pairing with a peer.
	mf.pressMenuButton("workspaces-more", "Scan")
	mf.waitTree(10*time.Second, "the scanner overlay again", func(s *treeSnapshot) bool {
		return s.byKey("scan-paste-link") != nil
	})
	mf.press("scan-paste-link")
	mf.waitTree(10*time.Second, "the paste sheet after scanner fallback", func(s *treeSnapshot) bool {
		return s.byKey("server-scanner-panel") == nil && s.byKey("paste-link") != nil
	})

	peerDir := mf.dir + "/scan-peer-workspace"
	if err := writeFiles(peerDir, map[string]string{"README.md": "# scanned" + "\n"}); err != nil {
		t.Fatal(err)
	}
	peer := mf.peerDaemon(nil)
	peer.workspace = peer.api.createWorkspace(peerDir)
	peerLink := mintDirectPairLink(t, peer.api)
	peerPayload, err := clientkit.ParsePairLink(peerLink)
	if err != nil {
		t.Fatal(err)
	}

	mf.typeInto("paste-link", peerLink)
	mf.press("paste-connect")
	mf.waitTree(15*time.Second, "the peer probe confirm step", func(s *treeSnapshot) bool {
		return s.byKey("paste-confirm") != nil
	})
	mf.press("paste-confirm")
	mf.waitTree(20*time.Second, "the pairing to complete", func(s *treeSnapshot) bool {
		return s.byKey("paste-close") != nil
	})
	mf.press("paste-close")
	mf.goSessionsRoot()

	// The newly added server is in the switcher and connects when selected.
	mf.pressMenuButton("workspaces-more", "Switch server")
	mf.waitTree(15*time.Second, "the newly added peer server in the switcher", func(s *treeSnapshot) bool {
		row := s.byKey("switch-" + peerPayload.Fingerprint)
		return row != nil && strings.Contains(row.Label, "direct ·")
	})
	mf.press("switch-" + peerPayload.Fingerprint)
	mf.waitTree(15*time.Second, "the switcher to close on peer server", func(s *treeSnapshot) bool {
		return s.byKey("switch-"+peerPayload.Fingerprint) == nil
	})
	mf.waitTree(15*time.Second, "the peer workspace visible after switching", func(s *treeSnapshot) bool {
		return s.byLabel("Workspace "+peer.workspace.Name) != nil
	})
}
