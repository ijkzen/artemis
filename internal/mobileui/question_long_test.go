package mobileui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/audit"
)

const mobileLongQuestionID = "que_0192f3a0-7b1c-7d2e-8f3a-123456789abc"

func wireLongQuestionSessionSync(t *testing.T, promptCount, optionCount int) (string, string) {
	t.Helper()
	qs := make([]map[string]any, promptCount)
	wantAnswers := make([][]string, promptCount)
	for i := range qs {
		options := make([]map[string]any, optionCount)
		for j := range options {
			options[j] = map[string]any{"label": fmt.Sprintf("Option %d-%d", i, j), "description": "touch note"}
		}
		qs[i] = map[string]any{
			"header":   fmt.Sprintf("Topic %d", i),
			"question": fmt.Sprintf("Question %d text?", i),
			"options":  options,
			"multiple": false,
		}
		wantAnswers[i] = []string{fmt.Sprintf("Option %d-%d", i, optionCount-1)}
	}
	askJSON, err := json.Marshal(map[string]any{
		"id": mobileLongQuestionID, "sessionID": wireSession, "workspaceID": wireWorkspace,
		"callID": "call_0192f3a0-7b1c-7d2e-8f3a-123456789abc", "messageID": wireUserMsg,
		"questions": qs, "createdAt": 6,
	})
	if err != nil {
		t.Fatalf("encode question: %v", err)
	}
	replyBody, err := json.Marshal(map[string]any{
		"questionID": mobileLongQuestionID, "sessionID": wireSession,
		"answers": wantAnswers, "dismissed": false, "actor": "local", "at": 7,
	})
	if err != nil {
		t.Fatalf("encode reply fixture: %v", err)
	}
	syncBody := strings.Replace(wireSessionSync(), `"questions": []`, `"questions":[`+string(askJSON)+`]`, 1)
	return syncBody, string(replyBody)
}

// assertMobileLongQuestionModal checks modal exclusivity and touch hit
// regions on a long question sheet: the dialog owns every visible button,
// passes the 44-DIP rendered-frame audit, and every visible option row lies
// inside the dialog above the fixed footer.
func assertMobileLongQuestionModal(t *testing.T, tt *ui.Tester, w, h int) ui.Rect {
	t.Helper()
	dialog, ok := tt.AccessByRole(ui.RoleDialog, "")
	if !ok || dialog.Bounds.W <= 0 || dialog.Bounds.H <= 0 {
		t.Fatalf("question sheet dialog missing: %+v", dialog)
	}
	dismiss := mobileSheetButton(t, tt, "Dismiss")
	issues := audit.Audit(tt.AccessAll(), audit.Options{
		Fixture: "mobile long question", WindowW: w, WindowH: h, MinHitSide: auditMobileMinHit,
	})
	if len(issues) != 0 {
		t.Fatalf("mobile long question audit issues: %+v", issues)
	}
	for _, r := range tt.AccessAll() {
		if r.Offscreen || r.Bounds.W <= 0 || r.Bounds.H <= 0 {
			continue
		}
		switch r.Role {
		case ui.RoleButton, ui.RoleTextField:
			if r.Bounds.X+r.Bounds.W/2 < dialog.Bounds.X || r.Bounds.X+r.Bounds.W/2 > dialog.Bounds.X+dialog.Bounds.W ||
				r.Bounds.Y+r.Bounds.H/2 < dialog.Bounds.Y || r.Bounds.Y+r.Bounds.H/2 > dialog.Bounds.Y+dialog.Bounds.H {
				t.Fatalf("role %d control %q leaks outside the modal dialog bounds", r.Role, r.Name)
			}
		case ui.RoleOption:
			if r.Bounds.X < dialog.Bounds.X-0.5 || r.Bounds.X+r.Bounds.W > dialog.Bounds.X+dialog.Bounds.W+0.5 ||
				r.Bounds.Y < dialog.Bounds.Y-0.5 || r.Bounds.Y+r.Bounds.H > dialog.Bounds.Y+dialog.Bounds.H+0.5 {
				t.Fatalf("option row %q escapes dialog bounds: %+v vs %+v", r.Name, r.Bounds, dialog.Bounds)
			}
			if r.Bounds.Y+r.Bounds.H > dismiss.Bounds.Y+0.5 {
				t.Fatalf("option row %q %+v overlaps footer Dismiss %+v", r.Name, r.Bounds, dismiss.Bounds)
			}
		}
	}
	return dialog.Bounds
}

func scrollMobileQuestionOption(t *testing.T, tt *ui.Tester, label string) ui.AccessInfo {
	t.Helper()
	for i := 0; i < 40; i++ {
		if info, ok := tt.AccessByRole(ui.RoleOption, label); ok && !info.Offscreen && info.Bounds.H+0.5 >= auditMobileMinHit {
			return info
		}
		ax, ay := float32(150), float32(200)
		for _, r := range tt.AccessAll() {
			if r.Role == ui.RoleOption && !r.Offscreen && r.Bounds.H > 0 {
				ax, ay = r.Bounds.X+r.Bounds.W/2, r.Bounds.Y+r.Bounds.H/2
				break
			}
		}
		tt.Scroll(ax, ay, 0, 140)
		tt.Frame()
	}
	info, ok := tt.AccessByRole(ui.RoleOption, label)
	t.Fatalf("mobile option %q never scrolled to 44-DIP height (ok=%v bounds=%+v off=%v)", label, ok, info.Bounds, info.Offscreen)
	return ui.AccessInfo{}
}

// Invariant (#19 UI): a >4-question, >4-option ask on mobile keeps the
// footer fixed inside the bottom sheet, scrolls only the option body, holds
// 44-DIP touch hit regions and modal exclusivity on small and tall phones,
// and sends index-aligned answers when tapping each page's last option.
func TestMobileLongQuestionSheetStaysUsable(t *testing.T) {
	for _, size := range [][2]int{{390, 844}, {320, 568}} {
		t.Run(fmt.Sprintf("%dx%d", size[0], size[1]), func(t *testing.T) {
			winW, winH := size[0], size[1]
			syncBody, replyBody := wireLongQuestionSessionSync(t, 7, 12)
			harness := newMobileHarnessSync(t, syncBody, "")
			harness.fake.setRoute("POST", "/api/v1/sessions/"+wireSession+"/questions/"+mobileLongQuestionID+"/reply",
				http.StatusOK, replyBody)
			tt := harness.tt
			tt.SetSize(winW, winH)
			awaitApproval(t, harness, func(tt *ui.Tester) bool { return tt.HasText("Question 0 text?") },
				"the long mobile question card")
			auditSettle(tt, auditMotionPrefs)

			for page := range 7 {
				primaryLabel := "Continue"
				if page == 6 {
					primaryLabel = "Submit"
				}
				assertMobileLongQuestionModal(t, tt, winW, winH)
				dismissBefore := mobileSheetButton(t, tt, "Dismiss")
				primaryBefore := mobileSheetButton(t, tt, primaryLabel)
				for _, b := range []ui.AccessInfo{dismissBefore, primaryBefore} {
					// Half a DIP of fractional-grid slack, as audit's hit-region
					// rule allows: a 44-DIP control laid out across a fractional
					// transform can report 43.99997.
					if b.Bounds.W+0.5 < auditMobileMinHit || b.Bounds.H+0.5 < auditMobileMinHit {
						t.Fatalf("footer action %q under 44-DIP touch side: %+v", b.Name, b.Bounds)
					}
					if b.Bounds.Y+b.Bounds.H > float32(winH)+0.5 {
						t.Fatalf("footer action %q outside window bottom: %+v", b.Name, b.Bounds)
					}
				}

				label := fmt.Sprintf("Option %d-11", page)
				opt := scrollMobileQuestionOption(t, tt, label)
				if opt.Bounds.W+0.5 < auditMobileMinHit || opt.Bounds.H+0.5 < auditMobileMinHit {
					t.Fatalf("target option below touch hit side: %+v", opt.Bounds)
				}
				assertMobileLongQuestionModal(t, tt, winW, winH)
				if got := mobileSheetButton(t, tt, "Dismiss").Bounds; got != dismissBefore.Bounds {
					t.Fatalf("Dismiss moved while options scrolled: %+v -> %+v", dismissBefore.Bounds, got)
				}
				if got := mobileSheetButton(t, tt, primaryLabel).Bounds; got != primaryBefore.Bounds {
					t.Fatalf("%s moved while options scrolled: %+v -> %+v", primaryLabel, primaryBefore.Bounds, got)
				}

				if err := tt.Click(label); err != nil {
					t.Fatalf("tap option %s: %v", label, err)
				}
				if page < 6 {
					nextText := fmt.Sprintf("Question %d text?", page+1)
					awaitApproval(t, harness, func(tt *ui.Tester) bool { return tt.HasText(nextText) },
						"the next question page after tapping an option")
				}
			}

			deadline := time.Now().Add(5 * time.Second)
			for harness.fake.postHits("/reply") < 1 && time.Now().Before(deadline) {
				tt.Frame()
				time.Sleep(5 * time.Millisecond)
			}
			if harness.fake.postHits("/reply") != 1 {
				t.Fatalf("expected one question reply POST, got %d", harness.fake.postHits("/reply"))
			}
			var posted struct {
				Answers [][]string `json:"answers"`
			}
			if err := json.Unmarshal([]byte(harness.fake.lastPost("/reply")), &posted); err != nil {
				t.Fatalf("decode mobile reply body: %v", err)
			}
			if len(posted.Answers) != 7 {
				t.Fatalf("mobile answers = %v, want 7 arrays", posted.Answers)
			}
			for i, a := range posted.Answers {
				want := fmt.Sprintf("Option %d-11", i)
				if len(a) != 1 || a[0] != want {
					t.Errorf("answers[%d] = %v, want [%s]", i, a, want)
				}
			}
		})
	}
}
