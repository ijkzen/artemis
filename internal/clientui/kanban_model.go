package clientui

import (
	"sort"
	"time"

	"github.com/egoist/mygo/ui"
)

// KanbanStatus is one of the three fixed board columns.
type KanbanStatus string

const (
	KanbanTodo  KanbanStatus = "todo"
	KanbanDoing KanbanStatus = "doing"
	KanbanDone  KanbanStatus = "done"
)

// KanbanHighlightWindow is how long a search-jump target card keeps its
// static highlight fill in the shells that own the highlight timer.
const KanbanHighlightWindow = 2200 * time.Millisecond

// KanbanBoardVM is the plain-Go board face shared by both shells. Shells
// convert their clientcore projections into these values.
type KanbanBoardVM struct {
	ID            string
	Name          string
	Archived      bool
	ArchivedAt    int64 // 0 when active
	Revision      int64
	CardsRevision int64
}

// KanbanCardVM is one card on a board. Position is the server fractional
// rank string, ordered ascending (binary collation) with ID tie-break.
type KanbanCardVM struct {
	ID       string
	Status   KanbanStatus
	Title    string
	Notes    string
	Position string
	Revision int64
}

// KanbanSearchHitVM is one search result row's view data.
type KanbanSearchHitVM struct {
	Card          KanbanCardVM
	BoardID       string
	BoardName     string
	BoardArchived bool
}

// KanbanStatuses returns the fixed column order in a fresh slice.
func KanbanStatuses() []KanbanStatus {
	return []KanbanStatus{KanbanTodo, KanbanDoing, KanbanDone}
}

// KanbanStatusLabel localizes one column status. Unknown statuses pass
// their wire string through unchanged.
func KanbanStatusLabel(c *ui.Context, s KanbanStatus) string {
	switch s {
	case KanbanTodo:
		return msg(c, "kanban.columnTodo", nil)
	case KanbanDoing:
		return msg(c, "kanban.columnDoing", nil)
	case KanbanDone:
		return msg(c, "kanban.columnDone", nil)
	default:
		return string(s)
	}
}

// GroupKanbanCards buckets cards by status, preserving each card's
// relative order from cards. The three known columns always map to non-nil
// slices, even when empty.
func GroupKanbanCards(cards []KanbanCardVM) map[KanbanStatus][]KanbanCardVM {
	out := make(map[KanbanStatus][]KanbanCardVM, len(KanbanStatuses()))
	for _, s := range KanbanStatuses() {
		out[s] = make([]KanbanCardVM, 0)
	}
	for _, card := range cards {
		out[card.Status] = append(out[card.Status], card)
	}
	return out
}

// SortKanbanCardsByPosition returns a copy of a single-column slice sorted
// by (Position asc, ID asc) without mutating the input slice.
func SortKanbanCardsByPosition(cards []KanbanCardVM) []KanbanCardVM {
	out := make([]KanbanCardVM, len(cards))
	copy(out, cards)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Position != out[j].Position {
			return out[i].Position < out[j].Position
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// kanbanInsertIndex resolves the beforeCardID anchor against rest (the
// target column's cards with the moved card already removed). Returns
// (index in rest, false) when beforeCardID is non-empty and not in rest.
func kanbanInsertIndex(rest []KanbanCardVM, beforeCardID string) (int, bool) {
	if beforeCardID == "" {
		return len(rest), true
	}
	for i, c := range rest {
		if c.ID == beforeCardID {
			return i, true
		}
	}
	return 0, false
}

// MoveKanbanCardInList returns a new slice moving cardID to targetStatus
// inserted before beforeCardID ("" = end of target column). The anchor is
// resolved in the target column AFTER excluding cardID, matching the
// server's /move beforeCardID contract.
//
// It never mutates cards. It returns (copy, false) when cardID is missing,
// when beforeCardID is not found among the target column's cards excluding
// cardID, or when the move would leave the list unchanged.
func MoveKanbanCardInList(cards []KanbanCardVM, cardID string, target KanbanStatus, beforeCardID string) ([]KanbanCardVM, bool) {
	out := make([]KanbanCardVM, len(cards))
	copy(out, cards)

	foundIdx := -1
	rest := make([]KanbanCardVM, 0)
	for i, c := range cards {
		if c.ID == cardID {
			foundIdx = i
		} else if c.Status == target {
			rest = append(rest, c)
		}
	}
	if foundIdx < 0 {
		return out, false
	}
	j, ok := kanbanInsertIndex(rest, beforeCardID)
	if !ok {
		return out, false
	}

	// Build the remaining list with cardID removed, then re-insert the
	// moved card adjacent to its anchor neighbors in the target column.
	without := make([]KanbanCardVM, 0, len(cards))
	var moved KanbanCardVM
	for _, c := range cards {
		if c.ID == cardID {
			moved = c
			continue
		}
		without = append(without, c)
	}
	moved.Status = target

	insertAt := len(without)
	if len(rest) == 0 {
		insertAt = len(without)
	} else if j < len(rest) {
		anchorID := rest[j].ID
		for i, c := range without {
			if c.ID == anchorID {
				insertAt = i
				break
			}
		}
	} else {
		// After the last remaining card of the target column.
		prevID := rest[len(rest)-1].ID
		for i, c := range without {
			if c.ID == prevID {
				insertAt = i + 1
				break
			}
		}
	}

	next := make([]KanbanCardVM, 0, len(cards))
	next = append(next, without[:insertAt]...)
	next = append(next, moved)
	next = append(next, without[insertAt:]...)
	if equalKanbanCards(next, cards) {
		return next, false
	}
	return next, true
}

func equalKanbanCards(a, b []KanbanCardVM) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// KanbanBeforeIDForInsert computes the beforeCardID argument for inserting
// draggedID relative to overCardID within columnCards (excluding draggedID
// internally). When beforeOver is true it inserts before overCardID;
// otherwise after overCardID (before the next remaining card, or "" when
// overCardID was last). Returns "" when overCardID is not found.
func KanbanBeforeIDForInsert(columnCards []KanbanCardVM, draggedID, overCardID string, beforeOver bool) string {
	if overCardID == "" || overCardID == draggedID {
		return ""
	}
	rest := make([]KanbanCardVM, 0, len(columnCards))
	for _, c := range columnCards {
		if c.ID != draggedID {
			rest = append(rest, c)
		}
	}
	for i, c := range rest {
		if c.ID != overCardID {
			continue
		}
		if beforeOver {
			return rest[i].ID
		}
		if i+1 < len(rest) {
			return rest[i+1].ID
		}
		return ""
	}
	return ""
}

// kanbanDragValue is the window-local drag payload shared by cards and
// column drop targets. Comparable and carrying IDs only.
type kanbanDragValue struct {
	boardID string
	cardID  string
}

// KanbanViewState carries cross-frame view state for KanbanBoardBody.
type KanbanViewState struct {
	lastRevealSeq uint64
	revealed      bool
	colScroll     map[KanbanStatus]*ui.ScrollState
}

// NewKanbanViewState creates an empty board view state.
func NewKanbanViewState() *KanbanViewState { return &KanbanViewState{} }

func (s *KanbanViewState) columnScroll(status KanbanStatus) *ui.ScrollState {
	if s.colScroll == nil {
		s.colScroll = map[KanbanStatus]*ui.ScrollState{}
	}
	if p := s.colScroll[status]; p != nil {
		return p
	}
	p := &ui.ScrollState{}
	s.colScroll[status] = p
	return p
}

// ColumnScrollOffset returns the vertical scroll offset (DIP) of one status
// column in this view state (0 when not tracked yet or s is nil).
func (s *KanbanViewState) ColumnScrollOffset(status KanbanStatus) float32 {
	if s == nil || s.colScroll == nil || s.colScroll[status] == nil {
		return 0
	}
	return s.colScroll[status].Y
}

const (
	kanbanOuterInset       float32 = Space8
	kanbanColPadding       float32 = Space8
	kanbanColGap           float32 = Space8
	kanbanColRadius        float32 = 8
	kanbanColMinWidth      float32 = 176
	kanbanColTouchInsetW   float32 = 48
	kanbanCardGap          float32 = Space4
	kanbanCardListGap      float32 = Space8
	kanbanCardPadding      float32 = Space8
	kanbanCardRadius       float32 = 8
	kanbanIndicatorHeight  float32 = 2
	kanbanHeaderHCompact   float32 = 32
	kanbanHeaderHTouch     float32 = 44
	kanbanAddActionCompact float32 = 28
	kanbanAddActionTouch   float32 = 44
	kanbanIconGlyphSize    float32 = 16
)
