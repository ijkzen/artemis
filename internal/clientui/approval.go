package clientui

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The approval card follows ZCode's PermissionDialog: a dock card that
// carries the ask's localized reason, one preview block per tool kind, a
// numbered option list plus the deny-feedback row, and a hint-and-confirm
// footer. The shells own the selection state and the reply path; this file
// owns the layout, the previews, and the option set the wire's three
// decisions become.

// approvalMeta is the tool metadata the preview blocks read: the shell
// tool's working directory, the path tools' exact target, and the mutation
// tools' file diffs.
type approvalMeta struct {
	Program string         `json:"program"`
	Workdir string         `json:"workdir"`
	Shell   string         `json:"shell"`
	Path    string         `json:"path"`
	Kind    string         `json:"kind"`
	Files   []approvalFile `json:"files"`
}

// approvalFile is one previewed file mutation.
type approvalFile struct {
	File      string `json:"file"`
	Status    string `json:"status"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Patch     string `json:"patch"`
}

// approvalKind is the preview block one request renders.
type approvalKind uint8

const (
	approvalExecute  approvalKind = iota // shell command spans
	approvalExternal                     // an external-directory stage
	approvalEdit                         // file mutations with diffs
	approvalRead                         // a path target
	approvalMCP                          // an MCP tool or resource
	approvalOther                        // subagent, skill, question, todo
)

// approvalKindOf routes one request to its preview block. MCP asks come
// through their reason — a tool's action is the server-and-tool name, which
// no static list can enumerate.
func approvalKindOf(request clientcore.PermissionRequest) approvalKind {
	switch string(request.Reason) {
	case "mcp_tool", "mcp_changed":
		return approvalMCP
	}
	switch request.Action {
	case "bash":
		return approvalExecute
	case "external_directory":
		return approvalExternal
	case "write", "edit":
		return approvalEdit
	case "read":
		return approvalRead
	case "mcp_list_resources", "mcp_read_resource":
		return approvalMCP
	}
	return approvalOther
}

// approvalIcon picks the preview row's glyph.
func approvalIcon(c *ui.Context, kind approvalKind, request clientcore.PermissionRequest) *ui.SVG {
	switch kind {
	case approvalExecute:
		return icons.Terminal
	case approvalExternal:
		return icons.Folder
	case approvalEdit:
		return icons.Pencil
	case approvalRead:
		return icons.File
	case approvalMCP:
		return icons.Wrench
	}
	switch request.Action {
	case "task":
		return icons.Bot
	case "skill":
		return icons.Sparkles
	case "question":
		return icons.MessageCirclePlus
	case "todo":
		return icons.ListChecks
	}
	return icons.FileText
}

// ApprovalOption is one numbered choice in the option list: the wire
// decision it sends, its label and description catalog keys, the command
// prefixes an Always reply would save, and why it cannot be chosen.
type ApprovalOption struct {
	Decision clientcore.Decision
	LabelKey string
	// DescriptionKey sits inline after the label; the rule chips replace it.
	DescriptionKey string
	// Scopes are the ":*" shell prefixes an Always reply saves, at most
	// five, shown as monospace text in the description's place.
	Scopes []string
	// DisabledKey names why the option cannot be chosen; empty is available.
	DisabledKey string
}

// ApprovalOptions builds the option list the approval card shows for the
// wire's decisions: allow once, always allow, deny — always in this order.
// Always is disabled exactly when the server would refuse it: a required
// ask, or one it already refused. A resource without a pattern no longer
// blocks Always, which the server tolerates since the OpenCode alignment.
func ApprovalOptions(proj *clientcore.SessionProjection, request clientcore.PermissionRequest) []ApprovalOption {
	always := ApprovalOption{
		Decision:       clientcore.DecisionAlways,
		LabelKey:       "approval.option.always",
		DescriptionKey: approvalAlwaysScopeKey(request),
	}
	if scopes := approvalCommandPrefixes(request); len(scopes) > 0 {
		always.Scopes = scopes
		always.DescriptionKey = ""
	}
	switch {
	case request.Required:
		always.DisabledKey = "approval.option.alwaysRequired"
	case proj != nil:
		if _, refused := proj.AlwaysUnavailable[request.ID]; refused {
			always.DisabledKey = "approval.option.alwaysRefused"
		}
	}
	return []ApprovalOption{
		{Decision: clientcore.DecisionOnce, LabelKey: "approval.option.allow", DescriptionKey: "approval.option.allowOnce"},
		always,
		{Decision: clientcore.DecisionReject, LabelKey: "approval.option.deny", DescriptionKey: "approval.option.denyOnce"},
	}
}

// approvalAlwaysScopeKey names the scope an Always reply covers: the same
// command, the same file operation, or the same request shape.
func approvalAlwaysScopeKey(request clientcore.PermissionRequest) string {
	for _, resource := range request.Resources {
		switch resource.Action {
		case "bash":
			return "approval.option.alwaysCommand"
		case "read", "write", "edit":
			return "approval.option.alwaysFile"
		}
	}
	return "approval.option.alwaysGeneric"
}

// approvalCommandPrefixes collects at most five ":*" shell prefixes, the
// rules the reference shows as chips. Exact patterns stay unshown, as the
// reference keeps them.
func approvalCommandPrefixes(request clientcore.PermissionRequest) []string {
	var scopes []string
	for _, resource := range request.Resources {
		if resource.Action != "bash" {
			continue
		}
		for _, pattern := range resource.Patterns {
			if len(scopes) == 5 {
				return scopes
			}
			if prefix, found := strings.CutSuffix(pattern, ":*"); found && prefix != "" {
				scopes = append(scopes, prefix)
			}
		}
	}
	return scopes
}

// FeedbackIndex is the feedback row's selection index: one past the options.
func FeedbackIndex(options int) int { return options }

// ApprovalCardOptions carries the card's caller-owned state and callbacks.
type ApprovalCardOptions struct {
	// Density picks the desktop or touch metrics.
	Density Density
	// Embedded renders the card chromeless for hosting inside a sheet
	// surface: the host supplies the surface and padding, so the card
	// drops its own background, border, radius, and outer padding (a
	// sheet never nests a card inside itself, DESIGN.md LAY-04).
	Embedded bool
	// Selected points at the selected row in the shell's own state: an
	// option index, or the options' count for the feedback row. The
	// selection lives in app state — the focus a click moves commits
	// within the same frame, so reading it back would make the first
	// click submit — and every handler below moves it with the focus.
	Selected *int
	// Focus, when set, is the desktop's roving-focus field: rows bind to
	// 1..n in it and the keyboard moves it with the selection. Zero means
	// nothing holds focus.
	Focus *int
	// Feedback is the deny note's draft text.
	Feedback *string
	// CommandOpen toggles the command preview's expanded clip, and FileOpen
	// the edit preview's diff; nil leaves the preview's default.
	CommandOpen *bool
	FileOpen    *bool
	// Replying holds the actions still while a reply is in flight.
	Replying bool
	// Err shows the destructive retry line under the options.
	Err string
	// OnSubmit confirms the option at index; the card skips disabled ones.
	// Desktop submissions go through the focus field's select-and-confirm
	// cycle, so OnSelect is unused there; touch shells pass OnSelect.
	OnSelect         func(index int)
	OnSubmit         func(index int)
	OnSubmitFeedback func(note string)
	// Width is the card's content width, for the command toggle's overflow
	// estimate. Zero shows the toggle whenever the command clips.
	Width float32
	// SourceLabel names the subagent session an aggregated ask belongs to;
	// empty for asks from the open session itself.
	SourceLabel string
}

// ApprovalCard renders one permission ask as the reference's dock card:
// the title and reason, the tool preview, the numbered options, the deny
// feedback row, the error line, and the hint-and-confirm footer. The shell
// places the returned card; the card is not dismissible — an ask leaves
// pending only through a decision or the server's own resolution.
func ApprovalCard(c *ui.Context, request clientcore.PermissionRequest,
	options []ApprovalOption, o ApprovalCardOptions) ui.Element {
	t := c.Theme()
	sel := o.selection()
	feedbackIndex := FeedbackIndex(len(options))
	card := ui.Column(c.Key("approval-card")).FillWidth().Gap(ApprovalCardGap)
	if !o.Embedded {
		card.Background(InputSurface(t)).BorderWidth(1).BorderColor(t.Border).
			Radius(ApprovalCardRadius).Padding(ApprovalCardPadding)
	}
	card.Children(func() {
		// Title, reason, and preview breathe 16 in one block, as the
		// reference's space-y-4 group does.
		ui.Column(c).Gap(ApprovalSectionGap).Children(func() {
			scale := textScale(c)
			if o.SourceLabel != "" {
				ui.Column(c).Gap(Space4).Children(func() {
					ui.Text(c, msg(c, "approval.title", nil)).FontSize(14 * scale).FontWeight(500).
						TextColor(t.TextMuted)
					ui.Text(c, o.SourceLabel).FontSize(12 * scale).TextColor(t.TextMuted).SingleLine()
				})
			} else {
				ui.Text(c, msg(c, "approval.title", nil)).FontSize(14 * scale).FontWeight(500).
					TextColor(t.TextMuted)
			}
			if reason := approvalReason(c, request); reason != "" {
				ui.Text(c, reason).FontSize(14 * scale).Wrap()
			}
			approvalPreview(c, request, o)
		})
		// The options and the feedback row group at four, as the
		// reference's space-y-1 wrapper does; the error line and the footer
		// sit a card-gap away.
		ui.Column(c).Gap(ApprovalRowGap).Children(func() {
			list := ui.Column(c.Key("approval-options")).Gap(ApprovalRowGap).
				Role(ui.RoleListBox).Label(msg(c, "approval.title", nil))
			list.Children(func() {
				for i := range options {
					approvalOptionRow(c, i, options, sel, o)
				}
			})
			approvalFeedbackRow(c, feedbackIndex, sel, o)
			if o.Focus != nil {
				card.OnShortcut(0, ui.KeyUp, func() { o.moveSelection(len(options), -1) })
				card.OnShortcut(0, ui.KeyDown, func() { o.moveSelection(len(options), 1) })
				list.OnShortcut(0, ui.KeyLeft, func() { o.moveSelection(len(options), -1) })
				list.OnShortcut(0, ui.KeyRight, func() { o.moveSelection(len(options), 1) })
				for i := range min(len(options), 3) {
					i := i
					list.OnShortcut(0, approvalDigit(i+1), func() { o.submit(options, i) })
				}
				if feedbackIndex < 9 {
					list.OnShortcut(0, approvalDigit(feedbackIndex+1), func() {
						o.selectRow(feedbackIndex)
					})
				}
			}
		})
		if o.Err != "" {
			ui.Text(c, o.Err).FontSize(13 * textScale(c)).TextColor(t.Danger).
				Role(ui.RoleAlert).Label(o.Err)
		}
		approvalFooter(c, feedbackIndex, sel, o)
	})
	return card
}

// selection reports the selected row from the shell's own state.
func (o ApprovalCardOptions) selection() int {
	if o.Selected == nil {
		return 0
	}
	return *o.Selected
}

// selectRow moves the selection to one row and, with a focus field bound,
// moves the real focus with it.
func (o ApprovalCardOptions) selectRow(index int) {
	if o.Selected != nil {
		*o.Selected = index
	}
	if o.Focus != nil {
		*o.Focus = index + 1
		return
	}
	if o.OnSelect != nil {
		o.OnSelect(index)
	}
}

// moveSelection moves the selection one row, wrapping through the feedback
// row the way the reference's arrows do.
func (o ApprovalCardOptions) moveSelection(count, delta int) {
	selectable := count + 1
	from := o.selection()
	if from < 0 {
		from = 0
	}
	o.selectRow(((from+delta)%selectable + selectable) % selectable)
}

// submit sends one option's decision, skipping a disabled one and holding
// still while a reply is in flight.
func (o ApprovalCardOptions) submit(options []ApprovalOption, index int) {
	if o.Replying || index < 0 || index >= len(options) {
		return
	}
	if options[index].DisabledKey != "" {
		return
	}
	if o.OnSubmit != nil {
		o.OnSubmit(index)
	}
}

// approvalDigit maps a number key to its Key constant.
func approvalDigit(n int) ui.Key {
	switch n {
	case 1:
		return ui.Key1
	case 2:
		return ui.Key2
	case 3:
		return ui.Key3
	case 4:
		return ui.Key4
	case 5:
		return ui.Key5
	case 6:
		return ui.Key6
	case 7:
		return ui.Key7
	case 8:
		return ui.Key8
	}
	return ui.Key9
}

// approvalOptionRow is one numbered listbox row: index, label, inline
// description or rule chips, with the shared hover and selected faces.
// The first click selects, the next submits.
func approvalOptionRow(c *ui.Context, index int, options []ApprovalOption,
	sel int, o ApprovalCardOptions) {
	t := c.Theme()
	option := options[index]
	selected := sel == index
	blocked := option.DisabledKey != ""
	row := ui.ButtonBase(c.Key("approval-option-"+strconv.Itoa(index))).FillWidth().
		AlignItems(ui.Center).Gap(ApprovalRowGapX).
		Padding(ApprovalRowInsetY, ApprovalRowInsetX).Radius(ApprovalCardRadius).
		Role(ui.RoleOption).PositionInSet(index+1, len(options)).Selected(selected).
		Label(msg(c, option.LabelKey, nil))
	if o.Density == DensityComfortable {
		row.MinHeight(ApprovalTouchRowMinHeight)
	}
	switch {
	case selected:
		row.Background(t.SurfacePressed)
	case row.Pressed():
		row.Background(t.SurfacePressed)
	case row.Hovered():
		row.Background(t.SurfaceHover)
	}
	if blocked {
		row.Opacity(0.5)
	}
	if o.Focus != nil {
		row.FocusBind(o.Focus, index+1)
	}
	row.Children(func() {
		indexColor := TextSubtle(t)
		if selected {
			indexColor = t.Text
		}
		ui.Text(c, strconv.Itoa(index+1)+".").Width(ApprovalIndexWidth * textScale(c)).Shrink(0).
			FontSize(14 * textScale(c)).FontWeight(500).TextColor(indexColor)
		body := ui.Row(c).Grow(1).Wrap().Gap(ApprovalRowGapX).AlignItems(ui.Start)
		body.Children(func() {
			ui.Text(c, msg(c, option.LabelKey, nil)).FontSize(14 * textScale(c)).FontWeight(500).
				TextColor(t.Text)
			switch {
			case blocked:
				ui.Text(c, msg(c, option.DisabledKey, nil)).FontSize(14 * textScale(c)).
					TextColor(t.TextMuted).Wrap().Grow(1)
			case len(option.Scopes) > 0:
				scopes := ui.Row(c).Grow(1).Wrap().Gap(ApprovalRowGapX)
				scopes.Children(func() {
					for _, scope := range option.Scopes {
						ui.Text(c, scope+"…").Font("monospace").FontSize(13 * textScale(c)).
							TextColor(t.TextMuted)
					}
				})
			case option.DescriptionKey != "":
				ui.Text(c, msg(c, option.DescriptionKey, nil)).FontSize(14 * textScale(c)).
					TextColor(t.TextMuted).Wrap().Grow(1)
			}
		})
	})
	if row.Clicked() {
		if selected {
			o.submit(options, index)
		} else {
			o.selectRow(index)
		}
	}
}

// approvalFeedbackRow is the deny note: an input inside the list's last
// row, numbered after the options. Enter submits it as the deny's message,
// Shift+Enter breaks the line, and Escape leaves it.
func approvalFeedbackRow(c *ui.Context, index, sel int, o ApprovalCardOptions) {
	t := c.Theme()
	selected := sel == index
	row := ui.ButtonBase(c.Key("approval-feedback")).FillWidth().
		AlignItems(ui.Center).Gap(ApprovalRowGapX).
		Padding(ApprovalRowInsetY, ApprovalRowInsetX).Radius(ApprovalCardRadius).
		Role(ui.RoleOption).PositionInSet(index+1, index+1).Selected(selected).
		Label(msg(c, "approval.feedback.aria", nil))
	switch {
	case selected:
		row.Background(t.SurfacePressed)
	case row.Pressed():
		row.Background(t.SurfacePressed)
	case row.Hovered():
		row.Background(t.SurfaceHover)
	}
	if o.Focus != nil {
		row.FocusBind(o.Focus, index+1)
	}
	row.Children(func() {
		indexColor := TextSubtle(t)
		if selected {
			indexColor = t.Text
		}
		ui.Text(c, strconv.Itoa(index+1)+".").Width(ApprovalIndexWidth * textScale(c)).Shrink(0).
			FontSize(14 * textScale(c)).FontWeight(500).TextColor(indexColor)
		input := ui.TextArea(c, o.Feedback).Grow(1).Placeholder(msg(c, "approval.feedback.placeholder", nil)).
			Label(msg(c, "approval.feedback.aria", nil)).
			MinHeight(pickDensity(o.Density, 52, 72)).FontSize(pickDensity(o.Density, 13, 16) * textScale(c)).
			// Selected(true) on the row stamps AccentText as its text color
			// and the switch below only restores the background; pin the
			// input's own foreground so typed text never inherits it.
			TextColor(t.Text).
			Background(InputSurface(t)).Radius(6).
			BorderWidth(1).BorderColor(t.Border).
			OnTextKey(func(k ui.TextKey) bool {
				switch k.Key {
				case ui.KeyEnter:
					if k.Mods&ui.Shift != 0 {
						return false
					}
					o.submitFeedback()
					return true
				case ui.KeyEscape:
					if o.Focus != nil {
						*o.Focus = 0
					}
					return true
				}
				return false
			})
		// Focus lives on the input, so the input carries the state: the
		// hairline steps from 10% to 15% while it is edited, as the
		// composer's well does.
		if input.Focused() {
			input.BorderColor(InputBorderFocused(t))
		}
		// A tap on the input itself misses the row's click; it still
		// selects the row, the way the reference's whole-row target does.
		if input.Clicked() {
			o.selectRow(index)
		}
	})
	if row.Clicked() {
		o.selectRow(index)
	}
}

// submitFeedback sends the deny note: the reply is still the deny decision
// with the trimmed feedback as its message, as the reference's feedback row
// does.
func (o ApprovalCardOptions) submitFeedback() {
	if o.Replying || o.OnSubmitFeedback == nil {
		return
	}
	if note := strings.TrimSpace(*o.Feedback); note != "" {
		o.OnSubmitFeedback(note)
	}
}

// approvalFooter carries the keyboard hint and the confirm action. The
// hint names desktop keys, so the touch card carries the confirm alone.
func approvalFooter(c *ui.Context, feedbackIndex, sel int, o ApprovalCardOptions) {
	t := c.Theme()
	footer := ui.Row(c).AlignItems(ui.Center).Gap(Space8).Padding(0, ApprovalRowInsetY)
	footer.Children(func() {
		if o.Density != DensityComfortable {
			ui.Icon(c, icons.Info).FontSize(16).TextColor(t.TextMuted).Shrink(0)
			ui.Text(c, msg(c, "approval.hint", nil)).FontSize(13 * textScale(c)).TextColor(t.TextMuted).Wrap()
		}
		ui.Spacer(c)
		confirm := ui.PrimaryButton(c, msg(c, "approval.confirm", nil))
		if o.Replying || (sel == feedbackIndex && strings.TrimSpace(*o.Feedback) == "") {
			confirm.Disabled(true)
		}
		if confirm.Clicked() {
			if sel == feedbackIndex {
				o.submitFeedback()
			} else {
				o.OnSubmit(sel)
			}
		}
	})
}

// approvalReason is the ask's why: the tool's own message when it carries
// one, else the localized reason.
func approvalReason(c *ui.Context, request clientcore.PermissionRequest) string {
	if message := request.Message.Or(""); message != "" {
		return message
	}
	switch string(request.Reason) {
	case "rule":
		return msg(c, "approval.reason.rule", nil)
	case "sensitive_file":
		return msg(c, "approval.reason.sensitive_file", nil)
	case "external_directory":
		return msg(c, "approval.reason.external_directory", nil)
	case "unanalyzable":
		return msg(c, "approval.reason.unanalyzable", nil)
	case "required":
		return msg(c, "approval.reason.required", nil)
	case "mcp_tool":
		return msg(c, "approval.reason.mcp_tool", nil)
	case "mcp_changed":
		return msg(c, "approval.reason.mcp_changed", nil)
	}
	return msg(c, "approval.reason.default", nil)
}

// approvalPreview renders the summary row and, per kind, its detail: the
// forced-open command card for a shell ask, the expandable diff for a
// mutation, and summary-only rows for the kinds the reference does not
// open.
func approvalPreview(c *ui.Context, request clientcore.PermissionRequest, o ApprovalCardOptions) {
	t := c.Theme()
	kind := approvalKindOf(request)
	meta := approvalMeta{}
	if len(request.Metadata) > 0 {
		_ = json.Unmarshal(request.Metadata, &meta)
	}
	content := func() {
		ui.Icon(c, approvalIcon(c, kind, request)).FontSize(16).TextColor(t.TextMuted).Shrink(0)
		ui.Text(c, msg(c, "approval.awaiting", nil)).FontSize(14 * textScale(c)).
			TextColor(t.TextMuted).Shrink(0)
		switch kind {
		case approvalExecute:
			if span := approvalFirstSpan(request); span != "" {
				ui.Text(c, span).FontSize(13 * textScale(c)).SingleLine().TextColor(TextSubtle(t))
			}
		case approvalEdit:
			approvalFileChips(c, meta)
		case approvalExternal:
			ui.Text(c, approvalResourceList(request)).FontSize(13 * textScale(c)).SingleLine().TextColor(t.TextMuted)
		case approvalMCP:
			ui.Text(c, approvalResourceList(request)).FontSize(13 * textScale(c)).SingleLine().TextColor(t.TextMuted)
		case approvalRead:
			ui.Text(c, pick(meta.Path != "", meta.Path, approvalResourceList(request))).
				FontSize(13 * textScale(c)).SingleLine().TextColor(t.TextMuted)
		default:
			ui.Text(c, pick(approvalResourceList(request) != "", approvalResourceList(request), request.Tool)).
				FontSize(13 * textScale(c)).SingleLine().TextColor(t.TextMuted)
		}
	}
	// The edit row folds its diff behind the summary, as the reference's
	// edit block does; the shell's command card is forced open, and the
	// summary-only kinds carry no detail.
	if kind == approvalEdit {
		row := ui.ButtonBase(c.Key("approval-summary-toggle")).FillWidth().
			AlignItems(ui.Center).Gap(Space8).Padding(0).
			Label(msg(c, "approval.awaiting", nil))
		row.Children(func() {
			content()
			rotation := float32(0)
			if o.FileOpen != nil && *o.FileOpen {
				rotation = 90
			}
			ui.Icon(c, icons.ChevronRight).FontSize(16).TextColor(TextSubtle(t)).Rotate(rotation)
		})
		if row.Clicked() && o.FileOpen != nil {
			*o.FileOpen = !*o.FileOpen
		}
	} else {
		ui.Row(c.Key("approval-summary")).Gap(Space8).AlignItems(ui.Center).Children(content)
	}
	switch kind {
	case approvalExecute:
		approvalCommandCard(c, request, o)
	case approvalEdit:
		approvalDiffCard(c, meta, o)
	}
}

// approvalFirstSpan is the shell ask's first raw command span, for the
// summary line.
func approvalFirstSpan(request clientcore.PermissionRequest) string {
	for _, resource := range request.Resources {
		if resource.Action == "bash" && resource.Resource != "" {
			return resource.Resource
		}
	}
	return ""
}

// approvalResourceList joins the ask's resources the way the reference
// joins a tool's targets.
func approvalResourceList(request clientcore.PermissionRequest) string {
	var parts []string
	for _, resource := range request.Resources {
		if resource.Resource != "" {
			parts = append(parts, resource.Resource)
		}
	}
	return strings.Join(parts, ", ")
}

// approvalFileChips is the edit summary's file chips with the change
// counts: the leaf name for the row, the full path in its tooltip.
func approvalFileChips(c *ui.Context, meta approvalMeta) {
	t := c.Theme()
	chips := ui.Row(c).Grow(1).Wrap().Gap(Space8).AlignItems(ui.Center)
	chips.Children(func() {
		for fi, file := range meta.Files {
			if fi > 0 {
				ui.Text(c, ",").FontSize(13).TextColor(TextSubtle(t)).Shrink(0)
			}
			leaf := ui.Text(c, pathLeaf(file.File)).FontSize(13 * textScale(c)).SingleLine().TextColor(t.Text)
			Tooltip(c, leaf, file.File)
		}
		if len(meta.Files) > 0 {
			file := meta.Files[0]
			ui.Text(c, "+"+itoa(file.Additions)).Font("monospace").FontSize(12 * textScale(c)).
				TextColor(t.Success).Shrink(0)
			ui.Text(c, "−"+itoa(file.Deletions)).Font("monospace").FontSize(12 * textScale(c)).
				TextColor(t.Danger).Shrink(0)
		}
	})
}

// approvalCommandCard is the shell ask's forced-open command viewport: the
// raw spans behind one $ prompt each, clipped at three lines until the
// toggle expands them into a ten-line scroll.
func approvalCommandCard(c *ui.Context, request clientcore.PermissionRequest, o ApprovalCardOptions) {
	t := c.Theme()
	var commands []string
	for _, resource := range request.Resources {
		if resource.Action == "bash" && resource.Resource != "" {
			commands = append(commands, resource.Resource)
		}
	}
	if len(commands) == 0 {
		return
	}
	expanded := o.CommandOpen != nil && *o.CommandOpen
	card := ui.Column(c.Key("approval-command")).FillWidth().Padding(Space12, Space16).
		Background(t.Surface).BorderWidth(1).BorderColor(t.Border).Radius(ToolDetailRadius)
	card.Children(func() {
		var lines int
		charsPerLine := int((o.Width - 2*Space16) / 8)
		for _, command := range commands {
			for _, segment := range strings.Split(command, "\n") {
				if charsPerLine <= 0 {
					lines++
					continue
				}
				span := utf8.RuneCountInString(segment) + 2
				lines += max(1, (span+charsPerLine-1)/charsPerLine)
			}
		}
		if expanded {
			ui.ScrollBoth(c).MaxHeight(ApprovalCommandMaxHeight * textScale(c)).Children(func() {
				approvalCommandText(c, commands)
			})
		} else {
			approvalCommandText(c, commands).MaxLines(ApprovalCommandClip)
		}
		if o.CommandOpen != nil && lines > ApprovalCommandClip {
			toggle := ui.ButtonBase(c.Key("approval-command-toggle")).
				Justify(ui.Start).AlignItems(ui.Center).Gap(Space4)
			rotation := float32(0)
			if expanded {
				rotation = 90
			}
			toggle.Children(func() {
				label := msg(c, "approval.showFullCommand", nil)
				if expanded {
					label = msg(c, "approval.collapse", nil)
				}
				ui.Text(c, label).FontSize(12 * textScale(c)).TextColor(t.TextMuted)
				ui.Icon(c, icons.ChevronRight).FontSize(12).TextColor(t.TextMuted).Rotate(rotation)
			})
			if toggle.Clicked() {
				*o.CommandOpen = !*o.CommandOpen
			}
		}
	})
}

// approvalCommandText writes the command lines with their prompts.
func approvalCommandText(c *ui.Context, commands []string) ui.Element {
	t := c.Theme()
	text := ui.Text(c, "$ "+strings.Join(commands, "\n$ ")).
		Font("monospace").FontSize(13 * textScale(c)).LineHeight(1.45).TextColor(t.Text).Wrap()
	return text
}

// approvalDiffCard is the edit ask's expandable diff: file headers with
// their change counts over the patch's unified lines.
func approvalDiffCard(c *ui.Context, meta approvalMeta, o ApprovalCardOptions) {
	if len(meta.Files) == 0 || o.FileOpen == nil || !*o.FileOpen {
		return
	}
	t := c.Theme()
	card := ui.Column(c.Key("approval-diff")).FillWidth().Padding(Space8, 0).
		Background(t.Surface).BorderWidth(1).BorderColor(t.Border).Radius(ToolDetailRadius)
	card.Children(func() {
		ui.ScrollBoth(c).MaxHeight(ApprovalDiffMaxHeight * textScale(c)).Children(func() {
			ui.Column(c).Gap(0).Children(func() {
				for _, file := range meta.Files {
					ui.Row(c).Gap(Space8).Padding(Space4, Space12).AlignItems(ui.Center).Children(func() {
						ui.Text(c, pathLeaf(file.File)).FontSize(12 * textScale(c)).SingleLine().TextColor(t.TextMuted)
						ui.Text(c, "+"+itoa(file.Additions)).Font("monospace").FontSize(12 * textScale(c)).
							TextColor(t.Success)
						ui.Text(c, "−"+itoa(file.Deletions)).Font("monospace").FontSize(12 * textScale(c)).
							TextColor(t.Danger)
					})
					for _, line := range strings.Split(file.Patch, "\n") {
						if strings.TrimSpace(line) == "" {
							continue
						}
						// File headers and hunks stay muted, as the reference's
						// diff renderer keeps them; only real changes carry
						// the marker and the state color.
						kind := byte(' ')
						if line[0] == '+' || line[0] == '-' {
							kind = line[0]
						}
						if strings.HasPrefix(line, "---") || strings.HasPrefix(line, "+++") ||
							strings.HasPrefix(line, "@@") {
							kind = ' '
						}
						transcriptDiffLine(c, DiffLine{Kind: kind, Text: line})
					}
				}
			})
		})
	})
}

// pickDensity chooses between the desktop and touch values.
func pickDensity(density Density, compact, comfortable float32) float32 {
	if density == DensityComfortable {
		return comfortable
	}
	return compact
}
