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

// awaitPanel frames until want holds, for a fetch to land.
func awaitPanel(t *testing.T, h *desktopHarness, want func(*ui.Tester) bool, describe string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		// Registered animations (the terminal panel's open and close)
		// run on the tester's clock, which only Advance moves. Step in
		// 50ms slices so the animation settles in a few frames instead of
		// burning a full settle loop every 10ms on a heavy tree.
		h.tt.Advance(50 * time.Millisecond)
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

// openPaneOn opens the side pane with one tab kind. The pane is closed on
// a fresh shell, so the tab tests open it the way a user's first action
// does and wait through the open animation.
func openPaneOn(t *testing.T, h *desktopHarness, kind string) {
	t.Helper()
	h.d.mu.Lock()
	h.d.paneOpen = true
	h.d.mu.Unlock()
	h.d.openPaneWith(kind)
	// Start the open motion, run it out on the tester's clock in one step,
	// and render the settled split. Spinning frame by frame on a heavy tree
	// burns the real-time deadline before the animation finishes on a loaded
	// CI runner.
	h.tt.Frame()
	h.tt.Advance(paneAnimation + 20*time.Millisecond)
	h.tt.Frame()
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("Side pane") },
		"the side pane to open")
}

// forgetFetchedFiles resets the Files tab's tree, the way the suite resets
// the model and command fetches: a test scripts the listings after the
// harness's first frame, then watches the fetch run.
func forgetFetchedFiles(d *Desktop) {
	d.mu.Lock()
	d.filesPanel = nil
	d.mu.Unlock()
}

// The Files tab walks the workspace lazily: the root lists at once, opening
// a directory loads its chain once, and opening a file reads its preview.
func TestShellFilesTabWalksTheTree(t *testing.T) {
	h := newDesktopHarness(t)
	fake := h.fake
	fake.setFiles("", filesTreeFixture())
	fake.setFiles("cmd", filesCmdFixture())
	fake.setFiles("cmd/lib", filesLibFixture())
	fake.setFileContent("main.go", "", `{"path":"main.go","size":420,"text":"package main\n\nfunc main() {\n\tfmt.Println(\"hello\")\n}\n"}`)
	forgetFetchedFiles(h.d)
	openPaneOn(t, h, paneTabFiles)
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

	// Opening the directory loads its single-child chain and compacts the
	// row to cmd/lib, with lib.go under it.
	if err := tt.Click("cmd"); err != nil {
		t.Fatalf("open cmd: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return tt.HasText("cmd/lib") && tt.HasText("lib.go")
	}, "the directory's compacted chain to show")
	cmdHits := fake.getHits("/api/v1/workspaces/" + wireWorkspace + "/files")

	// Closing hides the children; reopening does not refetch the loaded chain.
	if err := tt.Click("cmd/lib"); err != nil {
		t.Fatalf("close cmd/lib: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return !tt.HasText("lib.go") },
		"the directory to close")
	if !tt.HasText("cmd/lib") {
		t.Errorf("the compacted row disappeared on collapse: %q", tt.Texts())
	}
	if err := tt.Click("cmd/lib"); err != nil {
		t.Fatalf("reopen cmd/lib: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("lib.go") },
		"the directory to reopen")
	if got := fake.getHits("/api/v1/workspaces/" + wireWorkspace + "/files"); got != cmdHits {
		t.Errorf("reopening refetched the directory: %d then %d", cmdHits, got)
	}

	// Opening the file shows its line-numbered preview, selects its row,
	// and titles the tab with the file name.
	if err := tt.Click("main.go"); err != nil {
		t.Fatalf("open main.go: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("fmt.Println") },
		"the file preview to show")
	if !tt.HasText("1\n2\n3\n4\n5") {
		t.Errorf("the code preview lost its line numbers: %q", tt.Texts())
	}
	row, ok := tt.AccessByRole(ui.RoleTreeItem, "main.go")
	if !ok || !row.Selected {
		t.Errorf("main.go row selected = %v (found %v), want true", row.Selected, ok)
	}
	if !tt.HasText("Close main.go") {
		t.Errorf("the Files tab title did not follow the open file: %q", tt.Texts())
	}
}

// The file tree consumes the listing's nextCursor: a directory wider than
// one page loads every page itself and shows no load-more row, the way the
// reference's readdir does.
func TestShellFilesTabLoadsEveryPage(t *testing.T) {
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
	openPaneOn(t, h, paneTabFiles)
	tt := h.tt

	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("file-059.go") },
		"the last page to land")
	if tt.HasText("More in root") || tt.HasText("Load more") {
		t.Errorf("the tree exposed the API's page as a load-more row: %q", tt.Texts())
	}
	if got := h.fake.getHits("/api/v1/workspaces/" + wireWorkspace + "/files"); got != 2 {
		t.Errorf("listing hits = %d, want 2 pages", got)
	}
}

// The root error blocks with the reference's notice and the refresh
// command recovers it; a nested listing failure keeps the directory row
// and retries when the directory is reopened.
func TestShellFilesTabSurfacesFailuresAndRecovers(t *testing.T) {
	t.Run("root error with refresh", func(t *testing.T) {
		h := newDesktopHarness(t)
		h.fake.setFilesFail("", "")
		forgetFetchedFiles(h.d)
		openPaneOn(t, h, paneTabFiles)
		tt := h.tt
		awaitPanel(t, h, func(tt *ui.Tester) bool {
			return tt.HasText("Failed to read directory") && tt.HasText("no")
		}, "the root error notice")
		h.fake.setFiles("", filesTreeFixture())
		h.fake.mu.Lock()
		delete(h.fake.filesFail, "\x00")
		h.fake.mu.Unlock()
		if err := tt.Click("Refresh file tree"); err != nil {
			t.Fatalf("click refresh: %v", err)
		}
		awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("main.go") },
			"the refresh to recover the root")
	})

	t.Run("nested directory retries on reopen", func(t *testing.T) {
		h := newDesktopHarness(t)
		h.fake.setFiles("", `{"items":[{"name":"cmd","kind":"directory","size":0}]}`)
		h.fake.setFilesFail("cmd", "")
		forgetFetchedFiles(h.d)
		openPaneOn(t, h, paneTabFiles)
		tt := h.tt
		awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("cmd") },
			"the root listing to show")
		if err := tt.Click("cmd"); err != nil {
			t.Fatalf("open cmd: %v", err)
		}
		awaitPanel(t, h, func(tt *ui.Tester) bool {
			return h.fake.getHits("/api/v1/workspaces/"+wireWorkspace+"/files") >= 2
		}, "the failed directory read")
		// Recover the fake; closing and reopening retries the failed listing.
		h.fake.setFiles("cmd", filesCmdFixture())
		h.fake.setFiles("cmd/lib", filesLibFixture())
		h.fake.mu.Lock()
		delete(h.fake.filesFail, "cmd\x00")
		h.fake.mu.Unlock()
		if err := tt.Click("cmd"); err != nil {
			t.Fatalf("close cmd: %v", err)
		}
		tt.Frame()
		if err := tt.Click("cmd"); err != nil {
			t.Fatalf("reopen cmd: %v", err)
		}
		awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("lib.go") },
			"the reopened directory to retry")
	})
}

// The Files tab's refresh refetches the loaded tree, its More menu copies
// the workspace path, and the navigation toggle hides the directory pane.
func TestShellFilesTabRefreshesCopiesAndTogglesNavigation(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setFiles("", `{"items":[{"name":"cmd","kind":"directory","size":0},`+
		`{"name":"notes.txt","kind":"file","size":2}]}`)
	forgetFetchedFiles(h.d)
	openPaneOn(t, h, paneTabFiles)
	tt := h.tt
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("cmd") },
		"the root listing to show")

	// Refresh reads the root again and shows the new row.
	h.fake.setFiles("", `{"items":[{"name":"added.txt","kind":"file","size":1}]}`)
	hits := h.fake.getHits("/api/v1/workspaces/" + wireWorkspace + "/files")
	if err := tt.Click("Refresh file tree"); err != nil {
		t.Fatalf("click refresh: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("added.txt") },
		"the refreshed root to show")
	if tt.HasText("cmd") || tt.HasText("notes.txt") {
		t.Errorf("the refreshed root kept the old rows: %q", tt.Texts())
	}
	if got := h.fake.getHits("/api/v1/workspaces/" + wireWorkspace + "/files"); got != hits+1 {
		t.Errorf("refresh hits = %d, want %d", got, hits+1)
	}

	// More -> Copy path puts the workspace root on the clipboard.
	if err := tt.Click("More"); err != nil {
		t.Fatalf("open the More menu: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Copy path"); err != nil {
		t.Fatalf("choose Copy path: %v", err)
	}
	if got := tt.Clipboard(); got != "/repo" {
		t.Errorf("clipboard = %q, want /repo", got)
	}

	// Hiding the navigation drops the tree and leaves the preview.
	if err := tt.Click("Hide file navigation"); err != nil {
		t.Fatalf("hide navigation: %v", err)
	}
	tt.Frame()
	if tt.HasText("added.txt") {
		t.Errorf("the tree stayed visible after hiding navigation: %q", tt.Texts())
	}
	if !tt.HasText("Select a file from the navigation") {
		t.Errorf("the preview empty state is missing: %q", tt.Texts())
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Show file navigation"); !ok {
		t.Errorf("the toggle lost its Show label: %q", tt.Texts())
	}
}

// Below the reference's 384-DIP breakpoint the Files tab shows one pane:
// the tree first, the preview after a file is chosen, and the toggle brings
// the navigation back over the preview.
func TestShellFilesTabNarrowPaneShowsOneAtATime(t *testing.T) {
	h := newDesktopHarnessAt(t, wireSessionSync(), 1000, 820)
	h.fake.setFiles("", filesTreeFixture())
	h.fake.setFileContent("main.go", "", `{"path":"main.go","size":30,"text":"package main\n"}`)
	forgetFetchedFiles(h.d)
	openPaneOn(t, h, paneTabFiles)
	tt := h.tt
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("main.go") },
		"the narrow tree to show")
	if tt.HasText("Select a file from the navigation") {
		t.Errorf("the narrow pane shows the preview beside the tree: %q", tt.Texts())
	}
	if err := tt.Click("main.go"); err != nil {
		t.Fatalf("open main.go: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("package main") },
		"the narrow preview to show")
	if tt.HasText("notes.txt") {
		t.Errorf("the narrow pane kept the tree beside the preview: %q", tt.Texts())
	}
	if err := tt.Click("Show file navigation"); err != nil {
		t.Fatalf("show navigation: %v", err)
	}
	tt.Frame()
	if !tt.HasText("notes.txt") {
		t.Errorf("showing navigation did not bring the tree back: %q", tt.Texts())
	}
	if tt.HasText("package main") {
		t.Errorf("the preview stayed beside the navigation: %q", tt.Texts())
	}
}

// The preview's other faces: an empty directory, an empty file, a binary
// file, and a file cut at the 512 KB preview cap.
func TestShellFilesTabPreviewStates(t *testing.T) {
	t.Run("empty directory", func(t *testing.T) {
		h := newDesktopHarness(t)
		h.fake.setFiles("", `{"items":[]}`)
		forgetFetchedFiles(h.d)
		openPaneOn(t, h, paneTabFiles)
		awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("This directory is empty.") },
			"the empty directory notice")
	})

	t.Run("empty file", func(t *testing.T) {
		h := newDesktopHarness(t)
		h.fake.setFiles("", `{"items":[{"name":"blank.txt","kind":"file","size":0}]}`)
		h.fake.setFileContent("blank.txt", "", `{"path":"blank.txt","size":0,"text":""}`)
		forgetFetchedFiles(h.d)
		openPaneOn(t, h, paneTabFiles)
		tt := h.tt
		awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("blank.txt") },
			"the file row")
		if err := tt.Click("blank.txt"); err != nil {
			t.Fatalf("open blank.txt: %v", err)
		}
		awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("File is empty") },
			"the empty file state")
	})

	t.Run("binary file", func(t *testing.T) {
		h := newDesktopHarness(t)
		h.fake.setFiles("", `{"items":[{"name":"blob.bin","kind":"file","size":3}]}`)
		h.fake.setFileContent("blob.bin", "", `{"path":"blob.bin","size":3,"text":"a\u0000b"}`)
		forgetFetchedFiles(h.d)
		openPaneOn(t, h, paneTabFiles)
		tt := h.tt
		awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("blob.bin") },
			"the binary file row")
		if err := tt.Click("blob.bin"); err != nil {
			t.Fatalf("open blob.bin: %v", err)
		}
		awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("binary data") },
			"the binary file state")
	})

	t.Run("partial preview", func(t *testing.T) {
		h := newDesktopHarness(t)
		h.fake.setFiles("", `{"items":[{"name":"big.log","kind":"file","size":999999}]}`)
		h.fake.setFileContent("big.log", "", `{"path":"big.log","size":999999,"text":"first line\n","nextCursor":"NQ"}`)
		forgetFetchedFiles(h.d)
		openPaneOn(t, h, paneTabFiles)
		tt := h.tt
		awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("big.log") },
			"the big file row")
		if err := tt.Click("big.log"); err != nil {
			t.Fatalf("open big.log: %v", err)
		}
		awaitPanel(t, h, func(tt *ui.Tester) bool {
			return tt.HasText("Showing first 512 KB") && tt.HasText("File exceeds the preview limit")
		}, "the partial preview hint and banner")
		if !tt.HasText("first line") {
			t.Errorf("the partial preview lost the read text: %q", tt.Texts())
		}
	})

	t.Run("markdown preview and source", func(t *testing.T) {
		h := newDesktopHarness(t)
		h.fake.setFiles("", `{"items":[{"name":"README.md","kind":"file","size":30}]}`)
		h.fake.setFileContent("README.md", "", `{"path":"README.md","size":30,"text":"# Title\n\nhello **world**\n"}`)
		forgetFetchedFiles(h.d)
		openPaneOn(t, h, paneTabFiles)
		tt := h.tt
		awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("README.md") },
			"the markdown row")
		if err := tt.Click("README.md"); err != nil {
			t.Fatalf("open README.md: %v", err)
		}
		awaitPanel(t, h, func(tt *ui.Tester) bool {
			return tt.HasText("Title") && tt.HasText("hello world")
		}, "the rendered markdown preview")
		if tt.HasText("# Title") {
			t.Errorf("the markdown preview shows raw source: %q", tt.Texts())
		}
		if err := tt.Click("View options"); err != nil {
			t.Fatalf("open the view menu: %v", err)
		}
		tt.Frame()
		if err := tt.Click("Source"); err != nil {
			t.Fatalf("choose Source: %v", err)
		}
		awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("# Title") },
			"the markdown source view")
	})

	t.Run("wrap lines", func(t *testing.T) {
		h := newDesktopHarness(t)
		long := strings.Repeat("0123456789 ", 30)
		h.fake.setFiles("", `{"items":[{"name":"main.go","kind":"file","size":330}]}`)
		h.fake.setFileContent("main.go", "", fmt.Sprintf(
			`{"path":"main.go","size":330,"text":%q}`, long+"\n"))
		forgetFetchedFiles(h.d)
		openPaneOn(t, h, paneTabFiles)
		tt := h.tt
		awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("main.go") },
			"the code row")
		if err := tt.Click("main.go"); err != nil {
			t.Fatalf("open main.go: %v", err)
		}
		awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText(long) },
			"the code preview")
		if err := tt.Click("View options"); err != nil {
			t.Fatalf("open the view menu: %v", err)
		}
		tt.Frame()
		if err := tt.Click("Wrap lines"); err != nil {
			t.Fatalf("choose Wrap lines: %v", err)
		}
		awaitPanel(t, h, func(_ *ui.Tester) bool {
			h.d.mu.Lock()
			defer h.d.mu.Unlock()
			return h.d.filesPanel != nil && h.d.filesPanel.viewWrap
		}, "the wrap preference to turn on")
	})
}
