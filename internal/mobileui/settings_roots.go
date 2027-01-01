package mobileui

import (
	"path/filepath"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// Mobile settings definition root selection (ZCode H2 / D52): a project with
// multiple roots shows a root SettingsSelectTouch on its Skills / Agents /
// Commands settings pages. Default primary root keeps legacy cache keys and
// query strings.

func (m *Mobile) mobileDefRootMap() map[string]string {
	if m.defRootSel == nil {
		m.defRootSel = map[string]string{}
	}
	return m.defRootSel
}

func (m *Mobile) mobileDefSelectedRoot(workspaceID, page string) (string, bool) {
	if workspaceID == "" {
		return "", false
	}
	server, _, ok := m.activeServer()
	if !ok || server == nil {
		return "", false
	}
	m.mu.Lock()
	sel := m.mobileDefRootMap()[page]
	m.mu.Unlock()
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

func (m *Mobile) mobileDefListKey(workspaceID, page string) string {
	root, extra := m.mobileDefSelectedRoot(workspaceID, page)
	if !extra {
		return workspaceID
	}
	return workspaceID + "\x00" + root
}

func (m *Mobile) mobileDefRootArgs(workspaceID, page string) []string {
	root, extra := m.mobileDefSelectedRoot(workspaceID, page)
	if !extra {
		return nil
	}
	return []string{root}
}

func (m *Mobile) mobileDefExtraRoot(workspaceID, page string) bool {
	_, extra := m.mobileDefSelectedRoot(workspaceID, page)
	return extra
}

func (m *Mobile) mobileProjectRootSelector(c *ui.Context, server *clientcore.ServerCore, workspaceID, page string) {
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
	countBase := map[string]int{}
	for _, r := range ws.Roots {
		countBase[filepath.Base(r.Root)]++
	}
	items := make([]clientui.SettingsSelectItem, 0, len(ws.Roots))
	labelOf := map[string]string{}
	for _, r := range ws.Roots {
		base := filepath.Base(r.Root)
		label := base
		if countBase[base] > 1 {
			label = filepath.Base(filepath.Dir(r.Root)) + "/" + base
		}
		labelOf[r.Root] = label
		items = append(items, clientui.SettingsSelectItem{Value: r.Root, Label: label})
	}
	cur, _ := m.mobileDefSelectedRoot(workspaceID, page)
	if cur == "" {
		cur = ws.Root
	}
	curLabel := labelOf[cur]
	if curLabel == "" {
		curLabel = cur
	}
	m.mu.Lock()
	if m.defRootOpen == nil {
		m.defRootOpen = map[string]*bool{}
	}
	openPtr := m.defRootOpen[page]
	if openPtr == nil {
		b := false
		m.defRootOpen[page] = &b
		openPtr = &b
	}
	m.mu.Unlock()

	clientui.SettingsSelectTouch(c, clientui.SettingsSelectOptions{
		Key:          page + "-root-select",
		Open:         openPtr,
		Value:        curLabel,
		TriggerLabel: msg(c, "settings.definitions.folder", nil) + ": " + curLabel,
		Items:        items,
		OnPick: func(choice string) {
			m.mu.Lock()
			m.mobileDefRootMap()[page] = choice
			switch page {
			case "skills":
				m.skillDetailOpen = false
				m.skillFormOpen = false
				m.skillDeleteOpen = false
			case "commands":
				m.commandFormOpen = false
				m.commandDeleteOpen = false
			case "agents":
				m.agentFormOpen = false
				m.agentDeleteOpen = false
			}
			m.mu.Unlock()
		},
	})
}
