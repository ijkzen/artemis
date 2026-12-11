package ui

import (
	"context"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The right context panel is read-only: the workspace file tree with a paged
// viewer, the session's changes with a staged-revert banner, and the todo
// projection. Every fetch rides the connection off the UI thread, with the
// tried marks the slash commands and the model catalog already use.

// fileViewerPageBytes is the content page the viewer asks for first.
const fileViewerPageBytes = 64 << 10

// dirSnapshot is one directory's copied listing for the view: the view
// reads the copy, so the fetch goroutine's writes and the view's reads
// never share a field.
type dirSnapshot struct {
	entries []panelEntry
	next    string
	loading bool
	err     string
	// open marks this frame's expanded directories, copied under the lock.
	open map[string]bool
}

// viewerSnapshot is one open file's copied page state for the view.
type viewerSnapshot struct {
	path    string
	size    int64
	text    string
	next    string
	err     string
	loading bool
}

// dirNode is one directory's fetched listing, paged: next names the
// cursor the next page continues at, empty at the end.
type dirNode struct {
	entries []panelEntry
	next    string
	tried   bool
	loading bool
	err     string
}

// panelEntry is one listing entry, in the panel's own shape.
type panelEntry struct {
	name string
	kind string
	size int64
}

// fileViewer is one open file's paged text.
type fileViewer struct {
	path    string
	size    int64
	text    string
	next    string
	loading bool
	err     string
}

// panelFiles is the Files tab's state for one workspace: the lazily fetched
// directory tree, which directories are open, and the open viewer. All of
// it lives on the UI thread; the fetches report back through onMain.
type panelFiles struct {
	workspace string
	dirs      map[string]*dirNode
	open      map[string]bool
	viewer    *fileViewer
}

// syncPanel keeps the panel's state in step with its selected workspace:
// normally the open session's or the open draft's, or the project chosen in
// the sidebar. A workspace change drops the tree and the viewer, and the
// visible Files tab's root fetch starts once per workspace.
func (d *Desktop) syncPanel() {
	_, proj, ok := d.activeSession()
	workspace := ""
	if ok {
		workspace = string(proj.Session.WorkspaceID)
	} else if d.draftWorkspace != "" {
		// A draft has no session yet, but its project's files are readable:
		// the header's panel action works before the first message.
		workspace = d.draftWorkspace
	}
	d.mu.Lock()
	if d.panelWorkspace != "" {
		workspace = d.panelWorkspace
	}
	if d.filesPanel != nil && d.filesPanel.workspace == workspace {
		// A tree built while the panel was hidden has no root listing yet:
		// opening the panel under the same workspace starts that fetch. A
		// failed root keeps its node, so this does not retry every rebuild.
		root := d.filesPanel.dirs[""]
		fetch := d.rightOpen && d.rightTab == 0 && workspace != "" && root == nil
		d.mu.Unlock()
		if fetch {
			d.fetchDir(workspace, "", "")
		}
		return
	}
	d.filesPanel = &panelFiles{
		workspace: workspace,
		dirs:      map[string]*dirNode{},
		open:      map[string]bool{},
	}
	fetch := d.rightOpen && d.rightTab == 0 && workspace != ""
	d.mu.Unlock()
	if fetch {
		d.fetchDir(workspace, "", "")
	}
}

// fetchDir lists one directory: the first page once per attempt — the
// tried mark goes on before the fetch leaves, so a re-entry during the
// fetch does not start a second one, and a failed fetch takes the mark
// back off — and a later page while its mark holds.
func (d *Desktop) fetchDir(workspace, path, cursor string) {
	d.mu.Lock()
	panel := d.filesPanel
	if panel == nil || panel.workspace != workspace {
		d.mu.Unlock()
		return
	}
	node := panel.dirs[path]
	if node == nil {
		node = &dirNode{}
		panel.dirs[path] = node
	}
	if cursor == "" {
		if node.tried && node.err == "" {
			d.mu.Unlock()
			return
		}
		node.tried = true
		node.err = "" // a retry's loading state replaces the failure
	} else {
		if node.loading || node.next == "" {
			d.mu.Unlock()
			return
		}
		node.loading = true
	}
	d.mu.Unlock()
	server, _, ok := d.activeServer()
	if !ok || server == nil {
		d.mu.Lock()
		if node := d.filesPanel.dirs[path]; node != nil {
			if cursor == "" {
				node.tried = false
			} else {
				node.loading = false
			}
		}
		d.mu.Unlock()
		return
	}
	go func() {
		list, err := server.Connection().ListWorkspaceFiles(context.Background(),
			clientcore.ParseID(workspace), path, cursor, 0)
		d.onMain(func() {
			d.mu.Lock()
			panel := d.filesPanel
			node := panel.dirs[path]
			switch {
			case panel == nil || panel.workspace != workspace || node == nil:
				// The panel moved on: drop the result.
			case err != nil:
				if cursor == "" {
					node.tried = false
				} else {
					node.loading = false
				}
				node.err = "panel.listingFailed"
			default:
				node.err = ""
				node.loading = false
				if cursor == "" {
					// A first page replaces whatever the failed attempt
					// left; a later page appends.
					node.entries = toPanelEntries(list)
				} else {
					node.entries = append(node.entries, toPanelEntries(list)...)
				}
				if list.NextCursor.Set {
					node.next = list.NextCursor.Value
				} else {
					node.next = ""
				}
			}
			d.mu.Unlock()
		})
	}()
}

// toPanelEntries converts one listing to the panel's shape.
func toPanelEntries(list *clientcore.WorkspaceFileList) []panelEntry {
	entries := make([]panelEntry, 0, len(list.Items))
	for _, item := range list.Items {
		entries = append(entries, panelEntry{
			name: item.Name,
			kind: string(item.Kind),
			size: item.Size,
		})
	}
	return entries
}

// openFile opens one file in the viewer and fetches its first page.
func (d *Desktop) openFile(workspace, path string) {
	d.mu.Lock()
	panel := d.filesPanel
	if panel == nil || panel.workspace != workspace {
		d.mu.Unlock()
		return
	}
	panel.viewer = &fileViewer{path: path, loading: true}
	d.mu.Unlock()
	d.fetchFilePage(workspace, path, "")
}

// fetchFilePage fetches one page of the open viewer's file. The viewer's
// loading mark holds the Load more button while a page is in flight.
func (d *Desktop) fetchFilePage(workspace, path, cursor string) {
	d.mu.Lock()
	panel := d.filesPanel
	if panel == nil || panel.workspace != workspace ||
		panel.viewer == nil || panel.viewer.path != path {
		d.mu.Unlock()
		return
	}
	viewer := panel.viewer
	viewer.loading = true
	d.mu.Unlock()
	server, _, ok := d.activeServer()
	if !ok || server == nil {
		d.onMain(func() {
			d.mu.Lock()
			if viewer := d.filesPanel.viewer; viewer != nil && viewer.path == path {
				viewer.loading = false
				viewer.err = "panel.noServer"
			}
			d.mu.Unlock()
		})
		return
	}
	go func() {
		page, err := server.Connection().WorkspaceFileContent(context.Background(),
			clientcore.ParseID(workspace), path, cursor, fileViewerPageBytes)
		d.onMain(func() {
			d.mu.Lock()
			panel := d.filesPanel
			viewer := panel.viewer
			switch {
			case panel == nil || panel.workspace != workspace || viewer == nil || viewer.path != path:
				// The viewer moved on: drop the page.
			case err != nil:
				viewer.loading = false
				viewer.err = "panel.readingFailed"
			default:
				viewer.loading = false
				viewer.err = ""
				viewer.size = page.Size
				viewer.text += page.Text
				if page.NextCursor.Set {
					viewer.next = page.NextCursor.Value
				} else {
					viewer.next = ""
				}
			}
			d.mu.Unlock()
		})
	}()
}

// snapshotTreeLocked copies the panel's tree for the view. The caller
// holds the store lock.
func (d *Desktop) snapshotTreeLocked(panel *panelFiles) map[string]dirSnapshot {
	open := make(map[string]bool, len(panel.open))
	for path, isOpen := range panel.open {
		open[path] = isOpen
	}
	out := make(map[string]dirSnapshot, len(panel.dirs))
	for path, node := range panel.dirs {
		out[path] = dirSnapshot{
			entries: append([]panelEntry(nil), node.entries...),
			next:    node.next,
			loading: node.loading,
			err:     node.err,
			open:    open,
		}
	}
	return out
}

// snapshotViewerLocked copies the open file's page state for the view.
// The caller holds the store lock; nil when no file is open.
func (d *Desktop) snapshotViewerLocked(panel *panelFiles) *viewerSnapshot {
	if panel.viewer == nil {
		return nil
	}
	v := panel.viewer
	return &viewerSnapshot{
		path: v.path, size: v.size, text: v.text,
		next: v.next, err: v.err, loading: v.loading,
	}
}

// filesView builds the Files tab: the lazy tree above, the open viewer
// below it. The tree and the viewer render from snapshots taken under the
// lock, so the fetch goroutines' writes and the view's reads never share
// a field.
func (d *Desktop) filesView(c *ui.Context) {
	t := c.Theme()
	d.mu.Lock()
	panel := d.filesPanel
	if panel == nil || panel.workspace == "" {
		d.mu.Unlock()
		ui.Text(c, msg(c, "panel.noWorkspace", nil)).TextColor(t.TextMuted)
		return
	}
	tree := d.snapshotTreeLocked(panel)
	viewer := d.snapshotViewerLocked(panel)
	d.mu.Unlock()
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Icon(c, icons.File).FontSize(14)
		ui.Text(c, msg(c, "panel.workspaceFiles", nil)).FontSize(12)
	})
	ui.Scroll(c.Key("files-tree")).Grow(1).Shrink(1).Children(func() {
		ui.Column(c).Gap(2).Children(func() {
			d.dirRows(c, tree, "", 0)
		})
	})
	// The root's paging rides the tab's footer, where a scroll cannot move
	// it; a nested directory's rides after its own rows.
	if node, ok := tree[""]; ok {
		d.dirMoreRow(c, panel, "", "root", node)
	}
	d.viewerView(c, viewer)
}

// dirRows builds one directory's rows: its own entries, each open child
// directory nested after it.
func (d *Desktop) dirRows(c *ui.Context, tree map[string]dirSnapshot, path string, depth int) {
	t := c.Theme()
	node, ok := tree[path]
	if !ok {
		return
	}
	if node.err != "" {
		// The failure rides above what loaded before it: the rows stay,
		// and the More row below carries the retry.
		ui.Text(c, msg(c, node.err, nil)).TextColor(t.Danger).FontSize(12)
	}
	if depth > 0 && (node.next != "" || node.loading || node.err != "") {
		// A nested directory wider than one page offers its next page
		// after its rows; the root's rides the tab's footer, where a
		// scroll cannot move it. A failed listing keeps the row too: it
		// is the retry.
		defer d.dirMoreRow(c, nil, path, path, node)
	}
	for _, entry := range node.entries {
		entry := entry
		childPath := entry.name
		if path != "" {
			childPath = path + "/" + entry.name
		}
		switch entry.kind {
		case "directory":
			label := indentLabel(depth) + entry.name
			if node.open[childPath] {
				label = strings.Replace(label, "▸", "▾", 1)
			}
			if ui.Button(c.Key("dir-"+childPath), label).Justify(ui.Start).Height(24).
				Grow(1).Label(msg(c, "panel.openDir", map[string]any{"path": childPath})).Clicked() {
				d.toggleDir(childPath)
			}
			if node.open[childPath] {
				d.dirRows(c, tree, childPath, depth+1)
			}
		case "link":
			// A symlink lists but never opens: the server refuses to walk
			// through one.
			ui.Text(c, indentLabel(depth)+entry.name+" ↝").TextColor(t.TextMuted).
				FontSize(13)
		default:
			label := indentLabel(depth) + entry.name
			viewerPath := ""
			d.mu.Lock()
			if d.filesPanel != nil && d.filesPanel.viewer != nil {
				viewerPath = d.filesPanel.viewer.path
			}
			d.mu.Unlock()
			button := ui.Button(c.Key("file-"+childPath), label).Justify(ui.Start).
				Height(24).Grow(1).Label(msg(c, "panel.openFile", map[string]any{"path": childPath}))
			if viewerPath == childPath {
				button.Background(t.SurfacePressed)
			}
			if button.Clicked() {
				d.openFile(d.filesWorkspace(), childPath)
			}
		}
	}
}

// toggleDir opens or closes one directory, fetching its first page when it
// opens. It runs inside the view build; the mutations stay under the lock.
func (d *Desktop) toggleDir(path string) {
	d.mu.Lock()
	panel := d.filesPanel
	if panel == nil {
		d.mu.Unlock()
		return
	}
	opening := !panel.open[path]
	panel.open[path] = opening
	workspace := panel.workspace
	d.mu.Unlock()
	if opening {
		d.fetchDir(workspace, path, "")
	}
}

// filesWorkspace names the panel's workspace under the lock.
func (d *Desktop) filesWorkspace() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.filesPanel == nil {
		return ""
	}
	return d.filesPanel.workspace
}

// dirMoreRow is one directory's load-more row: the button when a page
// follows, the in-flight note while one fetches. panel is nil for a
// snapshot-only call; the cursor comes from the snapshot either way.
func (d *Desktop) dirMoreRow(c *ui.Context, panel *panelFiles, key, label string, node dirSnapshot) {
	t := c.Theme()
	if node.loading {
		ui.Text(c, msg(c, "panel.loading", nil)).TextColor(t.TextMuted).FontSize(11)
		return
	}
	cursor := node.next
	retry := cursor == "" && node.err != ""
	if cursor == "" && !retry {
		return
	}
	text := msg(c, "panel.moreIn", map[string]any{"path": label})
	if retry {
		text = msg(c, "panel.retryIn", map[string]any{"path": label})
	}
	if ui.Button(c.Key("more-"+key), text).
		Justify(ui.Start).Clicked() {
		d.mu.Lock()
		panel := d.filesPanel
		d.mu.Unlock()
		if panel != nil {
			d.fetchDir(panel.workspace, key, cursor)
		}
	}
}

// indentLabel is one depth level's prefix.
func indentLabel(depth int) string {
	prefix := ""
	for n := 0; n < depth; n++ {
		prefix += "   "
	}
	return prefix + "▸ "
}

// viewerView builds the open file's paged viewer from its snapshot, or the
// viewer-less state.
func (d *Desktop) viewerView(c *ui.Context, viewer *viewerSnapshot) {
	t := c.Theme()
	if viewer == nil {
		ui.Text(c, msg(c, "panel.noFile", nil)).TextColor(t.TextMuted).FontSize(12)
		return
	}
	ui.Column(c.Key("file-viewer")).Gap(4).Padding(4, 0).BorderWidth(1, 0, 0, 0).
		BorderColor(t.Border).Height(220).Shrink(0).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, icons.File).FontSize(12)
			ui.Text(c, viewer.path).FontSize(12)
			if viewer.size > 0 {
				ui.Text(c, msg(c, "panel.bytes", map[string]any{"count": int(viewer.size)})).TextColor(t.TextMuted).FontSize(11)
			}
			if ui.Button(c, "").Label(msg(c, "panel.closeFile", nil)).Children(func() {
				ui.Icon(c, icons.Close).FontSize(12)
			}).Clicked() {
				d.mu.Lock()
				if panel := d.filesPanel; panel != nil {
					panel.viewer = nil
				}
				d.mu.Unlock()
			}
		})
		if viewer.err != "" {
			ui.Text(c, msg(c, viewer.err, nil)).TextColor(t.Danger).FontSize(12)
		}
		ui.Scroll(c.Key("viewer-text")).Grow(1).Children(func() {
			if viewer.text == "" {
				ui.Text(c, msg(c, "panel.reading", nil)).TextColor(t.TextMuted).FontSize(12)
			} else {
				ui.Text(c, viewer.text).FontSize(12)
			}
		})
		if viewer.next != "" {
			if ui.PrimaryButton(c.Key("load-more"), msg(c, "panel.loadMore", nil)).Disabled(viewer.loading).Clicked() {
				d.mu.Lock()
				panel := d.filesPanel
				workspace, path, next := "", "", ""
				if panel != nil && panel.viewer != nil {
					workspace, path, next = panel.workspace, panel.viewer.path, panel.viewer.next
				}
				d.mu.Unlock()
				d.fetchFilePage(workspace, path, next)
			}
		} else if viewer.loading {
			ui.Text(c, msg(c, "panel.reading", nil)).TextColor(t.TextMuted).FontSize(11)
		}
	})
}

// changesView builds the Changes tab: the staged revert's banner over its
// grouped diff, or the empty state.
func (d *Desktop) changesView(c *ui.Context) {
	t := c.Theme()
	_, proj, ok := d.activeSession()
	if !ok || proj.Revert == nil {
		ui.Text(c, msg(c, "panel.noStaged", nil)).TextColor(t.TextMuted)
		return
	}
	revert := proj.Revert
	banner := msg(c, "panel.revertStaged", map[string]any{"count": len(revert.Files)})
	ui.Column(c.Key("changes")).Grow(1).Gap(8).Children(func() {
		ui.Column(c).FillWidth().Gap(8).Padding(8).Background(t.Warning).
			Radius(8).Role(ui.RoleStatus).Label(banner).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, icons.GitBranch).FontSize(14)
				ui.Text(c, banner).FontSize(12).Grow(1).SingleLine()
			})
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Spacer(c)
				if ui.Button(c.Key("revert-commit"), msg(c, "panel.commitRevert", nil)).Clicked() {
					d.commitRevert(proj.Session.ID, revert.SnapshotID)
				}
				if ui.Button(c.Key("revert-cancel"), msg(c, "panel.cancelRevert", nil)).Clicked() {
					d.clearRevert(proj.Session.ID)
				}
			})
		})
		d.groupedDiff(c, revert.Diff)
	})
}

// commitRevert commits the staged revert through the connection. The busy
// mark keeps a double-click from posting twice; the projection's
// revert.committed event clears the banner.
func (d *Desktop) commitRevert(session clientcore.ID, snapshot clientcore.ID) {
	d.mu.Lock()
	if d.revertBusy {
		d.mu.Unlock()
		return
	}
	d.revertBusy = true
	d.mu.Unlock()
	server, _, ok := d.activeServer()
	if !ok || server == nil {
		d.mu.Lock()
		d.revertBusy = false
		d.mu.Unlock()
		return
	}
	go func() {
		_ = server.Connection().CommitRevert(context.Background(), session, snapshot)
		d.onMain(func() {
			d.mu.Lock()
			d.revertBusy = false
			d.mu.Unlock()
		})
	}()
}

// clearRevert cancels the staged revert the way commitRevert is guarded.
func (d *Desktop) clearRevert(session clientcore.ID) {
	d.mu.Lock()
	if d.revertBusy {
		d.mu.Unlock()
		return
	}
	d.revertBusy = true
	d.mu.Unlock()
	server, _, ok := d.activeServer()
	if !ok || server == nil {
		d.mu.Lock()
		d.revertBusy = false
		d.mu.Unlock()
		return
	}
	go func() {
		_ = server.Connection().ClearRevert(context.Background(), session)
		d.onMain(func() {
			d.mu.Lock()
			d.revertBusy = false
			d.mu.Unlock()
		})
	}()
}

// diffGroup is one file's section of a unified diff.
type diffGroup struct {
	file  string
	lines []string
}

// splitDiffGroups splits a git-style unified diff at its `diff --git`
// headers, keeping each file's hunks together. The group's file is the
// header's post-image path, so added files name themselves.
func splitDiffGroups(diff string) []diffGroup {
	var groups []diffGroup
	current := diffGroup{}
	for _, line := range strings.Split(diff, "\n") {
		if header, ok := diffFileHeader(line); ok {
			if current.file != "" {
				groups = append(groups, current)
			}
			current = diffGroup{file: header}
			continue
		}
		if current.file == "" {
			continue
		}
		if strings.HasPrefix(line, "index ") {
			continue
		}
		current.lines = append(current.lines, line)
	}
	if current.file != "" {
		groups = append(groups, current)
	}
	return groups
}

// diffFileHeader reads one diff header's post-image path, "b/"-stripped.
func diffFileHeader(line string) (string, bool) {
	if !strings.HasPrefix(line, "diff --git ") {
		return "", false
	}
	rest := strings.TrimPrefix(line, "diff --git ")
	parts := strings.Split(rest, " ")
	a, b := parts[0], parts[len(parts)-1]
	file := strings.TrimPrefix(b, "b/")
	if file == "/dev/null" {
		file = strings.TrimPrefix(a, "a/")
	}
	return file, true
}

// groupedDiff renders the staged revert's diff, one file per group, with
// the additions and deletions colored.
func (d *Desktop) groupedDiff(c *ui.Context, diff string) {
	t := c.Theme()
	groups := splitDiffGroups(diff)
	if len(groups) == 0 {
		ui.Text(c, msg(c, "panel.noDiff", nil)).TextColor(t.TextMuted).FontSize(12)
		return
	}
	ui.Scroll(c.Key("changes-diff")).Grow(1).Shrink(1).Children(func() {
		ui.Column(c).Gap(12).Children(func() {
			for gi, group := range groups {
				gi, group := gi, group
				ui.Column(c.Key("diff-group-" + itoa(gi))).Gap(2).Children(func() {
					ui.Text(c, group.file).Bold().FontSize(12)
					for _, line := range group.lines {
						if line == "" {
							continue
						}
						text := ui.Text(c, line).FontSize(11)
						switch {
						case strings.HasPrefix(line, "+"):
							text.TextColor(t.Success)
						case strings.HasPrefix(line, "-"):
							text.TextColor(t.Danger)
						case strings.HasPrefix(line, "@@"):
							text.TextColor(t.Accent)
						default:
							text.TextColor(t.TextMuted)
						}
					}
				})
			}
		})
	})
}

// clearPanel drops the panel's state: a server or session change carries
// nothing over.
func (d *Desktop) clearPanel() {
	d.mu.Lock()
	d.filesPanel = nil
	d.panelWorkspace = ""
	d.mu.Unlock()
}

func (d *Desktop) showWorkspaceFiles(workspace string) {
	if workspace == "" {
		return
	}
	d.mu.Lock()
	d.panelWorkspace = workspace
	d.rightOpen = true
	d.rightTab = 0
	d.mu.Unlock()
}
