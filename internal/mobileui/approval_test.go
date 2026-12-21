package mobileui

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// The approval card takes the composer's slot while a permission waits:
// the reference's option rows and confirm footer over the transcript, with
// the composer hidden until the ask is answered.
func TestMobileApprovalCardRendersTheAsk(t *testing.T) {
	h := newMobileHarnessSync(t, wireSessionSync(), wirePermission())
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Confirm") },
		"the approval card to show")

	for _, want := range []string{
		"Permission required", "A permission rule asks for approval",
		"Allow", "Allow only this time", "Always allow", "Deny", "Reject it for now",
		"Confirm",
	} {
		if !h.tt.HasText(want) {
			t.Errorf("the card is missing %q: %q", want, h.tt.Texts())
		}
	}
	// The keyboard hint names desktop keys, so the touch card leaves it out.
	if h.tt.HasText("Use Tab / arrow keys") {
		t.Errorf("the touch card carries the desktop keyboard hint: %q", h.tt.Texts())
	}
	if h.tt.HasText("Message the agent…") {
		t.Errorf("the composer still shows beside the card: %q", h.tt.Texts())
	}
	// A tap on the card dismisses nothing: the ask stays until it is
	// decided.
	if err := h.tt.Click("Permission required"); err != nil {
		t.Fatalf("tap the card: %v", err)
	}
	h.tt.Frame()
	if !h.tt.HasText("Confirm") {
		t.Errorf("a tap outside dismissed the card")
	}
	// The ask rides the shared bottom sheet: a dialog labelled by its
	// title, and never dismissible — neither a scrim tap nor the back key
	// closes it.
	if _, ok := h.tt.AccessByRole(ui.RoleDialog, "Permission required"); !ok {
		t.Fatalf("the approval is not a dialog labelled by its title: %q", h.tt.Texts())
	}
	h.tt.ClickAt(5, 5)
	h.tt.Frame()
	overlaySettle(h.tt)
	if !h.tt.HasText("Confirm") {
		t.Fatalf("a scrim tap dismissed the approval sheet: %q", h.tt.Texts())
	}
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
	if !h.tt.HasText("Confirm") {
		t.Fatalf("the back key dismissed the approval sheet: %q", h.tt.Texts())
	}
}

// The first Allow row is selected from the start, so one tap replies once;
// the feedback row carries the deny's message; and the composer comes back
// with its slot after the reply lands.
func TestMobileApprovalCardReplies(t *testing.T) {
	h := newMobileHarnessSync(t, wireSessionSync(), wirePermission())
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Confirm") },
		"the approval card to show")

	if err := h.tt.Click("Allow"); err != nil {
		t.Fatalf("tap Allow: %v", err)
	}
	body := awaitReply(t, h, 1, "the once reply to reach the server")
	if !strings.Contains(body, `"decision":"once"`) {
		t.Errorf("the once reply lost its decision: %s", body)
	}
	awaitApproval(t, h, func(tt *ui.Tester) bool { return !h.tt.HasText("Confirm") },
		"the card to close after the reply")
	awaitApproval(t, h, func(tt *ui.Tester) bool { return h.tt.HasText("Message the agent…") },
		"the composer to return")

	// The deny feedback leaves as the reject's message.
	h = newMobileHarnessSync(t, wireSessionSync(), wirePermission())
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Confirm") },
		"the second card to show")
	tapVisible(t, h, "Optional feedback for the model when denying", "the feedback row")
	h.tt.Frame()
	h.tt.Type("not while it deletes files")
	tapVisible(t, h, "Confirm", "the confirm row")
	body = awaitReply(t, h, 1, "the deny reply to reach the server")
	if !strings.Contains(body, `"decision":"reject"`) || !strings.Contains(body, "not while it deletes files") {
		t.Errorf("the deny reply lost its decision or feedback: %s", body)
	}
}

// awaitApproval frames until want holds, then settles the card's entrance
// motion: the tap that follows must land on the resting layout, not a frame
// of the slide, where a row can still sit outside the window.
func awaitApproval(t *testing.T, h *mobileHarness, want func(*ui.Tester) bool, describe string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		h.tt.Frame()
		if want(h.tt) {
			overlaySettle(h.tt)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("never %s: %q", describe, h.tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// awaitReplyPost frames until the reply reached the fake, and returns its
// body.
func awaitReply(t *testing.T, h *mobileHarness, want int, describe string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for h.fake.postHits("/reply") < want {
		if time.Now().After(deadline) {
			t.Fatalf("never %s: %d posts", describe, h.fake.postHits("/reply"))
		}
		time.Sleep(5 * time.Millisecond)
	}
	return h.fake.lastPost("/reply")
}

// tapVisible taps a card control a taller platform font can push below the
// fold: it scrolls the view down until the tap lands.
func tapVisible(t *testing.T, h *mobileHarness, label, describe string) {
	t.Helper()
	for attempt := 0; ; attempt++ {
		err := h.tt.Click(label)
		if err == nil {
			return
		}
		if attempt == 20 {
			t.Fatalf("%s never came into reach: %v (%q)", describe, err, h.tt.Texts())
		}
		h.tt.Scroll(195, 420, 0, 120)
		h.tt.Frame()
	}
}
