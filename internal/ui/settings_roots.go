package ui

import (
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// Settings definition pages (skills / agents / commands) target a selected
// project root when the project has multiple roots. Default (no explicit
// selection, or primary selected) keeps the exact legacy list cache key and
// wire requests without a `root` query parameter.

// defRootSelMap returns (creating lazily) the per-page selected root map.
func (d *Desktop) defRootMap() map[string]string {
	if d.defRootSel == nil {
		d.defRootSel = map[string]string{}
	}
	return d.defRootSel
}

// defListKey is the list cache / fetch-gate key for a settings workspace on a
// given page: workspace ID for the default primary root, or workspace+root
// for an explicitly selected additional root.
func (d *Desktop) defListKey(workspaceID, page string) string {
	root, extra := d.defSelectedRoot(workspaceID, page)
	if !extra {
		return workspaceID
	}
	return workspaceID + "\x00" + root
}

// defRootArgs is the variadic root argument slice for clientkit methods.
func (d *Desktop) defRootArgs(workspaceID, page string) []string {
	root, extra := d.defSelectedRoot(workspaceID, page)
	if !extra {
		return nil
	}
	return []string{root}
}

// defExtraRoot reports whether an additional (non-primary) root is selected.
func (d *Desktop) defExtraRoot(workspaceID, page string) bool {
	_, extra := d.defSelectedRoot(workspaceID, page)
	return extra
}

func (d *Desktop) defSelectedRoot(workspaceID, page string) (string, bool) {
	if workspaceID == "" {
		return "", false
	}
	server, _, ok := d.activeServer()
	if !ok || server == nil {
		return "", false
	}
	d.mu.Lock()
	sel := d.defRootMap()[page]
	d.mu.Unlock()
	var ws *clientcore.Workspace
	for _, item := range server.Workspaces() {
		if string(item.ID) == workspaceID {
			copyItem := item
			ws = &copyItem
			break
		}
	}
	if ws == nil {
		return "", false
	}
	if sel == "" || sel == ws.Root {
		return ws.Root, false
	}
	for _, r := range ws.Roots {
		if r.Root == sel {
			return sel, true
		}
	}
	return ws.Root, false
}

// projectRootSelector renders a SettingsSelect choosing among a multi-root
// project's roots (only when it has more than one root). Choosing a root
// resets list caches for that root and closes any open definition form or
// detail modal so no draft writes to the wrong folder.
func (d *Desktop) projectRootSelector(c *ui.Context, server *clientcore.ServerCore, workspaceID, page string) {
	if server == nil {
		return
	}
	var ws clientcore.Workspace
	found := false
	for _, item := range server.Workspaces() {
		if string(item.ID) == workspaceID {
			ws = item
			found = true
			break
		}
	}
	if !found || len(ws.Roots) <= 1 {
		return
	}
	items := make([]clientui.SettingsSelectItem, 0, len(ws.Roots))
	countBase := map[string]int{}
	for _, r := range ws.Roots {
		countBase[filepath.Base(r.Root)]++
	}
	labelOf := map[string]string{}
	for _, r := range ws.Roots {
		base := filepath.Base(r.Root)
		label := base
		if countBase[base] > 1 {
			label = filepath.Base(filepath.Dir(r.Root)) + "/" + base
		}
		if label == "" {
			label = strings.TrimSpace(r.Root)
		}
		labelOf[r.Root] = label
		items = append(items, clientui.SettingsSelectItem{Value: r.Root, Label: label})
	}
	cur, _ := d.defSelectedRoot(workspaceID, page)
	if cur == "" {
		cur = ws.Root
	}
	curLabel := labelOf[cur]
	if curLabel == "" {
		curLabel = cur
	}
	d.mu.Lock()
	if d.defRootOpen == nil {
		d.defRootOpen = map[string]*bool{}
	}
	openPtr := d.defRootOpen[page]
	if openPtr == nil {
		b := false
		d.defRootOpen[page] = &b
		openPtr = &b
	}
	d.mu.Unlock()

	clientui.SettingsSelect(c, page+"-root-select", openPtr, 180, curLabel, items, func(choice string) {
		d.mu.Lock()
		d.defRootMap()[page] = choice
		switch page {
		case "skills":
			d.skillDetailOpen = false
			d.skillFormOpen = false
			d.skillDeleteOpen = false
		case "commands":
			d.commandFormOpen = false
			d.commandDeleteOpen = false
		case "agents":
			d.agentFormOpen = false
			d.agentDeleteOpen = false
		}
		d.mu.Unlock()
	})
}
