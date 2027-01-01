package clientui_test

import (
	"reflect"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

func cardIDs(cards []clientui.KanbanCardVM) []string {
	ids := make([]string, len(cards))
	for i, c := range cards {
		ids[i] = c.ID
	}
	return ids
}

// TestKanbanMoveAndAnchorContract protects the /move anchor convention:
// beforeCardID is resolved in the target column AFTER removing draggedID,
// and every before/after direction agrees with MoveKanbanCardInList.
func TestKanbanMoveAndAnchorContract(t *testing.T) {
	t.Parallel()

	base := []clientui.KanbanCardVM{
		{ID: "a", Status: clientui.KanbanTodo, Position: "a"},
		{ID: "b", Status: clientui.KanbanTodo, Position: "b"},
		{ID: "c", Status: clientui.KanbanTodo, Position: "c"},
		{ID: "d1", Status: clientui.KanbanDoing, Position: "a"},
	}
	snapshot := append([]clientui.KanbanCardVM(nil), base...)
	col := clientui.GroupKanbanCards(base)[clientui.KanbanTodo]

	cases := []struct {
		name       string
		dragged    string
		over       string
		beforeOver bool
		wantBefore string
		wantOrder  []string // todo column after move (nil = unchanged)
		wantMove   bool
	}{
		{"first over second top is no-op", "a", "b", true, "b", nil, false},
		{"first over second bottom moves after b", "a", "b", false, "c", []string{"b", "a", "c"}, true},
		{"last over second top moves before b", "c", "b", true, "b", []string{"a", "c", "b"}, true},
		{"last over second bottom is end no-op", "c", "b", false, "", nil, false},
		{"middle over first top moves to front", "b", "a", true, "a", []string{"b", "a", "c"}, true},
		{"middle over first bottom is original spot", "b", "a", false, "c", nil, false},
		{"middle over last bottom moves to end", "b", "c", false, "", []string{"a", "c", "b"}, true},
		{"first to end", "a", "c", false, "", []string{"b", "c", "a"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			before := clientui.KanbanBeforeIDForInsert(col, tc.dragged, tc.over, tc.beforeOver)
			if before != tc.wantBefore {
				t.Fatalf("beforeID = %q, want %q", before, tc.wantBefore)
			}
			next, changed := clientui.MoveKanbanCardInList(base, tc.dragged, clientui.KanbanTodo, before)
			if changed != tc.wantMove {
				t.Fatalf("changed = %v, want %v (order %v)", changed, tc.wantMove, cardIDs(next))
			}
			if tc.wantOrder != nil {
				got := cardIDs(clientui.GroupKanbanCards(next)[clientui.KanbanTodo])
				if !reflect.DeepEqual(got, tc.wantOrder) {
					t.Fatalf("todo order = %v, want %v", got, tc.wantOrder)
				}
			} else if !reflect.DeepEqual(next, base) {
				t.Fatalf("expected unchanged list, got %v", cardIDs(next))
			}
			if !reflect.DeepEqual(base, snapshot) {
				t.Fatalf("input slice mutated: %v", cardIDs(base))
			}
			// Doing column never loses or gains cards on a same-column move.
			if got := cardIDs(clientui.GroupKanbanCards(next)[clientui.KanbanDoing]); !reflect.DeepEqual(got, []string{"d1"}) {
				t.Fatalf("doing column changed: %v", got)
			}
		})
	}

	// Cross-column to empty column lands at end of doing's target.
	moved, changed := clientui.MoveKanbanCardInList(base, "b", clientui.KanbanDone, "")
	if !changed {
		t.Fatal("move to empty column reported no change")
	}
	if got := cardIDs(clientui.GroupKanbanCards(moved)[clientui.KanbanDone]); !reflect.DeepEqual(got, []string{"b"}) {
		t.Fatalf("done column = %v, want [b]", got)
	}
	if got := cardIDs(clientui.GroupKanbanCards(moved)[clientui.KanbanTodo]); !reflect.DeepEqual(got, []string{"a", "c"}) {
		t.Fatalf("todo after cross-column move = %v, want [a c]", got)
	}

	// Invalid anchors and missing cards return an unchanged copy, false.
	if _, ok := clientui.MoveKanbanCardInList(base, "missing", clientui.KanbanTodo, ""); ok {
		t.Fatal("missing cardID reported change")
	}
	if _, ok := clientui.MoveKanbanCardInList(base, "a", clientui.KanbanTodo, "d1"); ok {
		// d1 is a doing card: not among target column's cards excluding a.
		t.Fatal("anchor from another status must be rejected")
	}
	if _, ok := clientui.MoveKanbanCardInList(base, "a", clientui.KanbanTodo, "a"); ok {
		t.Fatal("beforeCardID equal to dragged cardID must be rejected as not in rest")
	}
	if got := clientui.KanbanBeforeIDForInsert(col, "a", "a", true); got != "" {
		t.Fatalf("self overCardID anchor = %q, want empty", got)
	}
	if got := clientui.KanbanBeforeIDForInsert(col, "a", "not-there", false); got != "" {
		t.Fatalf("missing overCardID anchor = %q, want empty", got)
	}
}

// TestKanbanGroupAndSortAndStatusesShapes protects non-nil grouped slices,
// (Position, ID) binary ordering, and fresh KanbanStatuses slices.
func TestKanbanGroupAndSortAndStatusesShapes(t *testing.T) {
	t.Parallel()
	grouped := clientui.GroupKanbanCards(nil)
	for _, s := range clientui.KanbanStatuses() {
		v, exists := grouped[s]
		if !exists || v == nil || len(v) != 0 {
			t.Fatalf("column %s = %v (exists %v), want non-nil empty slice", s, v, exists)
		}
	}
	unsorted := []clientui.KanbanCardVM{
		{ID: "b", Position: "m"},
		{ID: "a", Position: "m"},
		{ID: "z", Position: "a"},
	}
	sorted := clientui.SortKanbanCardsByPosition(unsorted)
	if got := cardIDs(sorted); !reflect.DeepEqual(got, []string{"z", "a", "b"}) {
		t.Fatalf("sorted IDs = %v, want [z a b]", got)
	}
	if unsorted[0].ID != "b" {
		t.Fatal("SortKanbanCardsByPosition mutated input")
	}
	s1 := clientui.KanbanStatuses()
	s1[0] = clientui.KanbanDone
	if clientui.KanbanStatuses()[0] != clientui.KanbanTodo {
		t.Fatal("KanbanStatuses shared backing array")
	}
}

// TestKanbanIconsParseAndRender proves both new Lucide icons load and paint
// non-background pixels on the 24 grid.
func TestKanbanIconsParseAndRender(t *testing.T) {
	t.Parallel()
	if icons.SquareKanban == nil || icons.ListFilter == nil {
		t.Fatal("kanban icons not registered")
	}
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Row(c).Padding(8).Gap(8).Children(func() {
			ui.Icon(c, icons.SquareKanban).FontSize(24)
			ui.Icon(c, icons.ListFilter).FontSize(24)
		})
	}, 100, 60)
	tt.Frame()
	img := tt.Image()
	colors := map[uint32]bool{}
	for y := 0; y < img.Bounds().Dy(); y++ {
		for x := 0; x < img.Bounds().Dx(); x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			colors[r<<16|g<<8|b] = true
		}
	}
	if len(colors) < 2 {
		t.Fatalf("icons rendered a uniform image (%d colors)", len(colors))
	}
}

// TestKanbanCrossColumnInsertBeforeAnchor protects inserting a card from
// one status into the middle of a non-empty target status column.
func TestKanbanCrossColumnInsertBeforeAnchor(t *testing.T) {
	t.Parallel()
	cards := []clientui.KanbanCardVM{
		{ID: "a", Status: clientui.KanbanTodo, Position: "1"},
		{ID: "b", Status: clientui.KanbanTodo, Position: "2"},
		{ID: "x", Status: clientui.KanbanDoing, Position: "1"},
		{ID: "y", Status: clientui.KanbanDoing, Position: "2"},
	}
	next, changed := clientui.MoveKanbanCardInList(cards, "y", clientui.KanbanTodo, "b")
	if !changed {
		t.Fatal("cross-column insert before b reported no change")
	}
	if got := cardIDs(clientui.GroupKanbanCards(next)[clientui.KanbanTodo]); !reflect.DeepEqual(got, []string{"a", "y", "b"}) {
		t.Fatalf("todo order = %v, want [a y b]", got)
	}
	if got := cardIDs(clientui.GroupKanbanCards(next)[clientui.KanbanDoing]); !reflect.DeepEqual(got, []string{"x"}) {
		t.Fatalf("doing remaining = %v, want [x]", got)
	}
	if cards[3].Status != clientui.KanbanDoing || cards[3].ID != "y" {
		t.Fatal("input mutated")
	}
}
