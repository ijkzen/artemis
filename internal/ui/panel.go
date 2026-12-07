package ui

import (
	"context"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/ui/icons"
)

// The right context panel is read-only: the workspace file tree with a paged
// viewer, the session's changes with a staged-revert banner, and the todo
// projection. Every fetch rides the connection off the UI thread, with the
// tried marks the slash commands and the model catalog already use.

// fileViewerPageBytes is the content page the viewer asks for first.
const fileViewerPageBytes = 64 << 10

// dirNode is one directory's fetched listing.
type dirNode struct {
	entries []panelEntry
	tried   bool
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

// syncPanel keeps the panel's state in step with the open session's
// workspace: a workspace change drops the tree and the viewer, and the
// visible Files tab's root fetch starts once per workspace.
func (d *Desktop) syncPanel() {
	_, proj, ok := d.activeSession()
	workspace := ""
	if ok {
		workspace = string(proj.Session.WorkspaceID)
	}
	d.mu.Lock()
	if d.filesPanel != nil && d.filesPanel.workspace == workspace {
		d.mu.Unlock()
		return
	}
	d.filesPanel = &panelFiles{
		workspace: workspace,
		dirs:      map[string]*dirNode{},
		open:      map[string]bool{},
	}
	fetch := ok && d.rightOpen && d.rightTab == 0 && workspace != ""
	d.mu.Unlock()
	if fetch {
		d.fetchDir(workspace, "")
	}
}

// fetchDir lists one directory, once per attempt: the tried mark goes on
// before the fetch leaves, so a re-entry during the fetch does not start a
// second one, and a failed fetch takes the mark back off.
func (d *Desktop) fetchDir(workspace, path string) {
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
	if node.tried {
		d.mu.Unlock()
		return
	}
	node.tried = true
	d.mu.Unlock()
	server, _, ok := d.activeServer()
	if !ok || server == nil {
		d.mu.Lock()
		if node := d.filesPanel.dirs[path]; node != nil {
			node.tried = false
		}
		d.mu.Unlock()
		return
	}
	go func() {
		list, err := server.Connection().ListWorkspaceFiles(context.Background(),
			clientcore.ParseID(workspace), path, "", 0)
		d.onMain(func() {
			d.mu.Lock()
			panel := d.filesPanel
			node := panel.dirs[path]
			switch {
			case panel == nil || panel.workspace != workspace || node == nil:
				// The panel moved on: drop the result.
			case err != nil:
				node.tried = false
				node.err = "Listing failed"
			default:
				node.err = ""
				node.entries = toPanelEntries(list)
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
				viewer.err = "No server attached"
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
				viewer.err = "Reading failed"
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

// filesView builds the Files tab: the lazy tree above, the open viewer
// below it.
func (d *Desktop) filesView(c *ui.Context) {
	t := c.Theme()
	d.mu.Lock()
	panel := d.filesPanel
	d.mu.Unlock()
	if panel == nil || panel.workspace == "" {
		ui.Text(c, "No workspace attached").TextColor(t.TextMuted)
		return
	}
	ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
		ui.Icon(c, icons.File).FontSize(14)
		ui.Text(c, "Workspace files").FontSize(12)
	})
	ui.Scroll(c.Key("files-tree")).Grow(1).Shrink(1).Children(func() {
		ui.Column(c).Gap(2).Children(func() {
			d.dirRows(c, panel, "", 0)
		})
	})
	d.viewerView(c)
}

// dirRows builds one directory's rows: its own entries, each open child
// directory nested after it.
func (d *Desktop) dirRows(c *ui.Context, panel *panelFiles, path string, depth int) {
	t := c.Theme()
	node := panel.dirs[path]
	if node == nil {
		return
	}
	if node.err != "" {
		ui.Text(c, node.err).TextColor(t.Danger).FontSize(12)
		return
	}
	for _, entry := range node.entries {
		entry := entry
		childPath := entry.name
		if path != "" {
			childPath = path + "/" + entry.name
		}
		switch entry.kind {
		case "directory", "link":
			indent := indentLabel(depth)
			if entry.kind == "link" {
				indent += " ↝"
			}
			label := indent + entry.name
			if panel.open[childPath] {
				label = strings.Replace(label, "▸", "▾", 1)
			}
			if ui.Button(c.Key("dir-"+childPath), label).Justify(ui.Start).Height(24).
				Grow(1).Label("Open directory " + childPath).Clicked() {
				d.mu.Lock()
				opening := !panel.open[childPath]
				panel.open[childPath] = opening
				d.mu.Unlock()
				if opening {
					d.fetchDir(panel.workspace, childPath)
				}
			}
			if panel.open[childPath] {
				d.dirRows(c, panel, childPath, depth+1)
			}
		default:
			label := indentLabel(depth) + entry.name
			viewerPath := ""
			d.mu.Lock()
			if panel.viewer != nil {
				viewerPath = panel.viewer.path
			}
			d.mu.Unlock()
			button := ui.Button(c.Key("file-"+childPath), label).Justify(ui.Start).
				Height(24).Grow(1).Label("Open file " + childPath)
			if viewerPath == childPath {
				button.Background(t.SurfacePressed)
			}
			if button.Clicked() {
				d.openFile(panel.workspace, childPath)
			}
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

// viewerView builds the open file's paged viewer, or the viewer-less state.
func (d *Desktop) viewerView(c *ui.Context) {
	t := c.Theme()
	d.mu.Lock()
	panel := d.filesPanel
	var viewer *fileViewer
	if panel != nil {
		viewer = panel.viewer
	}
	d.mu.Unlock()
	if viewer == nil {
		ui.Text(c, "No file open").TextColor(t.TextMuted).FontSize(12)
		return
	}
	ui.Column(c.Key("file-viewer")).Gap(4).Padding(6, 0).BorderWidth(1, 0, 0, 0).
		BorderColor(t.Border).Height(220).Shrink(0).Children(func() {
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, icons.File).FontSize(12)
			ui.Text(c, viewer.path).FontSize(12)
			if viewer.size > 0 {
				ui.Text(c, itoa(int(viewer.size))+" bytes").TextColor(t.TextMuted).FontSize(11)
			}
			if ui.Button(c, "").Label("Close file").Children(func() {
				ui.Icon(c, icons.Close).FontSize(12)
			}).Clicked() {
				d.mu.Lock()
				panel.viewer = nil
				d.mu.Unlock()
			}
		})
		if viewer.err != "" {
			ui.Text(c, viewer.err).TextColor(t.Danger).FontSize(12)
		}
		ui.Scroll(c.Key("viewer-text")).Grow(1).Children(func() {
			if viewer.text == "" {
				ui.Text(c, "Reading…").TextColor(t.TextMuted).FontSize(12)
			} else {
				ui.Text(c, viewer.text).FontSize(12)
			}
		})
		if viewer.next != "" {
			if ui.PrimaryButton(c.Key("load-more"), "Load more").Disabled(viewer.loading).Clicked() {
				d.mu.Lock()
				panel := d.filesPanel
				path, next := "", ""
				if panel != nil && panel.viewer != nil {
					path, next = panel.viewer.path, panel.viewer.next
				}
				d.mu.Unlock()
				d.fetchFilePage(panel.workspace, path, next)
			}
		} else if viewer.loading {
			ui.Text(c, "Reading…").TextColor(t.TextMuted).FontSize(11)
		}
	})
}

// changesView builds the Changes tab: the staged revert's banner over its
// grouped diff, or the empty state.
func (d *Desktop) changesView(c *ui.Context) {
	t := c.Theme()
	_, proj, ok := d.activeSession()
	if !ok || proj.Revert == nil {
		ui.Text(c, "No staged changes").TextColor(t.TextMuted)
		return
	}
	revert := proj.Revert
	banner := "A revert is staged: " + itoa(len(revert.Files)) + " file" + plural(len(revert.Files))
	ui.Column(c.Key("changes")).Grow(1).Gap(8).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Padding(6, 8).Background(t.Warning).
			Radius(8).Role(ui.RoleStatus).Label(banner).Children(func() {
			ui.Icon(c, icons.GitBranch).FontSize(14)
			ui.Text(c, banner).FontSize(12)
			ui.Spacer(c)
			if ui.Button(c.Key("revert-commit"), "Commit revert").Clicked() {
				d.commitRevert(proj.Session.ID, revert.SnapshotID)
			}
			if ui.Button(c.Key("revert-cancel"), "Cancel revert").Clicked() {
				d.clearRevert(proj.Session.ID)
			}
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
		ui.Text(c, "The staged revert carries no diff").TextColor(t.TextMuted).FontSize(12)
		return
	}
	ui.Scroll(c.Key("changes-diff")).Grow(1).Shrink(1).Children(func() {
		ui.Column(c).Gap(10).Children(func() {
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
	d.mu.Unlock()
}
