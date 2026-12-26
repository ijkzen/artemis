package ui

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The composer's todo capsule and its popover, measured against the
// reference's ConversationStatusPanel: the pill above the card, the panel's
// list above it, and the states both take.

// todoHarness builds the composer at a height that leaves the popover room
// above the capsule without AttachTo's flip, on the client's theme.
func todoHarness(t *testing.T) (*composerHarness, *ui.Tester) {
	t.Helper()
	return newTodoHarness(t, false)
}

// todoHarnessDark is the same harness on the dark theme.
func todoHarnessDark(t *testing.T) (*composerHarness, *ui.Tester) {
	t.Helper()
	return newTodoHarness(t, true)
}

func newTodoHarness(t *testing.T, dark bool) (*composerHarness, *ui.Tester) {
	t.Helper()
	h := newComposerHarness()
	theme := clientui.ThemeFor(dark)
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(theme)
		// The session pins the composer to the window's bottom; the
		// spacer keeps the popover's room above the capsule real.
		ui.Column(c).FillHeight().Children(func() {
			ui.Box(c).Grow(1)
			h.c.view(c, 16)
		})
	}, 760, 620)
	return h, tt
}

// todoFixtures is one item in each working state.
func todoFixtures() []clientcore.TodoItem {
	return []clientcore.TodoItem{
		{ID: "todo_1", Content: "Audit the plan", Status: "completed"},
		{ID: "todo_2", Content: "Fix the failing test", Status: "in_progress"},
		{ID: "todo_3", Content: "Write the changelog", Status: "pending"},
	}
}

// px reads one painted pixel as 8-bit channels.
func px(tt *ui.Tester, x, y float32) (r, g, b uint8) {
	pr, pg, pb, _ := tt.Image().At(int(x), int(y)).RGBA()
	return uint8(pr >> 8), uint8(pg >> 8), uint8(pb >> 8)
}

// darkestRed scans a region for its deepest red channel: text ink and icon
// strokes darken it, and the region's fill stays light.
func darkestRed(tt *ui.Tester, x0, y0, x1, y1 float32) int {
	dark := 255
	for y := int(y0); y < int(y1); y++ {
		for x := int(x0); x < int(x1); x++ {
			r, _, _, _ := tt.Image().At(x, y).RGBA()
			if v := int(r >> 8); v < dark {
				dark = v
			}
		}
	}
	return dark
}

// lightestRed scans a region for its brightest red channel: on the dark
// panel the ink is lighter than the fill, so the ink is the maximum.
func lightestRed(tt *ui.Tester, x0, y0, x1, y1 float32) int {
	light := 0
	for y := int(y0); y < int(y1); y++ {
		for x := int(x0); x < int(x1); x++ {
			r, _, _, _ := tt.Image().At(x, y).RGBA()
			if v := int(r >> 8); v > light {
				light = v
			}
		}
	}
	return light
}

// hasGreenInk reports whether a region paints a success-green stroke.
func hasGreenInk(tt *ui.Tester, x0, y0, x1, y1 float32) bool {
	for y := int(y0); y < int(y1); y++ {
		for x := int(x0); x < int(x1); x++ {
			r, g, b, _ := tt.Image().At(x, y).RGBA()
			R, G, B := int(r>>8), int(g>>8), int(b>>8)
			if G > R+25 && G > B+25 {
				return true
			}
		}
	}
	return false
}

// longestStruckRun measures the longest horizontal run of struck-text ink
// along one line: a completed row's line-through crosses its whole text,
// a plain row's glyphs break apart.
func longestStruckRun(tt *ui.Tester, y, x0, x1 float32, lo, hi int) int {
	best, run := 0, 0
	for x := int(x0); x < int(x1); x++ {
		r, _, _, _ := tt.Image().At(x, int(y)).RGBA()
		if v := int(r >> 8); v >= lo && v <= hi {
			run++
			if run > best {
				best = run
			}
			continue
		}
		run = 0
	}
	return best
}

// The capsule's word follows the reference's derivation: an in-progress
// item runs, all completed complete, anything else — cancelled included —
// pends, and the count only ever counts completed items. An empty list
// never reaches a capsule and reads pending, not completed.
func TestComposerTodoCapsuleStateMatrix(t *testing.T) {
	t.Parallel()
	all := func(status string, n int) []clientcore.TodoItem {
		items := make([]clientcore.TodoItem, n)
		for i := range items {
			items[i] = clientcore.TodoItem{ID: clientcore.ID("todo_" + itoa(i)), Content: "step", Status: clientcore.TodoStatus(status)}
		}
		return items
	}
	for _, tc := range []struct {
		name  string
		items []clientcore.TodoItem
		state string
		done  int
	}{
		{"empty", nil, "pending", 0},
		{"all pending", all("pending", 3), "pending", 0},
		{"one in progress", todoFixtures(), "inProgress", 1},
		{"all completed", all("completed", 2), "completed", 2},
		{"cancelled folds into pending", all("cancelled", 2), "pending", 0},
		{"completed with one cancelled", append(all("completed", 2),
			clientcore.TodoItem{ID: "todo_x", Content: "dropped", Status: "cancelled"}),
			"pending", 2},
	} {
		if state := todoCapsuleState(tc.items); state != tc.state {
			t.Errorf("%s: state = %q, want %q", tc.name, state, tc.state)
		}
		done, total := todoCapsuleCounts(tc.items)
		if done != tc.done || total != len(tc.items) {
			t.Errorf("%s: counts = %d/%d, want %d/%d", tc.name, done, total, tc.done, len(tc.items))
		}
	}
}

// The capsule's painted geometry is the reference's: 32 high, its label 30.5
// from the left edge (border 0.5, padding 8, the 16 icon slot, the 6 gap),
// its count 10.5 from the right edge, its left edge flush with the composer
// card's left edge (outer padding 12 + inset 16 = 28), and 16 DIP between
// the row and the card.
func TestComposerTodoCapsuleGeometry(t *testing.T) {
	h, tt := todoHarness(t)
	h.c.todos = todoFixtures()
	tt.Frame()
	capsule, ok := labelledRect(tt, "Todos: ")
	if !ok {
		t.Fatalf("the capsule is missing: %q", tt.Texts())
	}
	requireNear(t, "capsule height", capsule.H, 32)
	label, ok := tt.Find("In progress")
	if !ok {
		t.Fatalf("the state word is missing: %q", tt.Texts())
	}
	requireNear(t, "label left inset", label.X-capsule.X, 30.5)
	count, ok := tt.Find("1/3")
	if !ok {
		t.Fatalf("the count is missing: %q", tt.Texts())
	}
	requireNear(t, "count right inset", capsule.X+capsule.W-count.X-count.W, 10.5)
	requireNear(t, "slot gap", count.X-label.X-label.W, 6)
	// Flush with the composer's left edge: the well's left hairline sits
	// 12 DIP left of its editor box, and the capsule starts on that line.
	editorBox, ok := tt.AccessByRole(ui.RoleTextField, "")
	if !ok {
		t.Fatal("composer editor missing from accessibility tree")
	}
	requireNear(t, "capsule left edge flush with composer", capsule.X, editorBox.Bounds.X-12)
	// The row keeps the reference's 16 DIP above the card: the first
	// light pixel below the capsule is the well's fill, behind the gap
	// and the half-pixel hairline.
	wellTop := float32(0)
	for y := int(capsule.Y + capsule.H + 2); y < int(capsule.Y+capsule.H+40); y++ {
		if r, _, _ := px(tt, capsule.X+capsule.W/2, float32(y)); r == 255 {
			wellTop = float32(y)
			break
		}
	}
	if wellTop == 0 {
		t.Fatal("the composer well never starts below the capsule")
	}
	requireNear(t, "capsule row to well gap", wellTop-capsule.Y-capsule.H, 17)
}

// The capsule's fill is the opaque input surface, visibly lighter than the
// page in both themes.
func TestComposerTodoCapsuleFillIsOpaque(t *testing.T) {
	h, tt := todoHarness(t)
	h.c.todos = todoFixtures()
	tt.Frame()
	capsule, ok := labelledRect(tt, "Todos: ")
	if !ok {
		t.Fatalf("the capsule is missing: %q", tt.Texts())
	}
	// The sample sits between the count and the right padding, clear of
	// every glyph.
	sx, sy := capsule.X+capsule.W-5, capsule.Y+capsule.H/2
	r, _, _ := px(tt, sx, sy)
	if r < 250 {
		t.Fatalf("light capsule fill = %d, want the opaque white input surface", r)
	}
	page, _, _ := px(tt, capsule.X-20, sy)
	if page >= 250 {
		t.Fatalf("the page beside the capsule = %d, want the darker #f8f8f8", page)
	}
	// The dark theme's capsule is the dark input surface, well above the
	// #161616 page.
	hDark, ttDark := todoHarnessDark(t)
	hDark.c.todos = todoFixtures()
	ttDark.Frame()
	capsuleDark, ok := labelledRect(ttDark, "Todos: ")
	if !ok {
		t.Fatalf("the capsule is missing in the dark theme: %q", ttDark.Texts())
	}
	r, _, _ = px(ttDark, capsuleDark.X+capsuleDark.W-5, capsuleDark.Y+capsuleDark.H/2)
	if r < 38 || r > 48 {
		t.Fatalf("dark capsule fill = %d, want #2b2b2b (43)", r)
	}
	page, _, _ = px(ttDark, capsuleDark.X-20, capsuleDark.Y+capsuleDark.H/2)
	if page > 30 {
		t.Fatalf("the dark page beside the capsule = %d, want #161616 (22)", page)
	}
}

// Hover and open step the fill to bg-input/50 and the hairline to
// border-hover, as the reference's outline button does.
func TestComposerTodoCapsuleHoverSteps(t *testing.T) {
	h, tt := todoHarness(t)
	h.c.todos = todoFixtures()
	tt.Frame()
	capsule, ok := labelledRect(tt, "Todos: ")
	if !ok {
		t.Fatalf("the capsule is missing: %q", tt.Texts())
	}
	idle, _, _ := px(tt, capsule.X+capsule.W-5, capsule.Y+capsule.H/2)
	tt.Move(capsule.X+capsule.W/2, capsule.Y+capsule.H/2)
	railSettle(tt)
	hover, _, _ := px(tt, capsule.X+capsule.W-5, capsule.Y+capsule.H/2)
	if hover >= idle-1 || hover < 245 {
		t.Fatalf("hover fill = %d, want bg-input/50 under the idle %d", hover, idle)
	}
}

// The popover's rows keep the reference's hover and ink tones in the dark
// theme too: the fill is the dark input surface, the pending icon's ink
// the dark page's neutral-300 at 30 percent.
func TestComposerTodoCapsuleDarkInks(t *testing.T) {
	h, tt := todoHarnessDark(t)
	h.c.todos = todoFixtures()
	tt.Frame()
	clickLabelled(t, tt, "Todos: ")
	tt.Frame()
	overlaySettle(tt)
	pending, ok := tt.AccessByRole(ui.RoleListItem, "Write the changelog")
	if !ok {
		t.Fatalf("the pending row is missing: %q", tt.Texts())
	}
	b := pending.Bounds
	// #d4d4d4 at 30% over #2b2b2b lands near 94; the ink is lighter than
	// the fill, so the scan takes the brightest pixel.
	maxR := lightestRed(tt, b.X+6, b.Y+6, b.X+24, b.Y+24)
	if maxR < 80 || maxR > 110 {
		t.Errorf("dark pending icon ink = %d, want the 30%% neutral-300 tone", maxR)
	}
}

// Each row's icon paints its state: the completed circle in success green,
// the in-progress arrow in the foreground ink, the pending circle in the
// subtlest step — and the cancelled item takes the pending look, the
// reference's fallback for a status it does not know.
func TestComposerTodoPopoverRowIcons(t *testing.T) {
	h, tt := todoHarness(t)
	h.c.todos = todoFixtures()
	tt.Frame()
	clickLabelled(t, tt, "Todos: ")
	tt.Frame()
	overlaySettle(tt)
	for text, want := range map[string]struct {
		maxInk int
		loInk  int
		green  bool
	}{
		"Audit the plan":       {maxInk: 80, green: true},
		"Fix the failing test": {maxInk: 80},
		"Write the changelog":  {loInk: 130},
	} {
		rect, ok := tt.AccessByRole(ui.RoleListItem, text)
		if !ok {
			t.Fatalf("the %q row is missing: %q", text, tt.Texts())
		}
		b := rect.Bounds
		// The icon sits 8 in from the row, 8 down (6 padding, 2 offset),
		// 14 square.
		minR := darkestRed(tt, b.X+6, b.Y+6, b.X+24, b.Y+24)
		if minR > 255 {
			t.Errorf("%s: icon ink %d unreadable", text, minR)
		}
		if want.maxInk != 0 && minR > want.maxInk {
			t.Errorf("%s: icon ink %d is too light for the strong tone", text, minR)
		}
		if want.loInk != 0 && (minR < want.loInk || minR > 185) {
			t.Errorf("%s: icon ink %d is not the subtlest tone", text, minR)
		}
		green := hasGreenInk(tt, b.X+6, b.Y+6, b.X+24, b.Y+24)
		if green != want.green {
			t.Errorf("%s: green ink = %v, want %v", text, green, want.green)
		}
	}
}

// The popover floats 4 DIP above the capsule, 320 wide with 8 DIP of
// padding around contiguous 32-high rows; a left-aligned capsule near the
// window's left edge lets AttachTo slide the panel right into the window.
func TestComposerTodoPopoverGeometry(t *testing.T) {
	h, tt := todoHarness(t)
	h.c.todos = []clientcore.TodoItem{
		{ID: "todo_1", Content: "Audit the plan", Status: "pending"},
		{ID: "todo_2", Content: "Fix the failing test", Status: "pending"},
		{ID: "todo_3", Content: "Write the changelog", Status: "pending"},
	}
	tt.Frame()
	clickLabelled(t, tt, "Todos: ")
	tt.Frame()
	overlaySettle(tt)
	capsule, ok := labelledRect(tt, "Todos: ")
	if !ok {
		t.Fatalf("the capsule is missing: %q", tt.Texts())
	}
	rows := make([]ui.Rect, 0, 3)
	for _, text := range []string{"Audit the plan", "Fix the failing test", "Write the changelog"} {
		rect, ok := tt.AccessByRole(ui.RoleListItem, text)
		if !ok {
			t.Fatalf("the %q row is missing: %q", text, tt.Texts())
		}
		rows = append(rows, rect.Bounds)
	}
	requireNear(t, "row height", rows[0].H, 32)
	requireNear(t, "rows touch", rows[1].Y-(rows[0].Y+rows[0].H), 0)
	// Measure the panel's painted left hairline to the left of the row's
	// transparent background: rows sit 9 DIP inside it (1px border + p-2).
	// The 320-wide panel would overflow the left edge when centered on the
	// left-aligned capsule, so AttachTo shifts it onscreen instead.
	borderX := -1
	for x := int(rows[0].X) - 4; x >= 0; x-- {
		if r, _, _ := px(tt, float32(x), rows[0].Y+rows[0].H/2); r < 235 {
			borderX = x
			break
		}
	}
	if borderX < 0 {
		t.Fatal("the popover's left border is missing")
	}
	requireNear(t, "row left inset inside panel", rows[0].X-float32(borderX), 9)
	if right := float32(borderX) + todoPopoverWidth; right > 760 {
		t.Errorf("popover right edge = %.1f overflows the 760 window", right)
	}
	// p-2 above the first row and below the last, with the 4px side
	// offset down to the capsule: the panel's outer edge sits 4 above it,
	// and the row-derived bottom stands one hairline inside that edge.
	panelTop := rows[0].Y - 8
	panelBottom := rows[2].Y + rows[2].H + 8
	requireNear(t, "popover above the capsule", panelBottom-capsule.Y, -5)
	if panelBottom-panelTop != 3*32+16 {
		t.Errorf("popover height = %.1f, want three rows plus padding", panelBottom-panelTop)
	}
}

// A completed row strikes its text through in the subtlest step; a plain
// row keeps the foreground and no continuous line.
func TestComposerTodoPopoverCompletedRowStrikes(t *testing.T) {
	h, tt := todoHarness(t)
	h.c.todos = todoFixtures()
	tt.Frame()
	clickLabelled(t, tt, "Todos: ")
	tt.Frame()
	overlaySettle(tt)
	completed, ok := tt.AccessByRole(ui.RoleListItem, "Audit the plan")
	if !ok {
		t.Fatalf("the completed row is missing: %q", tt.Texts())
	}
	b := completed.Bounds
	// The struck line rides the text's middle band, alpha-composited over
	// the subtlest ink it crosses (the probe put its tone near 106).
	run := 0
	for _, dy := range []float32{16, 17, 18, 19, 20} {
		if line := longestStruckRun(tt, b.Y+dy, b.X+28, b.X+b.W-8, 90, 200); line > run {
			run = line
		}
	}
	if run < 60 {
		t.Errorf("completed text: longest struck run = %d, want the line-through", run)
	}
	pending, ok := tt.AccessByRole(ui.RoleListItem, "Write the changelog")
	if !ok {
		t.Fatalf("the pending row is missing: %q", tt.Texts())
	}
	b = pending.Bounds
	run = 0
	for _, dy := range []float32{16, 17, 18, 19, 20} {
		if line := longestStruckRun(tt, b.Y+dy, b.X+28, b.X+b.W-8, 90, 200); line > run {
			run = line
		}
	}
	if run > 20 {
		t.Errorf("pending text: struck run = %d, want none", run)
	}
}

// A long item wraps instead of truncating; its row grows past the 32
// minimum while its neighbours stay put.
func TestComposerTodoPopoverRowWrapsLongText(t *testing.T) {
	h, tt := todoHarness(t)
	wrappedText := strings.Repeat("wrap this long todo text ", 12)
	h.c.todos = []clientcore.TodoItem{
		{ID: "todo_1", Content: "Audit the plan", Status: "pending"},
		{ID: "todo_2", Content: wrappedText, Status: "pending"},
	}
	tt.Frame()
	clickLabelled(t, tt, "Todos: ")
	tt.Frame()
	overlaySettle(tt)
	first, ok := tt.AccessByRole(ui.RoleListItem, "Audit the plan")
	if !ok {
		t.Fatalf("the first row is missing: %q", tt.Texts())
	}
	wrapped, ok := tt.AccessByRole(ui.RoleListItem, wrappedText)
	if !ok {
		for _, a := range tt.AccessAll() {
			if a.Role == ui.RoleListItem {
				t.Logf("listitem name=%q bounds=%v", a.Name, a.Bounds)
			}
		}
		t.Fatalf("the wrapped row is missing: %q", tt.Texts())
	}
	if wrapped.Bounds.H <= first.Bounds.H {
		t.Errorf("wrapped row height = %.1f, want more than the single-line %.1f",
			wrapped.Bounds.H, first.Bounds.H)
	}
}

// Twenty items scroll inside the popover's cap, and opening scrolls the
// in-progress row into view: the top of the list and its tail both stay
// outside the viewport.
func TestComposerTodoPopoverRevealsTheActiveRow(t *testing.T) {
	h, tt := todoHarness(t)
	items := make([]clientcore.TodoItem, 0, 20)
	for i := 1; i <= 20; i++ {
		status := "pending"
		if i == 15 {
			status = "in_progress"
		}
		items = append(items, clientcore.TodoItem{
			ID:      clientcore.ID("todo_" + itoa(i)),
			Content: "Step " + itoa(i),
			Status:  clientcore.TodoStatus(status),
		})
	}
	h.c.todos = items
	tt.Frame()
	clickLabelled(t, tt, "Todos: ")
	tt.Frame()
	overlaySettle(tt)
	active, ok := tt.AccessByRole(ui.RoleListItem, "Step 15")
	if !ok {
		t.Fatalf("the active row is missing after the reveal: %q", tt.Texts())
	}
	// A row scrolled out of the viewport clips to a zero-size box.
	if s1, ok := tt.AccessByRole(ui.RoleListItem, "Step 1"); ok && s1.Bounds.W > 0 {
		t.Error("Step 1 is still visible: the list did not scroll to the active row")
	}
	if s20, ok := tt.AccessByRole(ui.RoleListItem, "Step 20"); ok && s20.Bounds.W > 0 {
		t.Error("Step 20 is visible: the popover cap does not scroll")
	}
	if active.Bounds.H != todoRowMinHeight {
		t.Errorf("active row height = %.1f, want %d", active.Bounds.H, todoRowMinHeight)
	}
}

// Esc closes the open popover first and only a further Esc stops the run;
// clicking outside closes it too.
func TestComposerTodoPopoverCloses(t *testing.T) {
	h, tt := todoHarness(t)
	h.c.todos = todoFixtures()
	tt.Frame()
	clickLabelled(t, tt, "Todos: ")
	tt.Frame()
	overlaySettle(tt)
	if !tt.HasText("Audit the plan") {
		t.Fatalf("the popover did not open: %q", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if tt.HasText("Audit the plan") {
		t.Fatal("Esc left the popover open")
	}
	if h.stopped != 0 {
		t.Fatalf("the first Esc stopped the run %d times", h.stopped)
	}
	clickLabelled(t, tt, "Todos: ")
	tt.Frame()
	overlaySettle(tt)
	if !tt.HasText("Audit the plan") {
		t.Fatal("the popover did not reopen")
	}
	tt.ClickAt(30, 30)
	tt.Frame()
	if tt.HasText("Audit the plan") {
		t.Fatal("an outside click left the popover open")
	}
}

// An empty list unmounts the whole row, popover included; the failure
// banner's gate suppresses it the same way.
func TestComposerTodoCapsuleHides(t *testing.T) {
	h, tt := todoHarness(t)
	h.c.todos = todoFixtures()
	tt.Frame()
	if !hasLabelled(tt, "Todos: ") {
		t.Fatal("the capsule is missing with todos present")
	}
	h.c.todos = nil
	tt.Frame()
	if hasLabelled(tt, "Todos: ") {
		t.Fatal("the capsule survived an empty list")
	}
	h.c.todos = todoFixtures()
	tt.Frame()
	h.c.todoSuppressed = true
	tt.Frame()
	if hasLabelled(tt, "Todos: ") {
		t.Fatal("the capsule survived the failure banner's gate")
	}
}
