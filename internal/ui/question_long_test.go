package ui

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/audit"
)

// longQuestionAskPayload builds a question.asked payload with promptCount
// prompts of optionCount options each (all multi-select unless noted by the
// caller's JSON fixture).
func longQuestionAskPayload(t *testing.T, promptCount, optionCount int, multiple bool) string {
	t.Helper()
	qs := make([]map[string]any, promptCount)
	for i := range qs {
		options := make([]map[string]any, optionCount)
		for j := range options {
			options[j] = map[string]any{"label": fmt.Sprintf("Option %d-%d", i, j), "description": "inline note"}
		}
		qs[i] = map[string]any{
			"header":   fmt.Sprintf("Topic %d", i),
			"question": fmt.Sprintf("Question %d text?", i),
			"options":  options,
			"multiple": multiple,
		}
	}
	raw, err := json.Marshal(map[string]any{"question": map[string]any{
		"id": wireQuestionID, "sessionID": wireSession, "workspaceID": wireWorkspace,
		"callID": "call_0192f3a0-7b1c-7d2e-8f3a-123456789abc", "messageID": "msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
		"createdAt": 5, "questions": qs,
	}})
	if err != nil {
		t.Fatalf("encode question payload: %v", err)
	}
	return string(raw)
}

func longQuestionButton(t *testing.T, tt *ui.Tester, label string) ui.AccessInfo {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleButton, label)
	if !ok {
		t.Fatalf("button %q missing from the question card", label)
	}
	return info
}

func assertRectInsideWindow(t *testing.T, r ui.Rect, w, h int, what string) {
	t.Helper()
	if r.W <= 0 || r.H <= 0 || r.X < -0.5 || r.Y < -0.5 || r.X+r.W > float32(w)+0.5 || r.Y+r.H > float32(h)+0.5 {
		t.Fatalf("%s = %+v outside or zero inside %dx%d window", what, r, w, h)
	}
}

// scrollQuestionOption brings a long option list's row into view at full
// unclipped hit height and returns its bounds. The anchor stays inside the
// card's scroll body (over an option row).
func scrollQuestionOption(t *testing.T, tt *ui.Tester, label string, minSide float32) ui.AccessInfo {
	t.Helper()
	for i := 0; i < 40; i++ {
		if info, ok := tt.AccessByRole(ui.RoleOption, label); ok && !info.Offscreen && info.Bounds.H >= minSide {
			return info
		}
		ax, ay := float32(300), float32(300)
		for _, r := range tt.AccessAll() {
			if r.Role == ui.RoleOption && !r.Offscreen && r.Bounds.H > 0 {
				ax, ay = r.Bounds.X+r.Bounds.W/2, r.Bounds.Y+r.Bounds.H/2
				break
			}
		}
		tt.Scroll(ax, ay, 0, 160)
		tt.Frame()
	}
	info, ok := tt.AccessByRole(ui.RoleOption, label)
	t.Fatalf("option %q never scrolled to full hit size (ok=%v bounds=%+v off=%v)", label, ok, info.Bounds, info.Offscreen)
	return ui.AccessInfo{}
}

// checkDesktopQuestionCardAudit audits the card's own buttons and text
// fields and checks that every visible option row stays inside the window
// above the footer, never colliding with the primary action.
func checkDesktopQuestionCardAudit(t *testing.T, tt *ui.Tester, w, h int) {
	t.Helper()
	buttonNames := map[string]bool{
		"Previous question": true, "Next question": true, "Dismiss": true,
		"Continue": true, "Submit": true,
	}
	fieldNames := map[string]bool{"Your own answer": true, "Optional note for a skip": true}
	var cardRows []ui.AccessInfo
	for _, r := range tt.AccessAll() {
		if (r.Role == ui.RoleButton && buttonNames[r.Name]) || (r.Role == ui.RoleTextField && fieldNames[r.Name]) {
			cardRows = append(cardRows, r)
		}
	}
	issues := audit.Audit(cardRows, audit.Options{
		Fixture: "desktop long question", WindowW: w, WindowH: h, MinHitSide: 24,
	})
	if len(issues) != 0 {
		t.Fatalf("question card audit issues: %+v", issues)
	}

	dismiss := longQuestionButton(t, tt, "Dismiss")
	for _, r := range tt.AccessAll() {
		if r.Role != ui.RoleOption || r.Offscreen || r.Bounds.W <= 0 || r.Bounds.H <= 0 {
			continue
		}
		assertRectInsideWindow(t, r.Bounds, w, h, "visible option row")
		if r.Bounds.Y+r.Bounds.H > dismiss.Bounds.Y+0.5 {
			t.Fatalf("option row %+v reaches over the footer Dismiss %+v", r.Bounds, dismiss.Bounds)
		}
	}
}

// Invariant (#19 UI): a >4-question, >4-option ask stays usable on desktop
// even at 800×600. The body scrolls while Dismiss and Continue/Submit stay
// fixed inside the window; the stepper and every target option hold desktop
// hit regions; answering all 7 pages sends q0..q6 index-aligned answers.
func TestShellQuestionDockLongListsStayUsable(t *testing.T) {
	for _, size := range [][2]int{{1280, 820}, {800, 600}} {
		t.Run(fmt.Sprintf("%dx%d", size[0], size[1]), func(t *testing.T) {
			w, h := size[0], size[1]
			harness := newDesktopHarnessAt(t, wireSessionSync(), w, h)
			harness.fake.publish(wireEnvelope("question.asked", wireSession,
				longQuestionAskPayload(t, 7, 12, true)))
			awaitSheetOrNotice(t, harness, func(tt *ui.Tester) bool { return tt.HasText("Question 0 text?") },
				"the long question dock to show")
			tt := harness.tt
			auditSettle(tt, auditMotionPrefs)

			if tt.HasText("Describe the task you want Artemis to complete…") {
				t.Fatalf("composer still shows beside the question dock")
			}
			// On the first page's top the stepper targets are visible at full
			// hit size and page through a 7-prompt ask.
			for _, name := range []string{"Previous question", "Next question"} {
				b := longQuestionButton(t, tt, name)
				if b.Offscreen || b.Bounds.W < 24 || b.Bounds.H < 24 {
					t.Fatalf("stepper button %q not usable at full hit size: %+v off=%v", name, b.Bounds, b.Offscreen)
				}
			}
			if err := tt.Click("Next question"); err != nil {
				t.Fatalf("click Next question: %v", err)
			}
			tt.Frame()
			if !tt.HasText("Question 1 text?") {
				t.Fatalf("Next question did not page to prompt 2: %q", tt.Texts())
			}
			if err := tt.Click("Previous question"); err != nil {
				t.Fatalf("click Previous question: %v", err)
			}
			tt.Frame()
			if !tt.HasText("Question 0 text?") {
				t.Fatalf("Previous question did not return to prompt 1: %q", tt.Texts())
			}

			for page := range 7 {
				if !tt.HasText(fmt.Sprintf("%d / 7", page+1)) {
					t.Fatalf("page counter %d / 7 missing: %q", page+1, tt.Texts())
				}
				checkDesktopQuestionCardAudit(t, tt, w, h)
				for _, name := range []string{"Previous question", "Next question"} {
					b := longQuestionButton(t, tt, name)
					if b.Offscreen || b.Bounds.W == 0 {
						continue
					}
					if b.Bounds.W < 24 || b.Bounds.H < 24 {
						t.Fatalf("stepper button %q too small: %+v", name, b.Bounds)
					}
					assertRectInsideWindow(t, b.Bounds, w, h, name)
				}
				dismissBefore := longQuestionButton(t, tt, "Dismiss")
				continueLabel := "Continue"
				if page == 6 {
					continueLabel = "Submit"
				}
				actionBefore := longQuestionButton(t, tt, continueLabel)
				for _, b := range []ui.AccessInfo{dismissBefore, actionBefore} {
					assertRectInsideWindow(t, b.Bounds, w, h, b.Name)
					if b.Bounds.W < 28 || b.Bounds.H < 28 {
						t.Fatalf("footer action %q below desktop hit size: %+v", b.Name, b.Bounds)
					}
				}

				label := fmt.Sprintf("Option %d-11", page)
				opt := scrollQuestionOption(t, tt, label, 24)
				assertRectInsideWindow(t, opt.Bounds, w, h, "target option")
				checkDesktopQuestionCardAudit(t, tt, w, h)
				if got := longQuestionButton(t, tt, "Dismiss").Bounds; got.Y != dismissBefore.Bounds.Y {
					t.Fatalf("Dismiss moved from Y=%v to %v while options scrolled", dismissBefore.Bounds.Y, got.Y)
				}
				if got := longQuestionButton(t, tt, continueLabel).Bounds; got.Y != actionBefore.Bounds.Y {
					t.Fatalf("%s moved from Y=%v to %v while options scrolled", continueLabel, actionBefore.Bounds.Y, got.Y)
				}

				if err := tt.Click(label); err != nil {
					t.Fatalf("click %s: %v", label, err)
				}
				tt.Frame()
				if !tt.HasText(fmt.Sprintf("Question %d text?", page)) {
					t.Fatalf("multi-select toggle on page %d advanced unexpectedly", page)
				}

				if page == 6 {
					// Free text still appends after selected options on a
					// multi-select page with >4 options.
					for i := 0; i < 20; i++ {
						if in, ok := tt.AccessByRole(ui.RoleTextField, "Your own answer"); ok && !in.Offscreen && in.Bounds.H > 0 {
							break
						}
						tt.Scroll(opt.Bounds.X+40, opt.Bounds.Y+opt.Bounds.H/2, 0, 120)
						tt.Frame()
					}
					if err := tt.Click("Your own answer"); err != nil {
						t.Fatalf("focus free-text row: %v", err)
					}
					tt.Type("extra note")
					tt.Frame()
				}
				if err := tt.Click(continueLabel); err != nil {
					t.Fatalf("click %s on page %d: %v", continueLabel, page, err)
				}
				tt.Frame()
			}

			body := awaitReplyPost(t, harness, 1, "the long question reply")
			var posted struct {
				Answers [][]string `json:"answers"`
			}
			if err := json.Unmarshal([]byte(body), &posted); err != nil {
				t.Fatalf("decode reply body %q: %v", body, err)
			}
			if len(posted.Answers) != 7 {
				t.Fatalf("reply answers = %v, want 7 arrays", posted.Answers)
			}
			for i := range posted.Answers {
				want := []string{fmt.Sprintf("Option %d-11", i)}
				if i == 6 {
					want = append(want, "extra note")
				}
				if strings.Join(posted.Answers[i], "|") != strings.Join(want, "|") {
					t.Errorf("answers[%d] = %v, want %v", i, posted.Answers[i], want)
				}
			}
		})
	}
}
