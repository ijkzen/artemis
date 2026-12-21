package mobileui

import (
	"net/http"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

// queueReorderSync is the busy fixture with three queued prompts waiting,
// so a drag can rewrite the send order.
func queueReorderSync() string {
	sync := strings.Replace(wireSessionSync(),
		`"inbox": [],`,
		`"inbox": [
	    {"id":"qb_1","messageID":"`+wireUserMsg+`","delivery":"queue","state":"pending","created":5},
	    {"id":"qb_2","messageID":"msg_q_2","delivery":"queue","state":"pending","created":6},
	    {"id":"qb_3","messageID":"msg_q_3","delivery":"queue","state":"pending","created":7}
	  ],`, 1)
	sync = strings.Replace(sync,
		`{"id":"`+wireUserMsg+`","role":"user","text":"fix the failing test","status":"complete","created":5},`,
		`{"id":"`+wireUserMsg+`","role":"user","text":"first queued","status":"complete","created":5},`+
			`{"id":"msg_q_2","role":"user","text":"second queued","status":"complete","created":6},`+
			`{"id":"msg_q_3","role":"user","text":"third queued","status":"complete","created":7},`, 1)
	return sync
}

// TestQueuePanelDragReorders protects the touch panel's parity with the
// desktop: dragging one row onto another rewrites the send order through
// the reorder call.
func TestQueuePanelDragReorders(t *testing.T) {
	h := newMobileHarnessSync(t, queueReorderSync(), "")
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions/"+wireSession+"/inbox/reorder",
		http.StatusNoContent, `{}`)
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		return tt.HasText("first queued") && tt.HasText("second queued") && tt.HasText("third queued")
	}, "the three queued rows")

	// Drive the drag the list arms: the gesture itself is the platform
	// list's own tested elsewhere; the shell's contract is the splice and
	// the reorder call. Dropping the second row on the first moves it
	// before the first (to names the row the dragged go before).
	if h.m.composer.queueList.Reorder == nil {
		t.Fatalf("the panel's reorder is not wired")
	}
	h.m.composer.queueList.Reorder([]int{1}, 0)
	h.tt.Frame()
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		return h.fake.postHits("/reorder") == 1
	}, "the reorder call")
	body := h.fake.lastPost("/reorder")
	if !strings.Contains(body, `"items":["qb_2","qb_1","qb_3"]`) {
		t.Errorf("the reordered IDs = %s, want qb_2 first", body)
	}
}
