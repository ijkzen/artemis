package clientui

import (
	"fmt"
	"path/filepath"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// ProjectEditorDraft is the unsaved form state for one project create or edit
// flow. Roots, Primary, Name, and Browsing change only in memory until Save /
// Create is explicitly chosen; shells own persistence and directory browsing.
type ProjectEditorDraft struct {
	Editing      bool
	WorkspaceID  string
	BaseRevision int64
	// Name is the name input's bound value. On create it starts empty with a
	// placeholder; on edit it starts at the project's current name.
	Name string
	// lastName is the last input value observed after a build, used to detect
	// user keystrokes without an input callback.
	lastName   string
	NameEdited bool
	Roots      []string
	Primary    string
	Browsing   bool
	Busy       bool
	ErrText    string
	// Gen invalidates late async replies when a dialog is reopened or closed.
	Gen uint64
}

// NewProjectEditorCreateDraft builds a create-mode draft, optionally seeded
// with initial root paths (first one becomes primary).
func NewProjectEditorCreateDraft(initialRoots ...string) *ProjectEditorDraft {
	d := &ProjectEditorDraft{Roots: []string{}}
	for _, r := range initialRoots {
		d.AddRoot(r)
	}
	d.lastName = d.Name
	return d
}

// NewProjectEditorEditDraft builds an edit-mode draft from a project's current
// values. NameEdited starts false so unrelated root edits keep an existing
// custom name server-side (ZCode nameEdited=false until onChange).
func NewProjectEditorEditDraft(id string, revision int64, name string, roots []string, primary string) *ProjectEditorDraft {
	d := &ProjectEditorDraft{
		Editing:      true,
		WorkspaceID:  id,
		BaseRevision: revision,
		Name:         name,
		Roots:        append([]string(nil), roots...),
		Primary:      primary,
	}
	if d.Primary == "" && len(d.Roots) > 0 {
		d.Primary = d.Roots[0]
	}
	d.lastName = d.Name
	return d
}

// AddRoot appends path after dedup, sets primary only when adding the first
// root, and leaves browsing (ZCode ProjectEditor addRoots).
func (d *ProjectEditorDraft) AddRoot(path string) {
	if d == nil || path == "" {
		return
	}
	hadRoots := len(d.Roots) > 0
	if !containsEditorString(d.Roots, path) {
		d.Roots = append(d.Roots, path)
	}
	if !hadRoots {
		d.Primary = d.Roots[0]
	}
	d.Browsing = false
}

// RemoveRoot removes path from draft roots; removing the primary selects the
// remaining first root or "" when none remain (ZCode remove row handler).
func (d *ProjectEditorDraft) RemoveRoot(path string) {
	if d == nil {
		return
	}
	next := make([]string, 0, len(d.Roots))
	for _, r := range d.Roots {
		if r != path {
			next = append(next, r)
		}
	}
	d.Roots = next
	if d.Primary == path {
		if len(next) > 0 {
			d.Primary = next[0]
		} else {
			d.Primary = ""
		}
	}
}

// SetPrimary changes the draft's primary choice without persisting anything.
func (d *ProjectEditorDraft) SetPrimary(root string) {
	if d == nil {
		return
	}
	if containsEditorString(d.Roots, root) {
		d.Primary = root
	}
}

func containsEditorString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

// ProjectEditorFormOptions configures the shared form body.
type ProjectEditorFormOptions struct {
	// KeyPrefix prefixes element keys (default "project-editor"); keep
	// distinct when a settings page and a dialog could coexist.
	KeyPrefix string
	Draft     *ProjectEditorDraft
	// Touch uses mobile text scale for text sizes.
	Touch bool
}

// ProjectEditorFormBody builds the name input, source folder list or 0-root
// empty block, and optional error line. It returns true when the user clicked
// an add-folder control and the shell should enter its directory browser
// sub-view (set draft.Browsing = true and load server directories).
func ProjectEditorFormBody(c *ui.Context, o ProjectEditorFormOptions) bool {
	draft := o.Draft
	if draft == nil {
		return false
	}
	prefix := o.KeyPrefix
	if prefix == "" {
		prefix = "project-editor"
	}
	t := c.Theme()
	scale := textScale(c)
	bodySize := float32(14)
	labelSize := float32(13)
	if o.Touch {
		bodySize = 16 * scale
		labelSize = 13 * scale
	}
	browseRequested := false
	inputHeight := float32(40)
	rowMin := float32(48)
	touchBtnH := float32(32)
	removeW := float32(32)
	if o.Touch {
		inputHeight = 44
		touchBtnH = 44
		removeW = 44
	}

	ui.Column(c).FillWidth().Gap(4).Children(func() {
		ui.Text(c, message(c, "project.editor.name", nil)).FontSize(labelSize).TextColor(t.TextMuted)
		nameInput := ui.TextInputBase(c.Key(prefix+"-name"), &draft.Name).
			Height(inputHeight).FillWidth().Padding(0, 12).Radius(8).
			BorderWidth(1).Background(InputSurface(t)).BorderColor(t.Border).
			FontSize(bodySize).TextColor(t.Text).
			Placeholder(message(c, "project.editor.new", nil)).
			Label(message(c, "project.editor.name", nil)).
			Disabled(draft.Busy)
		if !o.Touch {
			nameInput.AutoFocus()
		}
		if draft.Name != draft.lastName {
			draft.NameEdited = true
			draft.lastName = draft.Name
		}
		ui.Text(c, message(c, "project.editor.folders", nil)).FontSize(labelSize).TextColor(t.TextMuted)
	})

	if len(draft.Roots) == 0 {
		btn := ui.ButtonBase(c.Key(prefix + "-browse-empty")).
			FillWidth().Height(128).Radius(8).Background(t.Surface).
			BorderWidth(1).BorderColor(t.Border).
			AlignItems(ui.Center).Justify(ui.Center).
			Label(message(c, "project.editor.browse", nil)).Disabled(draft.Busy)
		btn.Children(func() {
			ui.Column(c).AlignItems(ui.Center).Gap(8).Children(func() {
				badge := ui.Row(c).Width(36).Height(36).Radius(18).Background(t.Background).
					AlignItems(ui.Center).Justify(ui.Center)
				badge.Children(func() {
					ui.Icon(c, icons.FolderPlus).FontSize(16).TextColor(t.TextMuted)
				})
				ui.Text(c, message(c, "project.editor.browse", nil)).FontSize(bodySize).FontWeight(600).TextColor(t.Text)
			})
		})
		if btn.Clicked() && !draft.Busy {
			browseRequested = true
		}
	} else {
		ui.Column(c).FillWidth().BorderWidth(1).BorderColor(t.Border).Radius(8).Background(t.Surface).Children(func() {
			for i, root := range draft.Roots {
				root := root
				idx := i
				if i > 0 {
					ui.Row(c.Key(fmt.Sprintf("%s-divider-%d", prefix, idx))).Height(1).FillWidth().Background(t.Border)
				}
				row := ui.Row(c.Key(fmt.Sprintf("%s-root-%d", prefix, idx))).
					FillWidth().MinHeight(rowMin).Padding(8, 12).Gap(8).AlignItems(ui.Center).Label(root)
				row.Children(func() {
					ui.Icon(c, icons.Folder).FontSize(16).TextColor(t.TextMuted)
					nameText := ui.Text(c, filepath.Base(root)).FontSize(bodySize).TextColor(t.Text).Grow(1).SingleLine()
					Tooltip(c, nameText, root)
					if root == draft.Primary {
						badge := ui.Row(c.Key(fmt.Sprintf("%s-primary-badge-%d", prefix, idx))).
							MinHeight(28).Padding(0, 8).Radius(6).BorderWidth(1).BorderColor(t.Border).
							AlignItems(ui.Center).Justify(ui.Center).
							Label(message(c, "project.editor.primary", nil))
						badge.Children(func() {
							ui.Text(c, message(c, "project.editor.primary", nil)).FontSize(labelSize).TextColor(t.TextMuted)
						})
					} else {
						setLabel := message(c, "project.editor.setPrimary", nil) + ": " + root
						setBtn := ui.ButtonBase(c.Key(fmt.Sprintf("%s-set-primary-%d", prefix, idx))).
							MinHeight(32).Padding(4, 8).Radius(6).
							AlignItems(ui.Center).Justify(ui.Center).
							Label(setLabel).Disabled(draft.Busy)
						setBtn.Children(func() {
							ui.Text(c, message(c, "project.editor.setPrimary", nil)).FontSize(labelSize).TextColor(t.TextMuted)
						})
						if setBtn.Hovered() {
							setBtn.Background(t.SurfaceHover)
						}
						if setBtn.Clicked() && !draft.Busy {
							draft.SetPrimary(root)
						}
					}
					removeLabel := message(c, "project.editor.removeFolder", nil) + ": " + root
					removeBtn := ui.ButtonBase(c.Key(fmt.Sprintf("%s-remove-root-%d", prefix, idx))).
						Width(removeW).MinHeight(touchBtnH).Radius(6).
						AlignItems(ui.Center).Justify(ui.Center).
						Label(removeLabel).Disabled(draft.Busy)
					Tooltip(c, removeBtn, message(c, "project.editor.removeFolder", nil))
					removeBtn.Children(func() {
						ui.Icon(c, icons.Close).FontSize(16).TextColor(t.TextMuted)
					})
					if removeBtn.Clicked() && !draft.Busy {
						draft.RemoveRoot(root)
					}
				})
			}
			addRow := ui.ButtonBase(c.Key(prefix+"-add-folder")).
				FillWidth().MinHeight(rowMin).Padding(8, 12).Gap(8).
				AlignItems(ui.Center).Justify(ui.Start).
				Label(message(c, "project.editor.addFolder", nil)).Disabled(draft.Busy)
			if addRow.Hovered() {
				addRow.Background(t.SurfaceHover)
			}
			addRow.Children(func() {
				ui.Icon(c, icons.FolderPlus).FontSize(16).TextColor(t.TextMuted)
				ui.Text(c, message(c, "project.editor.addFolder", nil)).FontSize(bodySize).TextColor(t.Text)
			})
			if addRow.Clicked() && !draft.Busy {
				browseRequested = true
			}
		})
	}
	if draft.ErrText != "" {
		ui.Text(c, draft.ErrText).FontSize(labelSize).TextColor(t.Danger).Role(ui.RoleAlert).FillWidth()
	}
	return browseRequested
}

// ProjectEditorFooterAction names a button clicked in the editor footer.
type ProjectEditorFooterAction string

const (
	ProjectEditorFooterNone         ProjectEditorFooterAction = ""
	ProjectEditorFooterSave         ProjectEditorFooterAction = "save"
	ProjectEditorFooterCancel       ProjectEditorFooterAction = "cancel"
	ProjectEditorFooterDelete       ProjectEditorFooterAction = "delete"
	ProjectEditorFooterChoose       ProjectEditorFooterAction = "choose"
	ProjectEditorFooterCancelBrowse ProjectEditorFooterAction = "cancelBrowse"
)

// ProjectEditorFooter builds the bottom action row for form or browser view.
// browseMode selects Cancel-browse + Choose instead of the Save/Create row.
func ProjectEditorFooter(c *ui.Context, keyPrefix string, draft *ProjectEditorDraft, browseMode bool, chooseDisabled ...bool) ProjectEditorFooterAction {
	if draft == nil {
		return ProjectEditorFooterNone
	}
	prefix := keyPrefix
	if prefix == "" {
		prefix = "project-editor"
	}
	t := c.Theme()
	action := ProjectEditorFooterNone
	if browseMode {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Justify(ui.End).Children(func() {
			if ui.Button(c.Key(prefix+"-browse-cancel"), message(c, "common.cancel", nil)).Disabled(draft.Busy).Clicked() {
				action = ProjectEditorFooterCancelBrowse
			}
			disabled := draft.Busy
			if len(chooseDisabled) > 0 && chooseDisabled[0] {
				disabled = true
			}
			choose := ui.PrimaryButton(c.Key(prefix+"-browse-choose"), message(c, "project.editor.browse", nil)).Disabled(disabled)
			if choose.Clicked() {
				action = ProjectEditorFooterChoose
			}
		})
		return action
	}
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
		if draft.Editing {
			del := ui.Button(c.Key(prefix+"-delete"), message(c, "project.editor.delete", nil)).TextColor(t.Danger).Disabled(draft.Busy)
			if del.Clicked() {
				action = ProjectEditorFooterDelete
			}
		}
		ui.Row(c).Grow(1)
		if ui.Button(c.Key(prefix+"-cancel"), message(c, "common.cancel", nil)).Disabled(draft.Busy).Clicked() {
			action = ProjectEditorFooterCancel
		}
		label := message(c, "project.editor.create", nil)
		if draft.Editing {
			label = message(c, "common.save", nil)
		}
		if ui.PrimaryButton(c.Key(prefix+"-save"), label).Disabled(draft.Busy).Clicked() {
			action = ProjectEditorFooterSave
		}
	})
	return action
}
