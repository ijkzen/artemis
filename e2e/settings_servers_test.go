//go:build e2e

package e2e_test

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
)

// The servers page over real pairing: a second standalone daemon is the
// other end of the flows. The manual add, the pasted pair link and its
// confirmation window, the invite's minted link, the device lifecycle, and
// the relay form run against live TLS endpoints the way two devices do.

// peerDaemon is a second, standalone artemisd with its own state
// directory: the other end of a pairing flow. Its API client reads its
// discovery file and local token the way the managed one's does.
type peerDaemon struct {
	api         *daemonAPI
	endpoint    string
	fingerprint string
}

// startPeerDaemon launches the standalone daemon beside the test's app.
// An isolated home keeps its configuration out of the developer's real
// one; its own runtime directory keeps the single-instance lock apart.
func startPeerDaemon(t *testing.T, dir string) *peerDaemon {
	t.Helper()
	stateDir := filepath.Join(dir, "peer-state")
	home := filepath.Join(dir, "peer-home")
	runtimeDir := filepath.Join(dir, "peer-runtime")
	for _, d := range []string{stateDir, home, runtimeDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	log, err := os.Create(filepath.Join(dir, "peer-artemisd.log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join(binDir, "artemisd"),
		"--state-dir", stateDir, "--listen", "127.0.0.1:0")
	env := make([]string, 0, len(os.Environ())+4)
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if name == "HOME" || name == "USERPROFILE" || name == "XDG_RUNTIME_DIR" ||
			strings.HasPrefix(name, "MYGO_") || strings.HasPrefix(name, "ARTEMIS_") {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = append(env, "HOME="+home, "USERPROFILE="+home, "XDG_RUNTIME_DIR="+runtimeDir)
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = log.Close()
	})

	// The discovery file is the daemon's "I serve" signal.
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(stateDir, "server.json")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the peer daemon never wrote server.json")
		}
		time.Sleep(50 * time.Millisecond)
	}
	raw, err := os.ReadFile(filepath.Join(stateDir, "server.json"))
	if err != nil {
		t.Fatal(err)
	}
	var disc struct {
		Endpoint    string `json:"endpoint"`
		Fingerprint string `json:"fingerprint"`
	}
	if err := json.Unmarshal(raw, &disc); err != nil || disc.Endpoint == "" || disc.Fingerprint == "" {
		t.Fatalf("parse server.json: %v (%s)", err, raw)
	}
	return &peerDaemon{api: openDaemonAPI(t, stateDir), endpoint: disc.Endpoint, fingerprint: disc.Fingerprint}
}

// pairLinkFields splits a minted artemis://pair link into the fields the
// flows read: the endpoint it dials, the code it redeems, the fingerprint
// it pins.
func pairLinkFields(t *testing.T, link string) (endpoint, code, fingerprint string) {
	t.Helper()
	parsed, err := url.Parse(strings.TrimSpace(link))
	if err != nil || parsed.Scheme != "artemis" || parsed.Host != "pair" {
		t.Fatalf("not a pair link: %q (%v)", link, err)
	}
	q := parsed.Query()
	endpoint, code, fingerprint = q.Get("endpoint"), q.Get("code"), q.Get("fingerprint")
	if endpoint == "" || code == "" || fingerprint == "" {
		t.Fatalf("pair link without its fields: %q", link)
	}
	return endpoint, code, fingerprint
}

// mintPairLink mints one direct pairing grant over the API and returns
// its artemis://pair link.
func mintPairLink(t *testing.T, api *daemonAPI) string {
	t.Helper()
	var grant struct {
		PairLink string `json:"pairLink"`
	}
	if err := api.do("POST", "/api/v1/pair", map[string]any{"link": "direct"}, &grant); err != nil {
		t.Fatalf("mint a pairing: %v", err)
	}
	if grant.PairLink == "" {
		t.Fatal("the minted pairing carries no link")
	}
	return grant.PairLink
}

// claimCode redeems a pairing code the way a second device would: the
// claim route is the only unauthenticated call, and the test's client
// skips verification because the instance's identity is the test's own.
func claimCode(t *testing.T, endpoint, code, name string) string {
	t.Helper()
	return claimDevice(t, endpoint, code, name).id
}

// claimedDevice is a claim's outcome: the enrolled device and the token
// that authenticates as it.
type claimedDevice struct {
	id    string
	token string
}

// claimDevice redeems one pairing code, returning the device ID and the
// token it issued exactly once.
func claimDevice(t *testing.T, endpoint, code, name string) claimedDevice {
	t.Helper()
	body, err := json.Marshal(map[string]any{"code": code, "name": name})
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
		Timeout:   15 * time.Second,
	}
	resp, err := client.Post(endpoint+"/api/v1/pair/claim", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("claim the pairing code: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		t.Fatalf("claim the pairing code: %s", resp.Status)
	}
	var claim struct {
		Device struct {
			ID string `json:"id"`
		} `json:"device"`
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&claim); err != nil {
		t.Fatalf("decode the claim: %v", err)
	}
	if claim.Device.ID == "" {
		t.Fatal("the claim enrolled no device")
	}
	return claimedDevice{id: claim.Device.ID, token: claim.Token}
}

// chooseMenuNearAt presses the popup menu item of the label that opened
// from the point: the page can carry two menus' worth of same-labeled
// items (a server tile and a device tile both offer Rename), and the item
// nearest the opening point is the one that menu owns.
func (f *appFixture) chooseMenuNearAt(x, y float64, label string) {
	f.t.Helper()
	s := f.waitTree(5*time.Second, "the menu item "+label, func(s *treeSnapshot) bool {
		return nearestMenuItem(s, x, y, label) != nil
	})
	f.pressNode(nearestMenuItem(s, x, y, label))
}

// nearestMenuItem returns the menu item of the label whose center sits
// closest to the point. Checked items render as menuItemCheckBox and
// radio-state items as menuItemRadio, so the match takes the whole
// menuItem* family.
func nearestMenuItem(s *treeSnapshot, x, y float64, label string) *treeNode {
	var best *treeNode
	bestD := 0.0
	for i := range s.Nodes {
		n := &s.Nodes[i]
		if !strings.HasPrefix(n.Role, "menuItem") || n.Label != label {
			continue
		}
		dx := n.Bounds.X + n.Bounds.Width/2 - x
		dy := n.Bounds.Y + n.Bounds.Height/2 - y
		d := dx*dx + dy*dy
		if best == nil || d < bestD {
			best, bestD = n, d
		}
	}
	return best
}

// openTileMenu opens a tile's overflow menu with a pointer click: the
// trigger is embedded in the tile's own button element, so it carries no
// a11y node of its own — the click aims at its fixed spot, the 24-DIP
// target inside the tile's 12-DIP inset at the top-right corner.
func (f *appFixture) openTileMenu(tileKey string) *treeNode {
	f.t.Helper()
	tile := f.client.tree(f.winID).byKey(tileKey)
	if tile == nil {
		f.t.Fatalf("no tile %q\n%s", tileKey, f.client.tree(f.winID).summarize(80))
	}
	x := tile.Bounds.X + tile.Bounds.Width - 24
	y := tile.Bounds.Y + 24
	f.client.rawInput(f.winID, inputEvent{Type: "click", X: x, Y: y})
	f.settle()
	return tile
}

// tileMenuChoose opens the tile's menu and picks the item nearest it.
func (f *appFixture) tileMenuChoose(tileKey, label string) {
	f.t.Helper()
	tile := f.openTileMenu(tileKey)
	f.chooseMenuNearAt(tile.Bounds.X+tile.Bounds.Width-24, tile.Bounds.Y+24, label)
}

// pressMenuButton opens a keyed menu button (the cards' add/invite/more
// controls carry their own a11y nodes) and picks the item of the label
// nearest it.
func (f *appFixture) pressMenuButton(key, label string) {
	f.t.Helper()
	f.press(key)
	f.settle()
	trigger := f.client.tree(f.winID).byKey(key)
	if trigger == nil {
		f.t.Fatalf("no menu button %q\n%s", key, f.client.tree(f.winID).summarize(80))
	}
	f.chooseMenuNearAt(trigger.Bounds.X+trigger.Bounds.Width/2, trigger.Bounds.Y+trigger.Bounds.Height/2, label)
}

// serverSwitcherState reads one server's state line off the switcher
// menu: the tile's own meta lines are not in the a11y tree — a labeled
// button is a leaf there — so the menu row's description is the UI's
// live-state surface. It leaves the shell on the main window.
func (f *appFixture) serverSwitcherState(name string, timeout time.Duration) string {
	f.t.Helper()
	f.press("settings-back")
	f.waitTree(5*time.Second, "the shell to return", func(s *treeSnapshot) bool {
		return s.byKey("server-switcher") != nil
	})
	f.press("server-switcher")
	row := f.waitTree(timeout, "the switcher row for "+name, func(s *treeSnapshot) bool {
		r := s.byRole("menuItemRadio", name)
		return r != nil && r.Description != ""
	}).byRole("menuItemRadio", name)
	state := row.Description
	f.pressEscape()
	return state
}

// waitWindow polls the windows list until one titled shows up.
func (f *appFixture) waitWindow(title string, timeout time.Duration) windowInfo {
	f.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		listed := f.client.windows()
		for _, w := range listed {
			if w.Title == title {
				return w
			}
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("the %q window never appeared; windows: %+v", title, listed)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// windowGone waits for a window to leave the list or turn invisible.
func (f *appFixture) windowGone(title string, timeout time.Duration) {
	f.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		gone := true
		for _, w := range f.client.windows() {
			if w.Title == title && w.Visible {
				gone = false
			}
		}
		if gone {
			return
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("the %q window never went away; windows: %+v", title, f.client.windows())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// waitWindowTree polls another window's tree for the predicate.
func (f *appFixture) waitWindowTree(winID int, timeout time.Duration, what string, pred func(*treeSnapshot) bool) *treeSnapshot {
	f.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		s := f.client.tree(winID)
		if pred(s) {
			return s
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("timed out after %s waiting for %s\n%s", timeout, what, s.summarize(80))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// pressIn presses an element that belongs to another window and settles.
func (f *appFixture) pressIn(winID int, n *treeNode) {
	f.t.Helper()
	f.client.actID(winID, n.ID, "press")
	f.settle()
}

// devicesList reads the daemon's paired devices.
func (a *daemonAPI) devicesList(t *testing.T) []struct {
	ID        string `json:"id"`
	RevokedAt *int64 `json:"revokedAt"`
} {
	t.Helper()
	var list struct {
		Items []struct {
			ID        string `json:"id"`
			RevokedAt *int64 `json:"revokedAt"`
		} `json:"items"`
	}
	if err := a.do("GET", "/api/v1/devices", nil, &list); err != nil {
		t.Fatalf("list devices: %v", err)
	}
	return list.Items
}

// TestServersManualAddRenameRemove protects the manual add: the save stays
// disabled while the draft is incomplete, a malformed fingerprint fails
// inside the dialog before anything stores, a canonical but wrong one
// stores and shows Needs attention once the TLS dial refuses it — the
// attach's failure is a connection state, not a dialog error — and the
// real one connects. The tile renames and removes through its menu; each
// removal revokes this client's device on the server.
func TestServersManualAddRenameRemove(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	peer := startPeerDaemon(t, f.dir)
	openSettings(f)
	gotoSettingsPage(f, "servers", "servers-add")

	// The add menu opens the manual form.
	f.pressMenuButton("servers-add", "Enter manually")
	f.waitTree(5*time.Second, "the add dialog", func(s *treeSnapshot) bool {
		return s.byKey("servers-add-panel") != nil
	})

	// An incomplete draft cannot leave: the save stays disabled.
	f.waitTree(5*time.Second, "the save to stay disabled while empty", func(s *treeSnapshot) bool {
		save := f.client.tree(f.winID).byLabel("Add server")
		return save != nil && save.Disabled()
	})

	// The probe pin: a canonical fingerprint that is not the daemon's.
	// The all-zero value would trip the zero-pin refusal instead, so the
	// probe pin is ones.
	wrongKey := "server-tile-sha256:" + strings.Repeat("1", 64)

	// A malformed fingerprint is refused before anything stores: the
	// dialog keeps the draft and shows the error.
	f.typeInto("add-name", "Peer Server")
	f.typeInto("add-endpoint", peer.endpoint)
	f.typeInto("add-pin", "not-a-fingerprint")
	f.typeInto("add-token", peer.api.token)
	pressLabelWhenEnabled(f, "Add server")
	f.waitTree(5*time.Second, "the malformed pin to fail inside the dialog", func(s *treeSnapshot) bool {
		for _, n := range f.client.tree(f.winID).subtreeOf("servers-add-panel") {
			if n.Role == "alert" {
				return true
			}
		}
		return false
	})
	if f.client.tree(f.winID).byKey(wrongKey) != nil {
		t.Error("the malformed add stored an entry")
	}

	// A canonical but wrong fingerprint stores and attaches; the pinned
	// TLS dial refuses it and the switcher's state line reads Needs
	// attention.
	f.typeInto("add-pin", "sha256:"+strings.Repeat("1", 64))
	pressLabelWhenEnabled(f, "Add server")
	f.waitTree(5*time.Second, "the add dialog to close", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("servers-add-panel") == nil
	})
	f.waitTree(10*time.Second, "the wrong-pin tile", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey(wrongKey) != nil
	})
	if state := f.serverSwitcherState("Peer Server", 15*time.Second); state != "Needs attention" {
		t.Errorf("the wrong pin's state = %q, want Needs attention", state)
	}

	// The removal drops the wrong entry. The connection never went live,
	// so the removal cannot reach the server to revoke its device — the
	// local entry still goes, and the enrolled device stays.
	openSettings(f)
	gotoSettingsPage(f, "servers", "servers-add")
	f.tileMenuChoose(wrongKey, "Delete")
	f.waitTree(5*time.Second, "the removal dialog", func(s *treeSnapshot) bool {
		return s.byKey("servers-remove-panel") != nil
	})
	f.pressInDialog("servers-remove-panel", "Delete")
	f.waitTree(10*time.Second, "the wrong-pin tile to vanish", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey(wrongKey) == nil
	})
	if revoked := countRevoked(t, peer.api); revoked != 0 {
		t.Errorf("the unreachable entry's removal revoked %d devices, want 0", revoked)
	}

	// The real fingerprint connects: a fresh claim replaces the token the
	// removal burned.
	link := mintPairLink(t, peer.api)
	_, code, _ := pairLinkFields(t, link)
	fresh := claimDevice(t, peer.endpoint, code, "Peer Server")
	f.pressMenuButton("servers-add", "Enter manually")
	f.waitTree(5*time.Second, "the add dialog to reopen", func(s *treeSnapshot) bool {
		return s.byKey("servers-add-panel") != nil
	})
	f.typeInto("add-name", "Peer Server")
	f.typeInto("add-endpoint", peer.endpoint)
	f.typeInto("add-pin", peer.fingerprint)
	f.typeInto("add-token", fresh.token)
	pressLabelWhenEnabled(f, "Add server")
	f.waitTree(5*time.Second, "the add dialog to close again", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("servers-add-panel") == nil
	})
	tileKey := "server-tile-" + peer.fingerprint
	f.waitTree(10*time.Second, "the peer tile", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey(tileKey) != nil
	})
	if state := f.serverSwitcherState("Peer Server", 20*time.Second); state != "Connected" {
		t.Errorf("the real pin's state = %q, want Connected", state)
	}

	// Rename through the tile's menu.
	openSettings(f)
	gotoSettingsPage(f, "servers", "servers-add")
	f.tileMenuChoose(tileKey, "Rename")
	f.waitTree(5*time.Second, "the rename dialog", func(s *treeSnapshot) bool {
		return s.byKey("servers-rename-panel") != nil
	})
	f.typeInto("rename-value", "Renamed Peer")
	pressLabelWhenEnabled(f, "Save")
	f.waitTree(10*time.Second, "the tile to carry the new name", func(s *treeSnapshot) bool {
		tile := f.client.tree(f.winID).byKey(tileKey)
		return tile != nil && tile.Label == "Renamed Peer"
	})

	// Remove through the tile's menu and its confirmation.
	f.tileMenuChoose(tileKey, "Delete")
	f.waitTree(5*time.Second, "the removal dialog again", func(s *treeSnapshot) bool {
		return s.byKey("servers-remove-panel") != nil
	})
	f.pressInDialog("servers-remove-panel", "Delete")
	f.waitTree(10*time.Second, "the tile to vanish", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey(tileKey) == nil
	})

	// The manual entry carries no device identity — the wire has no
	// self-disclosure — so even this live removal cannot revoke: the
	// device stays enrolled on the server. The paired flow's removal
	// (TestServersPasteInviteAndPairing) is where the promise holds.
	if revoked := countRevoked(t, peer.api); revoked != 0 {
		t.Errorf("the manual entry's removal revoked %d devices, want 0", revoked)
	}
}

// countRevoked counts the daemon's revoked devices.
func countRevoked(t *testing.T, api *daemonAPI) int {
	t.Helper()
	revoked := 0
	for _, d := range api.devicesList(t) {
		if d.RevokedAt != nil {
			revoked++
		}
	}
	return revoked
}

// TestServersPasteInviteAndPairing protects the pasted pair link and the
// invite: a link that is not ours is refused inside the dialog before any
// network call, the invite's Copy fills the real clipboard with the minted
// link, and the real link opens the confirmation window whose Pair press
// claims the code and lands the tile as Connected.
func TestServersPasteInviteAndPairing(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	peer := startPeerDaemon(t, f.dir)
	link := mintPairLink(t, peer.api)
	linkEndpoint, _, linkFingerprint := pairLinkFields(t, link)
	if linkFingerprint != peer.fingerprint || linkEndpoint != peer.endpoint {
		t.Errorf("the minted link does not name the daemon it minted: endpoint %q pin %q", linkEndpoint, linkFingerprint)
	}

	openSettings(f)
	gotoSettingsPage(f, "servers", "servers-add")

	// The invite dialog mints over the active server: a QR and two read-only
	// fields replace the link/code text, icon copy fills the real clipboard,
	// and no Close button exists.
	f.pressMenuButton("devices-invite", "Direct")
	f.waitTree(5*time.Second, "the invite dialog", func(s *treeSnapshot) bool {
		return s.byKey("servers-invite-panel") != nil
	})
	invite := f.waitTree(10*time.Second, "the minted link read-only input", func(s *treeSnapshot) bool {
		n := s.byKey("invite-link")
		return n != nil && strings.HasPrefix(n.Value, "artemis://pair?") && s.byKey("invite-code") != nil
	})
	linkNode := invite.byKey("invite-link")
	minted := linkNode.Value
	codeNode := invite.byKey("invite-code")
	code := codeNode.Value
	panelNode := invite.byKey("servers-invite-panel")
	for _, n := range invite.Nodes {
		if n.Role != "button" {
			continue
		}
		cx := n.Bounds.X + n.Bounds.Width/2
		cy := n.Bounds.Y + n.Bounds.Height/2
		inside := cx > panelNode.Bounds.X && cx < panelNode.Bounds.X+panelNode.Bounds.Width &&
			cy > panelNode.Bounds.Y && cy < panelNode.Bounds.Y+panelNode.Bounds.Height
		if inside && n.Label == "Close" {
			t.Fatalf("invite dialog must not contain a Close button: %+v", n)
		}
	}
	payload, err := clientkit.ParsePairLink(minted)
	if err != nil {
		t.Fatalf("minted invite link does not parse as artemis://pair: %v", err)
	}
	if code == "" || payload.Code != code {
		t.Errorf("pair code field %q does not match link's embedded code %q", code, payload.Code)
	}

	clipboardMu.Lock()
	f.pressInDialog("servers-invite-panel", "Copy link")
	f.settle()
	gotLink := pbpaste(t)
	f.pressInDialog("servers-invite-panel", "Copy code")
	f.settle()
	gotCode := pbpaste(t)
	clipboardMu.Unlock()
	if gotLink != minted {
		t.Errorf("the clipboard after link copy icon = %q, want the minted link", gotLink)
	}
	if gotCode != code {
		t.Errorf("the clipboard after code copy icon = %q, want the pairing code %q", gotCode, code)
	}

	// Click outside the modal panel closes it without any Close button.
	closedSnap := f.client.tree(f.winID)
	pn := closedSnap.byKey("servers-invite-panel")
	outX := pn.Bounds.X - 24
	if outX < 4 {
		outX = pn.Bounds.X + pn.Bounds.Width + 24
	}
	f.client.rawInput(f.winID, inputEvent{Type: "click", X: outX, Y: pn.Bounds.Y + 20})
	f.settle()
	f.waitTree(5*time.Second, "the invite dialog to close on outside click", func(s *treeSnapshot) bool {
		return s.byKey("servers-invite-panel") == nil
	})

	// Reopen and close with Escape as the keyboard path.
	f.pressMenuButton("devices-invite", "Direct")
	f.waitTree(10*time.Second, "reopened invite dialog", func(s *treeSnapshot) bool {
		n := s.byKey("invite-link")
		return n != nil && strings.HasPrefix(n.Value, "artemis://pair?")
	})
	f.pressEscape()
	f.waitTree(5*time.Second, "the invite dialog to close on Escape", func(s *treeSnapshot) bool {
		return s.byKey("servers-invite-panel") == nil
	})

	// The add menu's paste entry opens the link dialog.
	f.pressMenuButton("servers-add", "Paste a pairing link")
	f.waitTree(5*time.Second, "the paste dialog", func(s *treeSnapshot) bool {
		return s.byKey("servers-paste-panel") != nil
	})

	// A link that is not ours is refused before any network call.
	f.typeInto("paste-link", "https://example.com/not-a-pair-link")
	f.pressLabel("Connect")
	f.waitTree(5*time.Second, "the refusal", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).hasText("That is not an artemis://pair link.")
	})

	// The real link closes the dialog and opens the confirmation modal
	// inside the main window; the probe lands on the server's identity.
	f.typeInto("paste-link", link)
	f.pressLabel("Connect")
	f.waitTree(5*time.Second, "the paste dialog to close", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("servers-paste-panel") == nil
	})
	// No window titled like the dialog may open: it lives in the main window.
	f.windowGone("Pair a server", 5*time.Second)
	f.waitTree(15*time.Second, "the probe to verify the server", func(s *treeSnapshot) bool {
		return s.byKey("pair-confirm-panel") != nil && s.hasText("Server: ")
	})

	// The Pair press claims the code; the modal reports the claim.
	pair := f.waitTree(5*time.Second, "the Pair button to arm", func(s *treeSnapshot) bool {
		button := s.byRole("button", "Pair")
		return button != nil && !button.Disabled()
	}).byRole("button", "Pair")
	f.pressNode(pair)
	f.waitTree(20*time.Second, "the claim to land", func(s *treeSnapshot) bool {
		return s.hasText("Paired. The server is in your registry.")
	})
	if closeBtn := f.client.tree(f.winID).byRole("button", "Close"); closeBtn != nil {
		f.pressNode(closeBtn)
	}
	f.waitTree(5*time.Second, "the pairing dialog to close", func(s *treeSnapshot) bool {
		return s.byKey("pair-confirm-panel") == nil
	})

	// The registry carries the peer now, connected: the switcher's state
	// line is the UI's live-state surface.
	tileKey := "server-tile-" + peer.fingerprint
	f.waitTree(15*time.Second, "the paired tile", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey(tileKey) != nil
	})
	name := f.client.tree(f.winID).byKey(tileKey).Label
	if state := f.serverSwitcherState(name, 20*time.Second); state != "Connected" {
		t.Errorf("the paired server's state = %q, want Connected", state)
	}

	// The paired entry's removal keeps the remove dialog's promise: the
	// claim's device identity rides the entry, the connection is live,
	// and the device leaves the server.
	openSettings(f)
	gotoSettingsPage(f, "servers", "servers-add")
	f.tileMenuChoose(tileKey, "Delete")
	f.waitTree(5*time.Second, "the paired removal dialog", func(s *treeSnapshot) bool {
		return s.byKey("servers-remove-panel") != nil
	})
	f.pressInDialog("servers-remove-panel", "Delete")
	f.waitTree(10*time.Second, "the paired tile to vanish", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey(tileKey) == nil
	})
	if revoked := countRevoked(t, peer.api); revoked != 1 {
		t.Errorf("the paired removal revoked %d devices, want 1", revoked)
	}
}

// TestServersDeviceLifecycle protects the devices card: a claimed device
// shows as a tile, and the tile renames, revokes, and deletes through its
// menu, with the server's own records matching at each step.
func TestServersDeviceLifecycle(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	// A device that paired earlier exists before the page's first fetch.
	link := mintPairLink(t, f.api)
	_, code, _ := pairLinkFields(t, link)
	deviceID := claimCode(t, f.api.base, code, "E2E Claimant")

	openSettings(f)
	gotoSettingsPage(f, "servers", "servers-add")
	tileKey := "device-tile-" + deviceID
	f.waitTree(10*time.Second, "the claimed device's tile", func(s *treeSnapshot) bool {
		return s.byKey(tileKey) != nil
	})

	// Rename through the tile's menu; the dialog carries the current name.
	f.tileMenuChoose(tileKey, "Rename")
	f.waitTree(5*time.Second, "the rename dialog", func(s *treeSnapshot) bool {
		return s.byKey("servers-rename-panel") != nil
	})
	f.typeInto("rename-value", "Renamed Device")
	pressLabelWhenEnabled(f, "Save")
	f.waitTree(10*time.Second, "the tile to carry the new name", func(s *treeSnapshot) bool {
		tile := f.client.tree(f.winID).byKey(tileKey)
		return tile != nil && tile.Label == "Renamed Device"
	})

	// Revoke through the menu and its confirmation; the token stops at
	// once and the row stays. The menu is the UI's revocation surface: a
	// revoked device's tile offers the delete of the revoked row instead
	// of Revoke.
	f.tileMenuChoose(tileKey, "Revoke")
	f.waitTree(5*time.Second, "the revoke dialog", func(s *treeSnapshot) bool {
		return s.byKey("devices-remove-panel") != nil
	})
	f.pressInDialog("devices-remove-panel", "Revoke")
	listed := f.api.devicesList(t)
	revokedAt := (*int64)(nil)
	for _, d := range listed {
		if d.ID == deviceID {
			revokedAt = d.RevokedAt
		}
	}
	if revokedAt == nil {
		t.Errorf("the server's record shows no revocation: %+v", listed)
	}
	// The menu is the UI's revocation surface: a revoked device's tile
	// offers the delete of the revoked row instead of Revoke. The menu
	// rebuilds from the refetched rows, so a poll suffices.
	f.openTileMenu(tileKey)
	f.waitTree(10*time.Second, "the menu to offer the revoked delete", func(s *treeSnapshot) bool {
		return s.byRole("menuItem", "Delete the revoked device") != nil &&
			s.byRole("menuItem", "Revoke") == nil
	})
	f.pressEscape()

	// Delete the revoked row through its menu and its confirmation; the
	// record leaves the list for good.
	f.tileMenuChoose(tileKey, "Delete the revoked device")
	f.waitTree(5*time.Second, "the delete dialog", func(s *treeSnapshot) bool {
		return s.byKey("devices-remove-panel") != nil
	})
	f.pressInDialog("devices-remove-panel", "Delete")
	f.waitTree(10*time.Second, "the tile to vanish", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey(tileKey) == nil
	})
	for _, d := range f.api.devicesList(t) {
		if d.ID == deviceID {
			t.Errorf("the deleted device is still listed: %+v", d)
		}
	}
}

// TestServersRelayFormOnly protects the relay dialog's full lifecycle in a
// real window against a real server: unconfigured opens in edit with Apply
// disabled until the required fields fill; closing leaves configuration
// untouched. Applying writes a stanza and returns the open dialog to
// read-only; clearing after confirmation removes it and restores direct.
func TestServersRelayFormOnly(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	openSettings(f)
	gotoSettingsPage(f, "servers", "servers-add")

	f.press("servers-more")
	f.settle()
	more := f.client.tree(f.winID).byKey("servers-more")
	if more == nil {
		f.t.Fatal("no More actions control")
	}
	f.chooseMenuNearAt(more.Bounds.X+more.Bounds.Width/2, more.Bounds.Y+more.Bounds.Height/2, "Relay settings")
	f.waitTree(5*time.Second, "the relay dialog", func(s *treeSnapshot) bool {
		return s.byKey("servers-relay-panel") != nil
	})

	// Unconfigured dialog opens in edit state with Apply disabled until fields fill.
	f.waitTree(5*time.Second, "the apply to stay disabled while empty", func(s *treeSnapshot) bool {
		apply := f.client.tree(f.winID).byLabel("Apply")
		return apply != nil && apply.Disabled()
	})
	f.typeInto("relay-url", "wss://relay.example.com")
	f.typeInto("relay-id", "rly_ABCDEFGHIJKLMNOPQRSTUV")
	f.typeInto("relay-token", strings.Repeat("A", 43))
	f.waitTree(5*time.Second, "the apply to arm", func(s *treeSnapshot) bool {
		apply := f.client.tree(f.winID).byLabel("Apply")
		return apply != nil && !apply.Disabled()
	})

	// Closing without applying commits nothing and leaves no success note.
	f.pressInDialog("servers-relay-panel", "Cancel")
	f.waitTree(5*time.Second, "the relay dialog to close", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("servers-relay-panel") == nil
	})
	if f.client.tree(f.winID).hasText("The relay applies at once") {
		t.Error("the closed relay dialog left a success note behind")
	}

	// Reopen -> fill -> apply: dialog stays open and turns read-only.
	f.press("servers-more")
	f.settle()
	f.chooseMenuNearAt(more.Bounds.X+more.Bounds.Width/2, more.Bounds.Y+more.Bounds.Height/2, "Relay settings")
	f.waitTree(5*time.Second, "empty edit state on unconfigured server", func(s *treeSnapshot) bool {
		apply := s.byLabel("Apply")
		return apply != nil && apply.Disabled()
	})
	f.typeInto("relay-url", "wss://relay.example.com")
	f.typeInto("relay-id", "rly_ABCDEFGHIJKLMNOPQRSTUV")
	f.typeInto("relay-token", strings.Repeat("A", 43))
	f.waitTree(5*time.Second, "apply to arm after refill", func(s *treeSnapshot) bool {
		apply := s.byLabel("Apply")
		return apply != nil && !apply.Disabled()
	})
	f.pressInDialog("servers-relay-panel", "Apply")
	f.waitTree(5*time.Second, "read-only state after apply", func(s *treeSnapshot) bool {
		return s.byLabel("Edit") != nil && s.byLabel("Clear relay") != nil &&
			s.byLabel("Apply") == nil && s.hasText("The relay applies at once")
	})
	if u := f.client.tree(f.winID).byKey("relay-url"); u != nil {
		t.Fatalf("read-only summary must not render an input box: %+v", u)
	}
	if !f.client.tree(f.winID).hasText("wss://relay.example.com") {
		t.Fatal("read-only summary after apply does not show the saved relay URL")
	}
	f.pressInDialog("servers-relay-panel", "Clear relay")
	f.waitTree(5*time.Second, "inline clear confirmation", func(s *treeSnapshot) bool {
		return s.byLabel("Confirm clear") != nil
	})
	f.pressInDialog("servers-relay-panel", "Confirm clear")
	f.waitTree(5*time.Second, "unconfigured edit state after clear", func(s *treeSnapshot) bool {
		apply := s.byLabel("Apply")
		return apply != nil && apply.Disabled() && s.hasText("The relay is cleared")
	})
	f.pressLabel("Cancel")
	f.waitTree(5*time.Second, "the cleared relay dialog to close", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("servers-relay-panel") == nil
	})
}
