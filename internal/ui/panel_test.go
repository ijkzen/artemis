package ui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// Files-tab fixtures: the wire shapes of the workspace files endpoints.
//
//	filesTreeFixture lists the root with one directory and two files.
//	filesCmdFixture lists the directory's child directory.
//	filesLibFixture lists the child directory's file.

func filesTreeFixture() string {
	return `{"items":[` +
		`{"name":"cmd","kind":"directory","size":0},` +
		`{"name":"main.go","kind":"file","size":28},` +
		`{"name":"notes.txt","kind":"file","size":2}]}`
}

func filesCmdFixture() string {
	return `{"items":[{"name":"lib","kind":"directory","size":0}]}`
}

func filesLibFixture() string {
	return `{"items":[{"name":"lib.go","kind":"file","size":12}]}`
}

func filesMainPage1() string {
	return `{"path":"main.go","size":4096,"text":"package main\n\nfunc main() {\n","nextCursor":"NDk5Mg"}`
}

func filesMainPage2() string {
	return `{"path":"main.go","size":4096,"text":"}\n","nextCursor":"ODk5Mg"}`
}

func filesMainPage3() string {
	return `{"path":"main.go","size":4096,"text":"the end\n"}`
}

// awaitPanel frames until want holds, for a fetch to land.
func awaitPanel(t *testing.T, h *desktopHarness, want func(*ui.Tester) bool, describe string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		h.tt.Frame()
		if want(h.tt) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("never %s: %q", describe, h.tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The Files tab walks the workspace lazily: the root lists at once, opening
// a directory fetches its children once, and opening a file pages its text.
func TestShellFilesTabWalksTheTree(t *testing.T) {
	h := newDesktopHarness(t)
	fake := h.fake
	fake.setFiles("", filesTreeFixture())
	fake.setFiles("cmd", filesCmdFixture())
	fake.setFiles("cmd/lib", filesLibFixture())
	fake.setFileContent("main.go", "", filesMainPage1())
	fake.setFileContent("main.go", "NDk5Mg", filesMainPage2())
	fake.setFileContent("main.go", "ODk5Mg", filesMainPage3())
	forgetFetchedFiles(h.d)
	tt := h.tt

	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("cmd") },
		"the root listing to show")
	if !tt.HasText("main.go") || !tt.HasText("notes.txt") {
		t.Errorf("the root listing is incomplete: %q", tt.Texts())
	}

	// The root fetched once; a reframe does not refetch.
	rootHits := fake.getHits("/api/v1/workspaces/" + wireWorkspace + "/files")
	tt.Frame()
	if got := fake.getHits("/api/v1/workspaces/" + wireWorkspace + "/files"); got != rootHits {
		t.Errorf("the root refetched on a reframe: %d then %d", rootHits, got)
	}

	// Opening the directory fetches its children.
	if err := tt.Click("Open directory cmd"); err != nil {
		t.Fatalf("open cmd: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("lib") },
		"the directory's children to show")
	cmdHits := fake.getHits("/api/v1/workspaces/" + wireWorkspace + "/files")

	// Closing and reopening the directory does not refetch it.
	if err := tt.Click("Open directory cmd"); err != nil {
		t.Fatalf("close cmd: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return !tt.HasText("Open directory cmd/lib") },
		"the directory to close")
	if err := tt.Click("Open directory cmd"); err != nil {
		t.Fatalf("reopen cmd: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("Open directory cmd/lib") },
		"the directory to reopen")
	if got := fake.getHits("/api/v1/workspaces/" + wireWorkspace + "/files"); got != cmdHits {
		t.Errorf("reopening refetched the directory: %d then %d", cmdHits, got)
	}

	// Opening the file pages its text.
	if err := tt.Click("Open file main.go"); err != nil {
		t.Fatalf("open main.go: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("func main()") },
		"the file's first page to show")
	if !tt.HasText("Load more") {
		t.Errorf("the paged viewer is missing its next page: %q", tt.Texts())
	}
	// The second page.
	if err := tt.Click("Load more"); err != nil {
		t.Fatalf("load more: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("}") },
		"the file's second page to show")
	// The third page ends the file and the Load more affordance.
	if err := tt.Click("Load more"); err != nil {
		t.Fatalf("load more again: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return tt.HasText("the end") && !tt.HasText("Load more")
	}, "the file's last page to show")
	if tt.HasText("Load more") {
		t.Errorf("the viewer offers a page past the end: %q", tt.Texts())
	}
}

// A file the agent's diff names is reachable from the Changes tab: the
// grouped diff renders read-only, the staged-revert banner commits or
// cancels, and the todo projection renders. (Slice 4 covers the details;
// this one pins the tab frame.)
func TestShellChangesTabPlaceholderIsGone(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("Context panel") },
		"the panel to show")
	if err := tt.Click("Changes"); err != nil {
		t.Fatalf("switch to Changes: %v", err)
	}
	tt.Frame()
	if tt.HasText("No changes") {
		t.Errorf("the Changes tab still shows its placeholder: %q", tt.Texts())
	}
	if !tt.HasText("No staged changes") {
		t.Errorf("the Changes tab lost its empty state: %q", tt.Texts())
	}
}

// forgetFetchedFiles resets the Files tab's tree, the way the suite resets
// the model and command fetches: a test scripts the listings after the
// harness's first frame, then watches the fetch run.
func forgetFetchedFiles(d *Desktop) {
	d.mu.Lock()
	d.filesPanel = nil
	d.mu.Unlock()
}
