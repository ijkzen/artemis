//go:build e2e

package e2e_test

import (
	"testing"
	"time"
)

// The shell's own controls. The app menu bar is system chrome outside the
// app's a11y tree, and a synthetic accelerator key event never reaches it
// (probed: Cmd+, did not open Settings), so the menu's functions are
// driven through the window's own controls: the header's quiet actions,
// the sidebar's toggle, and the panels' own close actions.

// sendKey sends one accelerator-syntax key event to the window: the
// automation input parses "CmdOrCtrl+J" the way menu accelerators write
// them. View-level shortcuts receive it; the app menu does not.
func (f *appFixture) sendKey(accel string) {
	f.t.Helper()
	f.client.rawInput(f.winID, inputEvent{Type: "key", Key: accel})
	f.settle()
}

// chooseAppMenu picks one item of the native application menu by its
// titles along the path, the way a user's click on the menu bar does.
func (f *appFixture) chooseAppMenu(path ...string) {
	f.t.Helper()
	f.client.menu(f.winID, path...)
	f.settle()
}

// TestShellAppMenuDrivesTheShell protects the application menu: the
// View items toggle the terminal, the side pane, and the sidebar, File's
// Settings opens the page, and Add project opens the picker — each through
// the real menu bar, with the in-window close actions returning.
func TestShellAppMenuDrivesTheShell(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()

	// The terminal opens through the menu and closes through the panel's
	// own close.
	f.chooseAppMenu("View", "Toggle terminal")
	f.waitTree(5*time.Second, "the terminal panel to open", func(s *treeSnapshot) bool {
		return s.byKey("terminal-panel") != nil
	})
	f.press("terminal-close")
	f.waitTree(5*time.Second, "the terminal panel to close", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("terminal-panel") == nil
	})

	// The side pane opens through the menu and closes through the strip's
	// own toggle.
	f.chooseAppMenu("View", "Toggle side pane")
	f.waitTree(5*time.Second, "the side pane to open", func(s *treeSnapshot) bool {
		return s.byKey("side-pane") != nil
	})
	f.press("pane-toggle")
	f.waitTree(5*time.Second, "the side pane to close", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("side-pane") == nil
	})

	// The sidebar collapses through the menu and returns through the same
	// item.
	f.chooseAppMenu("View", "Toggle Sidebar")
	f.waitTree(5*time.Second, "the sidebar to collapse", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("sidebar") == nil
	})
	f.chooseAppMenu("View", "Toggle Sidebar")
	f.waitTree(5*time.Second, "the sidebar to expand", func(s *treeSnapshot) bool {
		return s.byKey("sidebar") != nil
	})

	// File's Settings opens the page; the back row returns.
	f.chooseAppMenu("File", "Settings…")
	f.waitTree(5*time.Second, "settings to open", func(s *treeSnapshot) bool {
		return s.byKey("settings-nav") != nil
	})
	f.press("settings-back")
	f.waitTree(5*time.Second, "settings to close", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("settings-nav") == nil
	})

	// File's Add project opens the picker over the main window.
	f.chooseAppMenu("File", "Add project")
	f.waitTree(5*time.Second, "the add-project picker to open", func(s *treeSnapshot) bool {
		return s.byKey("workspace-picker-panel") != nil
	})
	f.pressEscape()
	f.waitTree(5*time.Second, "the picker to close", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("workspace-picker-panel") == nil
	})
}

// TestShellQuietActionsDriveTheShell protects the shell's toggles: the
// header's terminal and pane actions open their panels, the panels' own
// close actions return, and the sidebar collapses and expands from the
// floating toggle beside the traffic lights.
func TestShellQuietActionsDriveTheShell(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()

	// The session view's header carries the quiet actions.
	f.waitTree(5*time.Second, "the header actions", func(s *treeSnapshot) bool {
		return s.byKey("terminal-toggle") != nil
	})

	// The terminal opens through the header action and closes through the
	// panel's own close. A panel's exit animates, so the next header
	// press waits for a fresh read rather than trusting the last frame.
	f.press("terminal-toggle")
	f.waitTree(5*time.Second, "the terminal panel to open", func(s *treeSnapshot) bool {
		return s.byKey("terminal-panel") != nil
	})
	f.press("terminal-close")
	f.waitTree(5*time.Second, "the terminal panel to close", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("terminal-panel") == nil
	})

	// The side pane opens through the draft header's toggle while it is
	// closed and closes through the strip's own toggle once it is open.
	f.pressNode(f.waitTree(5*time.Second, "the draft header's pane toggle", func(s *treeSnapshot) bool {
		return s.byKey("draft-panel-toggle") != nil
	}).byKey("draft-panel-toggle"))
	f.waitTree(5*time.Second, "the side pane to open", func(s *treeSnapshot) bool {
		return s.byKey("side-pane") != nil
	})
	f.press("pane-toggle")
	f.waitTree(5*time.Second, "the side pane to close", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("side-pane") == nil
	})

	// The sidebar collapses through the floating toggle and returns
	// through the same one, which keeps its spot while closed.
	f.press("sidebar-toggle")
	f.waitTree(5*time.Second, "the sidebar to collapse", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("sidebar") == nil
	})
	f.press("sidebar-toggle")
	f.waitTree(5*time.Second, "the sidebar to expand", func(s *treeSnapshot) bool {
		return s.byKey("sidebar") != nil
	})

	// The sidebar's Settings action opens the page; the back row returns.
	f.press("sidebar-settings")
	f.waitTree(5*time.Second, "settings to open", func(s *treeSnapshot) bool {
		return s.byKey("settings-nav") != nil
	})
	f.press("settings-back")
	f.waitTree(5*time.Second, "settings to close", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("settings-nav") == nil
	})
}

// TestShellNewSessionFromTheSidebar protects the sidebar's New session
// action: a run's transcript yields to a fresh draft, and the composer
// comes back empty.
func TestShellNewSessionFromTheSidebar(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	f.typeComposer("run this once")
	f.press("primary-send")
	f.waitTree(20*time.Second, "the turn to complete", composerIdle)
	if !f.client.tree(f.winID).hasText("a reply") {
		t.Fatal("the reply never rendered")
	}

	// New session: the draft resets, the reply leaves the view.
	f.press("new-session")
	f.waitTree(10*time.Second, "the transcript to yield to a fresh draft", func(s *treeSnapshot) bool {
		return !f.client.tree(f.winID).hasText("a reply") && composerIdle(f.client.tree(f.winID))
	})
}
