//go:build e2e

package e2e_test

import (
	"strings"
	"testing"
	"time"
)

// Real-window Kanban smoke over a real artemisd and the desktop Automation
// socket: launcher tool entry, board creation with a plain name, card creation,
// card status change through the edit form, board archive read-only + shared
// archived filter in card search, and search-hit jump back into the archived
// board. No model turn is needed, so no LLM stub is configured.

func kanbanE2ETopDialog(s *treeSnapshot) *treeNode {
	var top *treeNode
	for i := range s.Nodes {
		n := &s.Nodes[i]
		if n.Role == "dialog" || n.Role == "alertDialog" {
			top = n
		}
	}
	return top
}

func kanbanE2EInNode(s *treeSnapshot, root *treeNode, pred func(*treeNode) bool) *treeNode {
	if root == nil {
		return nil
	}
	inside := map[nodeID]bool{root.ID: true}
	for changed := true; changed; {
		changed = false
		for i := range s.Nodes {
			if n := &s.Nodes[i]; !inside[n.ID] && inside[n.Parent] {
				inside[n.ID] = true
				changed = true
			}
		}
	}
	for i := range s.Nodes {
		if n := &s.Nodes[i]; inside[n.ID] && pred(n) {
			return n
		}
	}
	return nil
}

func kanbanE2EPressInTopDialog(f *appFixture, label string) {
	f.t.Helper()
	s := f.waitTree(5*time.Second, "top dialog button "+label, func(s *treeSnapshot) bool {
		d := kanbanE2ETopDialog(s)
		return kanbanE2EInNode(s, d, func(n *treeNode) bool {
			return (n.Role == "button" || n.Role == "switch") && n.Label == label && !n.Disabled()
		}) != nil
	})
	n := kanbanE2EInNode(s, kanbanE2ETopDialog(s), func(n *treeNode) bool {
		return (n.Role == "button" || n.Role == "switch") && n.Label == label && !n.Disabled()
	})
	f.pressNode(n)
}

func kanbanE2EPressStatusDropdownInTopDialog(f *appFixture, label string) {
	f.t.Helper()
	s := f.waitTree(5*time.Second, "status dropdown "+label, func(s *treeSnapshot) bool {
		d := kanbanE2ETopDialog(s)
		return kanbanE2EInNode(s, d, func(n *treeNode) bool {
			return n.Role == "menuButton" && n.Label == label && !n.Disabled()
		}) != nil
	})
	n := kanbanE2EInNode(s, kanbanE2ETopDialog(s), func(n *treeNode) bool {
		return n.Role == "menuButton" && n.Label == label && !n.Disabled()
	})
	f.pressNode(n)
}

func kanbanE2ESetFieldInTopDialog(f *appFixture, label, text string) {
	f.t.Helper()
	s := f.waitTree(5*time.Second, "top dialog field "+label, func(s *treeSnapshot) bool {
		d := kanbanE2ETopDialog(s)
		return kanbanE2EInNode(s, d, func(n *treeNode) bool {
			return n.Role == "textField" && n.Label == label
		}) != nil
	})
	field := kanbanE2EInNode(s, kanbanE2ETopDialog(s), func(n *treeNode) bool {
		return n.Role == "textField" && n.Label == label
	})
	f.client.actIDText(f.winID, field.ID, "setValue", text)
	f.settle()
}

func kanbanE2EMenuItemExists(s *treeSnapshot, label string) bool {
	return s.find(func(n *treeNode) bool {
		return strings.HasPrefix(n.Role, "menuItem") && n.Label == label
	}) != nil
}

func TestKanbanDesktopRealWindowLifecycleAndSearchJump(t *testing.T) {
	f := startApp(t, startOptions{
		workspaceFiles:    map[string]string{"README.md": "# kanban e2e\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	f.openPaneTab("pane-tool-kanban")

	// Empty project initially has no boards: use the New board primary button.
	f.waitTree(10*time.Second, "kanban empty state", func(s *treeSnapshot) bool {
		return s.byLabel("New board") != nil
	})
	f.pressLabel("New board")
	kanbanE2ESetFieldInTopDialog(f, "Name", "2026 十二月")
	kanbanE2EPressInTopDialog(f, "Create board")

	// Three fixed columns and card add actions render for the new board.
	f.waitTree(10*time.Second, "new board three columns", func(s *treeSnapshot) bool {
		return s.byLabel("Add card: Todo") != nil &&
			s.byLabel("Todo") != nil && s.byLabel("Doing") != nil && s.byLabel("Done") != nil
	})

	// Create a card in Todo.
	f.pressLabel("Add card: Todo")
	kanbanE2ESetFieldInTopDialog(f, "Title", "Ship Kanban e2e card")
	kanbanE2EPressInTopDialog(f, "Add card")
	f.waitTree(10*time.Second, "created card on board", func(s *treeSnapshot) bool {
		return s.byRole("listItem", "Ship Kanban e2e card") != nil || s.byLabel("Ship Kanban e2e card") != nil
	})

	// Open card edit dialog and switch its status to Doing via the Status dropdown.
	cardBtn := f.client.tree(f.winID).find(func(n *treeNode) bool {
		return n.Role == "listItem" && n.Label == "Ship Kanban e2e card"
	})
	if cardBtn == nil {
		f.pressLabel("Ship Kanban e2e card")
	} else {
		f.pressNode(cardBtn)
	}
	kanbanE2EPressStatusDropdownInTopDialog(f, "Status")
	item := f.waitTree(5*time.Second, "status option Doing menu item", func(s *treeSnapshot) bool {
		return s.byRole("menuItem", "Doing") != nil
	}).byRole("menuItem", "Doing")
	f.pressNode(item)
	kanbanE2EPressInTopDialog(f, "Save")

	// Verify card now sits horizontally inside the Doing column group bounds.
	f.waitTree(10*time.Second, "card moved into Doing column", func(s *treeSnapshot) bool {
		card := s.byRole("listItem", "Ship Kanban e2e card")
		if card == nil {
			card = s.find(func(n *treeNode) bool { return n.Label == "Ship Kanban e2e card" })
		}
		doing := s.byLabel("Doing")
		todo := s.byLabel("Todo")
		if card == nil || doing == nil || todo == nil || card.Bounds.Width <= 0 {
			return false
		}
		return card.Bounds.X > todo.Bounds.X && card.Bounds.X >= doing.Bounds.X-4
	})

	// Archive the current board via Board actions: stays open, read-only,
	// archived chip inside the selector trigger (no banner row below toolbar).
	f.pressLabel("Board actions")
	f.chooseMenuItem("Archive board")
	f.waitTree(10*time.Second, "archived read-only board badge in selector", func(s *treeSnapshot) bool {
		trig := s.byLabelPrefix("Board: ")
		return trig != nil && strings.Contains(trig.Label, "Archived") && s.byLabel("Add card: Todo") == nil
	})

	// Board selector under default filter hides the archived board.
	s := f.client.tree(f.winID)
	trigger := s.byLabelPrefix("Board: ")
	if trigger == nil {
		trigger = s.byRolePrefix("menuButton", "Board: ")
	}
	if trigger == nil {
		t.Fatalf("board selector trigger not found\n%s", s.summarize(120))
	}
	f.pressNode(trigger)
	f.waitTree(5*time.Second, "board selector menu open", func(s *treeSnapshot) bool {
		return kanbanE2EMenuItemExists(s, "New board")
	})
	if kanbanE2EMenuItemExists(f.client.tree(f.winID), "2026 十二月") {
		t.Fatal("archived board still listed in default board selector menu")
	}
	f.pressKey("Escape")

	// Search with shared filter OFF finds no card from archived board; toggling
	// Show archived inside search reveals the card with its Archived badge.
	f.pressLabel("Search cards")
	s = f.waitTree(5*time.Second, "card search dialog", func(s *treeSnapshot) bool {
		d := kanbanE2ETopDialog(s)
		return d != nil && kanbanE2EInNode(s, d, func(n *treeNode) bool { return n.Role == "textField" }) != nil
	})
	searchField := kanbanE2EInNode(s, kanbanE2ETopDialog(s), func(n *treeNode) bool { return n.Role == "textField" })
	f.client.actIDText(f.winID, searchField.ID, "setValue", "Ship Kanban")
	f.settle()
	// Give 200ms debounce + HTTP roundtrip a moment via waitTree for either state.
	f.waitTree(8*time.Second, "filtered search returns No matching cards for archived-only hit", func(s *treeSnapshot) bool {
		d := kanbanE2ETopDialog(s)
		return d != nil && kanbanE2EInNode(s, d, func(n *treeNode) bool {
			return n.Label == "No matching cards"
		}) != nil
	})
	kanbanE2EPressInTopDialog(f, "Show archived")
	f.waitTree(10*time.Second, "search finds archived card when filter on", func(s *treeSnapshot) bool {
		d := kanbanE2ETopDialog(s)
		return kanbanE2EInNode(s, d, func(n *treeNode) bool {
			return n.Role == "listItem" && n.Label == "Ship Kanban e2e card"
		}) != nil
	})

	// Click the search result: search closes, current board shows card highlighted/visible.
	s = f.client.tree(f.winID)
	hit := kanbanE2EInNode(s, kanbanE2ETopDialog(s), func(n *treeNode) bool {
		return n.Role == "listItem" && n.Label == "Ship Kanban e2e card"
	})
	f.pressNode(hit)
	f.waitTree(10*time.Second, "search jump lands on card with search closed", func(s *treeSnapshot) bool {
		d := kanbanE2ETopDialog(s)
		card := s.byRole("listItem", "Ship Kanban e2e card")
		return d == nil && card != nil && card.Bounds.Width > 0
	})
}
