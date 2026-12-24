package audit_test

import (
	"fmt"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/audit"
)

// The auditor must fail a broken frame and pass a sound one, by rule, with
// the target a waiver can name. The synthetic cases pin each rule's
// boundary against hand-written rows; the real-render cases prove the same
// rules hold against MyGo's actual layout engine, where the rows come from
// a build instead of a table.

// accessRow is a hand-written accessibility row for the synthetic cases.
func accessRow(role ui.Role, name string, x, y, w, h float32, offscreen bool) ui.AccessInfo {
	return ui.AccessInfo{
		Role:      role,
		Name:      name,
		Bounds:    ui.Rect{X: x, Y: y, W: w, H: h},
		Offscreen: offscreen,
	}
}

// issueSet reduces issues to "rule/target" pairs, waived ones marked.
func issueSet(issues []audit.Issue) []string {
	out := make([]string, 0, len(issues))
	for _, i := range issues {
		mark := ""
		if i.Waived {
			mark = " (waived)"
		}
		out = append(out, fmt.Sprintf("%s/%s%s", i.Rule, i.Target, mark))
	}
	return out
}

// expectIssues fails when the audit's surviving (unwaived) issues are not
// exactly the wanted "rule/target" pairs, so each case pins its rule and
// proves it does not spill into the others.
func expectIssues(t *testing.T, got []audit.Issue, want ...string) {
	t.Helper()
	var survived []string
	for _, i := range got {
		if !i.Waived {
			survived = append(survived, fmt.Sprintf("%s/%s", i.Rule, i.Target))
		}
	}
	if fmt.Sprint(survived) != fmt.Sprint(want) {
		t.Fatalf("audit issues = %v, want %v", issueSet(got), want)
	}
}

// TestAuditRulesFireOnTheirOwnViolations walks every rule's boundary: each
// case builds rows that violate exactly one invariant and the audit must
// return exactly that violation, with the target a waiver would name.
func TestAuditRulesFireOnTheirOwnViolations(t *testing.T) {
	t.Parallel()
	button := func(name string, x, y, w, h float32) ui.AccessInfo {
		return accessRow(ui.RoleButton, name, x, y, w, h, false)
	}
	cases := []struct {
		what string
		rows []ui.AccessInfo
		want []string
	}{
		{
			what: "a sound control violates nothing",
			rows: []ui.AccessInfo{button("Alpha", 0, 0, 120, 30)},
		},
		{
			what: "a control under the hit side fires hit-region only",
			rows: []ui.AccessInfo{button("Tiny", 0, 0, 120, 10)},
			want: []string{"hit-region/Tiny"},
		},
		{
			what: "a control with no visible area fires zero-area only",
			rows: []ui.AccessInfo{button("Ghost", 0, 0, 0, 30)},
			want: []string{"zero-area/Ghost"},
		},
		{
			what: "an offscreen row is nobody's violation",
			rows: []ui.AccessInfo{accessRow(ui.RoleButton, "Ghost", 0, 0, 0, 0, true)},
		},
		{
			what: "an unnamed control fires unnamed only",
			rows: []ui.AccessInfo{button("", 0, 0, 120, 30)},
			want: []string{"unnamed/button at 0,0"},
		},
		{
			what: "two controls sharing a name fire duplicate once",
			rows: []ui.AccessInfo{button("Rename", 0, 0, 120, 30), button("Rename", 0, 40, 120, 30)},
			want: []string{"duplicate/Rename"},
		},
		{
			what: "two controls partially overlapping fire overlap once",
			rows: []ui.AccessInfo{button("Alpha", 0, 0, 120, 30), button("Beta", 100, 20, 120, 30)},
			want: []string{"overlap/Alpha × Beta"},
		},
		{
			what: "a control contained in another violates nothing",
			rows: []ui.AccessInfo{button("Card", 0, 0, 200, 60), accessRow(ui.RoleCheckBox, "Pick", 8, 8, 24, 24, false)},
		},
		{
			what: "a control outside the window fires out-of-window only",
			rows: []ui.AccessInfo{button("Stray", -6, 0, 120, 30)},
			want: []string{"out-of-window/Stray"},
		},
		{
			what: "a control outside an open dialog fires modal-leak only",
			rows: []ui.AccessInfo{
				accessRow(ui.RoleDialog, "Sheet", 0, 0, 400, 250, false),
				button("Inside", 10, 10, 120, 30),
				button("Behind", 10, 270, 120, 30),
			},
			want: []string{"modal-leak/Behind"},
		},
		{
			what: "a control inside an open dialog violates nothing",
			rows: []ui.AccessInfo{
				accessRow(ui.RoleDialog, "Sheet", 0, 0, 400, 300, false),
				button("Inside", 10, 10, 120, 30),
			},
		},
		{
			what: "text crossing a dialog's right edge fires dialog-overflow, not modal-leak",
			rows: []ui.AccessInfo{
				accessRow(ui.RoleDialog, "Sheet", 100, 50, 400, 300, false),
				accessRow(ui.RoleText, "Hint that runs wide", 128, 120, 400, 20, false),
			},
			want: []string{"dialog-overflow/Hint that runs wide"},
		},
		{
			what: "text inside a dialog violates nothing",
			rows: []ui.AccessInfo{
				accessRow(ui.RoleDialog, "Sheet", 100, 50, 400, 300, false),
				accessRow(ui.RoleText, "Fits", 120, 120, 360, 20, false),
			},
		},
		{
			what: "text scrolled outside the dialog's vertical span is not a side overflow",
			rows: []ui.AccessInfo{
				accessRow(ui.RoleDialog, "Sheet", 100, 50, 400, 300, false),
				accessRow(ui.RoleText, "Above the fold", 20, 10, 500, 20, false),
			},
		},
		{
			what: "text of a menu opened above a dialog may reach outside it",
			rows: []ui.AccessInfo{
				accessRow(ui.RoleDialog, "Sheet", 100, 50, 400, 300, false),
				accessRow(ui.RoleMenu, "Actions", 480, 120, 180, 80, false),
				accessRow(ui.RoleText, "Option label", 490, 130, 160, 20, false),
			},
		},
		{
			what: "a control crossing a dialog edge fires modal-leak only, never both",
			rows: []ui.AccessInfo{
				accessRow(ui.RoleDialog, "Sheet", 20, 10, 340, 200, false),
				accessRow(ui.RoleTextField, "Relay URL", 40, 60, 340, 29, false),
			},
			want: []string{"modal-leak/Relay URL"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.what, func(t *testing.T) {
			t.Parallel()
			got := audit.Audit(tc.rows, audit.Options{Fixture: "synthetic", WindowW: 400, WindowH: 300, MinHitSide: 24})
			expectIssues(t, got, tc.want...)
		})
	}
}

// TestAuditWaiversForgiveOnlyTheirTarget pins the waiver match: same
// fixture and target forgives, another fixture or another target does not,
// and the used key the fixture table marks is the waiver's own identity.
func TestAuditWaiversForgiveOnlyTheirTarget(t *testing.T) {
	t.Parallel()
	rows := []ui.AccessInfo{accessRow(ui.RoleButton, "Tiny", 0, 0, 120, 10, false)}
	opts := audit.Options{
		Fixture:    "synthetic",
		MinHitSide: 24,
		Waivers: []audit.Waiver{
			{Fixture: "other", Rule: audit.RuleHitRegion, Target: "Tiny", Reason: "not this fixture"},
			{Fixture: "*", Rule: audit.RuleHitRegion, Target: "Other", Reason: "not this target"},
			{Fixture: "synthetic", Rule: audit.RuleHitRegion, Target: "Tiny", Reason: "by design"},
		},
	}
	got := audit.Audit(rows, opts)
	expectIssues(t, got) // the third waiver forgives the only issue
	if len(got) != 1 || !got[0].Waived {
		t.Fatalf("the waived issue must survive in the list, marked: %v", issueSet(got))
	}
	key := audit.UsedWaiverKey(opts, got[0])
	wantKey := "synthetic\x00hit-region\x00Tiny"
	if key != wantKey {
		t.Fatalf("used waiver key = %q, want %q", key, wantKey)
	}
}

// TestAuditRunsFailThroughTestingTB proves Run reports each surviving
// issue through testing.TB and stays silent when the frame is sound and
// settled, so a fixture table cannot miss a violation.
func TestAuditRunsFailThroughTestingTB(t *testing.T) {
	t.Parallel()
	tt := ui.NewTester(func(c *ui.Context) {
		column := ui.Column(c).Gap(8).Padding(16)
		column.Children(func() {
			ui.Button(c, "Alpha")
			shrink := ui.Button(c, "Shrink")
			shrink.Height(18)
		})
	}, 400, 300)
	tt.Frame()

	rec := &recordingTB{}
	issues := audit.Run(rec, tt, audit.Options{Fixture: "real", WindowW: 400, WindowH: 300, MinHitSide: 24})
	if !rec.failed {
		t.Fatalf("Run must report the undersized Shrink through testing.TB: %v", issueSet(issues))
	}
	if len(issues) != 1 || issues[0].Rule != audit.RuleHitRegion || issues[0].Target != "Shrink" {
		t.Fatalf("Run surfaced %v, want exactly hit-region/Shrink", issueSet(issues))
	}

	// The same view, fixed: no report, and the settled frame audits clean.
	tt2 := ui.NewTester(func(c *ui.Context) {
		column := ui.Column(c).Gap(8).Padding(16)
		column.Children(func() {
			ui.Button(c, "Alpha")
			ui.Button(c, "Shrink")
		})
	}, 400, 300)
	tt2.Frame()
	rec2 := &recordingTB{}
	if issues := audit.Run(rec2, tt2, audit.Options{Fixture: "real", WindowW: 400, WindowH: 300, MinHitSide: 24}); len(issues) != 0 {
		t.Fatalf("the sound view must audit clean, got %v", issueSet(issues))
	}
	if rec2.failed {
		t.Fatalf("Run reported issues on a sound view: %v", rec2.errors)
	}
}

// TestAuditDuplicateNamesComeFromRealBuilds pins the duplicate rule against
// MyGo's real accessibility tree: two same-labelled buttons in one build
// must surface as one duplicate issue, and renaming one clears it.
func TestAuditDuplicateNamesComeFromRealBuilds(t *testing.T) {
	t.Parallel()
	build := func(second string) *ui.Tester {
		return ui.NewTester(func(c *ui.Context) {
			column := ui.Column(c).Gap(8).Padding(16)
			column.Children(func() {
				ui.Button(c, "Rename")
				ui.Button(c, second)
			})
		}, 400, 300)
	}
	broken := build("Rename")
	broken.Frame()
	got := audit.Audit(broken.AccessAll(), audit.Options{Fixture: "real", MinHitSide: 24})
	expectIssues(t, got, "duplicate/Rename")

	fixed := build("Delete")
	fixed.Frame()
	if got := audit.Audit(fixed.AccessAll(), audit.Options{Fixture: "real", MinHitSide: 24}); len(got) != 0 {
		t.Fatalf("distinct names must audit clean, got %v", issueSet(got))
	}
}

// TestModalDialogContainmentFromRealBuilds renders an open clientui.Modal
// with an inner fixed-width column that repeats the panel's outer width
// (the Relay URL defect: the inner column forgot the panel's 20-DIP side
// padding and painted inputs past the card). The audit must flag the
// escaping text field and the overflowing text on that render, report no
// background modal-leak noise (MyGo pruned the page), and pass the fixed
// FillWidth layout of the same dialog cleanly.
func TestModalDialogContainmentFromRealBuilds(t *testing.T) {
	t.Parallel()
	build := func(innerFixed bool) *ui.Tester {
		open := true
		tt := ui.NewTesterWith(func(c *ui.Context) {
			ui.Button(c, "Behind").Label("Behind")
			panel, _ := clientui.Modal(c, "relay-probe", &open, func() {
				inner := ui.Column(c)
				if innerFixed {
					inner.Width(480).Padding(8).Gap(12).Children(func() {
						ui.Text(c, "A relay hint sentence long enough to wrap inside the dialog frame").
							FontSize(14).TextColor(c.Theme().TextMuted).LineHeight(24.0 / 14.0)
						ui.TextInput(c, new(string)).Label("Relay URL").Placeholder("wss://relay.example.com").FillWidth()
					})
					return
				}
				ui.Column(c).FillWidth().Gap(12).Children(func() {
					ui.Text(c, "A relay hint sentence long enough to wrap inside the dialog frame").
						FontSize(14).TextColor(c.Theme().TextMuted).LineHeight(24.0 / 14.0)
					ui.TextInput(c, new(string)).Label("Relay URL").Placeholder("wss://relay.example.com").FillWidth()
				})
			})
			panel.Width(480).Label("Set the relay URL")
		}, 1280, 820, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
		tt.Frame()
		return tt
	}

	broken := build(true)
	issues := audit.Audit(broken.AccessAll(), audit.Options{Fixture: "modal", WindowW: 1280, WindowH: 820, MinHitSide: 24})
	byRuleTarget := map[string]bool{}
	for _, i := range issues {
		byRuleTarget[i.Rule+"/"+i.Target] = true
	}
	if !byRuleTarget["modal-leak/Relay URL"] {
		t.Fatalf("a text field sticking 12 DIP past the dialog must be caught, got %v", issueSet(issues))
	}
	sawTextOverflow := false
	for _, i := range issues {
		if i.Rule == audit.RuleDialogOverflow {
			sawTextOverflow = true
		}
	}
	if !sawTextOverflow {
		t.Fatalf("text painting past the dialog card's right edge must fire dialog-overflow, got %v", issueSet(issues))
	}
	if byRuleTarget["modal-leak/Behind"] {
		t.Fatalf("an open Modal must prune background controls out of AccessAll, got %v", issueSet(issues))
	}

	fixed := build(false)
	if issues := audit.Audit(fixed.AccessAll(), audit.Options{Fixture: "modal", WindowW: 1280, WindowH: 820, MinHitSide: 24}); len(issues) != 0 {
		t.Fatalf("the FillWidth dialog must audit clean, got %v", issueSet(issues))
	}
}

// recordingTB is a testing.TB that records Run's reports instead of failing
// the test, so the failure path is provable without a subtest.
type recordingTB struct {
	testing.TB
	errors []string
	failed bool
}

func (r *recordingTB) Helper() {}

func (r *recordingTB) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
	r.failed = true
}
