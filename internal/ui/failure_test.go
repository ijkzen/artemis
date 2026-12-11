package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

// wireFailedSessionSync is a sync read whose newest execution failed before
// producing a reply: the shape the failure banner exists for.
func wireFailedSessionSync(code, message string) string {
	return `{
	  "session": {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	    "title":"Wire test","status":"idle","agentID":"build","model":"openai/gpt-test","depth":0,"created":5,"updated":9},
	  "watermark": 100,
	  "messages": [
	    {"id":"` + wireUserMsg + `","role":"user","text":"what does the project do?","status":"complete","created":5},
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

// TestSessionFailureBannerExplainsAFailedExecution protects the session
// page's failure contract: a failed execution says why above the composer,
// offers the configuration path for a missing provider, and can be dismissed
// for good.
func TestSessionFailureBannerExplainsAFailedExecution(t *testing.T) {
	h := newDesktopHarnessWith(t, wireFailedSessionSync("provider_unavailable", "no model provider is configured"))
	tt := h.tt
	tt.Frame()

	if !tt.HasText("No model provider is available") {
		t.Fatalf("the session page does not explain the failure: %q", tt.Texts())
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Configure"); !ok {
		t.Fatalf("the banner has no configuration action: %q", tt.Texts())
	}
	// The action itself opens the Settings window, which a headless tester
	// has no window loop for; its wiring is the one-line callback in
	// failureBanner, and the visual check covers the page it lands on.
	// A configuration gap points at settings; raw provider details are not
	// the next step.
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
	tt.Frame()
	if tt.HasText("No model provider is available") {
		t.Errorf("the dismissal is not remembered across frames: %q", tt.Texts())
	}
}

// TestSessionFailureBannerShowsDetailsAndCopy protects the general failure
// contract: a failed execution with a typed code explains itself, opens the
// raw facts, and offers the copy action.
func TestSessionFailureBannerShowsDetailsAndCopy(t *testing.T) {
	h := newDesktopHarnessWith(t, wireFailedSessionSync("provider_auth", "the provider rejected the api key"))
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
	if h.d.failureDetails {
		t.Error("the details dialog did not close")
	}
}
