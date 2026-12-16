package ui

import (
	"os"
	"testing"

	"github.com/egoist/mygo/ui"
)

// filesPanelFixture sets a workspace tree with a nested directory, a
// single-child chain, files, and a symlink, then opens the Files tab.
func filesPanelFixture(t *testing.T) *desktopHarness {
	t.Helper()
	h := newDesktopHarness(t)
	h.fake.setFiles("", `{"items":[`+
		`{"name":"cmd","kind":"directory","size":0},`+
		`{"name":"docs","kind":"directory","size":0},`+
		`{"name":"README.md","kind":"file","size":120},`+
		`{"name":"main.go","kind":"file","size":28},`+
		`{"name":"notes.txt","kind":"file","size":2},`+
		`{"name":"run-link","kind":"link","size":0}]}`)
	h.fake.setFiles("cmd", `{"items":[{"name":"lib","kind":"directory","size":0}]}`)
	h.fake.setFiles("cmd/lib", `{"items":[{"name":"lib.go","kind":"file","size":12}]}`)
	h.fake.setFiles("docs", `{"items":[`+
		`{"name":"guide.md","kind":"file","size":20},`+
		`{"name":"image.png","kind":"file","size":20}]}`)
	h.fake.setFileContent("main.go", "", `{"path":"main.go","size":420,"text":"package main\n\nfunc main() {\n\tfmt.Println(\"hello\")\n}\n"}`)
	h.fake.setFileContent("README.md", "", `{"path":"README.md","size":120,"text":"# Files\n\nRead the **workspace** files here.\n"}`)
	forgetFetchedFiles(h.d)
	openPaneOn(t, h, paneTabFiles)
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("cmd") },
		"the root listing to show")
	return h
}

// TestSnapshotFilesPanelReview writes the Files panel's states for the
// human review loop: the tree and preview, the search filter, and the
// root error/empty/loading notices, in both themes and at 200% text.
func TestSnapshotFilesPanelReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}

	h := filesPanelFixture(t)
	writeSnapshot(t, dir, "files-panel-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "files-panel-dark.png", h.tt)

	// Open a directory and a file: the compacted chain appears, the row is
	// selected, and the preview shows line-numbered code.
	h.tt.SetDark(false)
	h.tt.Frame()
	if err := h.tt.Click("cmd"); err != nil {
		t.Fatalf("expand cmd: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return tt.HasText("cmd/lib") && tt.HasText("lib.go")
	}, "the compacted directory's children to show")
	if err := h.tt.Click("main.go"); err != nil {
		t.Fatalf("open main.go: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return tt.HasText(`fmt.Println("hello")`) && tt.HasText("5")
	}, "the file preview to show")
	writeSnapshot(t, dir, "files-panel-open-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "files-panel-open-dark.png", h.tt)
	h.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	h.tt.Frame()
	writeSnapshot(t, dir, "files-panel-open-text-200.png", h.tt)
	h.tt.SetPreferences(ui.Preferences{})
	h.tt.SetDark(false)
	h.tt.Frame()

	// The search filter: typing narrows the tree and shows the clear action.
	if err := h.tt.Click("Search files"); err != nil {
		t.Fatalf("focus the search field: %v", err)
	}
	h.tt.Type("lib")
	h.tt.Frame()
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("lib.go") },
		"the filtered rows to show")
	writeSnapshot(t, dir, "files-panel-search-light.png", h.tt)
	if err := h.tt.Click("Clear file search"); err != nil {
		t.Fatalf("clear the search: %v", err)
	}
	h.tt.Frame()

	// The Markdown preview.
	if err := h.tt.Click("README.md"); err != nil {
		t.Fatalf("open README.md: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return tt.HasText("Read the workspace files here.")
	}, "the rendered Markdown preview")
	writeSnapshot(t, dir, "files-panel-markdown-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "files-panel-markdown-dark.png", h.tt)
	h.tt.SetDark(false)
	h.tt.Frame()

	// The root error and empty notices.
	errEnv := newDesktopHarness(t)
	errEnv.fake.setFilesFail("", "")
	forgetFetchedFiles(errEnv.d)
	openPaneOn(t, errEnv, paneTabFiles)
	awaitPanel(t, errEnv, func(tt *ui.Tester) bool { return tt.HasText("Failed to read directory") },
		"the root error notice")
	errEnv.tt.SetDark(true)
	errEnv.tt.Frame()
	writeSnapshot(t, dir, "files-panel-error-dark.png", errEnv.tt)

	empty := newDesktopHarness(t)
	empty.fake.setFiles("", `{"items":[]}`)
	forgetFetchedFiles(empty.d)
	openPaneOn(t, empty, paneTabFiles)
	awaitPanel(t, empty, func(tt *ui.Tester) bool { return tt.HasText("This directory is empty.") },
		"the empty notice")
	writeSnapshot(t, dir, "files-panel-empty-light.png", empty.tt)
}
