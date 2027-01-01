package ui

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

// The side pane's standalone file preview tabs: one tab per workspace-relative
// path, opened by clicking a tool summary's filename (ZCode's file chip ->
// code viewer side tab). State reconstructs from the tab kind's path, so a
// closed tab reopened from the overview loads itself again.

// paneWorkspaceFile is one open file preview tab's fetch state. Its fields are
// read and written on the UI thread; fetch goroutines report through onMain.
type paneWorkspaceFile struct {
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

func workspaceFileStateKey(workspace, relPath string) string {
	return workspace + "\x00" + relPath
}

// workspaceRelativePath normalizes a tool call's path to a clean
// slash-separated workspace-relative path on every client OS. Server
// workspace roots may use the server's path convention: on Windows,
// filepath.IsAbs rejects a POSIX root such as "/repo/tracked.txt", and on a
// Unix client filepath leaves Windows separators alone. The slash-form root
// prefix is stripped before falling back to clientkit's OS-native resolution.
func workspaceRelativePath(root, rawPath string) string {
	rel := clientkit.WorkspaceRelativePath(root, rawPath)
	rootSlash := path.Clean(filepath.ToSlash(root))
	relSlash := path.Clean(filepath.ToSlash(rel))
	if strings.ContainsAny(root+rel, `\`) || hasWindowsVolume(root) || hasWindowsVolume(rel) {
		rootSlash = path.Clean(strings.ReplaceAll(filepath.ToSlash(root), `\`, "/"))
		relSlash = path.Clean(strings.ReplaceAll(filepath.ToSlash(rel), `\`, "/"))
	}
	if relSlash == "." {
		return ""
	}
	if rootSlash == "" || rootSlash == "." {
		return rel
	}
	if relSlash == rootSlash {
		return ""
	}
	rootAbs := strings.HasPrefix(rootSlash, "/") || hasWindowsVolume(rootSlash)
	if !rootAbs || rootSlash == "/" {
		return rel
	}
	if prefix := strings.TrimSuffix(rootSlash, "/") + "/"; strings.HasPrefix(relSlash, prefix) {
		return strings.TrimPrefix(relSlash, prefix)
	}
	return rel
}

func hasWindowsVolume(p string) bool {
	return len(p) >= 2 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) && p[1] == ':'
}

// cleanSlashPath normalizes either POSIX or Windows separators into a clean
// slash path, independent of the client's own OS (server roots and tool paths
// follow the server's convention, not the client's).
func cleanSlashPath(s string) string {
	return path.Clean(strings.ReplaceAll(s, "\\", "/"))
}

// pathInsideRootDir returns target's slash-separated path relative to root
// when target is inside (or equal to) root.
func pathInsideRootDir(root, target string) (string, bool) {
	rootSlash := strings.TrimSuffix(cleanSlashPath(root), "/")
	targetSlash := cleanSlashPath(target)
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
	if strings.HasPrefix(strings.ToLower(targetSlash), strings.ToLower(prefix)) && len(targetSlash) >= len(prefix) {
		return targetSlash[len(prefix):], true
	}
	return "", false
}

// resolveTranscriptFileLoc resolves rawPath to a dedupe key, server root
// scope, sessionID, request path, and tab kind. Primary-root files keep their
// workspace-relative tab kind/path (backwards compatible); files in another
// root (or a worktree cwd outside roots) use their absolute path scoped to
// that root so different roots never collide.
func (d *Desktop) resolveTranscriptFileLoc(workspace, rawPath string) (stateKey, root, sessionID, reqPath, kind string) {
	_, wsPrimary := d.workspaceInfo(workspace)
	var wsRoots []string
	server, _, hasServer := d.activeServer()
	if hasServer && server != nil {
		for _, item := range server.Workspaces() {
			if string(item.ID) == workspace {
				wsPrimary = item.Root
				wsRoots = workspaceRootPaths(item)
				break
			}
		}
	}
	cwd := wsPrimary
	if _, proj, ok := d.activeSession(); ok && string(proj.Session.WorkspaceID) == workspace && proj.Session.Directory != "" {
		cwd = proj.Session.Directory
		sessionID = string(proj.Session.ID)
	}
	candidates := make([]string, 0, len(wsRoots)+1)
	seenC := map[string]bool{}
	for _, r := range append([]string{cwd}, wsRoots...) {
		if r != "" && !seenC[r] {
			seenC[r] = true
			candidates = append(candidates, r)
		}
	}
	rawSlash := cleanSlashPath(rawPath)
	var abs string
	if strings.HasPrefix(rawSlash, "/") || hasWindowsVolume(rawSlash) || filepath.IsAbs(rawPath) {
		abs = rawSlash
	} else {
		abs = path.Join(cleanSlashPath(cwd), rawSlash)
	}
	for _, r := range candidates {
		if rel, ok := pathInsideRootDir(r, abs); ok && rel != "" {
			if r == wsPrimary {
				return workspaceFileStateKey(workspace, rel), "", sessionID, rel, clientui.WorkspaceFileTabKind(rel)
			}
			sk := workspaceFileStateKey(r, rel)
			absInRoot := path.Join(cleanSlashPath(r), rel)
			return sk, r, sessionID, absInRoot, clientui.WorkspaceFileTabKind(absInRoot)
		}
	}
	return "", "", "", "", ""
}

// openTranscriptFilePreview opens — or activates, deduped — the side pane's
// file preview tab for rawPath across all project roots.
func (d *Desktop) openTranscriptFilePreview(rawPath string) {
	d.syncPane()
	workspace := d.paneWorkspaceID()
	if workspace == "" || rawPath == "" {
		return
	}
	stateKey, root, sessionID, reqPath, kind := d.resolveTranscriptFileLoc(workspace, rawPath)
	if stateKey == "" || reqPath == "" {
		return
	}
	d.mu.Lock()
	if d.paneFiles == nil {
		d.paneFiles = map[string]*paneWorkspaceFile{}
	}
	if d.paneFiles[stateKey] == nil {
		d.paneFiles[stateKey] = &paneWorkspaceFile{
			workspace: workspace, path: reqPath, root: root, sessionID: sessionID,
			kind: kind, stateKey: stateKey,
		}
	}
	d.mu.Unlock()
	d.openPaneWith(kind)
}

// ensureWorkspaceFileTab returns the live state for a wfile tab kind, creating
// an unfetched entry when the tab came from saved tabs or recently closed.
func (d *Desktop) ensureWorkspaceFileTab(kind string) *paneWorkspaceFile {
	parsed, ok := clientui.WorkspaceFileTabPath(kind)
	if !ok {
		return nil
	}
	fallbackWS := d.paneWorkspaceID()
	d.mu.Lock()
	workspace := d.paneWorkspace
	if workspace == "" {
		workspace = fallbackWS
	}
	if workspace == "" {
		d.mu.Unlock()
		return nil
	}
	d.mu.Unlock()

	stateKey, root, sessionID, reqPath, parsedKind := d.resolveTranscriptFileLoc(workspace, parsed)
	if stateKey == "" {
		rel := workspaceRelativePath("", parsed)
		_ = rel
		stateKey = workspaceFileStateKey(workspace, parsed)
		root = ""
		sessionID = ""
		reqPath = parsed
	}
	_ = parsedKind

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.paneFiles == nil {
		d.paneFiles = map[string]*paneWorkspaceFile{}
	}
	if tab := d.paneFiles[stateKey]; tab != nil {
		return tab
	}
	tab := &paneWorkspaceFile{workspace: workspace, path: reqPath, root: root, sessionID: sessionID,
		kind: kind, stateKey: stateKey}
	d.paneFiles[stateKey] = tab
	return tab
} // loadWorkspaceFileTab starts one tab's full-file fetch once until it lands or
// fails (refresh clears those marks and bumps gen to supersede in-flight reads).
func (d *Desktop) loadWorkspaceFileTab(tab *paneWorkspaceFile, conn *clientkit.Connection) {
	if tab == nil || conn == nil || tab.loading || tab.loaded || tab.failed {
		return
	}
	tab.loading = true
	tab.errText = ""
	gen := tab.gen
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		res, err := clientkit.ReadWorkspaceFileText(ctx, conn,
			clientcore.ParseID(tab.workspace), tab.path)
		var edState *editor.State
		if err == nil && !res.Binary {
			edState = clientui.NewReadOnlyCodeEditor(tab.path, res.Text)
		}
		d.onMain(func() {
			d.mu.Lock()
			key := tab.stateKey
			if key == "" {
				key = workspaceFileStateKey(tab.workspace, tab.path)
			}
			live := d.paneFiles[key] == tab
			d.mu.Unlock()
			if !live || tab.gen != gen {
				return
			}
			tab.loading = false
			if err != nil {
				tab.failed = true
				tab.errText = apiDetail(err)
				return
			}
			tab.text = res.Text
			tab.binary = res.Binary
			tab.partial = res.Partial
			tab.edState = edState
			tab.loaded = true
		})
	}()
}

// workspaceFilePaneView renders the full-bleed file preview tab below the strip:
// a 40-DIP path/refresh header and the shared line-numbered file body.
func (d *Desktop) workspaceFilePaneView(c *ui.Context, kind string) {
	t := c.Theme()
	tab := d.ensureWorkspaceFileTab(kind)
	if tab == nil {
		return
	}
	server, _, hasServer := d.activeServer()
	if hasServer && server != nil {
		d.loadWorkspaceFileTab(tab, server.Connection())
	}
	refreshLabel := msg(c, "sidepane.refreshFile", nil)
	header := ui.Row(c.Key("wfile-tab-header")).Height(40).FillWidth().AlignItems(ui.Center).Gap(8).
		Padding(0, clientui.Space12).Background(t.Surface.Alpha(0.3)).
		BorderWidth(0, 0, clientui.Hairline, 0).BorderColor(t.Border)
	header.Children(func() {
		ui.Icon(c, icons.FileText).FontSize(14).TextColor(t.TextMuted).Shrink(0)
		pathText := ui.Text(c, tab.path).FontSize(12).Grow(1).SingleLine().TextColor(t.Text)
		clientui.Tooltip(c, pathText, tab.path)
		if clientui.QuietIcon(c, "wfile-refresh", refreshLabel, refreshLabel, icons.RefreshCw).
			Disabled(tab.loading || !hasServer).Clicked() {
			tab.gen++
			tab.loaded = false
			tab.failed = false
			tab.errText = ""
			d.loadWorkspaceFileTab(tab, server.Connection())
		}
	})
	header.Role(ui.RoleGroup).Label(msg(c, "sidepane.file", nil))

	errText := tab.errText
	if errText == "" && !hasServer && tab.text == "" {
		errText = msg(c, "files.noServer", nil)
	}
	body := ui.Column(c.Key("wfile-tab-body")).Grow(1).MinHeight(0).FillWidth().FillHeight()
	body.Children(func() {
		clientui.FilePreviewView(c, clientui.FileViewerData{
			Path: tab.path,
			Name: path.Base(tab.path),
			Text: tab.text,
			// Show the file's source text with line numbers rather than a
			// rendered Markdown view: the tab promises the file's full text.
			MarkdownSource: true,
			Loading:        tab.loading,
			Error:          errText,
			Binary:         tab.binary,
			Partial:        tab.partial,
			Editor:         tab.edState,
		})
	})
}
