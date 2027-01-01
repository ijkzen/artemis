package mobileui

import (
	"context"
	"path/filepath"
	"strings"
	"sync"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// Mobile composer @file cross-root search cache: searches session cwd (or
// draft primary root) plus all project roots deduplicated, cwd first.

type mobileFileSearchCache struct {
	query    string
	rootsKey string
	items    []clientui.FileMentionItem
	loading  bool
	done     bool
	gen      uint64
}

func (m *Mobile) mobileComposerFileScope() (workspaceID, cwd, sessionID string, roots []string) {
	server, _, ok := m.activeServer()
	if !ok || server == nil {
		return "", "", "", nil
	}
	var ws clientcore.Workspace
	foundWS := false
	if top, active := m.draftActive(); active {
		workspaceID = string(top.workspace)
		for _, item := range server.Workspaces() {
			if item.ID == top.workspace {
				ws, foundWS = item, true
				cwd = ws.Root
				break
			}
		}
	} else if _, proj, open := m.activeSession(); open {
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
	var wsRoots []string
	if foundWS {
		wsRoots = mobileWorkspaceRootPaths(ws)
	}
	seen := map[string]bool{}
	for _, r := range append([]string{cwd}, wsRoots...) {
		if r != "" && !seen[r] {
			seen[r] = true
			roots = append(roots, r)
		}
	}
	return workspaceID, cwd, sessionID, roots
}

func (m *Mobile) composerFiles() []clientui.FileMentionItem {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.fileSearch.items
}

func (m *Mobile) composerFilesLoading() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.fileSearch.loading
}

func (m *Mobile) searchComposerFiles(query string) {
	workspaceID, cwd, sessionID, roots := m.mobileComposerFileScope()
	rootsKey := strings.Join(roots, "\n")
	m.mu.Lock()
	c := &m.fileSearch
	if c.query == query && c.rootsKey == rootsKey && (c.loading || c.done) {
		m.mu.Unlock()
		return
	}
	c.gen++
	gen := c.gen
	c.query = query
	c.rootsKey = rootsKey
	c.done = false
	c.loading = true
	c.items = nil
	m.mu.Unlock()

	server, _, ok := m.activeServer()
	if !ok || server == nil || len(roots) == 0 {
		m.mu.Lock()
		if c.gen == gen {
			m.fileSearch.items = []clientui.FileMentionItem{}
			m.fileSearch.loading = false
			m.fileSearch.done = true
		}
		m.mu.Unlock()
		return
	}
	conn := server.Connection()
	go func() {
		perRoot := make([][]clientui.FileMentionItem, len(roots))
		var wg sync.WaitGroup
		for i, root := range roots {
			i, root := i, root
			wg.Add(1)
			go func() {
				defer wg.Done()
				list, err := conn.SearchWorkspaceFiles(context.Background(),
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
						Name: item.Name, RelativePath: item.RelativePath,
						RootName: rootName, MentionPath: mentionPath, AbsPath: item.Path,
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
		m.mu.Lock()
		if m.fileSearch.gen == gen {
			m.fileSearch.items = merged
			m.fileSearch.loading = false
			m.fileSearch.done = true
		}
		m.mu.Unlock()
	}()
}
