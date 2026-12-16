package mobileui

import (
	"strings"
	"testing"
	"time"
)

// TestApprovalSheetSlidesIn protects the mobile approval sheet's motion: a
// permission arriving after the shell is up slides its card up from below
// instead of popping it into place.
func TestApprovalSheetSlidesIn(t *testing.T) {
	sync := strings.Replace(wireSessionSync(), `"watermark": 100`, `"watermark": 0`, 1)
	h := newMobileHarnessSync(t, sync, "")
	h.fake.publish(wireEnvelope("permission.asked", wireSession,
		`{"request":{"id":"per_0192f3a0-7b1c-7d2e-8f3a-123456789abc","sessionID":"`+wireSession+`",`+
			`"workspaceID":"`+wireWorkspace+`","toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
			`"tool":"shell","action":"shell","resources":[],"required":false,"reason":"rule","createdAt":11}}`))
	deadline := time.Now().Add(10 * time.Second)
	for {
		proj, ok := h.server.Session(wireSession)
		if ok && len(proj.Permissions) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the pending permission never arrived")
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.tt.Frame()
	if _, ok := h.tt.Access("Confirm"); !ok {
		t.Fatalf("the approval card never showed: %q", h.tt.Texts())
	}
	start, _ := h.tt.Access("Confirm")
	overlaySettle(h.tt)
	rest, ok := h.tt.Access("Confirm")
	if !ok {
		t.Fatal("the approval card disappeared")
	}
	if start.Bounds.Y <= rest.Bounds.Y {
		t.Fatalf("the approval sheet did not slide from below: start %v rest %v", start.Bounds, rest.Bounds)
	}
}
