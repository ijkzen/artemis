package clientui_test

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

func newFormTester(view func(*ui.Context), w, h int) *ui.Tester {
	theme := clientui.ThemeFor(false)
	return ui.NewTesterWith(func(c *ui.Context) {
		c.SetTheme(theme)
		ui.Column(c).Fill().Background(theme.Background).Padding(12).Children(func() {
			view(c)
		})
	}, w, h, ui.TesterOptions{
		Now:         time.Unix(1_700_000_000, 0),
		Preferences: ui.Preferences{ReduceMotion: true},
	})
}

func clickTextFieldAndType(t *testing.T, tt *ui.Tester, label, text string) {
	t.Helper()
	in, ok := tt.AccessByRole(ui.RoleTextField, label)
	if !ok {
		t.Fatalf("text field %q missing from access tree", label)
	}
	tt.ClickAt(in.Bounds.X+8, in.Bounds.Y+in.Bounds.H/2)
	tt.Frame()
	tt.Type(text)
	tt.Frame()
}

// TestKanbanBoardFormBindingFooterAndTouch protects board form label,
// binding, Create board vs Save primary label, absence of Delete in board
// footer, RoleAlert error line, and touch 44-DIP targets.
func TestKanbanBoardFormBindingFooterAndTouch(t *testing.T) {
	t.Parallel()
	draft := &clientui.KanbanBoardFormDraft{}
	var action clientui.KanbanFormFooterAction
	tt := newFormTester(func(c *ui.Context) {
		clientui.KanbanBoardFormBody(c, clientui.KanbanBoardFormOptions{KeyPrefix: "bf", Draft: draft, Touch: true})
		ui.Box(c).Height(16)
		if a := clientui.KanbanBoardFormFooter(c, "bf", draft); a != clientui.KanbanFormFooterNone {
			action = a
		}
	}, 360, 360)
	tt.Frame()

	in, ok := tt.AccessByRole(ui.RoleTextField, "Name")
	if !ok || in.Placeholder != "Board name" || in.Bounds.H < 44 {
		t.Fatalf("board name field = %+v (ok=%v), want label Name, placeholder Board name, >=44 tall", in, ok)
	}
	clickTextFieldAndType(t, tt, "Name", "2026 十二月")
	if draft.Name != "2026 十二月" {
		t.Fatalf("typed name = %q, want 2026 十二月", draft.Name)
	}
	if !tt.HasText("Name") {
		t.Fatal("Name label text not rendered")
	}

	if err := tt.Click("Create board"); err != nil {
		t.Fatalf("click Create board: %v", err)
	}
	tt.Frame()
	if action != clientui.KanbanFormFooterSave {
		t.Fatalf("Create board action = %q, want save", action)
	}
	if hasButton(tt, "Delete board") || hasButton(tt, "Delete card") {
		t.Fatal("board form footer must not contain a Delete button")
	}

	action = clientui.KanbanFormFooterNone
	if err := tt.Click("Cancel"); err != nil {
		t.Fatalf("click %s: %v", "Cancel", err)
	}
	tt.Frame()
	if action != clientui.KanbanFormFooterCancel {
		t.Fatalf("Cancel action = %q, want cancel", action)
	}

	// Rename mode switches primary label to Save.
	draft.Editing = true
	draft.ErrText = "Enter a name"
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleButton, "Save"); !ok {
		t.Fatal("rename footer missing Save primary button")
	}
	alertFound := false
	for _, a := range tt.AccessAll() {
		if a.Role == ui.RoleAlert {
			alertFound = true
		}
	}
	if !alertFound || !tt.HasText("Enter a name") {
		t.Fatal("ErrText did not render with RoleAlert")
	}
	footSave, _ := tt.AccessByRole(ui.RoleButton, "Save")
	if footSave.Bounds.H < 44 {
		t.Fatalf("touch footer Save height = %v, want >=44", footSave.Bounds.H)
	}
}

func hasButton(tt *ui.Tester, name string) bool {
	_, ok := tt.AccessByRole(ui.RoleButton, name)
	return ok
}

// TestKanbanCardFormFieldsStatusAndFooters protects create/edit card form
// bindings, status choice selection, Conflict gating and Load latest,
// ReadOnly plain full-text fields with Close only, and action enums.
func TestKanbanCardFormFieldsStatusAndFooters(t *testing.T) {
	t.Parallel()
	draft := &clientui.KanbanCardFormDraft{}
	var action clientui.KanbanFormFooterAction
	tt := newFormTester(func(c *ui.Context) {
		clientui.KanbanCardFormBody(c, clientui.KanbanCardFormOptions{KeyPrefix: "cf", Draft: draft})
		ui.Box(c).Height(12)
		if a := clientui.KanbanCardFormFooter(c, "cf", draft); a != clientui.KanbanFormFooterNone {
			action = a
		}
	}, 420, 620)
	tt.Frame()

	if draft.Status != clientui.KanbanTodo {
		t.Fatalf("empty Status did not default to todo: %q", draft.Status)
	}
	for _, label := range []string{"Title", "Notes", "Status"} {
		if !tt.HasText(label) {
			t.Fatalf("form label %q missing", label)
		}
	}
	clickTextFieldAndType(t, tt, "Title", "Fix drag anchor")
	clickTextFieldAndType(t, tt, "Notes", "Line 1\nLine 2 notes")
	if draft.Title != "Fix drag anchor" || !strings.Contains(draft.Notes, "Line 2") {
		t.Fatalf("bound title/notes = %q / %q", draft.Title, draft.Notes)
	}

	// Status is a single dropdown trigger (no per-status buttons and no
	// Move up/Move down buttons); picking an item updates draft.Status and closes.
	for _, gone := range []string{"Move up", "Move down"} {
		if hasButton(tt, gone) {
			t.Fatalf("removed button %q still rendered", gone)
		}
	}
	trigger, ok := tt.AccessByRole(ui.RoleMenuButton, "Status")
	if !ok || trigger.Bounds.H <= 0 {
		t.Fatalf("Status dropdown trigger missing: %+v ok=%v", trigger, ok)
	}
	chooseStatusDropdownItem(t, tt, "Status", "Doing")
	if draft.Status != clientui.KanbanDoing {
		t.Fatalf("choosing Doing from status dropdown set Status = %q", draft.Status)
	}
	if _, open := tt.AccessByRole(ui.RoleMenuItem, "Doing"); open {
		t.Fatal("status dropdown popup still open after choosing Doing")
	}
	if hasButton(tt, "Doing") || hasButton(tt, "Todo") {
		t.Fatal("per-status buttons must not exist alongside the dropdown")
	}

	// Create primary is Add card.
	action = clientui.KanbanFormFooterNone
	if err := tt.Click("Add card"); err != nil {
		t.Fatalf("click Add card: %v", err)
	}
	tt.Frame()
	if action != clientui.KanbanFormFooterSave {
		t.Fatalf("Add card footer action = %q, want save", action)
	}
	// Create has no Delete.
	if hasButton(tt, "Delete card") {
		t.Fatal("create card footer must not show Delete card")
	}

	// Edit footer: Delete on left, Save on right.
	draft.Editing = true
	draft.ErrText = "Enter a title"
	tt.Frame()
	action = clientui.KanbanFormFooterNone
	if err := tt.Click("Delete card"); err != nil {
		t.Fatalf("click %s: %v", "Delete card", err)
	}
	tt.Frame()
	if action != clientui.KanbanFormFooterDelete {
		t.Fatalf("Delete card action = %q, want delete", action)
	}
	action = clientui.KanbanFormFooterNone
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("click %s: %v", "Save", err)
	}
	tt.Frame()
	if action != clientui.KanbanFormFooterSave {
		t.Fatalf("Save action = %q, want save", action)
	}

	// Conflict: updatedElsewhere line, Load latest action, disabled Save, draft intact.
	draft.Conflict = true
	draft.ErrText = ""
	tt.Frame()
	if !tt.HasText("Updated on another client") {
		t.Fatal("conflict line not shown")
	}
	saveInfo, ok := tt.AccessByRole(ui.RoleButton, "Save")
	if !ok || !saveInfo.Disabled {
		t.Fatalf("conflict Save should be disabled: %+v ok=%v", saveInfo, ok)
	}
	action = clientui.KanbanFormFooterNone
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("click %s: %v", "Save", err)
	}
	tt.Frame()
	if action != clientui.KanbanFormFooterNone {
		t.Fatalf("disabled Save fired action %q", action)
	}
	if err := tt.Click("Load latest"); err != nil {
		t.Fatalf("click Load latest: %v", err)
	}
	tt.Frame()
	if action != clientui.KanbanFormFooterLoadLatest {
		t.Fatalf("Load latest action = %q, want loadLatest", action)
	}
	if draft.Title != "Fix drag anchor" || draft.Notes == "" {
		t.Fatalf("conflict wiped draft: %+v", draft)
	}

	// ReadOnly (archived board): full plain text, status text, Close only.
	draft.ReadOnly = true
	draft.Conflict = false
	draft.Title = "A very long archived card title that must be shown in full without input chrome"
	draft.Notes = "Full notes line one\nFull notes line two with details"
	draft.Status = clientui.KanbanDone
	tt.Frame()
	if !tt.HasText(draft.Title) || !tt.HasText(draft.Notes) {
		t.Fatal("read-only card view did not render full wrapped title and notes")
	}
	if !tt.HasText("Done") {
		t.Fatal("read-only view missing status label text Done")
	}
	if hasButton(tt, "Save") || hasButton(tt, "Delete card") || hasButton(tt, "Add card") {
		t.Fatal("read-only card footer must not render Save/Delete/Add")
	}
	_, ok = tt.AccessByRole(ui.RoleButton, "Close")
	if !ok {
		t.Fatal("read-only Close button missing")
	}
	action = clientui.KanbanFormFooterNone
	if err := tt.Click("Close"); err != nil {
		t.Fatalf("click %s: %v", "Close", err)
	}
	tt.Frame()
	if action != clientui.KanbanFormFooterCancel {
		t.Fatalf("Close action = %q, want cancel", action)
	}

	// Touch card form: footer buttons and status dropdown trigger >=44 tall.
	draft.ReadOnly = false
	draft.Editing = false
	draft.Conflict = false
	tt2 := newFormTester(func(c *ui.Context) {
		clientui.KanbanCardFormBody(c, clientui.KanbanCardFormOptions{KeyPrefix: "ct", Draft: draft, Touch: true})
		clientui.KanbanCardFormFooter(c, "ct", draft)
	}, 360, 620)
	tt2.Frame()
	for _, name := range []string{"Cancel", "Add card"} {
		b, ok := tt2.AccessByRole(ui.RoleButton, name)
		if !ok || b.Bounds.H < 44 {
			t.Fatalf("touch card form button %q bounds = %+v (ok=%v), want >=44 tall", name, b.Bounds, ok)
		}
	}
	touchTrigger, ok := tt2.AccessByRole(ui.RoleMenuButton, "Status")
	if !ok || touchTrigger.Bounds.H < 44 {
		t.Fatalf("touch status dropdown trigger height = %+v (ok=%v), want >=44", touchTrigger.Bounds, ok)
	}
	chooseStatusDropdownItem(t, tt2, "Status", "Done")
	if draft.Status != clientui.KanbanDone {
		t.Fatalf("touch status dropdown chose Status = %q, want done", draft.Status)
	}
	titleField, _ := tt2.AccessByRole(ui.RoleTextField, "Title")
	if titleField.Bounds.H < 44 {
		t.Fatalf("touch title field height = %v, want >=44", titleField.Bounds.H)
	}
}

// chooseStatusDropdownItem opens the status dropdown by its accessible name,
// settles the menu enter transition, and clicks the target menu item row.
func chooseStatusDropdownItem(t *testing.T, tt *ui.Tester, triggerName, itemLabel string) {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleMenuButton, triggerName)
	if !ok {
		t.Fatalf("dropdown trigger %q missing", triggerName)
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	tt.Frame()
	tt.Advance(250 * time.Millisecond)
	tt.Frame()
	panel, ok := tt.AccessByRole(ui.RoleMenu, "")
	if !ok || math.Abs(float64(panel.Bounds.W-info.Bounds.W)) > 0.5 {
		t.Fatalf("dropdown panel width = %.2f, want trigger width %.2f", panel.Bounds.W, info.Bounds.W)
	}
	item, ok := tt.AccessByRole(ui.RoleMenuItem, itemLabel)
	if !ok || item.Bounds.W <= 0 || item.Bounds.H <= 0 {
		t.Fatalf("dropdown option %q missing or zero bounds: %+v ok=%v", itemLabel, item, ok)
	}
	tt.ClickAt(item.Bounds.X+item.Bounds.W/2, item.Bounds.Y+item.Bounds.H/2)
	tt.Frame()
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
}

// TestKanbanStatusDropdownKeyboardOperation protects keyboard-only status
// changes on the single dropdown: focus trigger, Down opens, arrows move
// highlight, Enter chooses and closes, and Esc closes without choosing.
func TestKanbanStatusDropdownKeyboardOperation(t *testing.T) {
	t.Parallel()
	draft := &clientui.KanbanCardFormDraft{Status: clientui.KanbanTodo}
	tt := newFormTester(func(c *ui.Context) {
		clientui.KanbanCardFormBody(c, clientui.KanbanCardFormOptions{KeyPrefix: "kb", Draft: draft})
	}, 420, 480)
	tt.Frame()

	// Click then Escape puts keyboard focus on the trigger with menu closed.
	chooseTrigger := func() {
		b, ok := tt.AccessByRole(ui.RoleMenuButton, "Status")
		if !ok {
			t.Fatal("Status trigger missing")
		}
		tt.ClickAt(b.Bounds.X+b.Bounds.W/2, b.Bounds.Y+b.Bounds.H/2)
		tt.Frame()
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		tt.Advance(200 * time.Millisecond)
		tt.Frame()
	}
	chooseTrigger()
	// Down opens menu; highlight starts on current (Todo). Down -> Doing, Enter chooses.
	tt.Key(0, ui.KeyDown)
	tt.Frame()
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleMenuItem, "Doing"); !ok {
		t.Fatal("Down on focused dropdown trigger did not open menu")
	}
	tt.Key(0, ui.KeyDown)
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if draft.Status != clientui.KanbanDoing {
		t.Fatalf("keyboard Down+Down+Enter chose Status = %q, want doing", draft.Status)
	}

	// Escape while open closes without changing the choice.
	chooseTrigger()
	tt.Key(0, ui.KeyDown)
	tt.Frame()
	tt.Key(0, ui.KeyDown)
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if draft.Status != clientui.KanbanDoing {
		t.Fatalf("Escape changed Status to %q, want unchanged doing", draft.Status)
	}
}

// TestKanbanArchivedFilterRowAndSearchResults protects shared Switch
// toggling, archived/status chips, row selection, pagination, retry, and
// loading/empty state rendering.
func TestKanbanArchivedFilterRowAndSearchResults(t *testing.T) {
	t.Parallel()
	on := false
	tt := newFormTester(func(c *ui.Context) {
		clientui.KanbanArchivedFilterRow(c, "flt", &on, false)
	}, 360, 120)
	tt.Frame()
	sw, ok := tt.AccessByRole(ui.RoleSwitch, "Show archived")
	if !ok || sw.Checked {
		t.Fatalf("initial switch = %+v ok=%v, want unchecked Show archived", sw, ok)
	}
	tt.ClickAt(sw.Bounds.X+sw.Bounds.W/2, sw.Bounds.Y+sw.Bounds.H/2)
	tt.Frame()
	if !on {
		t.Fatal("clicking Switch did not set *on = true")
	}
	sw, _ = tt.AccessByRole(ui.RoleSwitch, "Show archived")
	if !sw.Checked {
		t.Fatal("switch accessibility Checked not updated")
	}
	if sw.Bounds.W < 28 || sw.Bounds.H < 28 {
		t.Fatalf("compact filter switch hit box = %+v, want >=28x28", sw.Bounds)
	}
	// Touch variant exposes a 44x44 RoleSwitch hit box and ignores no clicks.
	onTouch := false
	tt2 := newFormTester(func(c *ui.Context) {
		clientui.KanbanArchivedFilterRow(c, "fltt", &onTouch, true)
	}, 360, 120)
	tt2.Frame()
	swT, okT := tt2.AccessByRole(ui.RoleSwitch, "Show archived")
	if !okT || swT.Bounds.W < 44 || swT.Bounds.H < 44 {
		t.Fatalf("touch filter switch hit box = %+v ok=%v, want >=44x44", swT.Bounds, okT)
	}
	tt2.ClickAt(swT.Bounds.X+swT.Bounds.W/2, swT.Bounds.Y+swT.Bounds.H/2)
	tt2.Frame()
	if !onTouch {
		t.Fatal("touch filter switch click did not toggle once")
	}
	tt.ClickAt(sw.Bounds.X+sw.Bounds.W/2, sw.Bounds.Y+sw.Bounds.H/2)
	tt.Frame()
	if on {
		t.Fatal("second Switch click did not reset *on to false")
	}

	items := []clientui.KanbanSearchHitVM{
		{
			Card:      clientui.KanbanCardVM{ID: "c1", Title: "Fix parser", Status: clientui.KanbanDoing},
			BoardID:   "b1",
			BoardName: "Alpha Board",
		},
		{
			Card:          clientui.KanbanCardVM{ID: "c2", Title: "Old migration", Status: clientui.KanbanTodo},
			BoardID:       "b2",
			BoardName:     "Legacy Board",
			BoardArchived: true,
		},
	}
	selIndex := -1
	selectedIdx := 0
	moreClicks, retryClicks := 0, 0
	searchOpts := clientui.KanbanSearchResultsOptions{
		KeyPrefix: "srch", Items: items, SelectedIndex: selectedIdx,
		ShowEmpty: true, HasMore: true,
		OnSelect: func(i int) { selIndex = i },
		OnLoadMore: func() {
			moreClicks++
		},
	}
	ts := newFormTester(func(c *ui.Context) {
		clientui.KanbanSearchResultsBody(c, searchOpts)
	}, 420, 500)
	ts.Frame()
	if !ts.HasText("Fix parser") || !ts.HasText("Doing") || !ts.HasText("Alpha Board") {
		t.Fatalf("first search hit missing title/status/board: texts=%v", ts.Texts())
	}
	if !ts.HasText("Archived") || !ts.HasText("Legacy Board") {
		t.Fatalf("archived badge or board name missing: texts=%v", ts.Texts())
	}
	if err := ts.Click("Old migration"); err != nil {
		t.Fatalf("click second hit row: %v", err)
	}
	ts.Frame()
	if selIndex != 1 {
		t.Fatalf("OnSelect index = %d, want 1", selIndex)
	}
	if err := ts.Click("Load more"); err != nil {
		t.Fatalf("click Load more: %v", err)
	}
	ts.Frame()
	if moreClicks != 1 {
		t.Fatalf("OnLoadMore calls = %d, want 1", moreClicks)
	}

	// Error + Retry state.
	searchOpts.Items = nil
	searchOpts.ErrText = "Search failed"
	searchOpts.OnRetry = func() { retryClicks++ }
	ts.Frame()
	if !ts.HasText("Search failed") {
		t.Fatal("ErrText line not rendered")
	}
	if err := ts.Click("Retry"); err != nil {
		t.Fatalf("click %s: %v", "Retry", err)
	}
	ts.Frame()
	if retryClicks != 1 {
		t.Fatalf("OnRetry calls = %d, want 1", retryClicks)
	}

	// Empty state gated by ShowEmpty.
	searchOpts.ErrText = ""
	searchOpts.HasMore = false
	searchOpts.ShowEmpty = true
	ts.Frame()
	if !ts.HasText("No matching cards") {
		t.Fatal("ShowEmpty=true empty results missing No matching cards")
	}
	searchOpts.ShowEmpty = false
	ts.Frame()
	if ts.HasText("No matching cards") {
		t.Fatal("ShowEmpty=false must not render No matching cards")
	}

	// Loading skeletons: no status/empty text and 5 same-height Surface bands.
	searchOpts.Loading = true
	ts.Frame()
	if ts.HasText("No matching cards") || ts.HasText("Doing") {
		t.Fatal("loading skeletons must not render result or empty copy")
	}
	if len(ts.AccessAll()) > 0 {
		for _, a := range ts.AccessAll() {
			if a.Role == ui.RoleButton {
				t.Fatalf("loading skeleton rendered button %+v", a)
			}
		}
	}
}

// TestKanbanFormsNilAndSkeletonInvariants protects nil-draft / nil-callback
// safety and proves loading renders five fixed-height skeleton rows.
func TestKanbanFormsNilAndSkeletonInvariants(t *testing.T) {
	t.Parallel()
	tt := newFormTester(func(c *ui.Context) {
		clientui.KanbanBoardFormBody(c, clientui.KanbanBoardFormOptions{Draft: nil})
		if a := clientui.KanbanBoardFormFooter(c, "", nil); a != clientui.KanbanFormFooterNone {
			t.Errorf("nil board draft footer = %q, want none", a)
		}
		clientui.KanbanCardFormBody(c, clientui.KanbanCardFormOptions{Draft: nil})
		if a := clientui.KanbanCardFormFooter(c, "", nil); a != clientui.KanbanFormFooterNone {
			t.Errorf("nil card draft footer = %q, want none", a)
		}
		clientui.KanbanArchivedFilterRow(c, "", nil, false)
	}, 300, 300)
	tt.Frame()

	// Skeleton geometry: five Surface bands of 40 DIP separated by 4 DIP gaps.
	theme := clientui.ThemeFor(false)
	loading := clientui.KanbanSearchResultsOptions{KeyPrefix: "sk", Loading: true}
	ts := ui.NewTesterWith(func(c *ui.Context) {
		c.SetTheme(theme)
		ui.Column(c).Fill().Background(theme.Background).Children(func() {
			clientui.KanbanSearchResultsBody(c, loading)
		})
	}, 300, 300, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	ts.Frame()
	img := ts.Image()
	// Skeleton t.Surface over theme.Background differs by ~8 RGB units per
	// channel; use a threshold tolerant of shader dither noise.
	isFillAt := func(x, y int) bool {
		r, g, b, _ := img.At(x, y).RGBA()
		br, bgc, bb := uint32(theme.Background.R)*257, uint32(theme.Background.G)*257, uint32(theme.Background.B)*257
		diff := func(a, b uint32) uint32 {
			if a > b {
				return a - b
			}
			return b - a
		}
		return diff(r, br) > 4*257 || diff(g, bgc) > 4*257 || diff(b, bb) > 4*257
	}
	runs := 0
	inRun := false
	runHeights := make([]int, 0, 5)
	curH := 0
	for y := 0; y < 260; y++ {
		isFill := isFillAt(20, y)
		if isFill && !inRun {
			inRun = true
			curH = 1
			runs++
		} else if isFill {
			curH++
		} else if inRun {
			inRun = false
			runHeights = append(runHeights, curH)
		}
	}
	if inRun {
		runHeights = append(runHeights, curH)
	}
	if len(runHeights) != 5 {
		t.Fatalf("skeleton fill bands = %v, want 5 bands", runHeights)
	}
	for i, h := range runHeights {
		if h < 36 || h > 44 {
			t.Fatalf("skeleton band %d height = %d, want ~40 (row height)", i, h)
		}
	}
}
