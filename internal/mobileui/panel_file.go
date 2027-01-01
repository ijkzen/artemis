package mobileui

import (
	"context"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The mobile context panel's workspace file preview tabs: opened by tapping a
// tool summary's filename (Read / Write / Edit), deduped per workspace path in
// the shared panel tab model, rendering the full file text below a compact
// path + refresh header.

// mobileWorkspaceFile is one open file preview tab's fetch state; mu guards it.
type mobileWorkspaceFile struct {
	workspace string
	path      string
	root      string
	sessionID string
	kind      string
	stateKey  string

	loading bool
	loaded  bool
	failed  bool
	gen     int
	text    string
	binary  bool
	partial bool
	errText string
	edState *editor.State
}

func mobileWorkspaceFileKey(workspace, relPath string) string {
	return workspace + "\x00" + relPath
}

func mobilePathInsideRoot(root, target string) (string, bool) {
	rootSlash := strings.TrimSuffix(filepath.ToSlash(filepath.Clean(root)), "/")
	targetSlash := filepath.ToSlash(filepath.Clean(target))
	if rootSlash == "" {
		return "", false
	}
	if targetSlash == rootSlash {
		return "", true
	}
	prefix := rootSlash + "/"
	if strings.HasPrefix(targetSlash, prefix) {
		return strings.TrimPrefix(targetSlash, prefix), true
	}
	if strings.HasPrefix(strings.ToLower(targetSlash), strings.ToLower(prefix)) {
		return strings.TrimPrefix(targetSlash, prefix), true
	}
	return "", false
}

func (m *Mobile) resolveMobileFileLoc(workspace, rawPath string) (stateKey, root, sessionID, reqPath, kind string) {
	_, wsPrimary := m.workspaceInfo(workspace)
	var wsRoots []string
	server, _, hasServer := m.activeServer()
	if hasServer && server != nil {
		for _, item := range server.Workspaces() {
			if string(item.ID) == workspace {
				wsPrimary = item.Root
				wsRoots = mobileWorkspaceRootPaths(item)
				break
			}
		}
	}
	cwd := wsPrimary
	if _, proj, ok := m.activeSession(); ok && string(proj.Session.WorkspaceID) == workspace && proj.Session.Directory != "" {
		cwd = proj.Session.Directory
		sessionID = string(proj.Session.ID)
	}
	var candidates []string
	seen := map[string]bool{}
	for _, r := range append([]string{cwd}, wsRoots...) {
		if r != "" && !seen[r] {
			seen[r] = true
			candidates = append(candidates, r)
		}
	}
	var abs string
	if filepath.IsAbs(rawPath) || strings.HasPrefix(rawPath, string(filepath.Separator)) {
		abs = filepath.Clean(rawPath)
	} else {
		abs = filepath.Join(cwd, filepath.FromSlash(rawPath))
	}
	for _, r := range candidates {
		if rel, ok := mobilePathInsideRoot(r, abs); ok && rel != "" {
			if r == wsPrimary {
				return mobileWorkspaceFileKey(workspace, rel), "", sessionID, rel, clientui.WorkspaceFileTabKind(rel)
			}
			sk := mobileWorkspaceFileKey(r, rel)
			absInRoot := filepath.Join(r, filepath.FromSlash(rel))
			return sk, r, sessionID, absInRoot, clientui.WorkspaceFileTabKind(absInRoot)
		}
	}
	return "", "", "", "", ""
}

// openWorkspaceFilePreview opens — or activates, deduped — a file preview tab
// across all project roots (and worktree cwd when sessionID is present).
func (m *Mobile) openWorkspaceFilePreview(rawPath string) {
	m.syncMobilePanelWorkspace()
	workspace := m.panelWorkspace()
	if workspace == "" || rawPath == "" {
		return
	}
	stateKey, root, sessionID, reqPath, kind := m.resolveMobileFileLoc(workspace, rawPath)
	if stateKey == "" || reqPath == "" {
		return
	}
	m.mu.Lock()
	if m.panelWFiles == nil {
		m.panelWFiles = map[string]*mobileWorkspaceFile{}
	}
	if m.panelWFiles[stateKey] == nil {
		m.panelWFiles[stateKey] = &mobileWorkspaceFile{workspace: workspace, path: reqPath,
			root: root, sessionID: sessionID, kind: kind, stateKey: stateKey}
	}
	m.mu.Unlock()
	m.openMobilePanelTab(kind)
}

// ensureMobileWorkspaceFileTab resolves a wfile tab kind to its live state.
func (m *Mobile) ensureMobileWorkspaceFileTab(kind string) *mobileWorkspaceFile {
	parsed, ok := clientui.WorkspaceFileTabPath(kind)
	if !ok {
		return nil
	}
	workspace := m.panelWorkspace()
	m.mu.Lock()
	if m.panelWorkspaceKey != "" {
		workspace = m.panelWorkspaceKey
	}
	m.mu.Unlock()
	if workspace == "" {
		return nil
	}
	stateKey, root, sessionID, reqPath, _ := m.resolveMobileFileLoc(workspace, parsed)
	if stateKey == "" {
		stateKey = mobileWorkspaceFileKey(workspace, parsed)
		root = ""
		sessionID = ""
		reqPath = parsed
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.panelWFiles == nil {
		m.panelWFiles = map[string]*mobileWorkspaceFile{}
	}
	if tab := m.panelWFiles[stateKey]; tab != nil {
		return tab
	}
	tab := &mobileWorkspaceFile{workspace: workspace, path: reqPath, root: root,
		sessionID: sessionID, kind: kind, stateKey: stateKey}
	m.panelWFiles[stateKey] = tab
	return tab
}

// loadMobileWorkspaceFileTab starts one full-file fetch until it lands or fails.
func (m *Mobile) loadMobileWorkspaceFileTab(tab *mobileWorkspaceFile, conn *clientkit.Connection) {
	if tab == nil || conn == nil {
		return
	}
	m.mu.Lock()
	if tab.loading || tab.loaded || tab.failed {
		m.mu.Unlock()
		return
	}
	tab.loading = true
	tab.errText = ""
	gen := tab.gen
	m.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		res, err := clientkit.ReadWorkspaceFileText(ctx, conn,
			clientcore.ParseID(tab.workspace), tab.path)
		var edState *editor.State
		if err == nil && !res.Binary {
			// FitContent + native ui.Scroll lets MyGo's touch recognizer pan the
			// inner scroll view natively (fling, axis lock, press delay) instead
			// of treating finger drags as sheet Draggable or editor selection.
			edState = clientui.NewReadOnlyCodeEditor(tab.path, res.Text)
			edState.FitContent = true
			edState.SoftWrap = true
		}
		m.mu.Lock()
		key := tab.stateKey
		if key == "" {
			key = mobileWorkspaceFileKey(tab.workspace, tab.path)
		}
		live := m.panelWFiles[key] == tab && tab.gen == gen
		if live {
			tab.loading = false
			if err != nil {
				tab.failed = true
				tab.errText = apiDetail(err)
			} else {
				tab.text = res.Text
				tab.binary = res.Binary
				tab.partial = res.Partial
				tab.edState = edState
				tab.loaded = true
			}
		}
		m.mu.Unlock()
		m.onMain(func() {})
	}()
}

func (m *Mobile) workspaceFilePanelView(c *ui.Context, kind string) {
	t := c.Theme()
	tab := m.ensureMobileWorkspaceFileTab(kind)
	if tab == nil {
		return
	}
	server, _, hasServer := m.activeServer()
	if hasServer && server != nil {
		m.loadMobileWorkspaceFileTab(tab, server.Connection())
	}
	m.mu.Lock()
	view := *tab
	m.mu.Unlock()

	refreshLabel := msg(c, "sidepane.refreshFile", nil)
	root := ui.Column(c.Key("wfile-panel-"+kind)).Grow(1).MinHeight(0).FillWidth().Gap(4).
		Padding(4, 0, 0, 0)
	root.Children(func() {
		header := ui.Row(c.Key("wfile-panel-header")).FillWidth().AlignItems(ui.Center).Gap(8)
		header.Children(func() {
			ui.Icon(c, icons.FileText).FontSize(14).TextColor(t.TextMuted).Shrink(0)
			pathText := ui.Text(c, view.path).FontSize(14).Grow(1).SingleLine().TextColor(t.Text)
			clientui.Tooltip(c, pathText, view.path)
			if clientui.QuietIcon(c, "wfile-panel-refresh", refreshLabel, refreshLabel, icons.RefreshCw,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).
				Disabled(view.loading || !hasServer).Clicked() {
				m.mu.Lock()
				tab.gen++
				tab.loaded = false
				tab.failed = false
				tab.errText = ""
				m.mu.Unlock()
				m.loadMobileWorkspaceFileTab(tab, server.Connection())
			}
		})
		header.Role(ui.RoleGroup).Label(msg(c, "sidepane.file", nil))

		errText := view.errText
		if errText == "" && !hasServer && view.text == "" {
			errText = msg(c, "files.noServer", nil)
		}
		body := ui.Column(c.Key("wfile-panel-body")).Grow(1).MinHeight(0).FillWidth()
		body.Children(func() {
			clientui.FilePreviewView(c, clientui.FileViewerData{
				Path:           view.path,
				Name:           path.Base(view.path),
				Text:           view.text,
				MarkdownSource: true,
				Loading:        view.loading,
				Error:          errText,
				Binary:         view.binary,
				Partial:        view.partial,
				Editor:         view.edState,
			})
		})
	})
}
