// Package audit checks a rendered frame against the layout invariants every
// Artemis screen must hold: interactive controls stay visible, inside the
// window, big enough to hit, and unambiguous by name; interactive siblings
// do not partially overlap; an open dialog owns the whole interactive
// surface, neither leaking controls from behind it nor painting its own
// inputs or text past the dialog card's edges. The rules run over the accessibility tree MyGo exposes to tests
// (ui.Tester's AccessAll), which carries every named control's role, states,
// and visible, clipped bounds. Layout-only containers are absent from that
// tree, so containment between two controls is inferred geometrically.
//
// The auditor exists so a broken render fails the gate by machine instead of
// passing a screenshot review by eye; see docs/research/
// ui-verification-enforcement.md for the design.
package audit

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/egoist/mygo/ui"
)

// Rule names. A waiver names one rule and the target it forgives; the
// fixture tables in internal/ui and internal/mobileui keep the ratchet
// files that may only shrink.
const (
	// RuleHitRegion: an interactive element is visible but smaller on one
	// side than the shell's minimum hit side.
	RuleHitRegion = "hit-region"
	// RuleZeroArea: an interactive element is built but shows nothing.
	RuleZeroArea = "zero-area"
	// RuleOverlap: two interactive elements share area without one
	// containing the other.
	RuleOverlap = "overlap"
	// RuleOutOfBounds: an interactive element reaches outside the window.
	RuleOutOfBounds = "out-of-window"
	// RuleUnnamed: an interactive element has no accessible name, so
	// Find/AccessByRole cannot target it and a screen reader reads nothing.
	RuleUnnamed = "unnamed"
	// RuleDuplicate: the same role and accessible name appear on several
	// visible interactive elements, so a by-name click is ambiguous.
	RuleDuplicate = "duplicate"
	// RuleModalLeak: a dialog is open while an interactive element outside
	// it still shows in the tree — either a background control MyGo did not
	// prune or a dialog control that overflows its dialog's bounds.
	RuleModalLeak = "modal-leak"
	// RuleDialogOverflow: visible text belonging to an open dialog paints
	// past the dialog card's left or right edge. Interactive controls are
	// RuleModalLeak's set, so the two rules never report one element twice.
	RuleDialogOverflow = "dialog-overflow"
	// RuleUnsettled: the tester still owed a frame when the audit ran, so
	// the rows describe a frame the fixture did not finish driving.
	RuleUnsettled = "unsettled-frame"
)

// interactiveRoles are the roles that own a pointer or keyboard target.
// Rows and tree items are deliberately absent: their geometry is the
// container's, and their names repeat by design across a list.
var interactiveRoles = map[ui.Role]bool{
	ui.RoleButton:           true,
	ui.RoleLink:             true,
	ui.RoleCheckBox:         true,
	ui.RoleRadio:            true,
	ui.RoleSwitch:           true,
	ui.RoleSlider:           true,
	ui.RoleTextField:        true,
	ui.RolePopUpButton:      true,
	ui.RoleComboBox:         true,
	ui.RoleMenuButton:       true,
	ui.RoleMenuItem:         true,
	ui.RoleMenuItemCheckBox: true,
	ui.RoleMenuItemRadio:    true,
	ui.RoleTab:              true,
	ui.RoleToggleButton:     true,
	ui.RoleDisclosure:       true,
	ui.RoleColorWell:        true,
	ui.RoleStepper:          true,
}

// roleNames name the roles an issue can be about, for targets and details
// that read like the element they point at.
var roleNames = map[ui.Role]string{
	ui.RoleButton:           "button",
	ui.RoleLink:             "link",
	ui.RoleCheckBox:         "checkbox",
	ui.RoleRadio:            "radio",
	ui.RoleSwitch:           "switch",
	ui.RoleSlider:           "slider",
	ui.RoleTextField:        "text field",
	ui.RolePopUpButton:      "popup button",
	ui.RoleComboBox:         "combo box",
	ui.RoleMenuButton:       "menu button",
	ui.RoleMenuItem:         "menu item",
	ui.RoleMenuItemCheckBox: "menu checkbox",
	ui.RoleMenuItemRadio:    "menu radio",
	ui.RoleTab:              "tab",
	ui.RoleToggleButton:     "toggle",
	ui.RoleDisclosure:       "disclosure",
	ui.RoleColorWell:        "color well",
	ui.RoleStepper:          "stepper",
	ui.RoleDialog:           "dialog",
	ui.RoleAlertDialog:      "alert dialog",
	ui.RoleText:             "text",
}

// hitMinSides lowers the general minimum for roles whose whole visual size
// is smaller than it by design. Only the desktop switch's stock track is
// here: the toolkit draws it 36×20, the size the platform's own switches
// use, and anything smaller than that track is still a finding. Mobile
// switches are 51×31 or larger and pass the general minimum.
var hitMinSides = map[ui.Role]float32{
	ui.RoleSwitch: 20,
}

// floatingRoles are the interactive roles of overlays drawn in the window:
// a menu's items legitimately paint over the page under them, so their
// overlap with a page control is not a layout bug. MyGo prunes the tree
// behind a modal dialog, so the modal-leak rule owns that class instead.
var floatingRoles = map[ui.Role]bool{
	ui.RoleMenuItem:         true,
	ui.RoleMenuItemCheckBox: true,
	ui.RoleMenuItemRadio:    true,
}

// Issue is one violation the auditor found in a rendered frame. Target is
// the stable identity a waiver can name: the accessible name where there is
// one, a role and position where there is not.
type Issue struct {
	Rule   string
	Target string
	Detail string
	Bounds ui.Rect
	Waived bool
}

// Options scopes one audit run: the fixture that produced the frame, the
// window the frame renders in, the smallest interactive side the shell
// allows (the desktop holds controls to 24 DIP, mobile to 44), and the
// fixture's waivers.
type Options struct {
	Fixture    string
	WindowW    int
	WindowH    int
	MinHitSide float32
	Waivers    []Waiver
}

// Audit runs every rule over one frame's accessibility rows, in reading
// order, and returns each violation with its waiver already applied. It
// never fails a test by itself: the caller decides, and Run does through
// testing.TB.
func Audit(rows []ui.AccessInfo, opts Options) []Issue {
	var issues []Issue

	// interactive collects the visible pointer targets the geometric rules
	// share; zero-area and offscreen rows leave the set.
	var interactive []ui.AccessInfo
	for _, row := range rows {
		if !interactiveRoles[row.Role] {
			continue
		}
		if row.Offscreen {
			continue
		}
		if row.Bounds.W <= 0 || row.Bounds.H <= 0 {
			issues = append(issues, Issue{
				Rule:   RuleZeroArea,
				Target: target(row),
				Detail: fmt.Sprintf("the %s %q is built but shows nothing", roleName(row.Role), row.Name),
				Bounds: row.Bounds,
			})
			continue
		}
		interactive = append(interactive, row)
	}

	for _, row := range interactive {
		minSide := opts.MinHitSide
		if roleMin, ok := hitMinSides[row.Role]; ok && roleMin < minSide {
			minSide = roleMin
		}
		// Bounds render on a fractional-DIP grid; half a DIP of slack keeps
		// a control drawn at exactly the minimum from failing on rounding.
		// A text input's bounds are its text-line box (15.31 high at the
		// field fonts) inside the container's taller visual field, so for
		// the role the width is the hit metric and the height is not.
		short := row.Bounds.W+0.5 < minSide
		if row.Role != ui.RoleTextField {
			short = short || row.Bounds.H+0.5 < minSide
		}
		if short {
			issues = append(issues, Issue{
				Rule:   RuleHitRegion,
				Target: target(row),
				Detail: fmt.Sprintf("the %s %q is %.0f×%.0f, under the %.0f hit side",
					roleName(row.Role), row.Name, row.Bounds.W, row.Bounds.H, minSide),
				Bounds: row.Bounds,
			})
		}
		if opts.WindowW > 0 && opts.WindowH > 0 {
			w, h := float32(opts.WindowW), float32(opts.WindowH)
			if b := row.Bounds; b.X < -0.5 || b.Y < -0.5 || b.X+b.W > w+0.5 || b.Y+b.H > h+0.5 {
				issues = append(issues, Issue{
					Rule:   RuleOutOfBounds,
					Target: target(row),
					Detail: fmt.Sprintf("the %s %q reaches outside the %d×%d window",
						roleName(row.Role), row.Name, opts.WindowW, opts.WindowH),
					Bounds: b,
				})
			}
		}
		if row.Name == "" {
			issues = append(issues, Issue{
				Rule:   RuleUnnamed,
				Target: target(row),
				Detail: fmt.Sprintf("the %s at %.0f,%.0f has no accessible name", roleName(row.Role), row.Bounds.X, row.Bounds.Y),
				Bounds: row.Bounds,
			})
		}
	}

	issues = append(issues, auditDuplicates(interactive)...)
	issues = append(issues, auditOverlaps(interactive)...)
	issues = append(issues, auditModal(interactive, rows)...)
	issues = append(issues, auditDialogOverflow(rows)...)

	for i := range issues {
		issues[i].Waived = matchWaiver(opts, issues[i])
	}
	return issues
}

// auditDuplicates reports each role and name that several visible
// interactive elements share, once per group.
func auditDuplicates(rows []ui.AccessInfo) []Issue {
	type key struct {
		role ui.Role
		name string
	}
	groups := map[key][]ui.AccessInfo{}
	var order []key
	for _, row := range rows {
		if row.Name == "" {
			continue
		}
		k := key{row.Role, row.Name}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], row)
	}
	var issues []Issue
	for _, k := range order {
		group := groups[k]
		if len(group) < 2 {
			continue
		}
		var boxes []string
		for _, row := range group {
			boxes = append(boxes, fmt.Sprintf("%.0f,%.0f", row.Bounds.X, row.Bounds.Y))
		}
		first := group[0]
		issues = append(issues, Issue{
			Rule:   RuleDuplicate,
			Target: target(first),
			Detail: fmt.Sprintf("%d %ss are named %q (at %s), so a by-name click is ambiguous",
				len(group), roleName(k.role), k.name, joinBoxes(boxes)),
			Bounds: first.Bounds,
		})
	}
	return issues
}

// auditOverlaps reports each pair of interactive elements that share area
// without one containing the other; containment is how a control carries
// its own label or sub-control.
func auditOverlaps(rows []ui.AccessInfo) []Issue {
	var issues []Issue
	for i := 0; i < len(rows); i++ {
		for j := i + 1; j < len(rows); j++ {
			if floatingRoles[rows[i].Role] || floatingRoles[rows[j].Role] {
				continue
			}
			a, b := rows[i].Bounds, rows[j].Bounds
			if intersect(a, b) && !contains(a, b) && !contains(b, a) {
				issues = append(issues, Issue{
					Rule:   RuleOverlap,
					Target: target(rows[i]) + " × " + target(rows[j]),
					Detail: fmt.Sprintf("the %s %q and the %s %q overlap without containing each other",
						roleName(rows[i].Role), rows[i].Name, roleName(rows[j].Role), rows[j].Name),
					Bounds: clip(a, b),
				})
			}
		}
	}
	return issues
}

// auditModal reports interactive elements that still show while a dialog is
// open but sit outside every open dialog, where a click would land behind
// the sheet.
func auditModal(interactive, rows []ui.AccessInfo) []Issue {
	var dialogs []ui.Rect
	for _, row := range rows {
		if (row.Role == ui.RoleDialog || row.Role == ui.RoleAlertDialog) && visible(row) {
			dialogs = append(dialogs, row.Bounds)
		}
	}
	if len(dialogs) == 0 {
		return nil
	}
	var issues []Issue
	for _, row := range interactive {
		owned := false
		for _, d := range dialogs {
			if contains(d, row.Bounds) {
				owned = true
				break
			}
		}
		if !owned {
			issues = append(issues, Issue{
				Rule:   RuleModalLeak,
				Target: target(row),
				Detail: fmt.Sprintf("the %s %q shows while a dialog is open but sits outside it",
					roleName(row.Role), row.Name),
				Bounds: row.Bounds,
			})
		}
	}
	return issues
}

// Run audits the tester's last frame and reports every surviving violation
// through tb, one Errorf each. It returns every issue, waived ones
// included, so a fixture table can prove its waivers are still in use.
func Run(tb testing.TB, tt *ui.Tester, opts Options) []Issue {
	tb.Helper()
	var issues []Issue
	if tt.FramePending() {
		issues = append(issues, Issue{
			Rule:   RuleUnsettled,
			Target: "frame",
			Detail: "the tester still owed a frame at audit time; settle the fixture (advance the clock, build a frame) before auditing",
		})
	}
	issues = append(issues, Audit(tt.AccessAll(), opts)...)
	for _, i := range issues {
		if i.Waived {
			continue
		}
		tb.Errorf("audit %s [%s] %s: %s @ %v", opts.Fixture, i.Rule, i.Target, i.Detail, i.Bounds)
	}
	return issues
}

// popupContainerRoles are the overlay containers drawn above a dialog on
// its behalf: their text may legitimately reach past the dialog card, as a
// select's option list or a tooltip does, so dialog-overflow skips them.
var popupContainerRoles = map[ui.Role]bool{
	ui.RoleMenu:    true,
	ui.RoleListBox: true,
	ui.RolePopup:   true,
	ui.RoleTooltip: true,
}

// auditDialogOverflow reports visible text rows that share a dialog's
// vertical span but cross the card's left or right edge. Vertical bounds
// outside the card are not flagged on their own: a Scroll inside the dialog
// holds text above and below the fold, and a Scroll clips its children to
// its own box inside the card.
func auditDialogOverflow(rows []ui.AccessInfo) []Issue {
	var dialogs, popups []ui.Rect
	for _, row := range rows {
		if !visible(row) {
			continue
		}
		if row.Role == ui.RoleDialog || row.Role == ui.RoleAlertDialog {
			dialogs = append(dialogs, row.Bounds)
		} else if popupContainerRoles[row.Role] {
			popups = append(popups, row.Bounds)
		}
	}
	if len(dialogs) == 0 {
		return nil
	}
	var issues []Issue
	for _, row := range rows {
		if row.Role != ui.RoleText || !visible(row) {
			continue
		}
		b := row.Bounds
		inPopup := false
		for _, p := range popups {
			if contains(p, b) {
				inPopup = true
				break
			}
		}
		if inPopup {
			continue
		}
		overflows := false
		for _, d := range dialogs {
			verticalOverlap := b.Y < d.Y+d.H && b.Y+b.H > d.Y
			horizontalEscape := b.X < d.X-0.5 || b.X+b.W > d.X+d.W+0.5
			if verticalOverlap && horizontalEscape && !contains(d, b) {
				overflows = true
				break
			}
		}
		if overflows {
			issues = append(issues, Issue{
				Rule:   RuleDialogOverflow,
				Target: target(row),
				Detail: fmt.Sprintf("the text %q spans x %.0f..%.0f across an open dialog's horizontal edge", row.Name, b.X, b.X+b.W),
				Bounds: b,
			})
		}
	}
	return issues
}

// Waiver forgives one issue of one rule on one target inside one fixture,
// and carries the reason it may exist. The ratchet files may only shrink:
// a waiver that matches nothing fails the fixture table that owns it.
type Waiver struct {
	Fixture string `json:"fixture"` // the fixture's name, or "*" for every fixture
	Rule    string `json:"rule"`
	Target  string `json:"target"`
	Reason  string `json:"reason"`
}

// LoadWaivers reads a ratchet file. A missing file forgives nothing;
// malformed JSON fails the test.
func LoadWaivers(tb testing.TB, path string) []Waiver {
	tb.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		tb.Fatalf("read the audit waivers: %v", err)
	}
	var waivers []Waiver
	if err := json.Unmarshal(data, &waivers); err != nil {
		tb.Fatalf("parse the audit waivers %s: %v", path, err)
	}
	return waivers
}

// UsedWaiverKey is the mark a waived issue leaves in the fixture table's
// used set.
func UsedWaiverKey(opts Options, i Issue) string {
	return waiverKey(Waiver{Fixture: opts.Fixture, Rule: i.Rule, Target: i.Target})
}

// ReportUnusedWaivers fails tb for every waiver that matched no issue in
// the run, so the ratchet may only shrink.
func ReportUnusedWaivers(tb testing.TB, waivers []Waiver, used map[string]bool, what string) {
	tb.Helper()
	for _, w := range waivers {
		if !used[waiverKey(w)] {
			tb.Errorf("%s: stale audit waiver (%s on %s for %q): %s; delete it", what, w.Rule, w.Fixture, w.Target, w.Reason)
		}
	}
}

// matchWaiver reports whether a waiver in the options covers the issue:
// same rule and target, in the issue's fixture or in every fixture.
func matchWaiver(opts Options, i Issue) bool {
	for _, w := range opts.Waivers {
		if (w.Fixture == "*" || w.Fixture == opts.Fixture) && w.Rule == i.Rule && w.Target == i.Target {
			return true
		}
	}
	return false
}

func waiverKey(w Waiver) string {
	return w.Fixture + "\x00" + w.Rule + "\x00" + w.Target
}

// target is the identity a waiver names: the accessible name where there is
// one, the role and position where there is not.
func target(row ui.AccessInfo) string {
	if row.Name != "" {
		return row.Name
	}
	return fmt.Sprintf("%s at %.0f,%.0f", roleName(row.Role), row.Bounds.X, row.Bounds.Y)
}

func roleName(r ui.Role) string {
	if name, ok := roleNames[r]; ok {
		return name
	}
	return fmt.Sprintf("role(%d)", uint8(r))
}

func visible(row ui.AccessInfo) bool {
	return !row.Offscreen && row.Bounds.W > 0 && row.Bounds.H > 0
}

// intersect reports whether two boxes share area.
func intersect(a, b ui.Rect) bool {
	return a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H
}

// contains reports whether a fully covers b, half a DIP of slack for the
// rounding in rendered bounds.
func contains(a, b ui.Rect) bool {
	return b.X >= a.X-0.5 && b.Y >= a.Y-0.5 &&
		b.X+b.W <= a.X+a.W+0.5 && b.Y+b.H <= a.Y+a.H+0.5
}

// clip is the shared area of two overlapping boxes.
func clip(a, b ui.Rect) ui.Rect {
	x1, y1 := max(a.X, b.X), max(a.Y, b.Y)
	x2 := min(a.X+a.W, b.X+b.W)
	y2 := min(a.Y+a.H, b.Y+b.H)
	return ui.Rect{X: x1, Y: y1, W: max(0, x2-x1), H: max(0, y2-y1)}
}

func joinBoxes(boxes []string) string {
	out := ""
	for i, b := range boxes {
		if i > 0 {
			out += ", "
		}
		out += b
	}
	return out
}
