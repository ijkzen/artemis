package mobileui

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

// wireFailedSessionSync is a sync read whose newest execution failed before
// producing a reply. Three messages keep the shared mobile harness's wait
// satisfied; the failed turn's empty assistant message is not rendered.
func wireFailedSessionSync(code, message string) string {
	return `{
	  "session": {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	    "title":"Wire test","status":"idle","agentID":"build","model":"openai/gpt-test","depth":0,"created":5,"updated":9},
	  "watermark": 100,
	  "messages": [
	    {"id":"` + wireUserMsg + `","role":"user","text":"hello","status":"complete","created":4},
	    {"id":"msg_0192f3a3-7b1c-7d2e-8f3a-123456789abc","role":"user","text":"what does the project do?","status":"complete","created":5},
	    {"id":"` + wireReplyMsg + `","role":"assistant","text":"","status":"complete","created":6}
	  ],
	  "execution": {"id":"evt_failed","status":"failed","code":"` + code + `",
	    "message":"` + message + `","started":5,"ended":6},
	  "inbox": [],
	  "questions": [],
	  "todos": [],
	  "compactions": []
	}`
}

// TestMobileFailureBannerExplainsAFailedExecution protects the phone's
// failure contract: the reason sits above the composer, the phone offers
// details and dismiss but no configuration path (its Settings has no
// provider page yet), and a dismissal sticks.
func TestMobileFailureBannerExplainsAFailedExecution(t *testing.T) {
	h := newMobileHarnessSync(t, wireFailedSessionSync("provider_unavailable", "no model provider is configured"), "")
	tt := h.tt
	tt.Frame()

	if !tt.HasText("No model provider is available") {
		t.Fatalf("the session page does not explain the failure: %q", tt.Texts())
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Configure"); ok {
		t.Errorf("the phone offered a configuration page it does not have: %q", tt.Texts())
	}
	if tt.HasText("Show details") || tt.HasText("Copy") {
		t.Errorf("a configuration gap offered raw details: %q", tt.Texts())
	}
	if err := tt.Click("Dismiss error"); err != nil {
		t.Fatalf("dismiss the failure: %v", err)
	}
	tt.Frame()
	if tt.HasText("No model provider is available") {
		t.Errorf("the dismissed failure came back: %q", tt.Texts())
	}
}

// TestMobileFailureBannerShowsDetails protects the phone's general failure
// path: details open the raw facts and close again.
func TestMobileFailureBannerShowsDetails(t *testing.T) {
	h := newMobileHarnessSync(t, wireFailedSessionSync("provider_auth", "the provider rejected the api key"), "")
	tt := h.tt
	tt.Frame()

	if !tt.HasText("The model provider rejected its credential") {
		t.Fatalf("the session page does not explain the failure: %q", tt.Texts())
	}
	if !tt.HasText("Show details") || !tt.HasText("Copy") {
		t.Fatalf("the banner is missing its actions: %q", tt.Texts())
	}
	if err := tt.Click("Show details"); err != nil {
		t.Fatalf("open the failure details: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Failure details") || !tt.HasText("the provider rejected the api key") {
		t.Errorf("the details dialog misses the raw facts: %q", tt.Texts())
	}
	if err := tt.Click("Close"); err != nil {
		t.Fatalf("close the failure details: %v", err)
	}
	tt.Frame()
	if h.m.failureDetails {
		t.Error("the details dialog did not close")
	}
}
