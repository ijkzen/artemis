package mobileui

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

const wireMobileJob = "job_0192f3a0-7b1c-7d2e-8f3a-123456789abc"

// wireMobileActivitySync is the fixture sync with one running background
// job so the mobile shell builds its activity capsule from the wire.
func wireMobileActivitySync() string {
	started := time.Now().UnixMilli() - 65_000
	return strings.Replace(wireSessionSync(), `"todos": []`,
		`"todos": [],
	  "jobs": [{"id":"`+wireMobileJob+`","sessionID":"`+wireSession+`",
	    "workspaceID":"`+wireWorkspace+`","toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
	    "command":"npm test","workdir":"/repo","shell":"/bin/sh","status":"running",
	    "started":`+fmt.Sprintf("%d", started)+`,"outputBytes":0,"truncated":false,"timedOut":false}]`, 1)
}

// TestMobileTodoCapsuleOpensList protects the mobile shell's todo capsule:
// the authoritative list rides above the composer, opens the shared detail
// popover, and closes on an outside tap.
func TestMobileTodoCapsuleOpensList(t *testing.T) {
	h := newMobileHarnessSync(t, wireTodoSessionSync(), "")
	tt := h.tt
	tt.Frame()
	found := false
	for _, text := range tt.Texts() {
		if strings.HasPrefix(text, "Todos: In progress") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("the todo capsule is missing: %q", tt.Texts())
	}
	clickMobileLabelled(t, tt, "Todos: ")
	tt.Frame()
	overlaySettle(tt)
	if !tt.HasText("Write the changelog") {
		t.Fatalf("the todo popover did not open: %q", tt.Texts())
	}
	tt.ClickAt(5, 5)
	tt.Frame()
	if tt.HasText("Write the changelog") {
		t.Fatalf("an outside tap left the todo popover open: %q", tt.Texts())
	}
}

// TestMobileActivityCapsuleJobOutputAndStop protects the mobile shell's
// activity capsule end to end: a running job opens the shared output modal
// with server output, and the modal's stop control posts the job's cancel.
func TestMobileActivityCapsuleJobOutputAndStop(t *testing.T) {
	h := newMobileHarnessSync(t, wireMobileActivitySync(), "")
	h.fake.setRoute(http.MethodGet,
		"/api/v1/sessions/"+wireSession+"/jobs/"+wireMobileJob, http.StatusOK,
		`{"id":"`+wireMobileJob+`","sessionID":"`+wireSession+`","workspaceID":"`+wireWorkspace+`",
		  "toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc","command":"npm test",
		  "workdir":"/repo","shell":"/bin/sh","status":"running","started":5,
		  "outputBytes":15,"truncated":false,"timedOut":false,"output":"streamed output"}`)
	h.fake.setRoute(http.MethodPost,
		"/api/v1/sessions/"+wireSession+"/jobs/"+wireMobileJob+"/cancel", http.StatusAccepted, `{}`)
	tt := h.tt
	tt.Frame()
	clickMobileLabelled(t, tt, "Activity: Active 1")
	tt.Frame()
	overlaySettle(tt)
	if !tt.HasText("npm test") {
		t.Fatalf("the activity popover is missing the job: %q", tt.Texts())
	}
	clickMobileLabelled(t, tt, "View output for npm test")
	tt.Frame()
	deadline := time.Now().Add(5 * time.Second)
	for !tt.HasText("streamed output") {
		if time.Now().After(deadline) {
			t.Fatalf("the job output modal never showed output: %q", tt.Texts())
		}
		time.Sleep(10 * time.Millisecond)
		tt.Frame()
	}
	// Cancel from the output modal posts the job's cancel route.
	if err := tt.Click("Cancel the job"); err != nil {
		t.Fatalf("click cancel: %v", err)
	}
	tt.Frame()
	deadline = time.Now().Add(5 * time.Second)
	for h.fake.postHits("/cancel") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the cancel never reached the server")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// clickMobileLabelled clicks the first element whose accessible label starts
// with prefix, the touch shell's analogue of the desktop click helper.
func clickMobileLabelled(t *testing.T, tt interface {
	Texts() []string
	Click(string) error
}, prefix string) {
	t.Helper()
	for _, text := range tt.Texts() {
		if !strings.HasPrefix(text, prefix) {
			continue
		}
		if err := tt.Click(text); err == nil {
			return
		}
	}
	t.Fatalf("no element labelled %q: %q", prefix, tt.Texts())
}

// TestMobileSessionListHidesChildSessions protects the left/list parity: a
// subagent child session is not a row in the workspace's session list; it
// opens from the activity capsule instead.
func TestMobileSessionListHidesChildSessions(t *testing.T) {
	h := newMobileHarness(t)
	tt := h.tt
	h.openWorkspacesPage()
	tt.Frame()
	if err := tt.Click("Workspace repo"); err != nil {
		t.Fatalf("open the session list: %v", err)
	}
	tt.Frame()
	deadline := time.Now().Add(5 * time.Second)
	for {
		tt.Frame()
		if tt.HasText("Wire test") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the session list never rendered the root session: %q", tt.Texts())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if tt.HasText("Child run") {
		t.Fatalf("a child session shows in the mobile session list: %q", tt.Texts())
	}
}
