package ui

import "testing"

// TestSidebarSearchToggles closes the filter when the search action is
// clicked again: the action is the filter's explicit dismiss, so a second
// press must never leave the sidebar stuck in its search state.
func TestSidebarSearchToggles(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	tt.Frame()

	if err := tt.Click("Search sessions"); err != nil {
		t.Fatalf("open the session filter: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Filter sessions") {
		t.Errorf("the first click did not open the filter: %q", tt.Texts())
	}

	if err := tt.Click("Search sessions"); err != nil {
		t.Fatalf("close the session filter: %v", err)
	}
	tt.Frame()
	if tt.HasText("Filter sessions") {
		t.Errorf("the second click did not close the filter: %q", tt.Texts())
	}
}

// TestSidebarSearchClosesOnFocusLoss keeps the filter's focus-out
// dismissal: an empty filter goes when the focus moves elsewhere, while a
// query in progress keeps the filter open.
func TestSidebarSearchClosesOnFocusLoss(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	tt.Frame()

	if err := tt.Click("Search sessions"); err != nil {
		t.Fatalf("open the session filter: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Frame()
	if tt.HasText("Filter sessions") {
		t.Errorf("an empty filter stayed open after the focus left it: %q", tt.Texts())
	}

	// A filter holding a query survives the focus leaving, so that the
	// user can move to the results and back.
	if err := tt.Click("Search sessions"); err != nil {
		t.Fatalf("reopen the session filter: %v", err)
	}
	tt.Frame()
	tt.Type("wire")
	tt.Frame()
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Filter sessions") {
		t.Errorf("a filter holding a query closed when the focus left it: %q", tt.Texts())
	}
}
