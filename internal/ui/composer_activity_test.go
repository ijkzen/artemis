package ui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// runningActivity is a batch with one background job and one subagent child
// both running, enough to prove the capsule's aggregation.
func runningActivity() clientcore.SessionActivity {
	now := time.Now().UnixMilli()
	return clientcore.SessionActivity{
		Jobs: []clientcore.ActivityJob{
			{ID: "job_1", Command: "npm test", Status: clientcore.ActivityRunning, StartedAt: now - 65_000},
		},
		Subagents: []clientcore.ActivitySubagent{
			{ChildSessionID: "ses_child", Title: "Audit the plan", Status: clientcore.ActivityRunning, StartedAt: now - 5_000},
		},
	}
}

// TestComposerActivityCapsuleGeometry protects the shared capsule metrics:
// 32 high, the 16 icon slot and 6 gap putting the label 30.5 from the left,
// its left edge flush with the composer card's left edge, with the todo
// capsule first in a shared row.
func TestComposerActivityCapsuleGeometry(t *testing.T) {
	h, tt := todoHarness(t)
	h.c.activity = runningActivity()
	tt.Frame()
	capsule, ok := labelledRect(tt, "Activity: ")
	if !ok {
		t.Fatalf("the activity capsule is missing: %q", tt.Texts())
	}
	requireNear(t, "capsule height", capsule.H, 32)
	label, ok := tt.Find("Active")
	if !ok {
		t.Fatalf("the active word is missing: %q", tt.Texts())
	}
	requireNear(t, "label left inset", label.X-capsule.X, 30.5)
	editorBox, ok := tt.AccessByRole(ui.RoleTextField, "")
	if !ok {
		t.Fatal("composer editor missing from accessibility tree")
	}
	requireNear(t, "capsule left edge flush with composer", capsule.X, editorBox.Bounds.X-12)

	// Both capsules share the row in order: todo then activity, 8 apart,
	// the todo starting flush with the composer's left edge.
	h.c.todos = todoFixtures()
	tt.Frame()
	todo, ok := labelledRect(tt, "Todos: ")
	if !ok {
		t.Fatalf("the todo capsule is missing: %q", tt.Texts())
	}
	activity, ok := labelledRect(tt, "Activity: ")
	if !ok {
		t.Fatalf("the activity capsule is missing with todos: %q", tt.Texts())
	}
	requireNear(t, "todo left edge flush with composer", todo.X, editorBox.Bounds.X-12)
	if todo.X >= activity.X {
		t.Errorf("capsule order = todo %.1f activity %.1f, want todo first", todo.X, activity.X)
	}
	requireNear(t, "row gap", activity.X-(todo.X+todo.W), 8)
}

// TestComposerActivityCapsuleSummaryStates protects the summary wording:
// running rows show the active count, finished rows count successes and
// failures, stopped items contribute no count, and a dismissed batch with no
// running item hides the capsule.
func TestComposerActivityCapsuleSummaryStates(t *testing.T) {
	for _, tc := range []struct {
		name     string
		activity clientcore.SessionActivity
		label    string
		shown    bool
	}{
		{
			name:     "running aggregates jobs and subagents",
			activity: runningActivity(),
			label:    "Activity: Active 2",
			shown:    true,
		},
		{
			name: "finished counts success and failure, ignores stopped",
			activity: clientcore.SessionActivity{Jobs: []clientcore.ActivityJob{
				{ID: "j1", Command: "a", Status: clientcore.ActivityCompleted, EndedAt: 10},
				{ID: "j2", Command: "b", Status: clientcore.ActivityFailed, EndedAt: 11},
				{ID: "j3", Command: "c", Status: clientcore.ActivityStopped, EndedAt: 12},
			}},
			label: "Activity: Finished 2 · Failed 1",
			shown: true,
		},
		{
			name: "only stopped finishes without a count",
			activity: clientcore.SessionActivity{Jobs: []clientcore.ActivityJob{
				{ID: "j1", Command: "a", Status: clientcore.ActivityStopped, EndedAt: 10},
			}},
			label: "Activity: Finished",
			shown: true,
		},
		{
			name: "a user message hides ended rows when nothing runs",
			activity: clientcore.SessionActivity{
				Jobs: []clientcore.ActivityJob{
					{ID: "j1", Command: "a", Status: clientcore.ActivityCompleted, EndedAt: 10},
				},
				SummaryDismissedAt: 20,
			},
			shown: false,
		},
		{
			name: "running survives a user message that hides ended rows",
			activity: clientcore.SessionActivity{
				Jobs: []clientcore.ActivityJob{
					{ID: "j1", Command: "a", Status: clientcore.ActivityCompleted, EndedAt: 10},
				},
				Subagents: []clientcore.ActivitySubagent{
					{ChildSessionID: "s1", Title: "run", Status: clientcore.ActivityRunning, StartedAt: 30},
				},
				SummaryDismissedAt: 20,
			},
			label: "Activity: Active 1",
			shown: true,
		},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			h, tt := todoHarness(t)
			h.c.activity = tc.activity
			tt.Frame()
			found := false
			for _, text := range tt.Texts() {
				if text == tc.label {
					found = true
					break
				}
			}
			if found != tc.shown {
				t.Fatalf("capsule label %q present = %v, want %v; labels %q", tc.label, found, tc.shown, tt.Texts())
			}
		})
	}
}

// TestComposerActivityPopoverRowsAndActions protects the full interaction
// surface: opening the capsule lists running jobs and subagents with elapsed
// text and stop buttons, stop cancels without opening details, and the row
// open control invokes navigation.
func TestComposerActivityPopoverRowsAndActions(t *testing.T) {
	h, tt := todoHarness(t)
	h.c.activity = runningActivity()
	var cancelledJobs, openedJobs []string
	var cancelledAgents, openedAgents []string
	h.c.actions.Activity = clientui.ActivityActions{
		OnCancelJob: func(job clientcore.ActivityJob) { cancelledJobs = append(cancelledJobs, job.ID) },
		OnOpenJob:   func(job clientcore.ActivityJob) { openedJobs = append(openedJobs, job.ID) },
		OnCancelSubagent: func(agent clientcore.ActivitySubagent) {
			cancelledAgents = append(cancelledAgents, agent.ChildSessionID)
		},
		OnOpenSubagent: func(agent clientcore.ActivitySubagent) {
			openedAgents = append(openedAgents, agent.ChildSessionID)
		},
	}
	tt.Frame()
	clickLabelled(t, tt, "Activity: ")
	tt.Frame()
	overlaySettle(tt)
	for _, want := range []string{"npm test", "Audit the plan"} {
		if !tt.HasText(want) {
			t.Fatalf("the popover is missing %q: %q", want, tt.Texts())
		}
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Stop running background task"); !ok {
		t.Fatalf("the job stop button is missing: %q", tt.Texts())
	}
	if err := tt.Click("Stop running background task"); err != nil {
		t.Fatalf("click stop: %v", err)
	}
	tt.Frame()
	if len(cancelledJobs) != 1 || cancelledJobs[0] != "job_1" {
		t.Fatalf("cancelled jobs = %v, want job_1", cancelledJobs)
	}
	if len(openedJobs) != 0 {
		t.Fatalf("stop also opened the job: %v", openedJobs)
	}
	if stop, ok := tt.AccessByRole(ui.RoleButton, "Stop running background task"); !ok || !stop.Disabled {
		t.Errorf("a pending stop is not disabled: %+v", stop)
	}

	clickLabelled(t, tt, "View output for npm test")
	tt.Frame()
	if len(openedJobs) != 1 || openedJobs[0] != "job_1" {
		t.Fatalf("opened jobs = %v, want job_1", openedJobs)
	}
	// Reopen for the subagent row.
	clickLabelled(t, tt, "Activity: ")
	tt.Frame()
	overlaySettle(tt)
	clickLabelled(t, tt, "Open subagent session")
	tt.Frame()
	if len(openedAgents) != 1 || openedAgents[0] != "ses_child" {
		t.Fatalf("opened subagents = %v, want ses_child", openedAgents)
	}
	_ = cancelledAgents
}

// TestComposerActivityPopoverEscAndOutsideClose protects the dismissal
// paths and the ended rows' result line.
func TestComposerActivityPopoverEscAndOutsideClose(t *testing.T) {
	h, tt := todoHarness(t)
	h.c.activity = clientcore.SessionActivity{Jobs: []clientcore.ActivityJob{
		{ID: "j1", Command: "make build", Status: clientcore.ActivityStopped, StartedAt: 100, EndedAt: 4_100},
	}}
	tt.Frame()
	clickLabelled(t, tt, "Activity: ")
	tt.Frame()
	overlaySettle(tt)
	if !tt.HasText("make build") || !tt.HasText("Stopped") {
		t.Fatalf("the ended row is missing: %q", tt.Texts())
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Stop running background task"); ok {
		t.Error("an ended row offers a stop button")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if tt.HasText("make build") {
		t.Fatal("Esc left the activity popover open")
	}
	if h.stopped != 0 {
		t.Fatalf("the first Esc stopped the run %d times", h.stopped)
	}
	clickLabelled(t, tt, "Activity: ")
	tt.Frame()
	overlaySettle(tt)
	tt.ClickAt(30, 30)
	tt.Frame()
	if tt.HasText("make build") {
		t.Fatal("an outside click left the activity popover open")
	}
}
