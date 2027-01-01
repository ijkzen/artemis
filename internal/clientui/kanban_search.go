package clientui

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
)

const (
	kanbanSearchRowHCompact float32 = 40
	kanbanSearchRowHTouch   float32 = 44
	kanbanSearchRowRadius   float32 = 8
	kanbanChipRadius        float32 = 4
	kanbanSkeletonRows      int     = 5
)

// KanbanSearchResultsOptions configures KanbanSearchResultsBody. Shells
// own the search input, debounce, pagination, and keyboard selection.
type KanbanSearchResultsOptions struct {
	KeyPrefix string
	Items     []KanbanSearchHitVM
	// Query is the current search query; when a hit matched only in Notes
	// (not in Title), a short surrounding note snippet is shown so the user
	// can see why the card matched.
	Query string
	// SelectedIndex is the keyboard-selected row index; negative or out of
	// range means no row is highlighted.
	SelectedIndex int
	// Loading with zero Items renders skeleton rows of result-row height.
	Loading bool
	// ErrText renders a short error line and Retry button when non-empty.
	ErrText string
	Touch   bool
	HasMore bool
	// ShowEmpty renders the localized "No matching cards" line when there
	// are no items, not loading, and no error. Shells pass false for an
	// empty query so a blank query renders a blank body.
	ShowEmpty bool

	OnSelect   func(index int)
	OnRetry    func()
	OnLoadMore func()
}

// KanbanSearchResultsBody renders flat search hit rows with title, status
// chip, board name, and optional archived badge, plus loading, error, and
// pagination states.
func KanbanSearchResultsBody(c *ui.Context, o KanbanSearchResultsOptions) {
	t := c.Theme()
	scale := textScale(c)
	prefix := o.KeyPrefix
	if prefix == "" {
		prefix = "kanban-search"
	}
	bodySize := float32(14) * scale
	rowH := kanbanSearchRowHCompact
	btnH := kanbanFormBtnHCompact
	if o.Touch {
		bodySize = 16 * scale
		rowH = kanbanSearchRowHTouch
		btnH = kanbanFormBtnHTouch
	}
	metaSize := float32(12) * scale

	ui.Column(c.Key(prefix)).FillWidth().Gap(Space4).Children(func() {
		switch {
		case o.Loading && len(o.Items) == 0:
			for i := 0; i < kanbanSkeletonRows; i++ {
				ui.Box(c.Key(fmt.Sprintf("%s-skeleton-%d", prefix, i))).
					Height(rowH).FillWidth().Radius(kanbanSearchRowRadius).Background(t.Surface)
			}
		case o.ErrText != "":
			ui.Row(c).FillWidth().Gap(Space8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, o.ErrText).FontSize(metaSize).TextColor(t.Danger).Role(ui.RoleAlert).
					Grow(1).MinWidth(0).SingleLine()
				retry := ui.Button(c.Key(prefix+"-retry"), msg(c, "kanban.retry", nil)).MinHeight(btnH)
				if retry.Clicked() && o.OnRetry != nil {
					o.OnRetry()
				}
			})
		case len(o.Items) == 0:
			if o.ShowEmpty {
				ui.Row(c).FillWidth().Justify(ui.Center).Padding(Space16, 0).Children(func() {
					ui.Text(c, msg(c, "kanban.noSearchResults", nil)).FontSize(metaSize).TextColor(t.TextMuted)
				})
			}
		default:
			for index, hit := range o.Items {
				index, hit := index, hit
				row := ui.ButtonBase(c.Key(fmt.Sprintf("%s-hit-%s-%d", prefix, hit.Card.ID, index))).
					Role(ui.RoleListItem).
					Column().FillWidth().MinHeight(rowH).AlignItems(ui.Start).
					Radius(kanbanSearchRowRadius).Padding(Space8).Gap(Space4).
					Label(hit.Card.Title)
				switch {
				case index == o.SelectedIndex || row.Pressed():
					row.Background(t.SurfacePressed)
				case row.Hovered():
					row.Background(t.SurfaceHover)
				default:
					row.Background(t.Background)
				}
				row.Children(func() {
					ui.Row(c).FillWidth().Gap(Space8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, hit.Card.Title).FontSize(bodySize).TextColor(t.Text).
							Grow(1).Shrink(1).MinWidth(0).SingleLine()
						kanbanSearchChip(c, KanbanStatusLabel(c, hit.Card.Status), metaSize)
					})
					ui.Row(c).FillWidth().Gap(Space8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, hit.BoardName).FontSize(metaSize).TextColor(t.TextMuted).
							Grow(1).Shrink(1).MinWidth(0).SingleLine()
						if hit.BoardArchived {
							kanbanSearchChip(c, msg(c, "kanban.archivedBadge", nil), metaSize)
						}
					})
					if KanbanSearchHitShowsNotesSnippet(hit.Card.Title, hit.Card.Notes, o.Query) {
						ui.Text(c, KanbanSearchNotesSnippet(hit.Card.Notes, o.Query)).FontSize(metaSize).TextColor(t.TextMuted).MaxLines(1).FillWidth()
					}
				})
				if row.Clicked() && o.OnSelect != nil {
					o.OnSelect(index)
				}
			}
		}

		if o.HasMore {
			ui.Row(c).FillWidth().Justify(ui.Center).Children(func() {
				more := ui.Button(c.Key(prefix+"-load-more"), msg(c, "kanban.loadMore", nil)).MinHeight(btnH)
				if more.Clicked() && o.OnLoadMore != nil {
					o.OnLoadMore()
				}
			})
		}
	})
}

func kanbanSearchChip(c *ui.Context, label string, size float32) {
	t := c.Theme()
	chip := ui.Row(c).Shrink(0).Radius(kanbanChipRadius).Padding(4).Background(t.Surface)
	chip.Children(func() {
		ui.Text(c, label).FontSize(size).TextColor(t.TextMuted).SingleLine()
	})
}

// KanbanArchivedFilterRow renders the shared "Show archived" label and
// Switch row bound to *on. Shells share the same *bool between the board
// filter popover and the search dialog so both stay in sync.
func KanbanArchivedFilterRow(c *ui.Context, keyPrefix string, on *bool, touch bool) {
	if on == nil {
		return
	}
	prefix := keyPrefix
	if prefix == "" {
		prefix = "kanban-filter"
	}
	t := c.Theme()
	scale := textScale(c)
	label := msg(c, "kanban.showArchived", nil)
	rowH := float32(32)
	bodySize := float32(14) * scale
	if touch {
		rowH = 44
		bodySize = 16 * scale
	}
	row := ui.Row(c.Key(prefix)).FillWidth().MinHeight(rowH).Padding(4, Space8).Gap(Space8).AlignItems(ui.Center)
	row.Children(func() {
		ui.Text(c, label).FontSize(bodySize).TextColor(t.Text).Grow(1).MinWidth(0).SingleLine()
		// Outer button carries the interactive RoleSwitch node so its a11y
		// hit box clears 28-DIP desktop and 44-DIP touch floors; the visual
		// 36x20 Switch inside is non-interactive and hidden from a11y so one
		// click toggles *on exactly once.
		hitW := float32(44)
		hit := ui.ButtonBase(c.Key(prefix + "-switch")).Width(hitW).Height(rowH).
			Center().Role(ui.RoleSwitch).Label(label).AccessSelected(*on)
		hit.Children(func() {
			Switch(c.Key(prefix+"-switch-visual"), on).AccessHidden(true).IgnoreInput(true)
		})
		if hit.Clicked() {
			*on = !*on
		}
	})
}

// KanbanSearchNotesSnippet returns a short single-line snippet around the
// first case-insensitive (ASCII-folded via strings.ToLower) match of query in
// notes when title did NOT already show the match context. Callers pass notes
// only; title filtering is done by KanbanSearchHitShowsNotesSnippet.
func KanbanSearchNotesSnippet(notes, query string) string {
	q := strings.TrimSpace(query)
	if q == "" || notes == "" {
		return ""
	}
	flat := strings.Join(strings.Fields(notes), " ")
	lower := strings.ToLower(flat)
	lq := strings.ToLower(q)
	idx := strings.Index(lower, lq)
	if idx < 0 {
		return ""
	}
	start := idx - 40
	if start < 0 {
		start = 0
	}
	end := idx + len(lq) + 40
	if end > len(flat) {
		end = len(flat)
	}
	for start > 0 && !utf8.RuneStart(flat[start]) {
		start--
	}
	for end < len(flat) && !utf8.RuneStart(flat[end]) {
		end++
	}
	snippet := flat[start:end]
	if start > 0 {
		snippet = "…" + snippet
	}
	if end < len(flat) {
		snippet = snippet + "…"
	}
	return snippet
}

// KanbanSearchHitShowsNotesSnippet reports whether a hit's snippet should be
// shown (query non-empty, title does not contain it case-insensitively, and
// notes contain it).
func KanbanSearchHitShowsNotesSnippet(title, notes, query string) bool {
	q := strings.TrimSpace(query)
	if q == "" {
		return false
	}
	if strings.Contains(strings.ToLower(title), strings.ToLower(q)) {
		return false
	}
	return KanbanSearchNotesSnippet(notes, q) != ""
}
