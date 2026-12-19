package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// The MCP page's geometry, against the shared settings constants: the
// toolbar's search ends at the content column's trailing edge, the rows'
// name sits one icon and one gap inside the list row's inset, the switch's
// trailing edge is one row inset inside the content column, and the
// pending row's detail lines align with its name.

// TestSettingsMCPLayoutFollowsTheSharedInsets proves the page's numbers at
// the review widths. The anchors come from the pending project row, whose
// plain row keeps its texts accessible; an editable row's texts fold into
// its button.
func TestSettingsMCPLayoutFollowsTheSharedInsets(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openMCPSettings(t, h)
	for _, width := range []int{840, 960} {
		tt.SetSize(width, 1000)
		tt.Frame()

		label := layoutRect(t, tt, ui.RoleText, "MCP")
		search := layoutRect(t, tt, ui.RoleSearch, "Search MCP servers…")
		listTitle := layoutRect(t, tt, ui.RoleText, "Installed")
		newServer := layoutRect(t, tt, ui.RoleButton, "New")
		name := layoutRect(t, tt, ui.RoleText, "context7")
		pending := layoutRect(t, tt, ui.RoleText, "Needs approval")
		switchRect, ok := tt.AccessByRole(ui.RoleSwitch, "Enable context7")
		if !ok {
			t.Fatalf("the context7 switch is missing")
		}

		// The toolbar and the group header share the content column: the
		// search and the create action end at its trailing edge, and the
		// toolbar's label and the list title start at its leading edge.
		requireNear(t, "the search's trailing edge at the content column",
			(search.X+search.W)-(newServer.X+newServer.W), 0)
		requireNear(t, "the toolbar label's leading edge at the content column",
			label.X-listTitle.X, 0)

		// The row's name sits the list row's inset, then the icon block and
		// its gap, inside the card.
		requireNear(t, "the row text's inset", name.X-label.X,
			clientui.SettingsRowInsetX+36+12)

		// The switch ends one row inset inside the content column.
		requireNear(t, "the switch's trailing inset",
			(newServer.X+newServer.W)-(switchRect.Bounds.X+switchRect.Bounds.W),
			clientui.SettingsRowInsetX)

		// The pending row's detail lines align with the name.
		requireNear(t, "the pending lines' alignment with the name",
			pending.X-name.X, 0)
	}
}

// TestSettingsMCPLayoutHoldsAtTwoTimesText proves the page reads at 200%
// text: the toolbar and the rows stay inside the window.
func TestSettingsMCPLayoutHoldsAtTwoTimesText(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openMCPSettings(t, h)
	tt.SetSize(840, 1000)
	tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	tt.Frame()
	for _, label := range []string{"New", "context7", "Enable"} {
		role := ui.RoleText
		if label != "context7" {
			role = ui.RoleButton
		}
		rect := layoutRect(t, tt, role, label)
		if rect.X < 0 || rect.X+rect.W > 840 || rect.Y < 0 {
			t.Errorf("the %q control left the window at 200%% text: %+v", label, rect)
		}
	}
}

// TestSettingsMCPFormViewRidesTheTopBarBreadcrumb proves the form view is
// the second-level page: its breadcrumb lives in the panel's 48-DIP top
// band, the section's own heading disappears behind it, and the title row
// sits below the band.
func TestSettingsMCPFormViewRidesTheTopBarBreadcrumb(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openMCPSettings(t, h)
	if err := tt.Click("Edit filesystem"); err != nil {
		t.Fatalf("the filesystem row is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("Edit MCP server") }, "the edit view")

	crumb, ok := tt.AccessByRole(ui.RoleButton, "MCP servers")
	if !ok {
		t.Fatalf("the section crumb is missing: %q", tt.Texts())
	}
	if crumb.Bounds.Y < clientui.SettingsPanelInset ||
		crumb.Bounds.Y+crumb.Bounds.H > clientui.SettingsPanelInset+clientui.SettingsSectionBarHeight {
		t.Errorf("the breadcrumb left the top band: %+v", crumb.Bounds)
	}
	if _, exists := tt.AccessByRole(ui.RoleHeading, "MCP servers"); exists {
		t.Errorf("the section heading shows behind the breadcrumb")
	}
	title := layoutRect(t, tt, ui.RoleHeading, "Edit MCP server")
	if title.Y < clientui.SettingsPanelInset+clientui.SettingsSectionBarHeight {
		t.Errorf("the form title sits in the top band: %+v", title)
	}
}

// TestSettingsMCPFormFieldsSpanTheCard proves the reference's field widths:
// the command input runs to the card's inner trailing edge while the name
// and timeout stay at 192, the scope pair reads on one line, and the
// expanded disclosure rides its textarea eight below the toggle.
func TestSettingsMCPFormFieldsSpanTheCard(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openMCPSettings(t, h)
	if err := tt.Click("New"); err != nil {
		t.Fatalf("New is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("New MCP server") }, "the create view")
	tt.SetSize(840, 1000)
	tt.Frame()

	// The mode capsule's trailing segment ends at the content column's edge
	// (the capsule pads it 2), so it anchors the card's trailing edge.
	formBtn := layoutRect(t, tt, ui.RoleButton, "JSON")
	name := layoutRect(t, tt, ui.RoleTextField, "Name")
	command := layoutRect(t, tt, ui.RoleTextField, "Command")
	timeout := layoutRect(t, tt, ui.RoleTextField, "Timeout (ms)")
	scope := layoutRect(t, tt, ui.RoleText, "Scope")
	scopeValue := layoutRect(t, tt, ui.RoleText, "Global")

	// The content column's trailing edge is the mode switch's, since the
	// title row fills the column.
	contentRight := formBtn.X + formBtn.W
	requireNear(t, "the name field's 192 width", name.W, 192)
	requireNear(t, "the timeout field's 192 width", timeout.W, 192)
	requireNear(t, "the command field's trailing edge at the card's inner edge",
		contentRight-(command.X+command.W), clientui.Hairline+16-2)

	// The scope label and its fixed value share one baseline.
	requireNear(t, "the scope pair's centerline",
		(scope.Y+scope.H/2)-(scopeValue.Y+scopeValue.H/2), 0)

	// The disclosure: expanding shows the textarea eight below the toggle,
	// and the textarea runs to the card's inner edge like the command.
	toggle := layoutRect(t, tt, ui.RoleButton, "Environment variables (optional)")
	if err := tt.Click("Environment variables (optional)"); err != nil {
		t.Fatalf("the disclosure toggle is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		_, ok := tt.AccessByRole(ui.RoleTextField, "Environment variables (optional)")
		return ok
	}, "the disclosure's textarea")
	envArea, ok := tt.AccessByRole(ui.RoleTextField, "Environment variables (optional)")
	if !ok {
		t.Fatalf("the env textarea is missing")
	}
	requireNear(t, "the textarea's gap under the toggle",
		envArea.Bounds.Y-(toggle.Y+toggle.H), 8)
	requireNear(t, "the textarea's trailing edge at the card's inner edge",
		contentRight-(envArea.Bounds.X+envArea.Bounds.W), clientui.Hairline+16-2)
}
