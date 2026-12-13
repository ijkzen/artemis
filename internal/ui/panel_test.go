package ui

import (
	"fmt"
	"strings"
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
		// Registered animations (the terminal panel's open and close)
		// run on the tester's clock, which only Advance moves.
		h.tt.Advance(10 * time.Millisecond)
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

// The file tree consumes the listing's nextCursor: a directory wider than
// one page shows its first page with a load-more affordance, and the
// follow-up page appends the rest without refetching the first.
func TestShellFilesTabPagesADirectory(t *testing.T) {
	h := newDesktopHarness(t)
	var page1, page2 strings.Builder
	page1.WriteString(`{"items":[`)
	for i := 0; i < 50; i++ {
		if i > 0 {
			page1.WriteString(",")
		}
		fmt.Fprintf(&page1, `{"name":"file-%03d.go","kind":"file","size":%d}`, i, i)
	}
	page1.WriteString(`],"nextCursor":"NQ"}`)
	page2.WriteString(`{"items":[`)
	for i := 50; i < 60; i++ {
		if i > 50 {
			page2.WriteString(",")
		}
		fmt.Fprintf(&page2, `{"name":"file-%03d.go","kind":"file","size":%d}`, i, i)
	}
	page2.WriteString(`]}`)
	h.fake.setFilesPage("", "", page1.String())
	h.fake.setFilesPage("", "NQ", page2.String())
	forgetFetchedFiles(h.d)
	tt := h.tt

	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("file-000.go") },
		"the listing's first page to show")
	if !tt.HasText("More in root") {
		t.Errorf("the wider-than-one-page directory lost its load-more affordance: %q", tt.Texts())
	}
	firstHits := h.fake.getHits("/api/v1/workspaces/" + wireWorkspace + "/files")
	if err := tt.Click("More in root"); err != nil {
		t.Fatalf("load the next page: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("file-059.go") },
		"the listing's last page to show")
	if tt.HasText("More in root") {
		t.Errorf("the exhausted directory still offers a page: %q", tt.Texts())
	}
	if got := h.fake.getHits("/api/v1/workspaces/" + wireWorkspace + "/files"); got != firstHits+1 {
		t.Errorf("the follow-up page refetched the listing: %d then %d", firstHits, got)
	}
}

// A nested directory whose page fetch failed keeps its loaded rows and its
// load-more affordance, and the retry recovers: neither the error nor the
// first-page guard strands the directory.
func TestShellFilesTabRecoversFromAFailedPage(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setFiles("", `{"items":[{"name":"cmd","kind":"directory","size":0}]}`)
	h.fake.setFilesPage("cmd", "", `{"items":[{"name":"a.go","kind":"file","size":1}],"nextCursor":"NQ"}`)
	h.fake.setFilesPage("cmd", "NQ", `{"items":[{"name":"b.go","kind":"file","size":2}]}`)
	h.fake.setFilesFail("cmd", "NQ")
	forgetFetchedFiles(h.d)
	tt := h.tt

	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("cmd") },
		"the root listing to show")
	if err := tt.Click("Open directory cmd"); err != nil {
		t.Fatalf("open cmd: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("a.go") },
		"the first page to show")
	if err := tt.Click("More in cmd"); err != nil {
		t.Fatalf("load the next page: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return tt.HasText("Listing failed") && tt.HasText("a.go") && tt.HasText("More in cmd")
	}, "the failed page to keep its rows and its affordance")
	if tt.HasText("b.go") {
		t.Errorf("the failed page's entries landed: %q", tt.Texts())
	}

	// The retry, with the fake recovered, appends the page. The second
	// page carries another cursor, whose third page the fake refuses: the
	// failure keeps the affordance, and closing and reopening the
	// directory retries the listing past the first-page guard, which
	// yields while a failure stands.
	h.fake.setFilesPage("cmd", "NQ", `{"items":[{"name":"b.go","kind":"file","size":2}],"nextCursor":"Nj"}`)
	h.fake.mu.Lock()
	delete(h.fake.filesFail, "cmd\x00NQ")
	h.fake.mu.Unlock()
	h.fake.setFilesFail("cmd", "Nj")
	if err := tt.Click("More in cmd"); err != nil {
		t.Fatalf("retry the page: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return tt.HasText("b.go") && !tt.HasText("Listing failed") && tt.HasText("More in cmd")
	}, "the retry to recover and offer the next page")
	if err := tt.Click("More in cmd"); err != nil {
		t.Fatalf("load the third page: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return tt.HasText("b.go") && tt.HasText("Listing failed") && tt.HasText("More in cmd")
	}, "the third page's failure to keep the affordance")
	if err := tt.Click("Open directory cmd"); err != nil {
		t.Fatalf("close cmd: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return !tt.HasText("a.go") },
		"the directory to close")
	if err := tt.Click("Open directory cmd"); err != nil {
		t.Fatalf("reopen cmd: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return tt.HasText("a.go") && !tt.HasText("Listing failed")
	}, "the reopened directory to retry its listing")
}
