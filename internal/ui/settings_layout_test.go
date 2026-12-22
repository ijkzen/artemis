package ui

import (
	"math"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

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

// At 200% text the header controls and the add action stay reachable.
