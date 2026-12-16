package ui

import (
	"context"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
)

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
	d.openPaneFiles(workspace)
}
