package clientui_test

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/audit"
)

// filesTestState holds the bindings and recorded callbacks for a FilesPane
// render.
type filesTestState struct {
	query          string
	menuOpen       bool
	viewMenuOpen   bool
	wrap           bool
	markdownSource bool
	width          float32
	toggled        []string
	opened         []string
	refreshed      int
	navToggles     int
	density        clientui.Density
}

// filesPaneTester renders FilesPane at the given size, applying state to data
// each frame so button feedback and text edits land as in the shell.
func filesPaneTester(width, height int, dark bool, data clientui.FilesPaneData, state *filesTestState) *ui.Tester {
	if state.width == 0 {
		state.width = clientui.FilesTreeDefaultWidth
	}
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(clientui.ThemeFor(dark))
		if data.WorkspaceTitle == "" {
			data.WorkspaceTitle = "repo"
		}
		data.TreeWidth = &state.width
		if data.Viewer != nil {
			data.Viewer.Wrap = state.wrap
			data.Viewer.MarkdownSource = state.markdownSource
		}
		clientui.FilesPane(c, float32(width), data, clientui.FilesPaneOptions{
			Query:        &state.query,
			MenuOpen:     &state.menuOpen,
			ViewMenuOpen: &state.viewMenuOpen,
			Density:      state.density,
			OnToggleNav: func() {
				state.navToggles++
			},
			OnRefresh: func() {
				state.refreshed++
			},
			OnToggleDirectory: func(row clientui.FileTreeRow) {
				state.toggled = append(state.toggled, row.Path)
			},
			OnOpenFile: func(row clientui.FileTreeRow) {
				state.opened = append(state.opened, row.Path)
			},
			OnToggleWrap: func() {
				state.wrap = !state.wrap
			},
			OnSetMarkdownSource: func(source bool) {
				state.markdownSource = source
			},
		})
	}, width, height)
	tt.Frame()
	return tt
}

func filesPaneRows() []clientui.FileTreeRow {
	return []clientui.FileTreeRow{
		{Path: "cmd", Name: "cmd", Kind: "directory", Depth: 0, Expanded: true},
		{Path: "cmd/sub", Name: "sub", Kind: "directory", Depth: 1, Expanded: true},
		{Path: "cmd/sub/inner.go", Name: "inner.go", Kind: "file", Depth: 2},
		{Path: "cmd/outer.go", Name: "outer.go", Kind: "file", Depth: 1},
		{Path: "run-link", Name: "run-link", Kind: "link", Depth: 0},
	}
}

// TestFilesPaneGeometryMatchesTheReference locks the measured geometry of
// ZCode's FileManagerPane and WorkspaceFileTree at a wide pane: the 40-DIP
// header with its 28-DIP toggle, the 192-DIP directory pane, the 28-DIP rows
// with 12-DIP indentation, the hierarchy rule, and the code preview's
// gutter/indent.
func TestFilesPaneGeometryMatchesTheReference(t *testing.T) {
	t.Parallel()
	data := clientui.FilesPaneData{
		WorkspaceTitle: "repo",
		WorkspaceRoot:  "/repo",
		Rows:           filesPaneRows(),
		Selected:       "cmd/outer.go",
		NavOpen:        true,
		Viewer: &clientui.FileViewerData{
			Path: "target.go",
			Name: "target.go",
			Text: "package main\n\nfunc main() {}\n",
		},
	}
	tt := filesPaneTester(480, 400, false, data, &filesTestState{})

	// The search field's text starts after the 8-DIP row inset, the box's
	// 8-DIP inset and border, the 14-DIP magnifier, and its 6-DIP gap.
	input, ok := tt.AccessByRole(ui.RoleTextField, "Search files")
	if !ok {
		t.Fatalf("search field missing: %q", tt.Texts())
	}
	wantInputX := clientui.FilesTreeListInsetX + clientui.Hairline + clientui.FilesTreeRowPaddingLeft +
		clientui.FilesSearchIconSize + clientui.Space6
	if input.Bounds.X != wantInputX {
		t.Errorf("search text x = %v, want %v", input.Bounds.X, wantInputX)
	}

	// Header: 40 DIP high, nav toggle 28 DIP centered with 6-DIP inset.
	toggle, ok := tt.AccessByRole(ui.RoleButton, "Hide file navigation")
	if !ok {
		t.Fatalf("nav toggle missing: %q", tt.Texts())
	}
	if toggle.Bounds.W != clientui.FilesNavToggleSize || toggle.Bounds.H != clientui.FilesNavToggleSize {
		t.Errorf("nav toggle = %vx%v, want %vx%v", toggle.Bounds.W, toggle.Bounds.H,
			clientui.FilesNavToggleSize, clientui.FilesNavToggleSize)
	}
	wantToggleY := (clientui.FilesHeaderHeight - clientui.Hairline - clientui.FilesNavToggleSize) / 2
	if toggle.Bounds.X != clientui.FilesNavInsetX || toggle.Bounds.Y != wantToggleY {
		t.Errorf("nav toggle at (%v,%v), want (%v,%v)", toggle.Bounds.X, toggle.Bounds.Y,
			clientui.FilesNavInsetX, wantToggleY)
	}
	if toggle.Expanded != true {
		t.Errorf("nav toggle Expanded = %v, want true while navigation shows", toggle.Expanded)
	}

	// Rows: 28 DIP high, 168 DIP wide inside the 192-DIP directory pane
	// (192 - 2*8 scroll inset - 2*4 row wrapper inset), 28 apart.
	cmd, ok := tt.AccessByRole(ui.RoleTreeItem, "cmd")
	if !ok {
		t.Fatalf("cmd row missing: %q", tt.Texts())
	}
	if cmd.Bounds.H != clientui.FilesTreeRowHeight {
		t.Errorf("row height = %v, want %v", cmd.Bounds.H, clientui.FilesTreeRowHeight)
	}
	wantRowW := clientui.FilesTreeDefaultWidth - 2*clientui.FilesTreeListInsetX - 2*clientui.FilesTreeRowInsetX
	if cmd.Bounds.W != wantRowW {
		t.Errorf("row width = %v, want %v", cmd.Bounds.W, wantRowW)
	}
	inner, ok := tt.AccessByRole(ui.RoleTreeItem, "cmd/sub")
	if !ok {
		t.Fatalf("sub row missing: %q", tt.Texts())
	}
	if inner.Bounds.Y-cmd.Bounds.Y != clientui.FilesTreeRowHeight {
		t.Errorf("row pitch = %v, want %v", inner.Bounds.Y-cmd.Bounds.Y, clientui.FilesTreeRowHeight)
	}
	// Indentation: one depth level shifts the row's content 12 DIP right.
	innerText, ok := tt.Find("inner.go")
	if !ok {
		t.Fatalf("inner.go name missing: %q", tt.Texts())
	}
	outerText, ok := tt.Find("outer.go")
	if !ok {
		t.Fatalf("outer.go name missing: %q", tt.Texts())
	}
	if delta := innerText.X - outerText.X; delta != clientui.FilesTreeIndent {
		t.Errorf("depth-1 text is %v DIP right of depth 0, want %v", delta, clientui.FilesTreeIndent)
	}

	// Selected row: a SurfacePressed fill like the session row's, the single
	// selection signal (COL-07), and no hierarchy rule crossing the fill.
	// The selected state stays exposed to assistive technology.
	outer, ok := tt.AccessByRole(ui.RoleTreeItem, "cmd/outer.go")
	if !ok || !outer.Selected {
		t.Errorf("outer.go selected = %v (found %v), want true", outer.Selected, ok)
	}
	if inner.Selected {
		t.Errorf("inner.go is marked selected")
	}
	img := tt.Image()
	// Sample inside the rows at the leading edge: the row's X is on the
	// fixed 12-DIP pane inset while its Y depends on platform text metrics,
	// so a horizontal middle sample stays inside the fill, left of the icon.
	fill := pixel(img.At(int(outer.Bounds.X)+2, int(outer.Bounds.Y+outer.Bounds.H/2)).RGBA())
	plainFill := pixel(img.At(int(cmd.Bounds.X)+2, int(cmd.Bounds.Y+cmd.Bounds.H/2)).RGBA())
	if fill == plainFill {
		t.Errorf("selected row fill %v equals the plain row %v", fill, plainFill)
	}
	if fill[0] > plainFill[0] {
		t.Errorf("selected row fill %v is not darker than the plain row %v", fill, plainFill)
	}
	// The depth-1 guide line stops at the selected row: its pixel on the
	// fill equals the fill, while the same guide shows on plain depth-1 rows.
	crossed := pixel(img.At(int(outer.Bounds.X+clientui.FilesGuideOffset), int(outer.Bounds.Y+outer.Bounds.H/2)).RGBA())
	if crossed != fill {
		t.Errorf("hierarchy rule crosses the selected row: %v on the fill %v", crossed, fill)
	}
	sub, ok := tt.AccessByRole(ui.RoleTreeItem, "cmd/sub")
	if !ok {
		t.Fatalf("sub row missing: %q", tt.Texts())
	}
	subFill := pixel(img.At(int(sub.Bounds.X)+2, int(sub.Bounds.Y+sub.Bounds.H/2)).RGBA())
	subGuide := pixel(img.At(int(sub.Bounds.X+clientui.FilesGuideOffset), int(sub.Bounds.Y+sub.Bounds.H/2)).RGBA())
	if subGuide == subFill {
		t.Errorf("hierarchy rule is invisible on the plain depth-1 row (%v)", subGuide)
	}

	// The hierarchy rule behind the depth-2 row: a 1-DIP border-colored line
	// at row outer X + 16.
	deep, ok := tt.AccessByRole(ui.RoleTreeItem, "cmd/sub/inner.go")
	if !ok {
		t.Fatalf("inner.go row missing: %q", tt.Texts())
	}
	ruleX := int(deep.Bounds.X + clientui.FilesGuideOffset)
	ruleY := int(deep.Bounds.Y + deep.Bounds.H/2)
	rule := pixel(img.At(ruleX, ruleY).RGBA())
	link, ok := tt.Access("run-link")
	plainY := int(outer.Bounds.Y + outer.Bounds.H/2)
	if ok && link.Bounds.H > 0 {
		plainY = int(link.Bounds.Y + link.Bounds.H/2)
	}
	plain := pixel(img.At(ruleX, plainY).RGBA())
	if rule == plain {
		t.Errorf("hierarchy rule at x=%d is invisible (pixel %v)", ruleX, rule)
	}

	// Preview pane starts right of the 192-DIP directory pane and the
	// split's 1-DIP divider; code text starts after the 6ch gutter plus the
	// 2ch line indent.
	code, ok := tt.Find("package main\n\nfunc main() {}")
	if !ok {
		t.Fatalf("code text missing: %q", tt.Texts())
	}
	fs := float32(clientui.FilesPreviewFontSize)
	charWidth := 0.6 * fs
	wantCodeX := clientui.FilesTreeDefaultWidth + clientui.Hairline + 6*charWidth + 2*charWidth
	if diff := code.X - wantCodeX; diff < -1 || diff > 1 {
		t.Errorf("code text x = %v, want %v", code.X, wantCodeX)
	}
	if code.Y < clientui.FilesHeaderHeight+clientui.FilesPreviewPaddingBlock {
		t.Errorf("code text y = %v, want below the header", code.Y)
	}
	for _, label := range tt.Texts() {
		if strings.Contains(label, "1\n2\n3") {
			return
		}
	}
	t.Errorf("line numbers missing from %q", tt.Texts())
}

// TestFilesPaneEmptyPreviewAndNotices locks the picker empty state and the
// loading, error, empty-directory, and no-results notices.
func TestFilesPaneEmptyPreviewAndNotices(t *testing.T) {
	t.Parallel()

	t.Run("empty preview", func(t *testing.T) {
		tt := filesPaneTester(480, 400, false, clientui.FilesPaneData{
			Rows: filesPaneRows(), NavOpen: true,
		}, &filesTestState{})
		rect, ok := tt.Find("Select a file from the navigation")
		if !ok {
			t.Fatalf("empty preview copy missing: %q", tt.Texts())
		}
		treeW := clientui.FilesTreeDefaultWidth
		wantCenterX := treeW + (480-treeW)/2
		wantGroupCenterY := clientui.FilesHeaderHeight + (400-clientui.FilesHeaderHeight)/2
		if diff := rect.X + rect.W/2 - wantCenterX; diff < -1 || diff > 1 {
			t.Errorf("empty preview center x = %v, want %v", rect.X+rect.W/2, wantCenterX)
		}
		// The text sits below the 24-DIP icon with a 12-DIP gap; the group
		// (icon + gap + text) is centered in the preview body.
		wantTextCenterY := wantGroupCenterY + (clientui.FilesEmptyPreviewIconSize+clientui.FilesEmptyPreviewGap)/2
		if diff := rect.Y + rect.H/2 - wantTextCenterY; diff < -1 || diff > 1 {
			t.Errorf("empty preview text center y = %v, want %v", rect.Y+rect.H/2, wantTextCenterY)
		}
		// The workspace heading carries its measured 10-DIP left and 4-DIP
		// vertical padding (pl-2.5 py-1), below the search row and its
		// supporting h-2 top spacer (FilesSearchInsetTop).
		title, ok := tt.Find("repo")
		if !ok {
			t.Fatalf("workspace heading missing: %q", tt.Texts())
		}
		wantTitleX := clientui.FilesTreeListInsetX + clientui.FilesToolbarTitleInsetLeft
		if title.X != wantTitleX {
			t.Errorf("workspace heading x = %v, want %v", title.X, wantTitleX)
		}
		wantTitleY := clientui.FilesHeaderHeight + clientui.FilesSearchInsetTop +
			clientui.FilesSearchHeight + clientui.FilesTreeListInsetX + clientui.FilesToolbarTitleInsetY
		if diff := title.Y - wantTitleY; diff < 0 || diff > 4 {
			t.Errorf("workspace heading y = %v, want about %v", title.Y, wantTitleY)
		}
	})

	t.Run("root loading", func(t *testing.T) {
		tt := filesPaneTester(480, 400, false, clientui.FilesPaneData{
			RootLoading: true, NavOpen: true,
		}, &filesTestState{})
		if !tt.HasText("Loading…") {
			t.Errorf("loading notice missing: %q", tt.Texts())
		}
	})

	t.Run("root error", func(t *testing.T) {
		tt := filesPaneTester(480, 400, false, clientui.FilesPaneData{
			RootError: "permission denied", NavOpen: true,
		}, &filesTestState{})
		if !tt.HasText("Failed to read directory") || !tt.HasText("permission denied") {
			t.Errorf("error notice missing its title or detail: %q", tt.Texts())
		}
	})

	t.Run("empty directory", func(t *testing.T) {
		tt := filesPaneTester(480, 400, false, clientui.FilesPaneData{
			Rows: nil, NavOpen: true,
		}, &filesTestState{})
		if !tt.HasText("This directory is empty.") {
			t.Errorf("empty notice missing: %q", tt.Texts())
		}
	})

	t.Run("no results", func(t *testing.T) {
		state := &filesTestState{query: "zzz"}
		tt := filesPaneTester(480, 400, false, clientui.FilesPaneData{
			Rows: filesPaneRows(), NavOpen: true,
		}, state)
		if !tt.HasText("No matching files.") {
			t.Errorf("no-results notice missing: %q", tt.Texts())
		}
		if tt.HasText("outer.go") {
			t.Errorf("the filtered-out row still shows: %q", tt.Texts())
		}
	})

	t.Run("preview states", func(t *testing.T) {
		cases := []struct {
			name string
			data clientui.FileViewerData
			want string
		}{
			{"loading", clientui.FileViewerData{Path: "a.go", Loading: true}, "Loading file..."},
			{"error", clientui.FileViewerData{Path: "a.go", Error: "read failed"}, "read failed"},
			{"binary", clientui.FileViewerData{Path: "a.bin", Binary: true, Text: "\x00"}, "binary data"},
			{"empty", clientui.FileViewerData{Path: "a.go", Text: ""}, "File is empty"},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				tt := filesPaneTester(480, 400, false, clientui.FilesPaneData{
					Rows: filesPaneRows(), NavOpen: true, Viewer: &tc.data,
				}, &filesTestState{})
				if !tt.HasText(tc.want) {
					t.Errorf("%s preview missing %q: %q", tc.name, tc.want, tt.Texts())
				}
			})
		}
	})

	t.Run("partial preview", func(t *testing.T) {
		tt := filesPaneTester(480, 400, false, clientui.FilesPaneData{
			Rows: filesPaneRows(), NavOpen: true,
			Viewer: &clientui.FileViewerData{
				Path: "big.log", Name: "big.log", Text: "line\n", Partial: true,
			},
		}, &filesTestState{})
		if !tt.HasText("Showing first 512 KB") {
			t.Errorf("partial hint missing: %q", tt.Texts())
		}
		if !tt.HasText("File exceeds the preview limit") {
			t.Errorf("partial banner missing: %q", tt.Texts())
		}
	})
}

// TestFilesPaneSearchAndCallbacks drives the search field, clear action, and
// row callbacks: typing filters the rows without a frame lag, clear restores
// them, and clicks reach the shell.
func TestFilesPaneSearchAndCallbacks(t *testing.T) {
	t.Parallel()
	state := &filesTestState{}
	tt := filesPaneTester(480, 400, false, clientui.FilesPaneData{
		Rows: filesPaneRows(), NavOpen: true,
	}, state)
	if err := tt.Click("Search files"); err != nil {
		t.Fatalf("focus search: %v", err)
	}
	tt.Type("inner")
	tt.Frame()
	if state.query != "inner" {
		t.Fatalf("query = %q, want inner", state.query)
	}
	if !tt.HasText("inner.go") || tt.HasText("outer.go") {
		t.Errorf("filtered rows = %q, want only inner.go", tt.Texts())
	}
	// Clear restores every row.
	if err := tt.Click("Clear file search"); err != nil {
		t.Fatalf("clear search: %v", err)
	}
	tt.Frame()
	if state.query != "" || !tt.HasText("outer.go") {
		t.Errorf("after clear query=%q texts=%q", state.query, tt.Texts())
	}

	// Row clicks call back to the shell: directories toggle, files open.
	if err := tt.Click("cmd"); err != nil {
		t.Fatalf("click cmd: %v", err)
	}
	if len(state.toggled) != 1 || state.toggled[0] != "cmd" {
		t.Errorf("toggled = %v, want [cmd]", state.toggled)
	}
	if err := tt.Click("cmd/sub/inner.go"); err != nil {
		t.Fatalf("click inner.go: %v", err)
	}
	if len(state.opened) != 1 || state.opened[0] != "cmd/sub/inner.go" {
		t.Errorf("opened = %v, want [cmd/sub/inner.go]", state.opened)
	}
}

// TestFilesPaneNarrowShowsOnePane protects the reference's compact layout:
// below 384 DIP only the open pane renders, and the toggle still appears.
func TestFilesPaneNarrowShowsOnePane(t *testing.T) {
	t.Parallel()
	state := &filesTestState{}
	data := clientui.FilesPaneData{Rows: filesPaneRows(), NavOpen: true, Narrow: true}
	tt := filesPaneTester(320, 400, false, data, state)
	if !tt.HasText("cmd") {
		t.Errorf("narrow tree missing: %q", tt.Texts())
	}
	if tt.HasText("Select a file from the navigation") {
		t.Errorf("narrow pane shows the preview beside the tree")
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Hide file navigation"); !ok {
		t.Errorf("narrow pane lost its navigation toggle: %q", tt.Texts())
	}
	if err := tt.Click("Hide file navigation"); err != nil {
		t.Fatalf("toggle navigation: %v", err)
	}
	if state.navToggles != 1 {
		t.Errorf("nav toggles = %d, want 1", state.navToggles)
	}
}

// TestFilesPaneTouchNarrowPreviewProtectsFileNameAndWrap protects the phone
// preview's narrow toolbar: long workspace/parent paths never crowd out the
// file name, the partial hint lives only in the body banner, plain code has a
// one-tap wrap switch, and every interactive control clears the 44-DIP touch
// floor.
func TestFilesPaneTouchNarrowPreviewProtectsFileNameAndWrap(t *testing.T) {
	t.Parallel()
	state := &filesTestState{density: clientui.DensityComfortable}
	data := clientui.FilesPaneData{
		WorkspaceTitle: "a-very-long-workspace-name-that-would-eat-a-desktop-breadcrumb",
		Rows:           filesPaneRows(),
		NavOpen:        false,
		Narrow:         true,
		Viewer: &clientui.FileViewerData{
			Path:    "internal/mobileui/a/deep/parent/chain/session_viewer.go",
			Name:    "session_viewer.go",
			Text:    "package mobileui\n\nfunc example() { println(\"hello\") }\n",
			Partial: true,
		},
	}
	tt := filesPaneTester(360, 700, false, data, state)

	back, ok := tt.AccessByRole(ui.RoleButton, "Back to file tree")
	if !ok || back.Bounds.W < 44 || back.Bounds.H < 44 {
		t.Fatalf("touch back-to-tree button = %+v ok=%v, want >=44x44", back.Bounds, ok)
	}
	wrap, ok := tt.AccessByRole(ui.RoleButton, "Wrap lines")
	if !ok || wrap.Bounds.W < 44 || wrap.Bounds.H < 44 {
		t.Fatalf("touch wrap toggle = %+v ok=%v, want >=44x44", wrap.Bounds, ok)
	}
	leaf, ok := tt.Find("session_viewer.go")
	if !ok || leaf.W <= 0 {
		t.Fatalf("leaf file name missing from compact header: %q", tt.Texts())
	}
	if leaf.X+leaf.W > wrap.Bounds.X || wrap.Bounds.X <= back.Bounds.X+back.Bounds.W {
		t.Errorf("header overlaps or crowds the leaf: back=%+v leaf=%+v wrap=%+v",
			back.Bounds, leaf, wrap.Bounds)
	}
	if tt.HasText("Showing first 512 KB") {
		t.Errorf("touch header repeats the partial hint instead of leaving room for the name")
	}
	if !tt.HasText("File exceeds the preview limit") {
		t.Errorf("partial banner missing from the preview body: %q", tt.Texts())
	}
	for _, iss := range audit.Audit(tt.AccessAll(), audit.Options{
		Fixture: "touch-files-preview", WindowW: 360, WindowH: 700, MinHitSide: 44,
	}) {
		t.Errorf("touch preview audit %s: %s @ %+v", iss.Rule, iss.Detail, iss.Bounds)
	}

	if err := tt.Click("Wrap lines"); err != nil {
		t.Fatalf("tap the quick wrap toggle: %v", err)
	}
	tt.Frame()
	if !state.wrap {
		t.Errorf("quick wrap toggle did not invoke the wrap callback")
	}
}

// TestFilesPaneTouchTreeKeeps44DipControls proves the directory side of the
// touch adaptation (search, clear, workspace actions, rows, and menu items)
// clears the mobile hit-target floor without changing desktop defaults.
func TestFilesPaneTouchTreeKeeps44DipControls(t *testing.T) {
	t.Parallel()
	state := &filesTestState{density: clientui.DensityComfortable}
	data := clientui.FilesPaneData{
		WorkspaceTitle: "repo",
		Rows:           filesPaneRows(),
		NavOpen:        true,
		Narrow:         true,
	}
	tt := filesPaneTester(360, 700, false, data, state)

	row, ok := tt.AccessByRole(ui.RoleTreeItem, "cmd/outer.go")
	if !ok || row.Bounds.H < 44 {
		t.Fatalf("touch tree row = %+v ok=%v, want height >=44", row.Bounds, ok)
	}
	input, ok := tt.AccessByRole(ui.RoleTextField, "Search files")
	if !ok || input.Bounds.H < 44 {
		t.Fatalf("touch search field = %+v ok=%v, want height >=44", input.Bounds, ok)
	}
	for _, label := range []string{"Hide file navigation", "Refresh file tree"} {
		btn, ok := tt.AccessByRole(ui.RoleButton, label)
		if !ok || btn.Bounds.W < 44 || btn.Bounds.H < 44 {
			t.Errorf("touch %q button = %+v ok=%v, want >=44x44", label, btn.Bounds, ok)
		}
	}
	more, ok := tt.AccessByRole(ui.RoleMenuButton, "More")
	if !ok || more.Bounds.W < 44 || more.Bounds.H < 44 {
		t.Errorf("touch More menu trigger = %+v ok=%v, want >=44x44", more.Bounds, ok)
	}
	if err := tt.Click("More"); err != nil {
		t.Fatalf("open the workspace more menu: %v", err)
	}
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	copyItem, ok := tt.AccessByRole(ui.RoleMenuItem, "Copy path")
	if !ok || copyItem.Bounds.H < 44 {
		t.Errorf("touch Copy path menu item = %+v ok=%v, want height >=44", copyItem.Bounds, ok)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	if err := tt.Click("Search files"); err != nil {
		t.Fatalf("focus the search field: %v", err)
	}
	tt.Type("outer")
	tt.Frame()
	clear, ok := tt.AccessByRole(ui.RoleButton, "Clear file search")
	if !ok || clear.Bounds.W < 44 || clear.Bounds.H < 44 {
		t.Errorf("touch clear-search button = %+v ok=%v, want >=44x44", clear.Bounds, ok)
	}
}

// TestFilesPaneHoverAndProgressStates drives the reference's row hover fill
// and the loading marks: hovering a row paints the 5% surface-hover layer,
// and directory loading and toolbar refresh expose their progress mark.
func TestFilesPaneHoverAndProgressStates(t *testing.T) {
	t.Parallel()
	tt := filesPaneTester(480, 400, false, clientui.FilesPaneData{
		Rows: filesPaneRows(), NavOpen: true,
	}, &filesTestState{})
	row, ok := tt.AccessByRole(ui.RoleTreeItem, "cmd/outer.go")
	if !ok {
		t.Fatalf("outer.go row missing: %q", tt.Texts())
	}
	x := int(row.Bounds.X + row.Bounds.W - 16)
	y := int(row.Bounds.Y + row.Bounds.H/2)
	before := pixel(tt.Image().At(x, y).RGBA())
	tt.Move(row.Bounds.X+row.Bounds.W/2, row.Bounds.Y+row.Bounds.H/2)
	tt.Frame()
	after := pixel(tt.Image().At(x, y).RGBA())
	if after[0] >= before[0] {
		t.Errorf("row hover fill did not darken the light surface: %v -> %v", before, after)
	}

	rows := filesPaneRows()
	rows[0].Loading = true
	loading := filesPaneTester(480, 400, false, clientui.FilesPaneData{
		Rows: rows, NavOpen: true, Refreshing: true,
	}, &filesTestState{})
	loadingMarks := 0
	for _, label := range loading.Texts() {
		if label == "Loading…" {
			loadingMarks++
		}
	}
	if loadingMarks < 2 {
		t.Errorf("loading marks = %d, want the row spinner and the refresh spinner: %q",
			loadingMarks, loading.Texts())
	}
}

// TestFilesPaneMarkdownAndViewMenu drives the view menu: Markdown files
// render as prose first and switch to raw source, plain code toggles
// wrapping, and the menu button sits at the header's trailing 28-DIP target.
func TestFilesPaneMarkdownAndViewMenu(t *testing.T) {
	t.Parallel()
	state := &filesTestState{}
	tt := filesPaneTester(480, 400, false, clientui.FilesPaneData{
		Rows: filesPaneRows(), NavOpen: true,
		Viewer: &clientui.FileViewerData{
			Path: "README.md", Name: "README.md",
			Text: "# Title\n\nhello **world**\n",
		},
	}, state)
	if !tt.HasText("Title") || !tt.HasText("hello world") {
		t.Errorf("markdown preview missing rendered prose: %q", tt.Texts())
	}
	if tt.HasText("# Title") {
		t.Errorf("markdown preview shows raw source: %q", tt.Texts())
	}
	menuBtn, ok := tt.AccessByRole(ui.RoleMenuButton, "View options")
	if !ok {
		t.Fatalf("view menu button missing: %q", tt.Texts())
	}
	if menuBtn.Bounds.W != clientui.FilesNavToggleSize || menuBtn.Bounds.H != clientui.FilesNavToggleSize {
		t.Errorf("view menu button = %vx%v, want 28x28", menuBtn.Bounds.W, menuBtn.Bounds.H)
	}
	wantX := float32(480) - clientui.FilesHeaderActionInset - clientui.FilesNavToggleSize
	if menuBtn.Bounds.X != wantX {
		t.Errorf("view menu button x = %v, want %v", menuBtn.Bounds.X, wantX)
	}

	// Preview -> Source shows the raw Markdown text.
	if err := tt.Click("View options"); err != nil {
		t.Fatalf("open view menu: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Source"); err != nil {
		t.Fatalf("choose Source: %v", err)
	}
	tt.Frame()
	tt.Frame()
	if !state.markdownSource {
		t.Fatalf("markdown source mode did not turn on")
	}
	if !tt.HasText("# Title") {
		t.Errorf("source mode missing raw Markdown: %q", tt.Texts())
	}

	// Source -> Preview renders the prose again.
	if err := tt.Click("View options"); err != nil {
		t.Fatalf("open view menu again: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Preview"); err != nil {
		t.Fatalf("choose Preview: %v", err)
	}
	tt.Frame()
	tt.Frame()
	if state.markdownSource {
		t.Fatalf("markdown preview mode did not turn back on")
	}
	if !tt.HasText("Title") || tt.HasText("# Title") {
		t.Errorf("preview mode after toggle = %q", tt.Texts())
	}

	// Code wrap: the long line grows taller inside the preview width.
	long := strings.Repeat("0123456789 ", 30)
	codeState := &filesTestState{}
	code := filesPaneTester(480, 400, false, clientui.FilesPaneData{
		Rows: filesPaneRows(), NavOpen: true,
		Viewer: &clientui.FileViewerData{Path: "main.go", Name: "main.go", Text: long + "\n"},
	}, codeState)
	plain, ok := code.Find(long)
	if !ok {
		t.Fatalf("long code line missing: %q", code.Texts())
	}
	if err := code.Click("View options"); err != nil {
		t.Fatalf("open code view menu: %v", err)
	}
	code.Frame()
	if err := code.Click("Wrap lines"); err != nil {
		t.Fatalf("choose Wrap lines: %v", err)
	}
	code.Frame()
	code.Frame()
	if !codeState.wrap {
		t.Fatalf("wrap mode did not turn on")
	}
	wrapped, ok := code.Find(long)
	if !ok {
		t.Fatalf("wrapped code line missing: %q", code.Texts())
	}
	if wrapped.H <= plain.H {
		t.Errorf("wrapped line height = %v, plain line height = %v; want wrapped taller",
			wrapped.H, plain.H)
	}
}

func pixel(r, g, b, a uint32) [3]uint32 {
	return [3]uint32{r >> 8, g >> 8, b >> 8}
}
