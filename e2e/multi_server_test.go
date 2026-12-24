//go:build e2e

package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// pairPeerThroughUI pairs a second daemon through the paste-link and pair
// confirmation flow and returns the server name shown on its tile.
func pairPeerThroughUI(t *testing.T, f *appFixture, peer *peerDaemon) string {
	t.Helper()
	link := mintPairLink(t, peer.api)
	openSettings(f)
	gotoSettingsPage(f, "servers", "servers-add")
	f.pressMenuButton("servers-add", "Paste a pairing link")
	f.waitTree(5*time.Second, "the paste dialog", func(s *treeSnapshot) bool {
		return s.byKey("servers-paste-panel") != nil
	})
	f.typeInto("paste-link", link)
	f.pressLabel("Connect")
	f.waitTree(5*time.Second, "the paste dialog to close", func(s *treeSnapshot) bool {
		return s.byKey("servers-paste-panel") == nil
	})
	// The confirmation is a modal in the main window, not a second window.
	f.windowGone("Pair a server", 5*time.Second)
	f.waitTree(15*time.Second, "the probe to verify the server", func(s *treeSnapshot) bool {
		return s.byKey("pair-confirm-panel") != nil && s.hasText("Server: ")
	})
	pair := f.waitTree(5*time.Second, "the Pair button to arm", func(s *treeSnapshot) bool {
		b := s.byRole("button", "Pair")
		return b != nil && !b.Disabled()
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

	tileKey := "server-tile-" + peer.fingerprint
	return f.waitTree(15*time.Second, "the paired peer tile", func(s *treeSnapshot) bool {
		return s.byKey(tileKey) != nil
	}).byKey(tileKey).Label
}

// switcherRowState reads one server row's description in the switcher
// menu and closes the menu again.
func switcherRowState(f *appFixture, name string, timeout time.Duration) string {
	f.t.Helper()
	if f.client.tree(f.winID).byKey("settings-back") != nil {
		f.press("settings-back")
	}
	f.waitTree(5*time.Second, "the shell before the switcher", func(s *treeSnapshot) bool {
		return s.byKey("server-switcher") != nil
	})
	f.press("server-switcher")
	row := f.waitTree(timeout, "the switcher row for "+name, func(s *treeSnapshot) bool {
		r := s.byRole("menuItemRadio", name)
		return r != nil && r.Description != ""
	}).byRole("menuItemRadio", name)
	desc := row.Description
	f.pressEscape()
	return desc
}

// TestServersSwitchActiveServerBetweenTwoDaemons protects multi-server
// routing: after pairing a second daemon, choosing it in the switcher
// moves the sidebar to that server's workspaces and sessions and hides
// the local server's, and switching back restores them.
func TestServersSwitchActiveServerBetweenTwoDaemons(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"local reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# local\n"},
		registerWorkspace: true,
	})
	f.api.createSession(f.workspaceID, "Local Only Session")

	peer := startPeerDaemon(t, f.dir)
	peerRoot := filepath.Join(f.dir, "peer-project")
	if err := writeFiles(peerRoot, map[string]string{"PEER.md": "# peer\n"}); err != nil {
		t.Fatal(err)
	}
	peerWs := peer.api.createWorkspace(peerRoot)
	peer.api.createSession(peerWs.ID, "Peer Only Session")

	peerName := pairPeerThroughUI(t, f, peer)
	f.press("settings-back")
	f.waitTree(10*time.Second, "the local session in the sidebar", func(s *treeSnapshot) bool {
		return s.hasText("Local Only Session")
	})

	// Switch to the peer server through the switcher radio item.
	f.press("server-switcher")
	peerRadio := f.waitTree(5*time.Second, "the peer radio row", func(s *treeSnapshot) bool {
		return s.byRole("menuItemRadio", peerName) != nil
	}).byRole("menuItemRadio", peerName)
	f.pressNode(peerRadio)
	f.waitTree(15*time.Second, "the peer server's projects and sessions", func(s *treeSnapshot) bool {
		return s.byLabel("Server "+peerName) != nil &&
			s.byLabel("Project "+filepath.Base(peerRoot)) != nil &&
			s.hasText("Peer Only Session") &&
			!s.hasText("Local Only Session")
	})

	// Switch back to the local managed server: its session returns and
	// the peer's leaves.
	f.press("server-switcher")
	localRadio := f.waitTree(5*time.Second, "the Local server radio row", func(s *treeSnapshot) bool {
		return s.byRole("menuItemRadio", "Local server") != nil
	}).byRole("menuItemRadio", "Local server")
	f.pressNode(localRadio)
	f.waitTree(15*time.Second, "the local server's view again", func(s *treeSnapshot) bool {
		return s.byLabel("Server Local server") != nil &&
			s.hasText("Local Only Session") &&
			!s.hasText("Peer Only Session")
	})
}

// TestRestartReattachesPairedPeerAndDropsTokenOnRemove protects durable
// remote-server credentials: the file token store persists the device
// token at 0600, a fresh app process reconnects the paired server without
// re-pairing, and removing the server deletes its token from disk.
func TestRestartReattachesPairedPeerAndDropsTokenOnRemove(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"local reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# local\n"},
		registerWorkspace: true,
	})
	peer := startPeerDaemon(t, f.dir)
	peerName := pairPeerThroughUI(t, f, peer)
	if state := switcherRowState(f, peerName, 20*time.Second); state != "Connected" {
		t.Fatalf("peer state before restart = %q, want Connected", state)
	}

	secretsPath := filepath.Join(f.dir, "secrets.json")
	info, err := os.Stat(secretsPath)
	if err != nil {
		t.Fatalf("stat secrets file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("secrets file mode = %o, want 600", perm)
	}
	readSecrets := func() map[string]string {
		raw, err := os.ReadFile(secretsPath)
		if err != nil {
			t.Fatalf("read secrets file: %v", err)
		}
		var m map[string]string
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("parse secrets file: %v", err)
		}
		return m
	}
	before := readSecrets()
	var savedKey, savedToken string
	for k, v := range before {
		if v != "" {
			savedKey, savedToken = k, v
			break
		}
	}
	if savedToken == "" {
		t.Fatalf("paired peer stored no token in the secrets file: %+v", before)
	}

	// Quit and relaunch against the same daemon and config directory.
	f.quitViaMenu()
	select {
	case <-f.done:
	case <-time.After(20 * time.Second):
		t.Fatal("the first app did not quit in 20s")
	}
	f.launch(f.bin, f.env())
	f.winID = int(waitForWindow(f.t, f.client, f.done, &f.waitErr, "Artemis", 30*time.Second).ID)
	f.waitConnected(45 * time.Second)

	// The switcher lists the peer as Connected on its own (no paste or
	// re-pair): the registry entry and file token both survived restart.
	f.press("server-switcher")
	f.waitTree(30*time.Second, "the peer auto-attached after restart", func(s *treeSnapshot) bool {
		r := s.byRole("menuItemRadio", peerName)
		return r != nil && r.Description == "Connected"
	})
	f.pressEscape()

	// Removing the server deletes its token from the file store as well.
	openSettings(f)
	gotoSettingsPage(f, "servers", "servers-add")
	tileKey := "server-tile-" + peer.fingerprint
	f.tileMenuChoose(tileKey, "Delete")
	f.waitTree(5*time.Second, "the peer removal dialog", func(s *treeSnapshot) bool {
		return s.byKey("servers-remove-panel") != nil
	})
	f.pressInDialog("servers-remove-panel", "Delete")
	f.waitTree(10*time.Second, "the peer tile to vanish", func(s *treeSnapshot) bool {
		return s.byKey(tileKey) == nil
	})
	after := readSecrets()
	if _, ok := after[savedKey]; ok {
		t.Error("the removed server's key is still in the secrets file")
	}
	for _, v := range after {
		if v == savedToken {
			t.Error("the removed server's token value is still in the secrets file")
		}
	}
}
