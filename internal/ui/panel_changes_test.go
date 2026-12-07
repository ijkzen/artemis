package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// Changes-tab fixtures: a staged revert in the session's sync read, and
// the todo projection.

// wireRevertSnapshot is the fixture revert's snapshot ID.
const wireRevertSnapshot = "snap_0192f3a0-7b1c-7d2e-8f3a-123456789abc"

// wireStagedRevertSync is the fixture session's sync read with a staged
// revert: two changed files and a two-file unified diff.
func wireStagedRevertSync() string {
	revert := `{"snapshotID":"` + wireRevertSnapshot + `","step":3,
	  "files":[{"path":"main.go","status":"modified"},{"path":"lib/new.go","status":"added"}],
	  "diff":"diff --git a/main.go b/main.go\nindex 111..222 100644\n--- a/main.go\n+++ b/main.go\n@@ -1,2 +1,3 @@\n package main\n-func old() {}\n+func new() {}\n+// added\n+func extra() {}\ndiff --git a/lib/new.go b/lib/new.go\nnew file mode 100644\nindex 000..333\n--- /dev/null\n+++ b/lib/new.go\n@@ -0,0 +1,1 @@\n+package lib\n",
	  "created":9}`
	return strings.Replace(wireSessionSync(), `"questions": [],`, `"revert": `+revert+`,`, 1)
}

// wireTodoSync is the fixture session's sync read with todos.
func wireTodoSync() string {
	return strings.Replace(wireSessionSync(),
		`"todos": [],`,
		`"todos": [{"id":"todo_a","content":"reproduce the failure","status":"completed"},`+
			`{"id":"todo_b","content":"patch the parser","status":"in-progress"},`+
			`{"id":"todo_c","content":"add a regression test","status":"pending"}],`, 1)
}

// The Changes tab groups the staged revert's diff by file, with the
// additions and deletions colored, and names the plan's files.
func TestShellChangesTabGroupsTheDiff(t *testing.T) {
	h := newDesktopHarnessWith(t, wireStagedRevertSync())
	tt := h.tt
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("staged") },
		"the staged-revert banner to show")
	if err := tt.Click("Changes"); err != nil {
		t.Fatalf("switch to Changes: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("main.go") },
		"the grouped diff to show")
	for _, want := range []string{"lib/new.go", "package lib", "func new() {}", "+func extra() {}", "-func old() {}"} {
		if !tt.HasText(want) {
			t.Errorf("the diff is missing %q: %q", want, tt.Texts())
		}
	}
	if !tt.HasText("2 files") {
		t.Errorf("the banner lost the plan's file count: %q", tt.Texts())
	}
}

// The banner commits the staged revert through the connection.
func TestShellChangesTabCommitsTheRevert(t *testing.T) {
	h := newDesktopHarnessWith(t, wireStagedRevertSync())
	tt := h.tt
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("staged") },
		"the staged-revert banner to show")
	if err := tt.Click("Changes"); err != nil {
		t.Fatalf("switch to Changes: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("Commit revert") },
		"the banner's actions to show")
	if err := tt.Click("Commit revert"); err != nil {
		t.Fatalf("click Commit revert: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for h.fake.postHits("/commit") == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the commit never reached the server")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if body := h.fake.lastPost("/commit"); !strings.Contains(body, wireRevertSnapshot) {
		t.Errorf("the commit lost the snapshot: %s", body)
	}
}

// The banner cancels the staged revert.
func TestShellChangesTabCancelsTheRevert(t *testing.T) {
	h := newDesktopHarnessWith(t, wireStagedRevertSync())
	tt := h.tt
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("staged") },
		"the staged-revert banner to show")
	if err := tt.Click("Changes"); err != nil {
		t.Fatalf("switch to Changes: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("Cancel revert") },
		"the banner's actions to show")
	if err := tt.Click("Cancel revert"); err != nil {
		t.Fatalf("click Cancel revert: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if h.fake.deleteHits("/revert") > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the cancel never reached the server")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The todo projection renders read-only with its statuses.
func TestShellTodosTabRendersTheProjection(t *testing.T) {
	h := newDesktopHarnessWith(t, wireTodoSync())
	tt := h.tt
	if err := tt.Click("Todos"); err != nil {
		t.Fatalf("switch to Todos: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("reproduce the failure") },
		"the todos to show")
	for _, want := range []string{"patch the parser", "add a regression test", "completed", "in-progress", "pending"} {
		if !tt.HasText(want) {
			t.Errorf("the todos are missing %q: %q", want, tt.Texts())
		}
	}
}

// splitDiffGroups is the grouped diff's splitter: each file's hunks stay
// together, the index lines drop, and a deleted file's group names the
// deleted path.
func TestSplitDiffGroups(t *testing.T) {
	diff := "diff --git a/main.go b/main.go\nindex 111..222 100644\n--- a/main.go\n+++ b/main.go\n@@ -1,2 +1,3 @@\n package main\n-func old() {}\n+func new() {}\ndiff --git a/gone.txt b/gone.txt\ndeleted file mode 100644\nindex 333..000\n--- a/gone.txt\n+++ /dev/null\n@@ -1 +0,0 @@\n-byeeee\n"
	groups := splitDiffGroups(diff)
	if len(groups) != 2 {
		t.Fatalf("groups = %d (%+v), want 2", len(groups), groups)
	}
	if groups[0].file != "main.go" || groups[1].file != "gone.txt" {
		t.Errorf("files = %q, %q", groups[0].file, groups[1].file)
	}
	if len(groups[0].lines) != 6 || groups[0].lines[0] != "--- a/main.go" {
		t.Errorf("first group's lines = %v", groups[0].lines)
	}
	if len(groups[1].lines) != 6 || groups[1].lines[4] != "-byeeee" {
		t.Errorf("second group's lines = %q", groups[1].lines)
	}
}
