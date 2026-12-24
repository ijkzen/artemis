package clientui

import (
	"image/color"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// TestSessionRowMetaTradesTimeForBadge protects the session row's metadata
// priority: an awaiting-user state — pending asks, waiting, needs approval —
// replaces the relative time entirely, the way the reference shell hides the
// time behind its awaiting-approval pill, while running and failed rows keep
// both the status words and the time.
func TestSessionRowMetaTradesTimeForBadge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		status    string
		pending   int
		want      string
		hidesTime bool
	}{
		{"busy keeps the time", "busy", 0, "Running · 2m", false},
		{"failed keeps the time", "failed", 0, "Failed · 2m", false},
		{"running with one pending replaces the time", "busy", 1, "Running · Awaiting approval", true},
		{"several pending count", "idle", 3, "Awaiting approval · 3", true},
		{"waiting replaces the time", "waiting", 0, "Needs approval", true},
		{"needs approval replaces the time", "needs_approval", 0, "Needs approval", true},
		{"idle shows only the time", "idle", 0, "2m", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tt := ui.NewTester(func(c *ui.Context) {
				c.SetTheme(ThemeFor(c.Theme().Dark))
				SessionRow(c, SessionRowOptions{
					Key: "row", Title: "Priority row", Status: tc.status, Pending: tc.pending,
					RelativeTime: "2m", Density: DensityComfortable, TrailingStatus: true,
				})
			}, 320, 96)
			tt.SetPreferences(ui.Preferences{ReduceMotion: true})
			tt.Frame()
			if !tt.HasText(tc.want) {
				t.Fatalf("%s: the row lost its metadata %q: %q", tc.name, tc.want, tt.Texts())
			}
			if tc.hidesTime && tt.HasText("2m") {
				t.Errorf("%s: the awaiting row still shows the relative time: %q", tc.name, tt.Texts())
			}
		})
	}
}

// TestSessionRowUnreadSlotPriority protects the unread dot's place in the
// status slot's single priority: it shows on an otherwise quiet row, loses to
// the waiting-on-you and failed states, outranks the running ring, and never
// trades away the row's relative time. The dot rides inside the main
// button's accessibility leaf, so its marker reads through the row's texts.
func TestSessionRowUnreadSlotPriority(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		status    string
		unread    bool
		want      bool // whether the Unread marker renders
		hidesTime bool // the waiting-on-you states trade the time away
	}{
		{"unread shows on an idle row", "idle", true, true, false},
		{"unread yields to failed", "failed", true, false, false},
		{"unread yields to waiting", "waiting", true, false, true},
		{"unread outranks running", "busy", true, true, false},
		{"unread clears without the marker", "idle", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tt := ui.NewTester(func(c *ui.Context) {
				c.SetTheme(ThemeFor(c.Theme().Dark))
				SessionRow(c, SessionRowOptions{
					// The title avoids the word "Unread", so HasText sees
					// only the slot's own marker.
					Key: "row", Title: "Quiet row", Status: tc.status, Unread: tc.unread,
					RelativeTime: "2m", Density: DensityComfortable, TrailingStatus: true,
				})
			}, 320, 96)
			tt.SetPreferences(ui.Preferences{ReduceMotion: true})
			tt.Frame()
			if got := tt.HasText("Unread"); got != tc.want {
				t.Fatalf("%s: Unread marker visible = %v, want %v: %q", tc.name, got, tc.want, tt.Texts())
			}
			// The unread dot is informational: the row keeps its relative
			// time unless its own state waits on the user.
			if tc.hidesTime && tt.HasText("2m") {
				t.Errorf("%s: the awaiting row still shows the relative time: %q", tc.name, tt.Texts())
			}
			if !tc.hidesTime && !tt.HasText("2m") {
				t.Errorf("%s: the row lost its relative time: %q", tc.name, tt.Texts())
			}
		})
	}
}

// TestSessionRowUnreadOnTheDesktopRow protects the compact row's unread dot:
// it rides the leading slot under the same priority and coexists with the
// trailing relative time.
func TestSessionRowUnreadOnTheDesktopRow(t *testing.T) {
	t.Parallel()
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(ThemeFor(c.Theme().Dark))
		SessionRow(c, SessionRowOptions{
			// The title avoids the word "Unread", so HasText sees only the
			// slot's own marker.
			Key: "row", Title: "Desktop row", Status: "idle", Unread: true,
			RelativeTime: "3d",
		})
	}, 320, 48)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	if !tt.HasText("Unread") {
		t.Fatalf("the desktop row lost its unread marker: %q", tt.Texts())
	}
}

// TestSessionRowDesktopPillTradesTimeAndActions protects the compact row's
// trailing priority: an awaiting-ask pill replaces both the relative time
// and the hover actions, the way the reference shell hides the row's tail
// behind its awaiting-approval pill; a quiet row shows the time alone.
func TestSessionRowDesktopPillTradesTimeAndActions(t *testing.T) {
	t.Parallel()
	build := func(c *ui.Context, pending int) {
		c.SetTheme(ThemeFor(c.Theme().Dark))
		SessionRow(c, SessionRowOptions{
			// The title avoids the pill's words, so HasText sees only the
			// row's own markers.
			Key: "row", Title: "Tail row", Status: "busy", Pending: pending,
			RelativeTime: "2m", AlwaysShowActions: true,
			Actions: func() {
				QuietIcon(c, "session-actions", "Session actions", "Session actions", icons.Ellipsis,
					QuietIconOptions{Density: DensityCompact})
			},
		})
	}
	tt := ui.NewTester(func(c *ui.Context) { build(c, 2) }, 320, 48)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	if !tt.HasText("Awaiting approval · 2") {
		t.Fatalf("the pending row lost its pill: %q", tt.Texts())
	}
	if tt.HasText("2m") {
		t.Errorf("the pending row still shows the relative time: %q", tt.Texts())
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Session actions"); ok {
		t.Errorf("the pending row still shows the hover actions: %q", tt.Texts())
	}

	quiet := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(ThemeFor(c.Theme().Dark))
		SessionRow(c, SessionRowOptions{
			Key: "row", Title: "Tail row", Status: "busy", RelativeTime: "2m",
		})
	}, 320, 48)
	quiet.SetPreferences(ui.Preferences{ReduceMotion: true})
	quiet.Frame()
	if !quiet.HasText("2m") {
		t.Errorf("the quiet row lost its relative time: %q", quiet.Texts())
	}
	if quiet.HasText("Awaiting approval") {
		t.Errorf("the quiet row shows a pending pill: %q", quiet.Texts())
	}
}

func TestSessionRowComfortableDensityAndActions(t *testing.T) {
	opened, action := 0, 0
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(SidebarTheme(ThemeFor(c.Theme().Dark)))
		SessionRow(c, SessionRowOptions{
			Key: "one", Title: "Ship the shared kit", Status: "busy", RelativeTime: "now",
			Pending: 1, Density: DensityComfortable, AlwaysShowActions: true,
			OnOpen: func() { opened++ },
			Actions: func() {
				if QuietIcon(c, "session-actions", "Session actions", "Session actions", icons.Ellipsis,
					QuietIconOptions{Density: DensityComfortable}).Clicked() {
					action++
				}
			},
		})
	}, 390, 160)
	tt.Frame()
	row, ok := tt.Access("Session Ship the shared kit")
	if !ok || row.Bounds.H < 52 || row.Bounds.H > 64 {
		t.Fatalf("comfortable row = %+v (found %v), want LIST-01 height in 52..64", row.Bounds, ok)
	}
	button, ok := tt.Access("Session actions")
	if !ok || int(button.Bounds.W) != 44 || int(button.Bounds.H) != 44 {
		t.Fatalf("touch action = %+v (found %v), want 44x44", button.Bounds, ok)
	}
	// An awaiting-user state — here one pending ask on a running session —
	// replaces the relative time entirely with the awaiting-approval words.
	for _, text := range []string{"Ship the shared kit", "Running · Awaiting approval"} {
		if !tt.HasText(text) {
			t.Errorf("the row is missing %q: %q", text, tt.Texts())
		}
	}
	if tt.HasText("now") {
		t.Errorf("the awaiting row still shows the relative time: %q", tt.Texts())
	}
	if err := tt.Click("Session actions"); err != nil {
		t.Fatalf("press the row action: %v", err)
	}
	if action != 1 || opened != 0 {
		t.Fatalf("action=%d open=%d, want only the action", action, opened)
	}
	if err := tt.Click("Session Ship the shared kit"); err != nil {
		t.Fatalf("open the session: %v", err)
	}
	if opened != 1 {
		t.Fatalf("open count = %d, want 1", opened)
	}
}

// TestSessionRowScalesWithoutShrinkingTouchTarget protects A11Y-06: at 200%
// text the row grows past its 64-DIP minimum rather than squeezing its two
// lines on top of each other or clipping them outside the row, and the row's
// action keeps its 44×44 touch target inside the row.
func TestSessionRowScalesWithoutShrinkingTouchTarget(t *testing.T) {
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(ThemeFor(c.Theme().Dark))
		SessionRow(c, SessionRowOptions{
			Key: "one", Title: "Large text", Status: "busy", RelativeTime: "now",
			Density: DensityComfortable, AlwaysShowActions: true,
			Actions: func() {
				QuietIcon(c, "session-actions", "Session actions", "Session actions", icons.Ellipsis,
					QuietIconOptions{Density: DensityComfortable})
			},
		})
	}, 320, 220)
	tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	tt.Frame()
	row, ok := tt.Access("Session Large text")
	if !ok || row.Bounds.H < 64 {
		t.Fatalf("large-text row = %+v (found %v), want height at least 64", row.Bounds, ok)
	}
	action, ok := tt.Access("Session actions")
	if !ok || action.Bounds.W < 44 || action.Bounds.H < 44 {
		t.Fatalf("large-text action = %+v (found %v), want at least 44x44", action.Bounds, ok)
	}
	if action.Bounds.X < row.Bounds.X+row.Bounds.W-0.5 ||
		action.Bounds.X+action.Bounds.W > 321 ||
		action.Bounds.Y+action.Bounds.H > row.Bounds.Y+row.Bounds.H+1 {
		t.Fatalf("action %+v overlaps or leaves row main target %+v at 200%% text", action.Bounds, row.Bounds)
	}
	titleR, ok := tt.Find("Large text")
	if !ok {
		t.Fatalf("large-text title missing from labels")
	}
	metaR, ok := tt.Find("Running · now")
	if !ok {
		t.Fatalf("large-text metadata missing from labels: %q", tt.Texts())
	}
	if titleR.Y+titleR.H > metaR.Y+0.5 {
		t.Errorf("title %+v overlaps metadata %+v at 200%% text", titleR, metaR)
	}
	if metaR.Y+metaR.H > row.Bounds.Y+row.Bounds.H+1 {
		t.Errorf("metadata %+v escapes row main target %+v at 200%% text", metaR, row.Bounds)
	}
}

// TestSessionRowTrailingStatusLeftAlignsText protects the phone session list's
// row anatomy: with TrailingStatus and no trailing menu button, the title and
// metadata start at the row's leading padding (no leading icon indent), the
// running ring sits at the trailing edge inside the row without overlapping
// the text, and an idle row shares the same left edge with no empty trailing
// slot, at default and 200% text.
func TestSessionRowTrailingStatusLeftAlignsText(t *testing.T) {
	t.Parallel()
	for _, scale := range []float32{1, 2} {
		tt := ui.NewTester(func(c *ui.Context) {
			c.SetTheme(SidebarTheme(ThemeFor(c.Theme().Dark)))
			ui.Column(c).FillWidth().Padding(0, Space16).Children(func() {
				SessionRow(c, SessionRowOptions{
					Key: "busy", Title: "Running row", Status: "busy", RelativeTime: "2m ago",
					Density: DensityComfortable, TrailingStatus: true,
				})
				SessionRow(c, SessionRowOptions{
					Key: "idle", Title: "Idle row", Status: "idle", RelativeTime: "Dec 20",
					Density: DensityComfortable, TrailingStatus: true,
				})
			})
		}, 320, 240)
		tt.SetPreferences(ui.Preferences{TextScale: scale, ReduceMotion: true})
		tt.Frame()

		busyRow, ok := tt.Access("Session Running row")
		if !ok {
			t.Fatalf("scale %v: busy row missing", scale)
		}
		busyTitle, ok := tt.Find("Running row")
		if !ok {
			t.Fatalf("scale %v: busy title missing", scale)
		}
		idleTitle, ok := tt.Find("Idle row")
		if !ok {
			t.Fatalf("scale %v: idle title missing", scale)
		}
		wantX := busyRow.Bounds.X + Space12
		if diff := busyTitle.X - wantX; diff > 0.5 || diff < -0.5 {
			t.Errorf("scale %v: busy title X = %.1f, want leading padding X = %.1f", scale, busyTitle.X, wantX)
		}
		if diff := idleTitle.X - wantX; diff > 0.5 || diff < -0.5 {
			t.Errorf("scale %v: idle title X = %.1f, want the same leading X = %.1f", scale, idleTitle.X, wantX)
		}
		// The main button folds its children into one accessibility leaf, so
		// measure the painted 16-DIP ring inside its 20-DIP trailing slot
		// (12-DIP row end padding + 2-DIP ring inset).
		rowRight := busyRow.Bounds.X + busyRow.Bounds.W
		ring, ok := paintedRingBounds(tt, 320, busyRow.Bounds)
		if !ok {
			t.Fatalf("scale %v: no ring painted in the trailing slot of row %+v", scale, busyRow.Bounds)
		}
		if ring.W < 15 || ring.W > 18 {
			t.Errorf("scale %v: painted ring width = %.1f, want ~16 DIP", scale, ring.W)
		}
		if diff := ring.X - (rowRight - Space12 - Space2 - Space16); diff > 1.5 || diff < -1.5 {
			t.Errorf("scale %v: ring leading edge = %.1f, want %.1f", scale, ring.X, rowRight-Space12-Space2-Space16)
		}
		if diff := ring.X + ring.W - (rowRight - Space12 - Space2); diff > 1.5 || diff < -1.5 {
			t.Errorf("scale %v: ring trailing edge = %.1f, want %.1f", scale, ring.X+ring.W, rowRight-Space12-Space2)
		}
		if busyTitle.X+busyTitle.W > ring.X+0.5 {
			t.Errorf("scale %v: title %+v overlaps trailing ring %+v", scale, busyTitle, ring)
		}
		if _, ok := tt.AccessByRole(ui.RoleButton, "Session actions"); ok {
			t.Errorf("scale %v: row rendered an unexpected actions button", scale)
		}
		idleRow, ok := tt.Access("Session Idle row")
		if !ok {
			t.Fatalf("scale %v: idle row missing", scale)
		}
		if idleRing, painted := paintedRingBounds(tt, 320, idleRow.Bounds); painted {
			t.Errorf("scale %v: idle row painted an unexpected trailing indicator %+v", scale, idleRing)
		}
	}
}

// paintedRingBounds measures the painted pixels inside a touch row's trailing
// 20-DIP status slot and returns their bounds in window DIPs.
func paintedRingBounds(tt *ui.Tester, width float32, row ui.Rect) (ui.Rect, bool) {
	img := tt.Image()
	if img == nil {
		return ui.Rect{}, false
	}
	scale := float32(img.Bounds().Dx()) / width
	slotRight := row.X + row.W - Space12
	slotLeft := slotRight - Space20
	centerY := row.Y + row.H/2
	bg := img.RGBAAt(int((row.X+Space4)*scale), int(centerY*scale))
	minX, minY := img.Bounds().Dx(), img.Bounds().Dy()
	maxX, maxY := -1, -1
	for y := max(0, int((centerY-Space10)*scale)); y <= int((centerY+Space10)*scale) && y < img.Bounds().Dy(); y++ {
		for x := max(0, int(slotLeft*scale)); x <= int(slotRight*scale) && x < img.Bounds().Dx(); x++ {
			if pixelDistance(img.RGBAAt(x, y), bg) <= 24 {
				continue
			}
			if x < minX {
				minX = x
			}
			if x > maxX {
				maxX = x
			}
			if y < minY {
				minY = y
			}
			if y > maxY {
				maxY = y
			}
		}
	}
	if maxX < minX || maxY < minY {
		return ui.Rect{}, false
	}
	return ui.Rect{
		X: float32(minX) / scale,
		Y: float32(minY) / scale,
		W: float32(maxX-minX+1) / scale,
		H: float32(maxY-minY+1) / scale,
	}, true
}

func pixelDistance(a, b color.Color) float64 {
	ar, ag, ab, _ := a.RGBA()
	br, bg, bb, _ := b.RGBA()
	dr := float64(ar)/257 - float64(br)/257
	dg := float64(ag)/257 - float64(bg)/257
	db := float64(ab)/257 - float64(bb)/257
	return math.Sqrt(dr*dr + dg*dg + db*db)
}

func TestProjectRowToggle(t *testing.T) {
	toggles := 0
	tt := ui.NewTester(func(c *ui.Context) {
		ProjectRow(c, ProjectRowOptions{Key: "one", Name: "repo", OnToggle: func() { toggles++ }})
	}, 320, 100)
	tt.Frame()
	row, ok := tt.Access("Project repo")
	if !ok || int(row.Bounds.H) != 32 {
		t.Fatalf("compact project row = %+v (found %v), want height 32", row.Bounds, ok)
	}
	if err := tt.Click("Project repo"); err != nil {
		t.Fatalf("toggle the project: %v", err)
	}
	if toggles != 1 {
		t.Fatalf("toggle count = %d, want 1", toggles)
	}
}

// TestRunningRingTurns protects the running state's activity: the arc
// moves while the desktop allows motion and holds still when it asks for
// less.
func TestRunningRingTurns(t *testing.T) {
	t.Parallel()
	turned := func(reduced bool) bool {
		tt := ui.NewTesterWith(func(c *ui.Context) {
			runningRing(c, 16, "Running")
		}, 32, 32, ui.TesterOptions{
			Preferences: ui.Preferences{ReduceMotion: reduced},
			Now:         time.Unix(1_700_000_000, 0),
		})
		tt.Frame()
		first := slices.Clone(tt.Image().Pix)
		tt.Advance(600 * time.Millisecond)
		tt.Frame()
		return !slices.Equal(first, tt.Image().Pix)
	}
	if !turned(false) {
		t.Error("the ring drew the same pixels 600 ms later, want it turning")
	}
	if turned(true) {
		t.Error("the ring turned with ReduceMotion, want it at rest")
	}
}

// TestSessionRowRunningRing protects the desktop row's option: the busy
// row holds still under ReduceMotion, where the shared wheel spinner keeps
// turning.
func TestSessionRowRunningRing(t *testing.T) {
	t.Parallel()
	still := func(ring bool) bool {
		tt := ui.NewTesterWith(func(c *ui.Context) {
			SessionRow(c, SessionRowOptions{
				Key: "one", Title: "Run", Status: "busy", RunningRing: ring,
			})
		}, 320, 64, ui.TesterOptions{
			Preferences: ui.Preferences{ReduceMotion: true},
			Now:         time.Unix(1_700_000_000, 0),
		})
		tt.Frame()
		first := slices.Clone(tt.Image().Pix)
		tt.Advance(600 * time.Millisecond)
		tt.Frame()
		return slices.Equal(first, tt.Image().Pix)
	}
	if !still(true) {
		t.Error("the running ring turned with ReduceMotion, want it at rest")
	}
	if still(false) {
		t.Error("the default row held still with ReduceMotion, want the wheel spinner the ring replaces")
	}
}

// TestRunningRingIsAccessible protects the ring's name and unknown length
// for assistive technology.
func TestRunningRingIsAccessible(t *testing.T) {
	t.Parallel()
	tt := ui.NewTester(func(c *ui.Context) {
		runningRing(c, 16, "Running")
	}, 32, 32)
	tt.Frame()
	ring, ok := tt.AccessByRole(ui.RoleProgress, "Running")
	if !ok {
		t.Fatalf("the ring is not a progress indicator named Running: %+v", tt.AccessAll())
	}
	if ring.Min != 0 || ring.Max != 1 || ring.Now != -1 {
		t.Fatalf("ring range = %v..%v at %v, want unknown length 0..1", ring.Min, ring.Max, ring.Now)
	}
	if int(ring.Bounds.W) != 16 || int(ring.Bounds.H) != 16 {
		t.Fatalf("ring bounds = %+v, want 16x16", ring.Bounds)
	}
}
