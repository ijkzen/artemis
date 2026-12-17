package ui

import (
	"os"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// TestSnapshotComposerStatusReview writes the activity capsule's states, its
// open popover, and the combined todo + activity row in both themes, plus a
// 200% text frame, so one pass covers the visual review.
func TestSnapshotComposerStatusReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	now := time.Now().UnixMilli()
	running := clientcore.SessionActivity{
		Jobs: []clientcore.ActivityJob{
			{ID: "job_1", Command: "npm test -- --watch=false", Status: clientcore.ActivityRunning, StartedAt: now - 65_000},
		},
		Subagents: []clientcore.ActivitySubagent{
			{ChildSessionID: "ses_child", Title: "Audit the plan", Status: clientcore.ActivityRunning, StartedAt: now - 5_000},
		},
	}
	finished := clientcore.SessionActivity{
		Jobs: []clientcore.ActivityJob{
			{ID: "job_1", Command: "npm test", Status: clientcore.ActivityCompleted, StartedAt: now - 70_000, EndedAt: now - 5_000},
			{ID: "job_2", Command: "npm run lint", Status: clientcore.ActivityFailed, StartedAt: now - 60_000, EndedAt: now - 10_000},
		},
		Subagents: []clientcore.ActivitySubagent{
			{ChildSessionID: "ses_child", Title: "Write the changelog", Status: clientcore.ActivityCompleted, StartedAt: now - 50_000, EndedAt: now - 20_000},
		},
	}
	states := map[string]clientcore.SessionActivity{
		"activity-running":  running,
		"activity-finished": finished,
		"activity-both":     running,
	}
	for name, activity := range states {
		for _, dark := range []bool{false, true} {
			h, tt := newTodoHarness(t, dark)
			h.c.activity = activity
			if name == "activity-both" {
				h.c.todos = todoFixtures()
			}
			tt.Frame()
			theme := "light"
			if dark {
				theme = "dark"
			}
			writeSnapshot(t, dir, name+"-"+theme+".png", tt)
		}
	}

	for _, dark := range []bool{false, true} {
		open, tt := newTodoHarness(t, dark)
		open.c.activity = running
		tt.Frame()
		clickLabelled(t, tt, "Activity: ")
		tt.Frame()
		overlaySettle(tt)
		theme := "light"
		if dark {
			theme = "dark"
		}
		writeSnapshot(t, dir, "activity-popover-"+theme+".png", tt)
	}

	big, bt := newTodoHarness(t, false)
	big.c.todos = todoFixtures()
	big.c.activity = finished
	bt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	bt.Frame()
	writeSnapshot(t, dir, "activity-both-text-200.png", bt)
}
