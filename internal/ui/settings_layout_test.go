package ui

import (
	"math"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// The provider settings page's geometry is measured against the ZCode
// reference: the settings navigation 268 with 8-DIP rows, the provider
// navigation 224 with an 8-DIP inset and 8-DIP row gaps, detail inset 24 on
// every edge inside the framed panel, label-to-control 4, and fields 12
// apart. These tests make a margin regression fail before the page reaches
// a screenshot review.

const providerLayoutWindowWidth = 840

// providerLayoutHarness opens the Providers page on a configured provider.
func providerLayoutHarness(t *testing.T) (*desktopHarness, *ui.Tester) {
	t.Helper()
	h := newDesktopHarness(t)
	fake := h.fake
	revision := "cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	fake.setRoute("GET", "/api/v1/providers", 200, `{"providers":[
		{"id":"gateway","name":"Gateway","protocol":"openai-chat","baseURL":"https://api.example.test/v1",
		 "available":true,"source":"configured","auth":{"type":"store","configured":true,"source":"store"}},
		{"id":"openai","name":"OpenAI","protocol":"openai-chat","baseURL":"https://api.example.test/v1",
		 "available":true,"source":"configured","auth":{"type":"store","configured":true,"source":"store"}}]}`)
	fake.setRoute("GET", "/api/v1/providers/gateway", 200, `{"id":"gateway","revision":"`+revision+`",
		"source":"configured","provider":{"name":"Gateway","protocol":"openai-chat",
		"baseURL":"https://api.example.test/v1","auth":{"type":"store"},"disabled":false}}`)
	fake.setRoute("GET", "/api/v1/providers/gateway/models", 200, `{"providerID":"gateway","revision":"`+revision+`","models":[
		{"id":"claude-sonnet-4-5","name":"Claude Sonnet 4.5","source":"catalog","configured":false,
		 "available":true,"context":200000,"maxOutput":64000,"tools":true,"input":["text","image"],
		 "reasoning":true,"variants":[{"id":"low"},{"id":"high"}]}],"diagnostics":[]}`)
	fake.setRoute("GET", "/api/v1/config", 200,
		`{"revision":"`+revision+`","scope":"global","sources":[],"diagnostics":[],"values":{},"updated":1}`)
	fake.setRoute("GET", "/api/v1/models/recommendation", 200,
		`{"matched":true,"match":"catalog","sourceProviderID":"anthropic","sourceModelID":"claude-sonnet-4-5",
		 "name":"Claude Sonnet 4.5","context":200000,"maxOutput":64000,"tools":true,
		 "input":["text","image"],"reasoning":true,
		 "variants":[{"id":"low","settings":{"reasoningEffort":"low"}},
		             {"id":"high","settings":{"reasoningEffort":"high"}}]}`)
	fake.setRoute("GET", "/api/v1/providers/gateway/models/remote", 200,
		`{"models":[{"id":"claude-sonnet-4-5","name":"Claude Sonnet 4.5"},{"id":"gpt-5"}]}`)
	tt := settingsTester(t, h)
	tt.Frame()
	if err := tt.Click("Providers & Models"); err != nil {
		t.Fatalf("open the Providers page: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Add model") && textsContain(tt.Texts(), "Base URL")
	}, "the provider detail")
	tt.Frame()
	return h, tt
}

// layoutRect finds one accessible element and fails when it is absent.
func layoutRect(t *testing.T, tt *ui.Tester, role ui.Role, name string) ui.Rect {
	t.Helper()
	info, ok := tt.AccessByRole(role, name)
	if !ok {
		t.Fatalf("the %q %v is missing from the last frame", name, role)
	}
	return info.Bounds
}

// requireNear fails when a measured edge misses the spec by more than half a
// DIP.
func requireNear(t *testing.T, what string, got, want float32) {
	t.Helper()
	if math.Abs(float64(got-want)) > 0.5 {
		t.Errorf("%s: got %.1f, want %.1f (spec %.1f)", what, got, want, want)
	}
}

// requireGap fails when the space between two stacked boxes misses the spec.
func requireGap(t *testing.T, what string, above ui.Rect, below ui.Rect, want float32) {
	t.Helper()
	requireNear(t, what, below.Y-(above.Y+above.H), want)
}

// The split, the list, the detail inset, and the footer follow the measured
// metrics at the window's default and a wider size.
func TestSettingsProviderLayoutFollowsMeasuredSpec(t *testing.T) {
	_, tt := providerLayoutHarness(t)
	for _, width := range []int{providerLayoutWindowWidth, 960} {
		tt.SetSize(width, 1000)
		tt.Frame()
		windowWidth := float32(width)
		// The panel starts at the nav's edge, its own border the first DIP
		// inside; the pane's pr-1 pb-1 and the detail's 24 inset own the
		// content edges.
		panelLeft := clientui.SettingsNavWidth + clientui.Hairline
		panelRight := windowWidth - clientui.SettingsPanelInset - clientui.Hairline
		navLeft := panelLeft + clientui.ProviderNavInset
		rowWidth := clientui.ProviderNavWidth - 2*clientui.ProviderNavInset - clientui.ScrollbarGutter
		detailLeft := panelLeft + clientui.ProviderNavWidth + clientui.Hairline + clientui.ProviderDetailInset
		detailRight := panelRight - clientui.ProviderDetailInset

		// The settings navigation keeps the reference's rows at the nav's
		// 8-DIP gutter, 252 wide.
		navTab := layoutRect(t, tt, ui.RoleTab, "General")
		requireNear(t, "settings navigation left", navTab.X, clientui.Space8)
		requireNear(t, "settings navigation width", navTab.W,
			clientui.SettingsNavWidth-2*clientui.Space8)
		add := layoutRect(t, tt, ui.RoleButton, "Add provider")
		requireNear(t, "add-provider right", add.X+add.W, panelRight-clientui.Space8)
		requireNear(t, "add-provider size", add.W, clientui.IconControlSize)
		requireNear(t, "add-provider height", add.H, clientui.IconControlSize)

		// The provider navigation is 224 wide with an 8-DIP inset and 8-DIP
		// row gaps, so row targets keep the documented 8-DIP separation.
		gateway := layoutRect(t, tt, ui.RoleButton, "Gateway Available")
		openai := layoutRect(t, tt, ui.RoleButton, "OpenAI Available")
		requireNear(t, "provider row left", gateway.X, navLeft)
		requireNear(t, "provider row width", gateway.W, rowWidth)
		requireNear(t, "provider row height", gateway.H, clientui.ControlHeight)
		requireGap(t, "provider row gap", gateway, openai, clientui.ProviderNavRowGap)

		// The search is one box across the list: it starts at the same
		// 8-DIP row inset, keeps the rows' right edge, and is the measured
		// height. Its magnifier sits inside the box, so the text input
		// starts after the leading inset instead of at the box's edge.
		search := layoutRect(t, tt, ui.RoleSearch, "Search providers")
		requireNear(t, "search field left", search.X, navLeft)
		requireNear(t, "search field width", search.W, rowWidth)
		requireNear(t, "search field height", search.H, clientui.SearchFieldHeight)
		searchInput := layoutRect(t, tt, ui.RoleTextField, "Search providers")
		if searchInput.X <= search.X+clientui.SearchFieldInset {
			t.Errorf("the search text starts at %.1f, not after the field's %.1f-DIP leading inset",
				searchInput.X, clientui.SearchFieldInset)
		}
		if searchInput.X+searchInput.W > search.X+search.W {
			t.Errorf("the search text leaves the field: input ends at %.1f, field at %.1f",
				searchInput.X+searchInput.W, search.X+search.W)
		}
		requireGap(t, "search to first row", search, gateway, clientui.ProviderNavRowGap)

		// The detail column owns a 24-DIP inset on every edge. The header
		// carries the enable switch and the actions menu at its trailing
		// edge, and the model list's add action ends on the content edge.
		connection := layoutRect(t, tt, ui.RoleHeading, "Connection")
		requireNear(t, "detail section left", connection.X, detailLeft)
		menu := layoutRect(t, tt, ui.RoleMenuButton, "More")
		requireNear(t, "actions menu right", menu.X+menu.W, detailRight)
		requireNear(t, "actions menu width", menu.W, clientui.IconControlSize)
		requireNear(t, "actions menu height", menu.H, clientui.IconControlSize)
		toggle := layoutRect(t, tt, ui.RoleSwitch, "Disable provider")
		if toggle.X+toggle.W > menu.X-clientui.Space8 {
			t.Errorf("the enable switch overlaps the actions menu: switch ends at %.1f, menu starts at %.1f",
				toggle.X+toggle.W, menu.X)
		}
		addModel := layoutRect(t, tt, ui.RoleButton, "Add model")
		requireNear(t, "add model right", addModel.X+addModel.W, detailRight-clientui.ScrollbarGutter)
		requireNear(t, "add model height", addModel.H, clientui.IconControlSize)

		// A label sits 4 DIPs above its control, and the next field starts
		// 12 below the control.
		label := layoutRect(t, tt, ui.RoleText, "Name")
		input := layoutRect(t, tt, ui.RoleTextField, "Name")
		requireGap(t, "label to control", label, input, clientui.Space4)
		protocol := layoutRect(t, tt, ui.RoleText, "Protocol")
		requireGap(t, "field to field", input, protocol, clientui.Space12)

		// Every control in the detail stays inside the window.
		for _, rect := range []ui.Rect{gateway, openai, search, connection, menu, toggle, addModel, label, input, protocol} {
			if rect.X < 0 || rect.Y < 0 || rect.X+rect.W > windowWidth || rect.Y+rect.H > 1000 {
				t.Errorf("element at %+v leaves the %d×1000 window", rect, width)
			}
		}
	}
}

// The nav leads with the back row and the search entry the reference's
// aside stacks: both 32-DIP rows at the nav's 12-DIP edge, sixteen apart,
// with the first group's title and rows following.
func TestShellSettingsBackButtonLeadsTheNav(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	tt.Frame()
	if err := tt.Click("Settings"); err != nil {
		t.Fatalf("open the Settings page: %v", err)
	}
	tt.Frame()
	back := layoutRect(t, tt, ui.RoleButton, "Close settings")
	requireNear(t, "back row left", back.X, 12)
	requireNear(t, "back row width", back.W, clientui.SettingsNavWidth-24)
	requireNear(t, "back row height", back.H, 32)
	search := layoutRect(t, tt, ui.RoleButton, "Search settings")
	requireNear(t, "search entry left", search.X, 12)
	requireNear(t, "search entry width", search.W, clientui.SettingsNavWidth-24)
	requireGap(t, "back row to search entry", back, search, clientui.SettingsNavRowToRow)
	general := layoutRect(t, tt, ui.RoleTab, "General")
	if general.Y <= search.Y+search.H {
		t.Errorf("the General row sits at %.1f, above the search entry's bottom %.1f",
			general.Y, search.Y+search.H)
	}
}

// The protocol menu takes the field's width, as the reference's select does,
// so its options line up with the value they replace.
func TestSettingsProviderProtocolMenuMatchesTheField(t *testing.T) {
	_, tt := providerLayoutHarness(t)
	baseURL := layoutRect(t, tt, ui.RoleTextField, "Base URL")
	if err := tt.Click("OpenAI Chat"); err != nil {
		t.Fatalf("open the protocol menu: %v", err)
	}
	tt.Frame()
	overlaySettle(tt)
	menu, ok := tt.AccessByRole(ui.RoleMenu, "")
	if !ok {
		t.Fatal("the protocol menu is missing")
	}
	requireNear(t, "protocol menu width", menu.Bounds.W, baseURL.W)
	requireNear(t, "protocol menu left", menu.Bounds.X, baseURL.X)
	for _, option := range []string{"OpenAI Responses", "Anthropic Messages"} {
		if _, ok := tt.AccessByRole(ui.RoleMenuItem, option); !ok {
			t.Errorf("the protocol menu lacks %q", option)
		}
	}
}

// At 200% text the header controls and the add action stay reachable.
func TestSettingsProviderLayoutHoldsAtTwoTimesText(t *testing.T) {
	_, tt := providerLayoutHarness(t)
	tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	tt.Frame()
	menu := layoutRect(t, tt, ui.RoleMenuButton, "More")
	addModel := layoutRect(t, tt, ui.RoleButton, "Add model")
	for name, rect := range map[string]ui.Rect{"More": menu, "Add model": addModel} {
		if rect.W < clientui.IconControlSize || rect.H < clientui.IconControlSize {
			t.Errorf("%s is not a visible target at 200%% text: %+v", name, rect)
		}
		if rect.X+rect.W > providerLayoutWindowWidth || rect.Y+rect.H > 1000 {
			t.Errorf("%s leaves the window at 200%% text: %+v", name, rect)
		}
	}
}
