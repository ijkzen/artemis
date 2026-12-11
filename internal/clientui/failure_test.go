package clientui_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// These tests set the tester's interface language, which MyGo's text engine
// holds per process: they run serially so one test's locale cannot change
// another's strings mid-frame.

// failureText evaluates fn in one frame, in the requested interface
// language, and returns its text.
func failureText(t *testing.T, locale string, fn func(c *ui.Context) string) string {
	t.Helper()
	var got string
	tt := ui.NewTester(func(c *ui.Context) { got = fn(c) }, 400, 200)
	if locale != "" {
		tt.SetLocale(locale)
	}
	tt.Frame()
	return got
}

// TestFailureSummaryLocalizesKnownCodes protects the banner's summary: a
// typed failure code says why in the interface language, a code with no
// mapping keeps the server's redacted message, and an empty failure never
// ends with a bare empty line.
func TestFailureSummaryLocalizesKnownCodes(t *testing.T) {

	cases := []struct {
		name    string
		locale  string
		code    string
		message string
		want    string
	}{
		{
			name:    "no provider, Chinese",
			locale:  "zh-Hans",
			code:    "provider_unavailable",
			message: "no model provider is configured",
			want:    "当前没有可用的模型供应商",
		},
		{
			name:    "no provider, English",
			code:    "provider_unavailable",
			message: "no model provider is configured",
			want:    "No model provider is available",
		},
		{
			name:    "missing credential",
			code:    "provider_unavailable",
			message: "provider credential is missing",
			want:    "The model provider's credential is missing",
		},
		{
			name:    "model removed",
			code:    "model_unavailable",
			message: "openai/gpt is not in the catalog",
			want:    "The selected model is unavailable",
		},
		{
			name:    "unknown code keeps the server message",
			code:    "some_new_code",
			message: "the server said exactly this",
			want:    "the server said exactly this",
		},
		{
			name: "empty failure",
			want: "The execution failed.",
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got := failureText(t, tc.locale, func(c *ui.Context) string {
				return clientui.FailureSummary(c, tc.code, tc.message)
			})
			if !strings.Contains(got, tc.want) {
				t.Errorf("FailureSummary(%q, %q) = %q, want %q", tc.code, tc.message, got, tc.want)
			}
		})
	}
}

// TestFailureNeedsConfig protects the banner's action split: a provider or
// model configuration gap points at settings; other failures explain and
// copy their raw facts.
func TestFailureNeedsConfig(t *testing.T) {

	for _, code := range []string{"provider_unavailable", "model_unavailable", "model_config_missing"} {
		if !clientui.FailureNeedsConfig(code) {
			t.Errorf("FailureNeedsConfig(%q) = false, want true", code)
		}
	}
	for _, code := range []string{"provider_auth", "rate_limited", "internal_error", ""} {
		if clientui.FailureNeedsConfig(code) {
			t.Errorf("FailureNeedsConfig(%q) = true, want false", code)
		}
	}
}

// TestDismissFailureKeyIsBoundedAndUnique protects the shell's dismissal
// memory: the same failure stays dismissed, a different execution or session
// is a different key, and the memory never grows past its bound.
func TestDismissFailureKeyIsBoundedAndUnique(t *testing.T) {

	first := clientui.FailureKey("ses_a", clientui.FailureOptions{ExecutionID: "evt_1", Code: "code", Message: "message"})
	again := clientui.FailureKey("ses_a", clientui.FailureOptions{ExecutionID: "evt_1", Code: "code", Message: "message"})
	other := clientui.FailureKey("ses_a", clientui.FailureOptions{ExecutionID: "evt_2", Code: "code", Message: "message"})
	otherSession := clientui.FailureKey("ses_b", clientui.FailureOptions{ExecutionID: "evt_1", Code: "code", Message: "message"})
	if first != again || first == other || first == otherSession {
		t.Fatalf("FailureKey is not stable and unique: %q %q %q %q", first, again, other, otherSession)
	}

	dismissed := []string{}
	for i := 0; i < 25; i++ {
		dismissed = clientui.DismissFailureKey(dismissed, first+"-"+strconv.Itoa(i))
	}
	if len(dismissed) != 20 {
		t.Fatalf("dismissal memory holds %d keys, want 20", len(dismissed))
	}
	if dismissed[0] != first+"-5" || dismissed[19] != first+"-24" {
		t.Errorf("dismissal memory = %v, want the newest 20", dismissed)
	}
	before := len(dismissed)
	dismissed = clientui.DismissFailureKey(dismissed, dismissed[3])
	if len(dismissed) != before {
		t.Errorf("a repeated dismissal grew the memory to %d", len(dismissed))
	}
}

// TestFailureCopyTextCarriesTheFacts protects the copy action: the copied
// block names the failure in the interface language and carries every raw
// fact a bug report needs.
func TestFailureCopyTextCarriesTheFacts(t *testing.T) {

	got := failureText(t, "zh-Hans", func(c *ui.Context) string {
		return clientui.FailureCopyText(c, clientui.FailureOptions{
			ExecutionID: "evt_01a264af",
			Code:        "provider_unavailable",
			Message:     "no model provider is configured",
		})
	})
	for _, want := range []string{
		"执行失败",
		"当前没有可用的模型供应商",
		"provider_unavailable",
		"no model provider is configured",
		"evt_01a264af",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("FailureCopyText misses %q:\n%s", want, got)
		}
	}
}

// TestFailureBannerShowsReasonAndActions protects the banner's visible
// contract: the reason, the actions, the details dialog, and the copy text.
func TestFailureBannerShowsReasonAndActions(t *testing.T) {

	details := false
	copied := false
	var copiedText string
	tt := ui.NewTester(func(c *ui.Context) {
		clientui.FailureBanner(c, clientui.FailureOptions{
			ExecutionID: "evt_01a264af",
			Code:        "provider_auth",
			Message:     "the provider rejected the api key",
			Density:     clientui.DensityCompact,
			DetailsOpen: &details,
			Copied:      &copied,
			OnDismiss:   func() {},
			OnCopy: func(_ *ui.Context, text string) {
				copiedText = text
			},
		})
	}, 760, 200)
	tt.Frame()

	if !tt.HasText("The model provider rejected its credential") {
		t.Fatalf("the banner is missing its localized reason: %q", tt.Texts())
	}
	if !tt.HasText("Show details") || !tt.HasText("Copy") {
		t.Fatalf("the banner is missing its actions: %q", tt.Texts())
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Dismiss error"); !ok {
		t.Fatalf("the banner is missing its dismiss action: %q", tt.Texts())
	}
	if err := tt.Click("Show details"); err != nil {
		t.Fatalf("open the details dialog: %v", err)
	}
	tt.Frame()
	if !details {
		t.Fatal("the details dialog did not open")
	}
	if !tt.HasText("Failure details") {
		t.Errorf("the details dialog is missing its title: %q", tt.Texts())
	}
	if err := tt.Click("Close"); err != nil {
		t.Fatalf("close the details dialog: %v", err)
	}
	tt.Frame()
	if details {
		t.Error("the details dialog did not close")
	}

	if err := tt.Click("Copy"); err != nil {
		t.Fatalf("copy the failure: %v", err)
	}
	if !strings.Contains(copiedText, "the provider rejected the api key") {
		t.Errorf("the copy text misses the server message: %q", copiedText)
	}
	copied = true
	tt.Frame()
	if !tt.HasText("Copied") {
		t.Errorf("the copy action has no confirmation: %q", tt.Texts())
	}
}

// TestFailureBannerOffersConfigurationForAMissingModel protects the
// configuration path: the banner offers settings, not raw details, and a
// dismiss reaches the shell.
func TestFailureBannerOffersConfigurationForAMissingModel(t *testing.T) {

	configured, dismissed := 0, 0
	details := false
	tt := ui.NewTester(func(c *ui.Context) {
		clientui.FailureBanner(c, clientui.FailureOptions{
			ExecutionID: "evt_01a264af",
			Code:        "provider_unavailable",
			Message:     "no model provider is configured",
			Density:     clientui.DensityCompact,
			DetailsOpen: &details,
			OnConfigure: func() { configured++ },
			OnDismiss:   func() { dismissed++ },
		})
	}, 760, 200)
	tt.Frame()

	if !tt.HasText("No model provider is available") {
		t.Fatalf("the banner is missing its reason: %q", tt.Texts())
	}
	if tt.HasText("Show details") || tt.HasText("Copy") {
		t.Errorf("a configuration gap offered raw details: %q", tt.Texts())
	}
	if err := tt.Click("Configure"); err != nil {
		t.Fatalf("open the configuration path: %v", err)
	}
	if configured != 1 {
		t.Errorf("Configure ran %d times, want once", configured)
	}
	if err := tt.Click("Dismiss error"); err != nil {
		t.Fatalf("dismiss the banner: %v", err)
	}
	if dismissed != 1 {
		t.Errorf("Dismiss ran %d times, want once", dismissed)
	}
}
