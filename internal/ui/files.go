package ui

import (
	"context"
	"path"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The Files tab's desktop state: a lazy directory tree, the open file's
// preview, and the panel's UI-thread controls (search, selection, navigation
// visibility). All network reads report back through onMain; mu guards the
// tree and viewer against those results.

// filesNoServer is the fetch marker for a connection that is not up yet,
// rendered as the localized offline copy.
const filesNoServer = "no_server"

// panelEntry is one listing entry, in the panel's own shape.
type panelEntry struct {
	name string
	kind string
	size int64
}

// dirNode is one directory's loaded listing. gen drops a result superseded
// by a refresh or a newer fetch for the same directory.
type dirNode struct {
	entries []panelEntry
	loaded  bool
	loading bool
	err     string
	gen     int
}

// dirSnapshot is one directory's copied listing for the view.
type dirSnapshot struct {
	entries []panelEntry
	loaded  bool
	loading bool
	err     string
}

// fileViewer is one open file's preview state.
type fileViewer struct {
	path    string
	size    int64
	text    string
	loading bool
	partial bool
	binary  bool
	err     string
	gen     int
}

// viewerSnapshot is one open file's copied page state for the view.
type viewerSnapshot struct {
	path    string
	size    int64
	text    string
	loading bool
	partial bool
	binary  bool
	err     string
}

// panelFiles is the Files tab's state for one workspace. dirs, open, selected,
// viewer, query, navOpen, refreshing, and menuOpen are UI-thread state; the
// fetch goroutines mutate dirs, viewer, and refreshing through onMain under
// the desktop lock.
type panelFiles struct {
	workspace string
	// root is the project root directory this file tree lists (empty = the
	// workspace's primary root).
	root           string
	dirs           map[string]*dirNode
	open           map[string]bool
	selected       string
	viewer         *fileViewer
	query          string
	navOpen        bool
	refreshing     bool
	refreshSeq     int
	menuOpen       bool
	viewMenuOpen   bool
	viewWrap       bool
	markdownSource bool
}

// syncPanel keeps the Files tab's state in step with its selected workspace:
// the open session's, the draft's, then the project the sidebar picked. A
// workspace change drops the tree and the viewer, and the visible Files tab's
// root fetch starts once per workspace.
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
	// paneActiveKind takes the lock itself, so it reads before this
	// function's own lock, never inside it.
	active := d.paneActiveKind()
	d.mu.Lock()
	if d.panelWorkspace != "" {
		workspace = d.panelWorkspace
	}
	if d.filesPanel != nil && d.filesPanel.workspace == workspace && d.filesPanel.root == d.panelFilesRoot {
		// A tree built while the pane was hidden has no root listing yet:
		// opening the pane on the Files tab starts that fetch. A failed
		// root keeps its node, so this does not retry every rebuild.
		root := d.filesPanel.dirs[""]
		fetch := d.paneOpen && active == paneTabFiles && workspace != "" &&
			(root == nil || (!root.loaded && !root.loading && root.err == ""))
		d.mu.Unlock()
		if fetch {
			d.fetchDir(workspace, "", false, false)
		}
		return
	}
	d.filesPanel = &panelFiles{
		workspace: workspace,
		root:      d.panelFilesRoot,
		dirs:      map[string]*dirNode{},
		open:      map[string]bool{},
		navOpen:   true,
	}
	fetch := d.paneOpen && active == paneTabFiles && workspace != ""
	d.mu.Unlock()
	if fetch {
		d.fetchDir(workspace, "", false, false)
	}
}

// joinFileTreePath joins a relative directory path and a child name.
func joinFileTreePath(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

// listDirectory reads every page of one directory, so the tree renders the
// whole listing the way the reference's readdir does rather than exposing
// the API's 200-entry pages as load-more rows.
func listDirectory(server *clientcore.ServerCore, workspace, rootDir, dirPath string) ([]panelEntry, string) {
	var entries []panelEntry
	cursor := ""
	scope := clientkit.FileScope{Root: rootDir}
	for pages := 0; pages < 1000; pages++ {
		list, err := server.Connection().ListWorkspaceFiles(context.Background(),
			clientcore.ParseID(workspace), dirPath, cursor, 0, scope)
		if err != nil {
			return nil, apiDetail(err)
		}
		entries = append(entries, toPanelEntries(list)...)
		if !list.NextCursor.Set || list.NextCursor.Value == "" || list.NextCursor.Value == cursor {
			break
		}
		cursor = list.NextCursor.Value
	}
	return entries, ""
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

// fetchDir lists one directory and replaces its node's entries. A normal
// fetch skips a loading or loaded directory; force refetches for the
// refresh action, and silent leaves the directory's spinner alone for the
// reference's single-child chain preload. The first page loads the whole
// directory; a failure keeps the node's old rows and records the error for
// the row mark or blocking notice.
func (d *Desktop) fetchDir(workspace, dirPath string, force, silent bool) {
	d.mu.Lock()
	panel := d.filesPanel
	if panel == nil || panel.workspace != workspace {
		d.mu.Unlock()
		return
	}
	node := panel.dirs[dirPath]
	if node == nil {
		node = &dirNode{}
		panel.dirs[dirPath] = node
	}
	if !force && (node.loading || node.loaded) {
		d.mu.Unlock()
		return
	}
	node.gen++
	gen := node.gen
	if !silent {
		node.loading = true
	}
	node.err = ""
	d.mu.Unlock()

	server, _, ok := d.activeServer()
	if !ok || server == nil {
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if p := d.filesPanel; p != nil && p.workspace == workspace {
				if n := p.dirs[dirPath]; n != nil && n.gen == gen {
					n.loading = false
					n.err = filesNoServer
				}
			}
		})
		return
	}
	go func() {
		entries, errText := listDirectory(server, workspace, panel.root, dirPath)
		d.onMain(func() {
			var preload string
			d.mu.Lock()
			if d.filesPanel != panel {
				d.mu.Unlock()
				return
			}
			node := panel.dirs[dirPath]
			if node == nil || node.gen != gen {
				d.mu.Unlock()
				return
			}
			node.loading = false
			if errText != "" {
				node.err = errText
				d.mu.Unlock()
				return
			}
			node.entries = entries
			node.loaded = true
			node.err = ""
			if len(entries) == 1 && entries[0].kind == "directory" {
				preload = joinFileTreePath(dirPath, entries[0].name)
			}
			d.mu.Unlock()
			if preload != "" {
				d.fetchDir(workspace, preload, false, true)
			}
		})
	}()
}

// refreshFiles refetches the root and every loaded or expanded directory,
// keeping the rows visible while the toolbar refresh mark turns, like the
// reference's refreshLoadedDirectories.
func (d *Desktop) refreshFiles(workspace string) {
	d.mu.Lock()
	panel := d.filesPanel
	if panel == nil || panel.workspace != workspace || panel.refreshing {
		d.mu.Unlock()
		return
	}
	paths := []string{""}
	seen := map[string]bool{"": true}
	add := func(p string) {
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		paths = append(paths, p)
	}
	for p, node := range panel.dirs {
		if node.loaded || panel.open[p] {
			add(p)
		}
	}
	for p, open := range panel.open {
		if open {
			add(p)
		}
	}
	panel.refreshing = true
	panel.refreshSeq++
	seq := panel.refreshSeq
	type refreshJob struct {
		path string
		gen  int
	}
	jobs := make([]refreshJob, 0, len(paths))
	for _, p := range paths {
		node := panel.dirs[p]
		if node == nil {
			node = &dirNode{}
			panel.dirs[p] = node
		}
		node.gen++
		node.err = ""
		if p == "" && !node.loaded {
			node.loading = true
		}
		jobs = append(jobs, refreshJob{path: p, gen: node.gen})
	}
	d.mu.Unlock()

	server, _, ok := d.activeServer()
	if !ok || server == nil {
		d.onMain(func() {
			d.mu.Lock()
			if p := d.filesPanel; p == panel && p.refreshSeq == seq {
				p.refreshing = false
				if root := p.dirs[""]; root != nil {
					root.loading = false
					root.err = filesNoServer
				}
			}
			d.mu.Unlock()
		})
		return
	}
	go func() {
		for _, job := range jobs {
			entries, errText := listDirectory(server, workspace, panel.root, job.path)
			d.onMain(func() {
				var preload string
				d.mu.Lock()
				if d.filesPanel != panel || panel.refreshSeq != seq {
					d.mu.Unlock()
					return
				}
				node := panel.dirs[job.path]
				if node == nil || node.gen != job.gen {
					d.mu.Unlock()
					return
				}
				node.loading = false
				if errText != "" {
					node.err = errText
					d.mu.Unlock()
					return
				}
				node.entries = entries
				node.loaded = true
				node.err = ""
				if len(entries) == 1 && entries[0].kind == "directory" {
					preload = joinFileTreePath(job.path, entries[0].name)
				}
				d.mu.Unlock()
				if preload != "" {
					d.fetchDir(workspace, preload, false, true)
				}
			})
		}
		d.onMain(func() {
			d.mu.Lock()
			if p := d.filesPanel; p == panel && p.refreshSeq == seq {
				p.refreshing = false
			}
			d.mu.Unlock()
		})
	}()
}

// openFile selects one file and reads its preview, capped at the reference's
// 512 KB. Re-clicking the already loaded file only keeps the selection.
func (d *Desktop) openFile(workspace, filePath string) {
	d.mu.Lock()
	panel := d.filesPanel
	if panel == nil || panel.workspace != workspace {
		d.mu.Unlock()
		return
	}
	panel.selected = filePath
	if panel.viewer != nil && panel.viewer.path == filePath &&
		!panel.viewer.loading && panel.viewer.err == "" {
		d.mu.Unlock()
		return
	}
	viewer := &fileViewer{path: filePath, loading: true, gen: 1}
	panel.viewer = viewer
	// The reference resets its per-file view overrides on a new source.
	panel.viewWrap = false
	panel.markdownSource = false
	panel.viewMenuOpen = false
	d.mu.Unlock()
	d.fetchFile(workspace, viewer)
}

// fetchFile reads one file's preview, one request up to the 512 KB cap.
func (d *Desktop) fetchFile(workspace string, viewer *fileViewer) {
	server, _, ok := d.activeServer()
	if !ok || server == nil {
		d.onMain(func() {
			d.mu.Lock()
			if p := d.filesPanel; p != nil && p.workspace == workspace && p.viewer == viewer {
				viewer.loading = false
				viewer.err = filesNoServer
			}
			d.mu.Unlock()
		})
		return
	}
	gen := viewer.gen
	d.mu.Lock()
	rootDir := ""
	if p := d.filesPanel; p != nil {
		rootDir = p.root
	}
	d.mu.Unlock()
	go func() {
		page, err := server.Connection().WorkspaceFileContent(context.Background(),
			clientcore.ParseID(workspace), viewer.path, "", clientui.FilesPreviewMaxBytes,
			clientkit.FileScope{Root: rootDir})
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			panel := d.filesPanel
			if panel == nil || panel.workspace != workspace || panel.viewer != viewer || viewer.gen != gen {
				return
			}
			viewer.loading = false
			if err != nil {
				viewer.err = apiDetail(err)
				return
			}
			viewer.err = ""
			viewer.size = page.Size
			viewer.text = page.Text
			viewer.binary = strings.ContainsRune(page.Text, 0)
			viewer.partial = page.NextCursor.Set
		})
	}()
}

// activateFileRow handles a tree row click: directories select and toggle
// (clearing an active search so the row is revealed in the tree), files
// select and open their preview. A narrow pane folds the navigation away
// once a file opens, as the reference does.
func (d *Desktop) activateFileRow(workspace string, row clientui.FileTreeRow, narrow bool) {
	d.mu.Lock()
	panel := d.filesPanel
	if panel == nil || panel.workspace != workspace {
		d.mu.Unlock()
		return
	}
	panel.selected = row.Path
	if row.Kind == "directory" {
		if strings.TrimSpace(panel.query) != "" {
			panel.query = ""
		}
		represented := row.Compacted
		if len(represented) == 0 {
			represented = []string{row.Path}
		}
		wasOpen := false
		for _, p := range represented {
			if panel.open[p] {
				wasOpen = true
				break
			}
		}
		if wasOpen {
			for _, p := range represented {
				delete(panel.open, p)
			}
		} else {
			panel.open[row.Path] = true
		}
		d.mu.Unlock()
		if !wasOpen {
			d.fetchDir(workspace, row.Path, false, false)
		}
		return
	}
	if narrow {
		panel.navOpen = false
	}
	d.mu.Unlock()
	if row.Kind == "file" {
		d.openFile(workspace, row.Path)
	}
}

// toggleFilesNav shows or hides the directory navigation.
func (d *Desktop) toggleFilesNav() {
	d.mu.Lock()
	if panel := d.filesPanel; panel != nil {
		panel.navOpen = !panel.navOpen
	}
	d.mu.Unlock()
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

// filesTabTitle is the Files tab's label: the open file's name while a
// preview exists, empty for the plain "Files" title.
func (d *Desktop) filesTabTitle() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.filesPanel == nil || d.filesPanel.viewer == nil {
		return ""
	}
	return path.Base(d.filesPanel.viewer.path)
}

// workspaceInfo resolves a workspace's display title and root path.
func (d *Desktop) workspaceInfo(id string) (title, root string) {
	server, _, ok := d.activeServer()
	if !ok || server == nil {
		return "", ""
	}
	for _, ws := range server.Workspaces() {
		if string(ws.ID) != id {
			continue
		}
		title = strings.TrimSpace(ws.Name)
		if title == "" {
			title = path.Base(ws.Root)
		}
		if title == "." || title == "/" {
			title = ""
		}
		return title, ws.Root
	}
	return "", ""
}

// filesErrorText turns a fetch marker or server detail into the copy the
// panel shows.
func filesErrorText(c *ui.Context, errText string) string {
	if errText == filesNoServer {
		return msg(c, "files.noServer", nil)
	}
	return errText
}

// snapshotDirsLocked copies the tree's nodes for the view. The caller holds
// the desktop lock.
func snapshotDirsLocked(panel *panelFiles) map[string]dirSnapshot {
	out := make(map[string]dirSnapshot, len(panel.dirs))
	for p, node := range panel.dirs {
		out[p] = dirSnapshot{
			entries: append([]panelEntry(nil), node.entries...),
			loaded:  node.loaded,
			loading: node.loading,
			err:     node.err,
		}
	}
	return out
}

// snapshotViewerLocked copies the open file's state for the view.
func snapshotViewerLocked(panel *panelFiles) *viewerSnapshot {
	if panel.viewer == nil {
		return nil
	}
	v := panel.viewer
	return &viewerSnapshot{
		path: v.path, size: v.size, text: v.text,
		loading: v.loading, partial: v.partial, binary: v.binary, err: v.err,
	}
}

// flattenFileTree turns the loaded directory map into the flat rows the
// view renders, porting the reference's compact single-child directory
// chains and depth accounting.
func flattenFileTree(dirs map[string]dirSnapshot, open map[string]bool) []clientui.FileTreeRow {
	var rows []clientui.FileTreeRow
	var visit func(dirPath string, depthOffset int)
	visit = func(dirPath string, depthOffset int) {
		node, ok := dirs[dirPath]
		if !ok {
			return
		}
		for _, child := range node.entries {
			childPath := joinFileTreePath(dirPath, child.name)
			baseDepth := strings.Count(childPath, "/")
			row := clientui.FileTreeRow{
				Path:  childPath,
				Name:  child.name,
				Kind:  child.kind,
				Depth: baseDepth - depthOffset,
			}
			if child.kind != "directory" {
				rows = append(rows, row)
				continue
			}
			names := []string{child.name}
			paths := []string{childPath}
			current := childPath
			for len(paths) < 64 {
				cur, ok := dirs[current]
				if !ok || !cur.loaded || cur.loading || cur.err != "" {
					break
				}
				if len(cur.entries) != 1 || cur.entries[0].kind != "directory" {
					break
				}
				next := cur.entries[0]
				current = joinFileTreePath(current, next.name)
				names = append(names, next.name)
				paths = append(paths, current)
			}
			row.Name = strings.Join(names, "/")
			row.Path = current
			row.Compacted = paths
			if cur, ok := dirs[current]; ok {
				row.Loading = cur.loading
				row.Error = cur.err
			}
			for _, p := range paths {
				if open[p] {
					row.Expanded = true
					break
				}
			}
			rows = append(rows, row)
			if row.Expanded {
				visit(current, depthOffset+len(paths)-1)
			}
		}
	}
	visit("", 0)
	return rows
}

// filesPane builds the Files tab at the pane width, full-bleed below the
// tab strip.
func (d *Desktop) filesPane(c *ui.Context, width float32) {
	d.mu.Lock()
	panel := d.filesPanel
	if panel == nil || panel.workspace == "" {
		d.mu.Unlock()
		ui.Text(c, msg(c, "panel.noWorkspace", nil)).TextColor(c.Theme().TextMuted)
		return
	}
	workspace := panel.workspace
	selected := panel.selected
	navOpen := panel.navOpen
	refreshing := panel.refreshing
	viewWrap := panel.viewWrap
	markdownSource := panel.markdownSource
	dirs := snapshotDirsLocked(panel)
	open := make(map[string]bool, len(panel.open))
	for p, isOpen := range panel.open {
		open[p] = isOpen
	}
	viewer := snapshotViewerLocked(panel)
	d.mu.Unlock()

	title, rootPath := d.workspaceInfo(workspace)
	if title == "" {
		title = msg(c, "files.workspaceFallback", nil)
	}
	rootNode, hasRoot := dirs[""]
	rootLoading := !hasRoot
	rootError := ""
	if hasRoot {
		switch {
		case !rootNode.loaded && rootNode.err != "":
			rootError = filesErrorText(c, rootNode.err)
			rootLoading = false
		case !rootNode.loaded:
			rootLoading = true
		default:
			rootLoading = false
		}
	}
	rows := flattenFileTree(dirs, open)
	var viewerData *clientui.FileViewerData
	if viewer != nil {
		name := path.Base(viewer.path)
		errText := ""
		if viewer.err != "" {
			errText = filesErrorText(c, viewer.err)
		}
		viewerData = &clientui.FileViewerData{
			Path:           viewer.path,
			Name:           name,
			Text:           viewer.text,
			Loading:        viewer.loading,
			Error:          errText,
			Binary:         viewer.binary,
			Partial:        viewer.partial,
			Wrap:           viewWrap,
			MarkdownSource: markdownSource,
		}
	}
	narrow := width > 0 && width < clientui.FilesNarrowWidth
	if d.filesTreeWidth <= 0 {
		d.filesTreeWidth = clientui.FilesTreeDefaultWidth
	}
	clientui.FilesPane(c, width, clientui.FilesPaneData{
		WorkspaceTitle: title,
		WorkspaceRoot:  rootPath,
		Rows:           rows,
		RootLoading:    rootLoading,
		RootError:      rootError,
		Refreshing:     refreshing,
		Selected:       selected,
		Viewer:         viewerData,
		NavOpen:        navOpen,
		Narrow:         narrow,
		TreeWidth:      &d.filesTreeWidth,
	}, clientui.FilesPaneOptions{
		Query:        &panel.query,
		MenuOpen:     &panel.menuOpen,
		ViewMenuOpen: &panel.viewMenuOpen,
		OnToggleNav:  d.toggleFilesNav,
		OnRefresh: func() {
			d.refreshFiles(workspace)
		},
		OnToggleDirectory: func(row clientui.FileTreeRow) {
			d.activateFileRow(workspace, row, narrow)
		},
		OnOpenFile: func(row clientui.FileTreeRow) {
			d.activateFileRow(workspace, row, narrow)
		},
		OnToggleWrap: func() {
			d.mu.Lock()
			if p := d.filesPanel; p != nil {
				p.viewWrap = !p.viewWrap
			}
			d.mu.Unlock()
		},
		OnSetMarkdownSource: func(source bool) {
			d.mu.Lock()
			if p := d.filesPanel; p != nil {
				p.markdownSource = source
			}
			d.mu.Unlock()
		},
	})
}
