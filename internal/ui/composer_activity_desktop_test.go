package ui

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

const wireActivityJob = "job_0192f3a0-7b1c-7d2e-8f3a-123456789abc"

// wireActivitySessionSync is the fixture sync with one running background
// job in it, so the shell builds the activity capsule from the wire.
func wireActivitySessionSync() string {
	return strings.Replace(wireSessionSync(), `"todos": []`,
		`"todos": [],
	  "jobs": [{"id":"`+wireActivityJob+`","sessionID":"`+wireSession+`",
	    "workspaceID":"`+wireWorkspace+`","toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
	    "command":"npm test","workdir":"/repo","shell":"/bin/sh","status":"running",
	    "started":`+fmt.Sprintf("%d", time.Now().UnixMilli()-65_000)+`,"outputBytes":0,"truncated":false,"timedOut":false}]`, 1)
}

// TestDesktopActivityOpensJobOutput protects the desktop end-to-end row
// interaction: the capsule's row opens the shared output modal, which fetches
// the job detail from the server and renders its bounded output.
func TestDesktopActivityOpensJobOutput(t *testing.T) {
	h := newDesktopHarnessFull(t, wireActivitySessionSync(), "", "")
	h.fake.setRoute(http.MethodGet,
		"/api/v1/sessions/"+wireSession+"/jobs/"+wireActivityJob, http.StatusOK,
		`{"id":"`+wireActivityJob+`","sessionID":"`+wireSession+`","workspaceID":"`+wireWorkspace+`",
		  "toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc","command":"npm test",
		  "workdir":"/repo","shell":"/bin/sh","status":"running","started":5,
		  "outputBytes":15,"truncated":false,"timedOut":false,"output":"streamed output"}`)
	tt := h.tt
	tt.Frame()
	clickLabelled(t, tt, "Activity: Active 1")
	tt.Frame()
	overlaySettle(tt)
	if !tt.HasText("npm test") {
		t.Fatalf("the activity popover is missing the job: %q", tt.Texts())
	}
	clickLabelled(t, tt, "View output for npm test")
	tt.Frame()
	deadline := time.Now().Add(5 * time.Second)
	for !tt.HasText("streamed output") {
		if time.Now().After(deadline) {
			t.Fatalf("the job output modal never showed the output; texts %q", tt.Texts())
		}
		time.Sleep(10 * time.Millisecond)
		tt.Frame()
	}
	// Escape dismisses the modal through the shared Modal helper.
	tt.Key(0, ui.KeyEscape)
	overlaySettle(tt)
	if tt.HasText("streamed output") {
		t.Fatalf("Escape left the job output modal open: %q", tt.Texts())
	}
}

// TestComposerActivitySummaryModel pins the derived counts the capsule reads.
func TestComposerActivitySummaryModel(t *testing.T) {
	t.Parallel()
	activity := clientcore.SessionActivity{
		Jobs: []clientcore.ActivityJob{
			{ID: "j1", Status: clientcore.ActivityRunning, StartedAt: 10},
			{ID: "j2", Status: clientcore.ActivityCompleted, EndedAt: 20},
			{ID: "j3", Status: clientcore.ActivityFailed, EndedAt: 30},
			{ID: "j4", Status: clientcore.ActivityStopped, EndedAt: 40},
		},
		Subagents: []clientcore.ActivitySubagent{
			{ChildSessionID: "s1", Status: clientcore.ActivityRunning, StartedAt: 15},
			{ChildSessionID: "s2", Status: clientcore.ActivityFailed, EndedAt: 35},
		},
	}
	view := clientui.DeriveActivity(activity)
	if view.Running != 2 || view.Success != 1 || view.Failed != 2 || view.Stopped != 1 {
		t.Fatalf("summary = %+v, want 2 running, 1 success, 2 failed, 1 stopped", view)
	}
	activity.SummaryDismissedAt = 25
	view = clientui.DeriveActivity(activity)
	if view.Running != 2 || view.Success != 0 || view.Failed != 2 || view.Stopped != 1 {
		// Ended rows at or before 25 (j2 completed at 20) are hidden; j3/j4
		// ended after the boundary remain visible.
		t.Fatalf("dismissed summary = %+v, want completed at 20 hidden", view)
	}
}
