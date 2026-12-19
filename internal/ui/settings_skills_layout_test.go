package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// The Skills page's geometry, against the traceability table's numbers: the
// scope select and the count share the header row, the installed header
// carries the actions on one line, the row's glyph seat is the 36-DIP circle
// before the name, and the detail dialog is the reference's 576-DIP body.

// TestSkillsSettingsLayoutFollowsTheReference proves the page's numbers:
// the scope select and the count share the header row's center line, the
// installed header carries the actions on its center line with the create
// action at the content column's trailing edge, and the row's name sits the
// avatar seat and gap inside the list card's inset.
func TestSkillsSettingsLayoutFollowsTheReference(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openSkillsSettings(t, h)
	for _, width := range []int{840, 960} {
		tt.SetSize(width, 1000)
		tt.Frame()

		// The scope select and the count share the header row's center line.
		count := layoutRect(t, tt, ui.RoleText, "4 skills")
		selectRect := layoutRect(t, tt, ui.RoleMenuButton, "User")
		requireNear(t, "the header row's shared center line",
			count.Y+count.H/2, selectRect.Y+selectRect.H/2)

		// The installed header carries the count and the actions on one
		// center line; the create action ends at the content column's
		// trailing edge and the refresh trigger sits 8 before it.
		title := layoutRect(t, tt, ui.RoleText, "Installed")
		create := layoutRect(t, tt, ui.RoleButton, "New skill")
		refresh := layoutRect(t, tt, ui.RoleButton, "Refresh")
		requireNear(t, "the installed header's shared center line",
			title.Y+title.H/2, create.Y+create.H/2)
		requireNear(t, "the refresh trigger's 28-DIP square",
			refresh.W+refresh.H, 2*clientui.IconControlSize)
		requireNear(t, "the refresh and create actions' gap",
			create.X-(refresh.X+refresh.W), clientui.Space8)

		// The name sits the 36-DIP seat and the 12-DIP gap inside the list
		// row's inset, against the title that starts at the column's edge.
		// The row's click region carries the name, so the button's left edge
		// is the name's.
		name := layoutRect(t, tt, ui.RoleButton, "Skill release-notes details")
		requireNear(t, "the row name's seat offset",
			name.X-title.X, clientui.SettingsRowInsetX+36+12)

		// The switch and the delete action trail the row, 8 apart, and the
		// delete action's trailing edge is one list-row inset inside the
		// content column's.
		switchRect, ok := tt.AccessByRole(ui.RoleSwitch, "Enable skill")
		if !ok {
			t.Fatalf("the release-notes switch is missing")
		}
		deleteAction := layoutRect(t, tt, ui.RoleButton, "Delete")
		requireNear(t, "the switch and delete action's gap",
			deleteAction.X-(switchRect.Bounds.X+switchRect.Bounds.W), clientui.Space8)
		requireNear(t, "the row actions' trailing inset",
			(create.X+create.W)-(deleteAction.X+deleteAction.W), clientui.SettingsRowInsetX)
	}
}

// TestSkillsDetailDialogCarriesItsWidth proves the detail dialog's numbers:
// the frame is the reference's 576-DIP body centered in the window, the
// scope and status labels share the grid's center line, and the body's left
// inset composes the modal's and the frame's paddings.
func TestSkillsDetailDialogCarriesItsWidth(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openSkillsSettings(t, h)
	if err := tt.Click("release-notes"); err != nil {
		t.Fatalf("the row's name is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return tt.HasText("Skill release-notes details")
	}, "the detail dialog")
	overlaySettle(tt)

	// The dialog's bounds are the frame's: the 576-DIP body the reference's
	// max-w-xl dialog carries, centered in the window.
	dialog := layoutRect(t, tt, ui.RoleDialog, "Skill release-notes details")
	requireNear(t, "the detail dialog's 576-DIP body", dialog.W, 576)
	requireNear(t, "the detail dialog's centering", dialog.X, (840-576)/2)

	scope := layoutRect(t, tt, ui.RoleText, "Scope")
	status := layoutRect(t, tt, ui.RoleText, "Status")
	requireNear(t, "the detail grid's shared center line",
		scope.Y+scope.H/2, status.Y+status.H/2)

	// The two columns split the body evenly around the 24-DIP gap; the
	// column span composes the body's and the modal frame's insets.
	description := layoutRect(t, tt, ui.RoleText, "Description")
	requireNear(t, "the detail body's left inset", description.X-dialog.X, 44)
	requireNear(t, "the detail grid's column span", status.X-scope.X, 276)
}

// TestSkillsDiagnosticsBannerCarriesItsOpening proves the banner's opening
// distance: the expanded list's first finding starts the summary row's
// height and the list's 8-DIP inset below it, as the reference's collapsible
// does.
func TestSkillsDiagnosticsBannerCarriesItsOpening(t *testing.T) {
	h := newDesktopHarness(t)
	body := `{"items":[{"id":"claude-skill","name":"claude-skill","description":"From Claude",
		"scope":"global","source":"compat","enabled":true}],
		"diagnostics":[{"severity":"error","code":"config_skill_unavailable",
		"path":"skills.remote","source":"/x","message":"skill definition could not be read"}]}`
	tt := openSkillsSettingsWith(t, h, body, "From Claude")
	tt.SetSize(960, 1000)
	if err := tt.Click("1 errors, 0 warnings loading this workspace's skills"); err != nil {
		t.Fatalf("the banner is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return tt.HasText("skill definition could not be read")
	}, "the expanded findings")

	// The toggle's children fold into its own accessible node, so the
	// header measures as the button. The list opens the button's bottom by
	// its 1-DIP border and 8-DIP inset, plus the button's hit inset; the
	// band pins that inset against a lost padding or a runaway, without
	// pinning platform font metrics.
	toggle := layoutRect(t, tt, ui.RoleButton,
		"1 errors, 0 warnings loading this workspace's skills")
	severity := layoutRect(t, tt, ui.RoleText, "ERROR")
	opening := severity.Y - (toggle.Y + toggle.H)
	if opening < 9 || opening > 14 {
		t.Errorf("the banner's opening distance = %.1f, want the 1-DIP border and 8-DIP inset band", opening)
	}
}

// TestSkillsSettingsLayoutHoldsAtTwoTimesText proves the page reads at 200%
// text: the header and the rows stay inside the window.
func TestSkillsSettingsLayoutHoldsAtTwoTimesText(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openSkillsSettings(t, h)
	tt.SetSize(840, 1000)
	tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	tt.Frame()
	// The rows' inner texts register under their click region's label, so
	// the check reads the button.
	for _, label := range []string{"New skill", "Refresh", "Delete",
		"Skill archived details"} {
		rect := layoutRect(t, tt, ui.RoleButton, label)
		if rect.X < 0 || rect.X+rect.W > 840 || rect.Y < 0 {
			t.Errorf("the %q control left the window at 200%% text: %+v", label, rect)
		}
	}
}
