package ui

import (
	"context"
	"path/filepath"
	"strings"
	"sync"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// Composer @file cross-root search cache. Roots searched are the session cwd
// (or draft primary root) plus all project roots deduplicated, cwd first so
// cwd files use relative mention paths and win path deduplication (ZCode
// fileMentionProvider.ts:137-172).

type fileSearchCache struct {
	query    string
	rootsKey string
	items    []clientui.FileMentionItem
	loading  bool
	done     bool
	gen      uint64
}

func (d *Desktop) composerFileScope() (workspaceID, cwd, sessionID string, roots []string) {
	server, _, ok := d.activeServer()
	if !ok || server == nil {
		return "", "", "", nil
	}
	var ws clientcore.Workspace
	foundWS := false
	if d.draftWorkspace != "" {
		workspaceID = d.draftWorkspace
		for _, item := range server.Workspaces() {
			if string(item.ID) == workspaceID {
				ws, foundWS = item, true
				break
			}
		}
		if foundWS {
			cwd = ws.Root
		}
	} else if _, proj, open := d.activeSession(); open {
		workspaceID = string(proj.Session.WorkspaceID)
		cwd = proj.Session.Directory
		sessionID = string(proj.Session.ID)
		for _, item := range server.Workspaces() {
			if string(item.ID) == workspaceID {
				ws, foundWS = item, true
				break
			}
		}
	}
	if workspaceID == "" || clientcore.IsLooseWorkspace(clientcore.ParseID(workspaceID)) {
		return "", "", "", nil
	}
	var ordered []string
	seen := map[string]bool{}
	var wsRoots []string
	if foundWS {
		wsRoots = workspaceRootPaths(ws)
	}
	for _, r := range append([]string{cwd}, wsRoots...) {
		if r != "" && !seen[r] {
			seen[r] = true
			ordered = append(ordered, r)
		}
	}
	return workspaceID, cwd, sessionID, ordered
}

func (d *Desktop) composerFiles() []clientui.FileMentionItem {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.fileSearch.items
}

func (d *Desktop) composerFilesLoading() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.fileSearch.loading
}

func (d *Desktop) searchComposerFiles(query string) {
	workspaceID, cwd, sessionID, roots := d.composerFileScope()
	rootsKey := strings.Join(roots, "\n")
	d.mu.Lock()
	c := &d.fileSearch
	if c.query == query && c.rootsKey == rootsKey && (c.loading || c.done) {
		d.mu.Unlock()
		return
	}
	c.gen++
	gen := c.gen
	c.query = query
	c.rootsKey = rootsKey
	c.done = false
	c.loading = true
	c.items = nil
	d.mu.Unlock()

	server, _, ok := d.activeServer()
	if !ok || server == nil || len(roots) == 0 {
		d.mu.Lock()
		if c.gen == gen {
			c.items = []clientui.FileMentionItem{}
			c.loading = false
			c.done = true
		}
		d.mu.Unlock()
		return
	}

	go func() {
		perRoot := make([][]clientui.FileMentionItem, len(roots))
		var wg sync.WaitGroup
		for i, root := range roots {
			i, root := i, root
			wg.Add(1)
			go func() {
				defer wg.Done()
				list, err := server.Connection().SearchWorkspaceFiles(context.Background(),
					clientcore.ParseID(workspaceID), root, query, 50, sessionID)
				if err != nil || list == nil {
					return
				}
				rootName := filepath.Base(root)
				rows := make([]clientui.FileMentionItem, 0, len(list.Items))
				for _, item := range list.Items {
					mentionPath := item.Path
					if root == cwd {
						mentionPath = item.RelativePath
					}
					rows = append(rows, clientui.FileMentionItem{
						Name:         item.Name,
						RelativePath: item.RelativePath,
						RootName:     rootName,
						MentionPath:  mentionPath,
						AbsPath:      item.Path,
					})
				}
				perRoot[i] = rows
			}()
		}
		wg.Wait()

		seen := map[string]bool{}
		merged := make([]clientui.FileMentionItem, 0, 50)
		for _, rows := range perRoot {
			for _, row := range rows {
				if seen[row.AbsPath] || len(merged) >= 50 {
					continue
				}
				seen[row.AbsPath] = true
				merged = append(merged, row)
			}
		}
		d.onMain(func() {
			d.mu.Lock()
			if d.fileSearch.gen == gen {
				d.fileSearch.items = merged
				d.fileSearch.loading = false
				d.fileSearch.done = true
			}
			d.mu.Unlock()
		})
	}()
}

// editDraftProject opens the ProjectEditor dialog for the open draft's project.
func (d *Desktop) editDraftProject() {
	if d.draftWorkspace == "" || clientcore.IsLooseWorkspace(clientcore.ParseID(d.draftWorkspace)) {
		return
	}
	server, _, ok := d.activeServer()
	if !ok || server == nil {
		return
	}
	for _, ws := range server.Workspaces() {
		if string(ws.ID) == d.draftWorkspace {
			d.openProjectEditorEdit(ws)
			return
		}
	}
}
