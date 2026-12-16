package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// The question dock's geometry is the reference's measured card: option
// rows four apart with 12-DIP edge insets and a 20-DIP index column, the
// header chip inset eight from the card's content edge, and the footer's
// two actions sharing one height.
func TestQuestionDockRowsGeometry(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.publish(wireEnvelope("question.asked", wireSession, `{"question":{`+
		`"id":"qst_0192f3a0-7b1c-7d2e-8f3a-123456789abc","sessionID":"`+wireSession+`",`+
		`"workspaceID":"`+wireWorkspace+`","callID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
		`"messageID":"msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc","createdAt":5,"questions":[`+
		`{"header":"Deploy","question":"Ship to staging now?","options":[`+
		`{"label":"Ship it","description":"deploy now"},{"label":"Hold"}],"multiple":false}]}}`))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("Ship to staging now?") },
		"the question dock")
	tt := h.tt

	ship := layoutRect(t, tt, ui.RoleOption, "Ship it")
	hold := layoutRect(t, tt, ui.RoleOption, "Hold")
	other := layoutRect(t, tt, ui.RoleOption, "Your own answer")
	requireGap(t, "option row gap", ship, hold, clientui.QuestionRowGap)
	requireGap(t, "free-text row gap", hold, other, clientui.QuestionRowGap)

	one := layoutRect(t, tt, ui.RoleText, "1.")
	// A row's bounds carry its padding: the row's left edge is the card's
	// content edge, the text one inset in.
	contentX := ship.X
	requireNear(t, "row edge inset", one.X-ship.X, clientui.QuestionRowInsetX)
	requireNear(t, "index column width", one.W, clientui.QuestionIndexWidth)

	// The description sits inline after its label, one row-inset down from
	// the row's top edge, one row gap in.
	label := layoutRect(t, tt, ui.RoleText, "Ship it")
	description := layoutRect(t, tt, ui.RoleText, "deploy now")
	requireNear(t, "row top inset", description.Y-ship.Y, clientui.QuestionRowInsetY)
	requireNear(t, "inline description gap", description.X-(label.X+label.W), clientui.QuestionRowGapX)

	// The header chip is inset eight from the content edge — nine counting
	// its hairline — inline with the question text it labels; the pill's
	// own insets drop its text a hair below the question's first line, as
	// the reference's align-baseline badge does.
	chip := layoutRect(t, tt, ui.RoleText, "Deploy")
	question := layoutRect(t, tt, ui.RoleText, "Ship to staging now?")
	requireNear(t, "chip inset", chip.X-contentX, clientui.QuestionChipInsetX+1)
	if step := question.Y - chip.Y; step < -4 || step > 4 {
		t.Errorf("the question text is not inline with its chip: %v", step)
	}

	// The card is the opaque input surface, not the page's translucent
	// layer: a pixel two DIP inside the card's left edge reads near-white
	// against the #f8f8f8 page (the ui-fidelity surface-mode failure).
	img := tt.Image()
	if img == nil {
		t.Fatalf("the tester rendered no image")
	}
	r, _, _, _ := img.At(int(contentX-clientui.QuestionCardPadding+2), int(ship.Y)).RGBA()
	if r < 0xfb00 {
		t.Errorf("the card's fill is not the opaque input surface: red channel %d", r>>8)
	}

	// The footer's skip and submit share the reference's lg height.
	dismiss := layoutRect(t, tt, ui.RoleButton, "Dismiss")
	submit := layoutRect(t, tt, ui.RoleButton, "Submit")
	requireNear(t, "footer button heights", dismiss.H, submit.H)
	requireNear(t, "footer button height", dismiss.H, clientui.QuestionButtonMinHeight)
}

// The multi-select marker is the reference's 16-DIP rounded square: an
// empty box over the card's surface until chosen, then the accent fill.
func TestQuestionDockCheckboxGeometry(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.publish(wireEnvelope("question.asked", wireSession, `{"question":{`+
		`"id":"qst_0192f3a0-7b1c-7d2e-8f3a-123456789abc","sessionID":"`+wireSession+`",`+
		`"workspaceID":"`+wireWorkspace+`","callID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
		`"messageID":"msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc","createdAt":5,"questions":[`+
		`{"header":"Deploy","question":"What ships?","options":[`+
		`{"label":"Pick A"},{"label":"Pick B"}],"multiple":true}]}}`))
	awaitSheetOrNotice(t, h, func(tt *ui.Tester) bool { return tt.HasText("What ships?") },
		"the question dock")
	tt := h.tt

	pickA := layoutRect(t, tt, ui.RoleOption, "Pick A")
	boxX := int(pickA.X + clientui.QuestionRowInsetX + 3)
	boxY := int(pickA.Y + (pickA.H-clientui.QuestionCheckboxSize)/2 + 3)
	sample := func() uint8 {
		img := tt.Image()
		if img == nil {
			t.Fatalf("the tester rendered no image")
		}
		r, _, _, _ := img.At(boxX, boxY).RGBA()
		return uint8(r >> 8)
	}
	if r := sample(); r < 0xd0 {
		t.Errorf("the unchecked box is not the card's surface: red channel %d", r)
	}

	// A click toggles without submitting; the box fills with the accent.
	if err := tt.Click("Pick A"); err != nil {
		t.Fatalf("toggle the option: %v", err)
	}
	tt.Frame()
	if r := sample(); r > 0x40 {
		t.Errorf("the chosen box is not the accent fill: red channel %d", r)
	}
	if h.fake.postHits("/reply") != 0 {
		t.Errorf("the toggle submitted the ask")
	}
}
