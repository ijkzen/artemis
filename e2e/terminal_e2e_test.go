//go:build e2e

package e2e_test

import (
	"testing"
	"time"
)

// The terminal panel over the daemon's real PTYs: the header's toggle
// starts the workspace shell, the server's PTY list proves the process,
// the panel's new-terminal opens a second tab, and the panel's close ends
// the PTYs. Editor-style key events need the OS window's keyboard focus
// (see the non-parallel composer keyboard tests), so this case drives the
// process lifecycle through the panel controls and server PTY state.

// workspacePTYs counts the workspace's live PTYs on the server.
func (f *appFixture) workspacePTYs() int {
	var list struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := f.api.do("GET", "/api/v1/workspaces/"+f.workspaceID+"/ptys", nil, &list); err != nil {
		return -1
	}
	return len(list.Items)
}

func TestTerminalPanelRunsRealPTYs(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	f.press("terminal-toggle")

	// The panel opens with the workspace's shell tab.
	f.waitTree(5*time.Second, "the terminal panel", func(s *treeSnapshot) bool {
		return s.byKey("terminal-panel") != nil
	})
	f.waitTree(10*time.Second, "the shell tab", func(s *treeSnapshot) bool {
		return s.byRolePrefix("tab", "Terminal tab:") != nil
	})

	// A real PTY exists on the server for the workspace.
	f.waitTree(10*time.Second, "the server's PTY to appear", func(s *treeSnapshot) bool {
		return f.workspacePTYs() >= 1
	})

	// New terminal: a second tab, a second PTY.
	f.press("new-terminal")
	f.waitTree(5*time.Second, "a second tab", func(s *treeSnapshot) bool {
		tabs := 0
		for i := range s.Nodes {
			if n := &s.Nodes[i]; n.Role == "tab" && len(n.Label) > 13 && n.Label[:13] == "Terminal tab:" {
				tabs++
			}
		}
		return tabs >= 2
	})
	f.waitTree(10*time.Second, "a second PTY", func(s *treeSnapshot) bool {
		return f.workspacePTYs() >= 2
	})

	// One tab's own close ends its PTY; the panel's close is a view
	// toggle whose PTYs keep running. The per-tab close is embedded in
	// the tab's own control, so it carries no a11y node — the click aims
	// at its fixed spot in the active tab's right edge.
	active := f.client.tree(f.winID).find(func(n *treeNode) bool {
		return n.Role == "tab" && n.has("checked")
	})
	if active == nil {
		t.Fatal("no active terminal tab")
	}
	f.client.rawInput(f.winID, inputEvent{Type: "click",
		X: active.Bounds.X + active.Bounds.Width - 16,
		Y: active.Bounds.Y + active.Bounds.Height/2,
	})
	f.settle()
	f.waitTree(10*time.Second, "one PTY to remain", func(s *treeSnapshot) bool {
		return f.workspacePTYs() == 1
	})
	f.press("terminal-close")
	f.waitTree(5*time.Second, "the panel to close", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("terminal-panel") == nil
	})
	f.settle()
	if got := f.workspacePTYs(); got != 1 {
		t.Errorf("the PTYs after the panel close = %d, want the surviving 1", got)
	}
}
