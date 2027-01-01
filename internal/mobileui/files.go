package mobileui

import (
	"context"
	"path"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The files tab: the mobile port of the desktop side pane's Files tab. The
// shell owns the lazy directory tree, the open file's preview, and the
// UI-thread controls (search, selection, navigation); the shared
// clientui.FilesPane renders one snapshot, the desktop's same widget.

// filesNoServer is the fetch marker for a connection that is not up yet,
// rendered as the localized offline copy.
const filesNoServer = "no_server"

// mobileFileEntry is one listing entry, in the panel's own shape.
type mobileFileEntry struct {
	name string
	kind string
	size int64
}

// mobileDirNode is one directory's loaded listing. gen drops a result
// superseded by a refresh or a newer fetch for the same directory.
type mobileDirNode struct {
	entries []mobileFileEntry
	loaded  bool
	loading bool
	err     string
	gen     int
}

// mobileDirSnapshot is one directory's copied listing for the view.
type mobileDirSnapshot struct {
	entries []mobileFileEntry
	loaded  bool
	loading bool
	err     string
}

// mobileFileViewer is one open file's preview state.
type mobileFileViewer struct {
	path    string
	size    int64
	text    string
	loading bool
	partial bool
	binary  bool
	err     string
	gen     int
}

// mobileViewerSnapshot is one open file's copied page state for the view.
type mobileViewerSnapshot struct {
	path    string
	size    int64
	text    string
	loading bool
	partial bool
	binary  bool
	err     string
}

// mobilePanelFiles is the Files tab's state for one workspace, the desktop
// panelFiles' mobile twin: dirs, open, selected, viewer, query, navOpen,
// refreshing, and the view-menu flags. UI-thread state; the fetch
// goroutines mutate dirs and viewer through onMain under the shell lock.
type mobilePanelFiles struct {
	workspace      string
	root           string
	dirs           map[string]*mobileDirNode
	open           map[string]bool
	selected       string
	viewer         *mobileFileViewer
	query          string
	navOpen        bool
	refreshing     bool
	refreshSeq     int
	menuOpen       bool
	viewMenuOpen   bool
	viewWrap       bool
	markdownSource bool
}

// syncFiles keeps the Files tab's state in step with its workspace: the
// open session's or the draft's. A workspace change drops the tree and the
// viewer, and the Files tab's root fetch starts when the tab shows with no
// root listing yet. A failed root keeps its node, so this does not retry
// every rebuild.
func (m *Mobile) syncFiles() {
	workspace := m.panelWorkspace()
	m.mu.Lock()
	if m.filesPanel != nil && m.filesPanel.workspace == workspace && m.filesPanel.root == m.filesPanelRoot {
		root := m.filesPanel.dirs[""]
		fetch := m.panelOpen && m.panelTab == mobilePanelTabFiles && workspace != "" &&
			(root == nil || (!root.loaded && !root.loading && root.err == ""))
		m.mu.Unlock()
		if fetch {
			m.fetchDir(workspace, "", false, false)
		}
		return
	}
	m.filesPanel = nil
	if workspace != "" {
		m.filesPanel = &mobilePanelFiles{
			workspace: workspace,
			root:      m.filesPanelRoot,
			dirs:      map[string]*mobileDirNode{},
			open:      map[string]bool{},
			navOpen:   true,
		}
	}
	fetch := workspace != "" && m.panelOpen && m.panelTab == mobilePanelTabFiles
	m.mu.Unlock()
	if fetch {
		m.fetchDir(workspace, "", false, false)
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
// the API's pages as load-more rows.
func listDirectory(server *clientcore.ServerCore, workspace, rootDir, dirPath string) ([]mobileFileEntry, string) {
	var entries []mobileFileEntry
	cursor := ""
	for pages := 0; pages < 1000; pages++ {
		list, err := server.Connection().ListWorkspaceFiles(context.Background(),
			clientcore.ParseID(workspace), dirPath, cursor, 0, clientkit.FileScope{Root: rootDir})
		if err != nil {
			return nil, apiDetail(err)
		}
		entries = append(entries, toMobileFileEntries(list)...)
		if !list.NextCursor.Set || list.NextCursor.Value == "" || list.NextCursor.Value == cursor {
			break
		}
		cursor = list.NextCursor.Value
	}
	return entries, ""
}

// toMobileFileEntries converts one listing to the panel's shape.
func toMobileFileEntries(list *clientcore.WorkspaceFileList) []mobileFileEntry {
	entries := make([]mobileFileEntry, 0, len(list.Items))
	for _, item := range list.Items {
		entries = append(entries, mobileFileEntry{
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
// reference's single-child chain preload. A failure keeps the node's old
// rows and records the error for the row mark or blocking notice.
func (m *Mobile) fetchDir(workspace, dirPath string, force, silent bool) {
	m.mu.Lock()
	rootDir := ""
	if p := m.filesPanel; p != nil {
		rootDir = p.root
	}
	m.mu.Unlock()
	m.mu.Lock()
	panel := m.filesPanel
	if panel == nil || panel.workspace != workspace {
		m.mu.Unlock()
		return
	}
	node := panel.dirs[dirPath]
	if node == nil {
		node = &mobileDirNode{}
		panel.dirs[dirPath] = node
	}
	if !force && (node.loading || node.loaded) {
		m.mu.Unlock()
		return
	}
	node.gen++
	gen := node.gen
	if !silent {
		node.loading = true
	}
	node.err = ""
	m.mu.Unlock()

	server, _, ok := m.activeServer()
	if !ok || server == nil {
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if p := m.filesPanel; p != nil && p.workspace == workspace {
				if n := p.dirs[dirPath]; n != nil && n.gen == gen {
					n.loading = false
					n.err = filesNoServer
				}
			}
		})
		return
	}
	go func() {
		entries, errText := listDirectory(server, workspace, rootDir, dirPath)
		m.onMain(func() {
			var preload string
			m.mu.Lock()
			if m.filesPanel != panel {
				m.mu.Unlock()
				return
			}
			node := panel.dirs[dirPath]
			if node == nil || node.gen != gen {
				m.mu.Unlock()
				return
			}
			node.loading = false
			if errText != "" {
				node.err = errText
				m.mu.Unlock()
				return
			}
			node.entries = entries
			node.loaded = true
			node.err = ""
			if len(entries) == 1 && entries[0].kind == "directory" {
				preload = joinFileTreePath(dirPath, entries[0].name)
			}
			m.mu.Unlock()
			if preload != "" {
				m.fetchDir(workspace, preload, false, true)
			}
		})
	}()
}

// refreshFiles refetches the root and every loaded or expanded directory,
// keeping the rows visible while the toolbar refresh mark turns, like the
// reference's refreshLoadedDirectories.
func (m *Mobile) refreshFiles(workspace string) {
	m.mu.Lock()
	rootDir := ""
	if p := m.filesPanel; p != nil {
		rootDir = p.root
	}
	m.mu.Unlock()
	m.mu.Lock()
	panel := m.filesPanel
	if panel == nil || panel.workspace != workspace || panel.refreshing {
		m.mu.Unlock()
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
			node = &mobileDirNode{}
			panel.dirs[p] = node
		}
		node.gen++
		node.err = ""
		if p == "" && !node.loaded {
			node.loading = true
		}
		jobs = append(jobs, refreshJob{path: p, gen: node.gen})
	}
	m.mu.Unlock()

	server, _, ok := m.activeServer()
	if !ok || server == nil {
		m.onMain(func() {
			m.mu.Lock()
			if p := m.filesPanel; p == panel && p.refreshSeq == seq {
				p.refreshing = false
				if root := p.dirs[""]; root != nil {
					root.loading = false
					root.err = filesNoServer
				}
			}
			m.mu.Unlock()
		})
		return
	}
	go func() {
		for _, job := range jobs {
			entries, errText := listDirectory(server, workspace, rootDir, job.path)
			m.onMain(func() {
				var preload string
				m.mu.Lock()
				if m.filesPanel != panel || panel.refreshSeq != seq {
					m.mu.Unlock()
					return
				}
				node := panel.dirs[job.path]
				if node == nil || node.gen != job.gen {
					m.mu.Unlock()
					return
				}
				node.loading = false
				if errText != "" {
					node.err = errText
					m.mu.Unlock()
					return
				}
				node.entries = entries
				node.loaded = true
				node.err = ""
				if len(entries) == 1 && entries[0].kind == "directory" {
					preload = joinFileTreePath(job.path, entries[0].name)
				}
				m.mu.Unlock()
				if preload != "" {
					m.fetchDir(workspace, preload, false, true)
				}
			})
		}
		m.onMain(func() {
			m.mu.Lock()
			if p := m.filesPanel; p == panel && p.refreshSeq == seq {
				p.refreshing = false
			}
			m.mu.Unlock()
		})
	}()
}

// openFile selects one file and reads its preview, capped at the reference's
// 512 KB. Re-clicking the already loaded file only keeps the selection.
func (m *Mobile) openFile(workspace, filePath string) {
	m.mu.Lock()
	panel := m.filesPanel
	if panel == nil || panel.workspace != workspace {
		m.mu.Unlock()
		return
	}
	panel.selected = filePath
	if panel.viewer != nil && panel.viewer.path == filePath &&
		!panel.viewer.loading && panel.viewer.err == "" {
		m.mu.Unlock()
		return
	}
	viewer := &mobileFileViewer{path: filePath, loading: true, gen: 1}
	panel.viewer = viewer
	// The reference resets its per-file view overrides on a new source.
	panel.viewWrap = false
	panel.markdownSource = false
	panel.viewMenuOpen = false
	m.mu.Unlock()
	m.fetchFile(workspace, viewer)
}

// fetchFile reads one file's preview, one request up to the 512 KB cap.
func (m *Mobile) fetchFile(workspace string, viewer *mobileFileViewer) {
	server, _, ok := m.activeServer()
	if !ok || server == nil {
		m.onMain(func() {
			m.mu.Lock()
			if p := m.filesPanel; p != nil && p.workspace == workspace && p.viewer == viewer {
				viewer.loading = false
				viewer.err = filesNoServer
			}
			m.mu.Unlock()
		})
		return
	}
	gen := viewer.gen
	m.mu.Lock()
	rootDir := ""
	if p := m.filesPanel; p != nil {
		rootDir = p.root
	}
	m.mu.Unlock()
	go func() {
		page, err := server.Connection().WorkspaceFileContent(context.Background(),
			clientcore.ParseID(workspace), viewer.path, "", clientui.FilesPreviewMaxBytes, clientkit.FileScope{Root: rootDir})
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			panel := m.filesPanel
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
func (m *Mobile) activateFileRow(workspace string, row clientui.FileTreeRow, narrow bool) {
	m.mu.Lock()
	panel := m.filesPanel
	if panel == nil || panel.workspace != workspace {
		m.mu.Unlock()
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
		m.mu.Unlock()
		if !wasOpen {
			m.fetchDir(workspace, row.Path, false, false)
		}
		return
	}
	if narrow {
		panel.navOpen = false
	}
	m.mu.Unlock()
	if row.Kind == "file" {
		m.openFile(workspace, row.Path)
	}
}

// toggleFilesNav shows or hides the directory navigation.
func (m *Mobile) toggleFilesNav() {
	m.mu.Lock()
	if panel := m.filesPanel; panel != nil {
		panel.navOpen = !panel.navOpen
	}
	m.mu.Unlock()
}

// filesErrorText turns a fetch marker or server detail into the copy the
// panel shows.
func filesErrorText(c *ui.Context, errText string) string {
	if errText == filesNoServer {
		return msg(c, "files.noServer", nil)
	}
	return errText
}

// snapshotMobileDirsLocked copies the tree's nodes for the view. The caller
// holds the shell lock.
func snapshotMobileDirsLocked(panel *mobilePanelFiles) map[string]mobileDirSnapshot {
	out := make(map[string]mobileDirSnapshot, len(panel.dirs))
	for p, node := range panel.dirs {
		out[p] = mobileDirSnapshot{
			entries: append([]mobileFileEntry(nil), node.entries...),
			loaded:  node.loaded,
			loading: node.loading,
			err:     node.err,
		}
	}
	return out
}

// snapshotMobileViewerLocked copies the open file's state for the view.
func snapshotMobileViewerLocked(panel *mobilePanelFiles) *mobileViewerSnapshot {
	if panel.viewer == nil {
		return nil
	}
	v := panel.viewer
	return &mobileViewerSnapshot{
		path: v.path, size: v.size, text: v.text,
		loading: v.loading, partial: v.partial, binary: v.binary, err: v.err,
	}
}

// flattenMobileFileTree turns the loaded directory map into the flat rows
// the view renders, porting the reference's compact single-child directory
// chains and depth accounting.
func flattenMobileFileTree(dirs map[string]mobileDirSnapshot, open map[string]bool) []clientui.FileTreeRow {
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

// filesTabView builds the panel's Files tab, the desktop filesPane's mobile
// twin: the tree and preview snapshots through the shared FilesPane widget.
// The width is the tablet panel's width, zero on the phone sheet, where the
// widget measures its own.
func (m *Mobile) filesTabView(c *ui.Context, width float32) {
	m.mu.Lock()
	panel := m.filesPanel
	if panel == nil || panel.workspace == "" {
		m.mu.Unlock()
		ui.Text(c, msg(c, "panel.noWorkspace", nil)).TextColor(c.Theme().TextMuted)
		return
	}
	workspace := panel.workspace
	selected := panel.selected
	navOpen := panel.navOpen
	refreshing := panel.refreshing
	viewWrap := panel.viewWrap
	markdownSource := panel.markdownSource
	dirs := snapshotMobileDirsLocked(panel)
	open := make(map[string]bool, len(panel.open))
	for p, isOpen := range panel.open {
		open[p] = isOpen
	}
	viewer := snapshotMobileViewerLocked(panel)
	m.mu.Unlock()

	title, rootPath := m.workspaceInfo(workspace)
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
	rows := flattenMobileFileTree(dirs, open)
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
	// The phone bottom sheet passes width=0 ("measure inside the pane"), and
	// is always a narrow single-pane surface; without width<=0 the split view
	// squeezed the preview beside a 160–192 DIP directory column. A tablet's
	// persistent right pane enters single-pane mode below FilesNarrowWidth.
	narrow := width <= 0 || width < clientui.FilesNarrowWidth
	if m.filesTreeWidth <= 0 {
		m.filesTreeWidth = clientui.FilesTreeDefaultWidth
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
		TreeWidth:      &m.filesTreeWidth,
	}, clientui.FilesPaneOptions{
		Query:        &panel.query,
		MenuOpen:     &panel.menuOpen,
		ViewMenuOpen: &panel.viewMenuOpen,
		Density:      clientui.DensityComfortable,
		OnToggleNav:  m.toggleFilesNav,
		OnRefresh: func() {
			m.refreshFiles(workspace)
		},
		OnToggleDirectory: func(row clientui.FileTreeRow) {
			m.activateFileRow(workspace, row, narrow)
		},
		OnOpenFile: func(row clientui.FileTreeRow) {
			m.activateFileRow(workspace, row, narrow)
		},
		OnToggleWrap: func() {
			m.mu.Lock()
			if p := m.filesPanel; p != nil {
				p.viewWrap = !p.viewWrap
			}
			m.mu.Unlock()
		},
		OnSetMarkdownSource: func(source bool) {
			m.mu.Lock()
			if p := m.filesPanel; p != nil {
				p.markdownSource = source
			}
			m.mu.Unlock()
		},
	})
}

// workspaceInfo resolves a workspace's display title and root path.
func (m *Mobile) workspaceInfo(id string) (title, root string) {
	server, _, ok := m.activeServer()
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
