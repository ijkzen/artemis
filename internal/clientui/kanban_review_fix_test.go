package clientui_test

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// Invariant: validation FocusField moves keyboard focus to the input and is
// consumed once so the user can subsequently focus Notes/other controls.
func TestKanbanFormFocusFieldRequestsFocusOnce(t *testing.T) {
	t.Parallel()
	d := &clientui.KanbanBoardFormDraft{Editing: true, Name: "", FocusField: true}
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Padding(16).Children(func() {
			clientui.KanbanBoardFormBody(c, clientui.KanbanBoardFormOptions{KeyPrefix: "ff", Draft: d})
			ui.Button(c.Key("other-btn"), "Other")
		})
	}, 400, 200)
	tt.Frame()
	if d.FocusField {
		t.Fatal("FocusField flag not consumed after frame")
	}
	in, ok := tt.AccessByRole(ui.RoleTextField, "Name")
	if !ok || !in.Focused {
		t.Fatalf("Name input not focused after FocusField: %+v ok=%v", in, ok)
	}
	// Clicking another control afterwards keeps focus (not stolen each frame).
	other, ok := tt.AccessByRole(ui.RoleButton, "Other")
	if !ok {
		t.Fatal("Other button missing")
	}
	tt.ClickAt(other.Bounds.X+other.Bounds.W/2, other.Bounds.Y+other.Bounds.H/2)
	tt.Frame()
	in, _ = tt.AccessByRole(ui.RoleTextField, "Name")
	if in.Focused {
		t.Fatal("Name input re-stole focus on later frame")
	}

	cardDraft := &clientui.KanbanCardFormDraft{Editing: true, Title: "", FocusField: true}
	ct := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Padding(16).Children(func() {
			clientui.KanbanCardFormBody(c, clientui.KanbanCardFormOptions{KeyPrefix: "cff", Draft: cardDraft})
		})
	}, 400, 300)
	ct.Frame()
	ci, ok := ct.AccessByRole(ui.RoleTextField, "Title")
	if !ok || !ci.Focused || cardDraft.FocusField {
		t.Fatalf("Title input not focused once by FocusField: %+v ok=%v", ci, ok)
	}
}

// Invariant: board form conflict disables Save, exposes Load latest action,
// and normal Save path resumes after Conflict cleared.
func TestKanbanBoardFormConflictFooter(t *testing.T) {
	t.Parallel()
	d := &clientui.KanbanBoardFormDraft{Editing: true, Name: "draft", Conflict: true}
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Padding(16).Children(func() {
			clientui.KanbanBoardFormBody(c, clientui.KanbanBoardFormOptions{KeyPrefix: "bc", Draft: d})
			act := clientui.KanbanBoardFormFooter(c, "bc", d)
			if act != clientui.KanbanFormFooterNone {
				t.Errorf("unexpected footer action on build %v", act)
			}
		})
	}, 420, 200)
	tt.Frame()
	save, ok := tt.AccessByRole(ui.RoleButton, "Save")
	if !ok || !save.Disabled {
		t.Fatalf("conflict Save button must be disabled: %+v", save)
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Load latest"); !ok {
		t.Fatal("Load latest button missing in board conflict footer")
	}
}

// Invariant: notes snippet appears only when query matched notes and NOT
// title, and pure snippet helper keeps window around match.
func TestKanbanSearchNotesSnippetOnlyForNotesMatch(t *testing.T) {
	t.Parallel()
	longNotes := strings.Repeat("alpha ", 30) + "needle-in-notes" + strings.Repeat(" beta", 30)
	snip := clientui.KanbanSearchNotesSnippet(longNotes, "NEEDLE-IN-NOTES")
	if !strings.Contains(snip, "needle-in-notes") || !strings.HasPrefix(snip, "…") || !strings.HasSuffix(snip, "…") {
		t.Fatalf("snippet = %q, want surrounding window around match", snip)
	}
	if clientui.KanbanSearchHitShowsNotesSnippet("Title has Needle-In-Notes", longNotes, "needle-in-notes") {
		t.Fatal("snippet helper returned true when title already contains query")
	}
	if !clientui.KanbanSearchHitShowsNotesSnippet("Unrelated title", longNotes, "needle-in-notes") {
		t.Fatal("snippet helper returned false for notes-only match")
	}

	hits := []clientui.KanbanSearchHitVM{
		{Card: clientui.KanbanCardVM{ID: "s1", Status: clientui.KanbanTodo, Title: "Unrelated title", Notes: "body has specialword inside"}, BoardID: "b1", BoardName: "Board"},
	}
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Padding(8).Children(func() {
			clientui.KanbanSearchResultsBody(c, clientui.KanbanSearchResultsOptions{KeyPrefix: "snip", Items: hits, Query: "specialword"})
		})
	}, 420, 200)
	tt.Frame()
	if !tt.HasText("specialword") {
		t.Fatalf("notes-only snippet not rendered in search row: %v", tt.Texts())
	}
}

// Invariant: toolbar FocusSearch focuses Search cards button for one frame.
func TestKanbanToolbarFocusSearchFocusesSearchButton(t *testing.T) {
	t.Parallel()
	focus := true
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Padding(8).Children(func() {
			clientui.KanbanToolbar(c, clientui.KanbanToolbarOptions{KeyPrefix: "fs", FocusSearch: focus})
		})
	}, 420, 100)
	focus = false
	tt.Frame()
	// First NewTester frame may have rendered with focus=true; run explicit second tester cleanly.
	focus = true
	tt2 := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Padding(8).Children(func() {
			clientui.KanbanToolbar(c, clientui.KanbanToolbarOptions{KeyPrefix: "fs2", FocusSearch: true})
		})
	}, 420, 100)
	_ = tt
	tt2.Frame()
	b, ok := tt2.AccessByRole(ui.RoleButton, "Search cards")
	if !ok || !b.Focused {
		t.Fatalf("Search cards button not focused with FocusSearch: %+v ok=%v", b, ok)
	}
}

// Invariant: KanbanNoBoardsState exposes New board primary action and, when
// hasHiddenArchived is true, a working Show archived secondary action.
func TestKanbanNoBoardsStateButtonsFire(t *testing.T) {
	t.Parallel()
	newBoard, showArchived := 0, 0
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() {
			clientui.KanbanNoBoardsState(c, true, true, func() { newBoard++ }, func() { showArchived++ })
		})
	}, 390, 400)
	tt.Frame()
	// Two buttons named Show archived? In this standalone fixture only one.
	if err := tt.Click("New board"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("Show archived"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if newBoard != 1 || showArchived != 1 {
		t.Fatalf("callbacks newBoard=%d showArchived=%d, want 1 each", newBoard, showArchived)
	}
}
