//go:build e2e

package e2e_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// The scheduled-task page over real server state: the list's create, edit,
// and delete flows through the shared controller; the custom-repeat
// dialog's steppers, unit menu, weekday toggles, monthly rule, and ends
// calendar; and a manual run whose history row jumps to its session.

// openAutomationsPage opens the page from the sidebar and waits for its
// list state: the actions row plus either the empty state or a task card
// (the card's run badge is a text inside a labeled button, invisible to
// the a11y tree, so a populated list proves itself by its cards).
func (f *appFixture) openAutomationsPage() {
	f.t.Helper()
	f.press("automations-entry")
	f.waitTree(10*time.Second, "the page to load", func(s *treeSnapshot) bool {
		return s.byKey("automations-add") != nil &&
			(s.hasText("No scheduled tasks yet") ||
				s.find(func(n *treeNode) bool {
					return strings.HasPrefix(n.keyString, "automation-card-")
				}) != nil)
	})
}

// automationCard returns the card of the task title. The match takes the
// card key, not just the label: a run's session row in the sidebar can
// carry the task's title too.
func (f *appFixture) automationCard(title string) *treeNode {
	f.t.Helper()
	card := f.client.tree(f.winID).find(func(n *treeNode) bool {
		return n.Role == "button" && strings.HasPrefix(n.keyString, "automation-card-") &&
			n.Label == title
	})
	if card == nil {
		f.t.Fatalf("no card %q\n%s", title, f.client.tree(f.winID).summarize(80))
	}
	return card
}

// openAutomationCardMenu opens a card's overflow menu with a pointer
// click: the trigger is embedded in the card's own button element, so it
// carries no a11y node of its own — the click aims at its fixed spot, the
// 24-DIP trigger inside the card's 12-DIP padding at the top-right corner.
func (f *appFixture) openAutomationCardMenu(card *treeNode) {
	f.t.Helper()
	x := card.Bounds.X + card.Bounds.Width - 24
	y := card.Bounds.Y + 24
	f.client.rawInput(f.winID, inputEvent{Type: "click", X: x, Y: y})
	f.settle()
}

// chooseCardMenuItem opens the card's overflow menu and picks the item
// nearest the trigger.
func (f *appFixture) chooseCardMenuItem(card *treeNode, label string) {
	f.t.Helper()
	f.openAutomationCardMenu(card)
	f.chooseMenuNearAt(card.Bounds.X+card.Bounds.Width-24, card.Bounds.Y+24, label)
}

// TestAutomationsCreateEditDelete protects the list's CRUD: the required
// fields gate the create, a daily schedule fills the draft, the card lists
// with its schedule, the edit form renames the task, the status filters
// narrow, and the card menu's delete confirms before removing.
func TestAutomationsCreateEditDelete(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.openAutomationsPage()

	// The create form gates on its required fields: with the schedule
	// unset and the prompt empty, a submit leaves the draft open.
	f.press("automations-add")
	f.waitTree(5*time.Second, "the create form", func(s *treeSnapshot) bool {
		return s.byKey("automation-create") != nil
	})
	f.press("automation-create")
	f.waitTree(5*time.Second, "the draft to stay open", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("automation-create") != nil &&
			f.client.tree(f.winID).byLabel("Nightly readme check") == nil
	})

	// The daily frequency fills the draft's schedule; the row's preview
	// reads it back.
	f.typeInto("automation-title", "Nightly readme check")
	f.typeInto("automation-prompt", "Read the readme and summarize it.")
	f.pressMenuButton("automation-schedule-add", "Daily")
	// The schedule row is a keyed plain row, so it emits no a11y node of
	// its own — its remove button and the row's preview text do.
	f.waitTree(5*time.Second, "the schedule row", func(s *treeSnapshot) bool {
		return s.byKey("automation-schedule-remove") != nil && s.hasText("Daily at")
	})

	// The create lands and the list shows the card. The card's schedule
	// badge is a text inside a labeled button, invisible to the a11y
	// tree — the card's key and label are its list surface.
	f.press("automation-create")
	f.waitTree(15*time.Second, "the card to list", func(s *treeSnapshot) bool {
		return s.find(func(n *treeNode) bool {
			return n.Role == "button" && strings.HasPrefix(n.keyString, "automation-card-") &&
				n.Label == "Nightly readme check"
		}) != nil
	})

	// The status filters appear with the first task; the failed filter
	// holds no match, and All returns the card.
	f.press("automations-filter-failed")
	f.waitTree(5*time.Second, "the failed filter to empty", func(s *treeSnapshot) bool {
		return s.hasText("No tasks match this filter")
	})
	f.press("automations-filter-all")
	f.waitTree(5*time.Second, "the card to return", func(s *treeSnapshot) bool {
		return s.byLabel("Nightly readme check") != nil
	})

	// The card's click opens the edit form; a rename lands on the card.
	f.pressNode(f.automationCard("Nightly readme check"))
	f.waitTree(5*time.Second, "the edit form", func(s *treeSnapshot) bool {
		return s.byKey("automation-save") != nil
	})
	f.typeInto("automation-title", "Nightly readme sweep")
	pressLabelWhenEnabled(f, "Save")
	f.waitTree(15*time.Second, "the renamed card to list", func(s *treeSnapshot) bool {
		return s.byLabel("Nightly readme sweep") != nil
	})

	// The card menu's delete confirms over a dialog, and the removal
	// returns the empty state.
	f.chooseCardMenuItem(f.automationCard("Nightly readme sweep"), "Delete")
	f.waitTree(5*time.Second, "the delete dialog", func(s *treeSnapshot) bool {
		return s.byKey("automation-delete-panel") != nil &&
			s.hasText("Delete “Nightly readme sweep”? This cannot be undone.")
	})
	f.pressInDialog("automation-delete-panel", "Delete")
	f.waitTree(10*time.Second, "the empty state to return", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byLabel("Nightly readme sweep") == nil &&
			f.client.tree(f.winID).hasText("No scheduled tasks yet")
	})
}

// TestAutomationsCustomRepeatDialog protects the custom-repeat dialog: the
// interval stepper steps, the unit menu switches the rule row, the weekday
// toggles add days, the monthly rule moves to by-weekday, and the ends
// option arms a calendar whose pick arms the confirm.
func TestAutomationsCustomRepeatDialog(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.openAutomationsPage()
	f.press("automations-add")
	f.waitTree(5*time.Second, "the create form", func(s *treeSnapshot) bool {
		return s.byKey("automation-schedule-add") != nil
	})

	// Custom opens the dialog.
	f.pressMenuButton("automation-schedule-add", "Custom")
	f.waitTree(5*time.Second, "the custom repeat dialog", func(s *treeSnapshot) bool {
		return s.byKey("automation-custom-repeat-panel") != nil
	})

	// The stepper raises the interval's value.
	interval := f.client.tree(f.winID).byKey("automation-custom-interval")
	if interval == nil {
		t.Fatalf("no interval field\n%s", f.client.tree(f.winID).summarize(80))
	}
	start := interval.Value
	f.press("custom-interval-up")
	f.waitTree(5*time.Second, "the interval to step", func(s *treeSnapshot) bool {
		now := f.client.tree(f.winID).byKey("automation-custom-interval")
		return now != nil && now.Value != start && now.Value != ""
	})

	// Weeks arms the weekday toggle row; Wednesday joins Monday.
	f.pressMenuButton("automation-custom-unit", "weeks")
	f.waitTree(5*time.Second, "the weekday toggles", func(s *treeSnapshot) bool {
		return s.byKey("custom-weekday-1") != nil
	})
	f.press("custom-weekday-3")
	pressLabelWhenEnabled(f, "Confirm")
	// The schedule row is a keyed plain row, so it emits no a11y node of
	// its own — its remove button and the row's preview text do.
	f.waitTree(5*time.Second, "the schedule row to read the repeat", func(s *treeSnapshot) bool {
		return s.byKey("automation-schedule-remove") != nil &&
			s.hasText("Every 2 weeks") && s.hasText("Mon, Wed")
	})

	// Reopening carries the saved interval; months moves the rule to
	// by-weekday and Friday wins.
	f.pressMenuButton("automation-custom-repeat", "Custom repeat")
	f.waitTree(5*time.Second, "the dialog to reopen", func(s *treeSnapshot) bool {
		now := f.client.tree(f.winID).byKey("automation-custom-interval")
		return f.client.tree(f.winID).byKey("automation-custom-repeat-panel") != nil &&
			now != nil && now.Value != "" && now.Value != "1"
	})
	f.pressMenuButton("automation-custom-unit", "months")
	f.waitTree(5*time.Second, "the monthly rule row", func(s *treeSnapshot) bool {
		return s.byKey("custom-monthly-mode") != nil
	})
	f.pressMenuButton("custom-monthly-mode", "By weekday")
	f.waitTree(5*time.Second, "the monthly weekday toggles", func(s *treeSnapshot) bool {
		return s.byKey("custom-monthly-weekday-5") != nil
	})
	f.press("custom-monthly-weekday-5")
	pressLabelWhenEnabled(f, "Confirm")
	f.waitTree(5*time.Second, "the rule to read the first Friday", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).hasText("the first Fri")
	})

	// Reopening carries the saved repeat; the ends option arms a date
	// picker whose calendar day fills the value and the confirm lands it.
	f.pressMenuButton("automation-custom-repeat", "Custom repeat")
	f.waitTree(5*time.Second, "the dialog to reopen", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("automation-custom-repeat-panel") != nil
	})
	f.press("custom-ends-date")
	f.press("custom-end-date")
	// The calendar panel is a keyed plain column, so it emits no a11y
	// node of its own — its day buttons do.
	f.waitTree(5*time.Second, "the calendar", func(s *treeSnapshot) bool {
		return s.find(func(n *treeNode) bool {
			return strings.HasPrefix(n.keyString, "custom-end-day-")
		}) != nil
	})
	// The current month's later days can fall behind today's date guard
	// near month's end; a step forward lands on a whole available month.
	f.press("custom-end-next")
	next := time.Now().AddDate(0, 1, 0)
	day := fmt.Sprintf("%d-%02d-15", next.Year(), int(next.Month()))
	f.press("custom-end-day-" + day)
	pressLabelWhenEnabled(f, "Confirm")
	f.waitTree(5*time.Second, "the dialog to land", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("automation-custom-repeat-panel") == nil
	})

	// A final reopen reads the end date's radio as the chosen end.
	f.pressMenuButton("automation-custom-repeat", "Custom repeat")
	f.waitTree(5*time.Second, "the dialog to reopen", func(s *treeSnapshot) bool {
		radio := f.client.tree(f.winID).byKey("custom-ends-date")
		return f.client.tree(f.winID).byKey("automation-custom-repeat-panel") != nil &&
			radio != nil && (radio.has("checked") || radio.has("selected"))
	})
}

// TestAutomationsRunNowHistoryAndSession protects the run path: a seeded
// task's run-now dispatches a real execution against the model, the
// history tab lists the run once it succeeds, the row menu jumps to the
// run's session, and the run deletes from its menu.
func TestAutomationsRunNowHistoryAndSession(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"the task ran"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	seed := struct {
		ID string `json:"id"`
	}{}
	if err := f.api.do("POST", "/api/v1/automations", map[string]any{
		"workspaceID": f.workspaceID,
		"title":       "Morning digest",
		"prompt":      "Read the readme and summarize it.",
		"cronExpr":    "0 12 * * *",
		"recurring":   true,
	}, &seed); err != nil {
		t.Fatalf("seed the task: %v", err)
	}
	f.openAutomationsPage()
	f.pressNode(f.automationCard("Morning digest"))
	f.waitTree(5*time.Second, "the edit form", func(s *treeSnapshot) bool {
		return s.byKey("automation-run-now") != nil
	})

	// Run now dispatches through the server; the task's prompt reaches
	// the model in a fresh session.
	f.press("automation-run-now")

	// The run record appears and finishes against the scripted model.
	runID := ""
	f.waitTree(45*time.Second, "the run to succeed", func(s *treeSnapshot) bool {
		var list struct {
			Items []struct {
				RunID     string          `json:"runID"`
				Outcome   json.RawMessage `json:"outcome"`
				SessionID json.RawMessage `json:"sessionID"`
			} `json:"items"`
		}
		if err := f.api.do("GET", "/api/v1/automations/"+seed.ID+"/runs", nil, &list); err != nil {
			return false
		}
		if len(list.Items) == 0 {
			return false
		}
		if !strings.Contains(string(list.Items[0].Outcome), "succeeded") {
			return false
		}
		runID = list.Items[0].RunID
		return runID != ""
	})

	// The history tab lists the run with its success and source. The
	// run's row is a keyed plain row, so it emits no a11y node of its
	// own — its menu button and the row's status/source texts do.
	f.press("automation-tab-history")
	f.waitTree(15*time.Second, "the run row", func(s *treeSnapshot) bool {
		return s.byKey("automation-run-menu-"+runID) != nil &&
			s.hasText("Succeeded") && s.hasText("Manual")
	})

	// The row menu opens the run's session; the transcript shows the
	// task's answer, and the prompt bubble carries the scheduled-task
	// marker.
	f.pressMenuButton("automation-run-menu-"+runID, "Go to session")
	f.waitTree(15*time.Second, "the run's session", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("automations-add") == nil &&
			f.client.tree(f.winID).hasText("the task ran") &&
			f.client.tree(f.winID).hasText("Sent by scheduled task")
	})
	if texts := f.stub.userTexts(); !strings.Contains(strings.Join(texts, "\n"),
		"Read the readme and summarize it.") {
		t.Errorf("the model never saw the task's prompt, saw %q", texts)
	}

	// The page returns through the sidebar, straight to its list.
	f.press("automations-entry")
	f.waitTree(5*time.Second, "the page to return", func(s *treeSnapshot) bool {
		return s.byKey("automations-add") != nil
	})
	f.pressNode(f.automationCard("Morning digest"))
	f.waitTree(5*time.Second, "the history tab", func(s *treeSnapshot) bool {
		return s.byKey("automation-tab-history") != nil
	})
	f.press("automation-tab-history")
	f.waitTree(15*time.Second, "the run row to return", func(s *treeSnapshot) bool {
		return s.byKey("automation-run-menu-"+runID) != nil
	})
	f.pressMenuButton("automation-run-menu-"+runID, "Delete run")
	f.waitTree(10*time.Second, "the run to leave the history", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("automation-run-menu-"+runID) == nil &&
			f.client.tree(f.winID).hasText("No runs yet.")
	})
}
