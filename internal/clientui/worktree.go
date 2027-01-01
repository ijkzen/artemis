package clientui

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// maxWorktreeListedRefs caps local and remote branch groups in the dropdown
// so large repositories keep the menu compact, matching the reference's 30.
const maxWorktreeListedRefs = 30

// WorktreeDraftBarOptions configures the draft worktree controls that live
// on the repository row of the composer: optional starting-branch capsule
// next to the project chip, worktree checkbox at the row's right end, and
// compact notes below the row. Touch switches sizing to mobile 44-DIP rows.
type WorktreeDraftBarOptions struct {
	Checked           bool
	Ref               string // empty means current HEAD
	CurrentBranchName string // label shown when Ref is empty
	HeadDetailLabel   string // branch or detached sha label inside Current HEAD (...)
	LocalBranches     []string
	RemoteBranches    []string
	IncludeEntries    []string
	Touch             bool // true on mobile rows (44-DIP touch targets)
	OnToggle          func(on bool)
	OnSelectRef       func(ref string) // "" selects current HEAD
}

func (o WorktreeDraftBarOptions) minHeight() float32 {
	if o.Touch {
		return 44
	}
	return 28
}

func (o WorktreeDraftBarOptions) labelSize() float32 {
	if o.Touch {
		return 14
	}
	return 12
}

// WorktreeBranchCapsule renders the starting-branch picker capsule for
// embedding inside the composer repository row when worktree is on.
func WorktreeBranchCapsule(c *ui.Context, o WorktreeDraftBarOptions) {
	t := c.Theme()
	trigger := o.Ref
	if trigger == "" {
		trigger = o.CurrentBranchName
	}
	chip := ui.ButtonBase(c.Key("worktree-ref-picker")).Padding(Space4, Space8).Radius(6).Gap(Space4).
		AlignItems(ui.Center).MinHeight(o.minHeight()).Label(msg(c, "worktree.branch.button", map[string]any{"branch": trigger}))
	switch {
	case chip.Pressed():
		chip.Background(t.SurfacePressed)
	case chip.Hovered():
		chip.Background(t.SurfaceHover)
	}
	maxLabelW := float32(160)
	if o.Touch {
		maxLabelW = 104
	}
	chip.Children(func() {
		ui.Icon(c, icons.GitBranch).FontSize(16).TextColor(t.TextMuted)
		ui.Text(c, trigger).FontSize(o.labelSize()).MaxWidth(maxLabelW).SingleLine()
		ui.Icon(c, icons.ChevronDown).FontSize(12).TextColor(t.TextMuted)
	})
	chip.PopoverMenuButton(func(m *ui.Menu) {
		headLabel := o.HeadDetailLabel
		if headLabel == "" {
			headLabel = o.CurrentBranchName
		}
		headItem := m.Item(msg(c, "worktree.ref.currentHead", map[string]any{"ref": headLabel}))
		if o.Ref == "" {
			headItem.Trailing("✓")
		}
		if headItem.Chosen() && o.OnSelectRef != nil {
			o.OnSelectRef("")
		}
		listedAny := false
		for _, branches := range [][]string{o.LocalBranches, o.RemoteBranches} {
			if len(branches) == 0 {
				continue
			}
			if listedAny {
				m.Separator()
			}
			limit := len(branches)
			if limit > maxWorktreeListedRefs {
				limit = maxWorktreeListedRefs
			}
			for i := 0; i < limit; i++ {
				name := branches[i]
				item := m.Item(name)
				if o.Ref == name {
					item.Trailing("✓")
				}
				if item.Chosen() && o.OnSelectRef != nil {
					o.OnSelectRef(name)
				}
				listedAny = true
			}
		}
	}, ComposerMenuOptions(t, false, 288))
}

// WorktreeToggleCheckbox renders the worktree checkbox for the right end of
// the composer repository row.
func WorktreeToggleCheckbox(c *ui.Context, o WorktreeDraftBarOptions) {
	checked := o.Checked
	cb := ui.Checkbox(c.Key("worktree-toggle"), &checked, msg(c, "worktree.toggle.label", nil)).MinHeight(o.minHeight())
	Tooltip(c, cb, msg(c, "worktree.toggle.tooltip", nil))
	if checked != o.Checked && o.OnToggle != nil {
		o.OnToggle(checked)
	}
}

// WorktreeDraftNotes renders compact start-point and WS-6 include notes
// below the repository row only while worktree is checked.
func WorktreeDraftNotes(c *ui.Context, o WorktreeDraftBarOptions) {
	if !o.Checked {
		return
	}
	t := c.Theme()
	ui.Column(c.Key("worktree-draft-notes")).FillWidth().Gap(Space2).Children(func() {
		ui.Text(c, msg(c, "worktree.ref.note", nil)).FontSize(12).TextColor(t.TextMuted).FillWidth()
		if len(o.IncludeEntries) > 0 {
			patterns := strings.Join(o.IncludeEntries, ", ")
			ui.Text(c, msg(c, "worktree.include.note", map[string]any{"patterns": patterns})).
				FontSize(12).TextColor(t.TextMuted).FillWidth()
		}
	})
}

// WorktreeCreationViewOptions configures the in-flight / failed worktree
// session creation card shown instead of the draft composer while active.
type WorktreeCreationViewOptions struct {
	Phase             string // creation phase string (creating/starting-session/awaiting-attachments/failed)
	PromptText        string
	Output            string
	ExpandedOutput    bool
	ErrorCode         string
	ErrorDetail       string
	Running           bool // a local HTTP call is currently in flight
	OnRetry           func(initialize bool)
	OnWithoutWorktree func()
	OnDismiss         func()
	OnToggleOutput    func()
}

// WorktreeCreationView renders the user message preview plus the progress or
// failure card for a worktree session being created on the server.
func WorktreeCreationView(c *ui.Context, o WorktreeCreationViewOptions) {
	t := c.Theme()
	failed := o.Phase == "failed"
	ui.Column(c.Key("worktree-creation-view")).Gap(Space12).FillWidth().Children(func() {
		if strings.TrimSpace(o.PromptText) != "" {
			ui.Column(c.Key("worktree-prompt-preview")).FillWidth().Padding(Space12).Radius(12).
				Background(t.SurfacePressed).Children(func() {
				ui.Text(c, o.PromptText).FontSize(14).TextColor(t.Text).FillWidth()
			})
		}
		card := ui.Column(c.Key("worktree-creation-card")).Gap(Space8).Padding(Space12).Radius(12).
			BorderWidth(0.5).BorderColor(t.Border).Background(t.Surface).FillWidth()
		if failed {
			card.BorderColor(t.Danger.Alpha(0.3))
		}
		card.Children(func() {
			titleKey := "worktree.creating"
			if o.Phase != "creating" {
				titleKey = "worktree.startingSession"
			}
			if failed {
				titleKey = "worktree.failed"
			}
			title := msg(c, titleKey, nil)
			ui.Row(c).Gap(Space8).AlignItems(ui.Center).Children(func() {
				if failed {
					ui.Icon(c, icons.CircleAlert).FontSize(16).TextColor(t.Danger)
					ui.Text(c, title).FontSize(14).Bold().TextColor(t.Text).Role(ui.RoleAlert).Label(title)
				} else {
					ui.Spinner(c)
					ui.Text(c, title).FontSize(14).Bold().TextColor(t.Text).Role(ui.RoleStatus).Label(title)
				}
			})
			if failed {
				ui.Text(c, WorktreeErrorMessage(c, o.ErrorCode)).FontSize(13).TextColor(t.Text).FillWidth()
				if strings.TrimSpace(o.ErrorDetail) != "" {
					ui.Text(c, o.ErrorDetail).FontSize(12).TextColor(t.TextMuted).FillWidth()
				}
				if o.ErrorCode == "unborn_head" {
					primary := ui.PrimaryButton(c.Key("worktree-initialize"), msg(c, "worktree.initialize", nil)).
						Disabled(o.Running).MinHeight(32)
					if primary.Clicked() && o.OnRetry != nil {
						o.OnRetry(true)
					}
				}
				ui.Row(c).FillWidth().Gap(Space8).AlignItems(ui.Center).Children(func() {
					retry := ui.Button(c.Key("worktree-retry"), msg(c, "worktree.retry", nil)).Disabled(o.Running).MinHeight(32)
					if retry.Clicked() && o.OnRetry != nil {
						o.OnRetry(false)
					}
					plain := ui.Button(c.Key("worktree-continue-local"), msg(c, "worktree.continueLocal", nil)).Disabled(o.Running).MinHeight(32)
					if plain.Clicked() && o.OnWithoutWorktree != nil {
						o.OnWithoutWorktree()
					}
					dismiss := ui.Button(c.Key("worktree-dismiss"), msg(c, "worktree.dismiss", nil)).Disabled(o.Running).MinHeight(32)
					if dismiss.Clicked() && o.OnDismiss != nil {
						o.OnDismiss()
					}
				})
			}
			if strings.TrimSpace(o.Output) != "" {
				toggleLabel := msg(c, "worktree.showOutput", nil)
				if o.ExpandedOutput {
					toggleLabel = msg(c, "worktree.hideOutput", nil)
				}
				toggle := ui.ButtonBase(c.Key("worktree-output-toggle")).Padding(Space4, Space8).Radius(6).
					MinHeight(28).Justify(ui.Start).Label(toggleLabel)
				if toggle.Clicked() && o.OnToggleOutput != nil {
					o.OnToggleOutput()
				}
				toggle.Children(func() {
					ui.Text(c, toggleLabel).FontSize(12).TextColor(t.TextMuted)
				})
			}
			if o.ExpandedOutput && strings.TrimSpace(o.Output) != "" {
				scroll := ui.Scroll(c.Key("worktree-output-scroll")).FillWidth().Height(160).
					Background(t.SurfacePressed).Radius(8)
				scroll.Children(func() {
					ui.Column(c).FillWidth().Padding(Space8).Children(func() {
						ui.Text(c, o.Output).Font("monospace").FontSize(12).TextColor(t.Text).FillWidth()
					})
				})
			}
		})
	})
}

// WorktreeErrorMessage localizes a structured server error code.
func WorktreeErrorMessage(c *ui.Context, code string) string {
	switch code {
	case "unborn_head":
		return msg(c, "worktree.err.unborn_head", nil)
	case "invalid_base":
		return msg(c, "worktree.err.invalid_base", nil)
	case "invalid_name":
		return msg(c, "worktree.err.invalid_name", nil)
	case "start_ref_missing_subdir":
		return msg(c, "worktree.err.start_ref_missing_subdir", nil)
	case "copy_failed":
		return msg(c, "worktree.err.copy_failed", nil)
	case "not_repository":
		return msg(c, "worktree.err.not_repository", nil)
	case "git_failed":
		return msg(c, "worktree.err.git_failed", nil)
	case "session_failed":
		return msg(c, "worktree.err.session_failed", nil)
	case "upload_failed":
		return msg(c, "worktree.err.upload_failed", nil)
	case "transport":
		return msg(c, "worktree.err.transport", nil)
	default:
		return msg(c, "worktree.err.generic", nil)
	}
}

// WorktreeMarkerViewOptions configures a persistent "Worktree created" card.
type WorktreeMarkerViewOptions struct {
	ID       string
	Path     string
	SHA      string
	Ref      string
	Output   string
	Expanded bool
	OnToggle func()
}

// WorktreeMarkerView renders a compact expandable timeline card for a
// worktree creation. It is not a user bubble and its body never enters the
// model context; the accessible label is a stable catalog string.
func WorktreeMarkerView(c *ui.Context, o WorktreeMarkerViewOptions) {
	t := c.Theme()
	title := msg(c, "worktree.created.title", nil)
	ui.Column(c.Key("worktree-marker-wrap-"+o.ID)).FillWidth().Padding(Space8, Space16).Children(func() {
		card := ui.Column(c.Key("worktree-marker-" + o.ID)).FillWidth().Radius(12).
			BorderWidth(0.5).BorderColor(t.Border).Background(t.Surface)
		card.Children(func() {
			header := ui.ButtonBase(c.Key("worktree-marker-btn-"+o.ID)).FillWidth().Padding(Space8, Space12).
				Radius(12).Gap(Space8).AlignItems(ui.Center).Label(title)
			header.Children(func() {
				ui.Icon(c, icons.GitBranch).FontSize(16).TextColor(t.TextMuted)
				ui.Text(c, title).FontSize(13).TextColor(t.Text)
				short := o.SHA
				if len(short) > 7 {
					short = short[:7]
				}
				if short != "" {
					ui.Text(c, short).Font("monospace").FontSize(12).TextColor(t.TextMuted)
				}
				ui.Spacer(c)
				if o.Expanded {
					ui.Icon(c, icons.ChevronDown).FontSize(16).TextColor(t.TextMuted)
				} else {
					ui.Icon(c, icons.ChevronRight).FontSize(16).TextColor(t.TextMuted)
				}
			})
			if header.Clicked() && o.OnToggle != nil {
				o.OnToggle()
			}
			if o.Expanded {
				ui.Column(c).Padding(Space4, Space12, Space12, Space12).Gap(Space4).FillWidth().Children(func() {
					if o.Path != "" {
						ui.Text(c, o.Path).Font("monospace").FontSize(12).TextColor(t.TextMuted).FillWidth()
					}
					if o.Ref != "" {
						ui.Text(c, msg(c, "worktree.marker.ref", map[string]any{"ref": o.Ref})).FontSize(12).TextColor(t.TextMuted).FillWidth()
					}
					if strings.TrimSpace(o.Output) != "" {
						ui.Text(c, o.Output).Font("monospace").FontSize(12).TextColor(t.Text).FillWidth()
					}
				})
			}
		})
	})
}

// WorktreeReadOnlyBanner is the read-only composer replacement when a
// worktree session's directory has been deleted.
func WorktreeReadOnlyBanner(c *ui.Context) {
	t := c.Theme()
	text := msg(c, "worktree.readonly", nil)
	ui.Row(c.Key("worktree-readonly-banner")).FillWidth().Padding(Space12).Radius(12).
		Background(t.Surface).BorderWidth(0.5).BorderColor(t.Border).
		Role(ui.RoleStatus).Label(text).Children(func() {
		ui.Text(c, text).FontSize(13).TextColor(t.TextMuted).FillWidth()
	})
}

// WorktreeMarkerExpansion holds expanded-card toggles on the shell struct.
type WorktreeMarkerExpansion struct {
	Expanded map[string]bool
}

// IsExpanded reports whether one marker card is open.
func (m *WorktreeMarkerExpansion) IsExpanded(id string) bool {
	return m != nil && m.Expanded[id]
}

// Toggle flips one marker card's expanded state.
func (m *WorktreeMarkerExpansion) Toggle(id string) {
	if m.Expanded == nil {
		m.Expanded = make(map[string]bool)
	}
	m.Expanded[id] = !m.Expanded[id]
}
