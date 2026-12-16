package mobileui

import (
	"testing"
)

// wireTodoSessionSync carries one todo in each working state, so the
// details sheet's status words and dot colors can be checked against the
// wire's snake_case statuses.
func wireTodoSessionSync() string {
	return `{
	  "session": {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	    "title":"Wire test","status":"idle","agentID":"build","model":"openai/gpt-test","depth":0,"created":5,"updated":9},
	  "watermark": 100,
	  "messages": [
	    {"id":"` + wireUserMsg + `","role":"user","text":"hello","status":"complete","created":4},
	    {"id":"` + wireReplyMsg + `","role":"assistant","text":"done","status":"complete","created":6}
	  ],
	  "inbox": [],
	  "questions": [],
	  "todos": [
	    {"id":"todo_1","content":"Fix the failing test","status":"in_progress"},
	    {"id":"todo_2","content":"Write the changelog","status":"pending"}
	  ],
	  "compactions": []
	}`
}

// TestMobileDetailsShowsInProgressTodo protects the details sheet's status
// words: the sheet read the wire's in_progress as its old in-progress
// literal, so a running todo showed its raw status string and the wrong
// dot color.
func TestMobileDetailsShowsInProgressTodo(t *testing.T) {
	h := newMobileHarnessSync(t, wireTodoSessionSync(), "")
	tt := h.tt
	tt.Frame()
	if err := tt.Click("Session details"); err != nil {
		t.Fatalf("open the details sheet: %v", err)
	}
	tt.Frame()
	if !tt.HasText("In progress") {
		t.Fatalf("the in-progress todo shows its raw status: %q", tt.Texts())
	}
	if !tt.HasText("Pending") {
		t.Errorf("the pending todo lost its status word: %q", tt.Texts())
	}
	if tt.HasText("in_progress") {
		t.Errorf("a raw status string leaked into the sheet: %q", tt.Texts())
	}
}
