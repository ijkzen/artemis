package clientui

import (
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The tool row follows ZCode's ToolLayout: one summary line — icon, verb,
// target, status — that unfolds the call's own detail. The detail is as
// specific as the tool: a command and its output, a file's text, a diff.

// transcriptToolRow is one tool call's summary and detail.
func transcriptToolRow(c *ui.Context, row TranscriptRow, o TranscriptOptions) {
	transcriptToolRowIn(c, row, o, false)
}

func transcriptToolRowIn(c *ui.Context, row TranscriptRow, o TranscriptOptions, inGroup bool) {
	card := row.Card
	if card == nil {
		return
	}
	// The reference's ask row cannot unfold while it waits: the ask is
	// being asked in the dock, and the summary says so.
	if card.Family == ToolQuestion && card.Running() {
		t := c.Theme()
		ui.Row(c.Key("tool-" + row.ID)).FillWidth().AlignItems(ui.Center).Gap(Space8).Children(func() {
			if !inGroup {
				ui.Icon(c, transcriptToolIcon(card)).FontSize(16).TextColor(t.TextMuted)
			}
			transcriptShimmerText(c, "tool-verb-"+row.ID, transcriptToolVerb(c, card),
				14*textScale(c), t.Text, 0)
		})
		return
	}
	open := o.open("tool:"+row.ID, false)
	label := transcriptToolLabel(c, card)
	transcriptDisclosure(c, "tool-"+row.ID, label, open, o, false, func(hint ui.Color, hovered bool) {
		transcriptToolSummaryHeaderIn(c, row, o, hint, hovered, inGroup)
	}, func() {
		ui.Column(c).FillWidth().AlignItems(ui.Stretch).Padding(Space8, 0, 0, 0).Children(func() {
			transcriptToolDetail(c, card)
		})
	}, false, toolFileLinkEnabled(card, o))
}

// toolFileLinkEnabled reports whether a tool summary's filename chip opens a
// file preview rather than toggling only the tool detail.
func toolFileLinkEnabled(card *ToolCard, o TranscriptOptions) bool {
	return o.OnOpenFile != nil && card != nil && card.Path != "" &&
		(card.Family == ToolRead || card.Family == ToolWrite || card.Family == ToolEdit)
}

func transcriptToolSummaryHeaderIn(c *ui.Context, row TranscriptRow, o TranscriptOptions, hint ui.Color, hovered bool, inGroup bool) {
	card := row.Card
	t := c.Theme()
	if !inGroup {
		ui.Icon(c, transcriptToolIcon(card)).FontSize(16).TextColor(hint)
	}
	if card.Running() {
		transcriptShimmerText(c, "tool-verb-"+row.ID, transcriptToolVerb(c, card),
			14*textScale(c), t.Text, 0)
	} else {
		ui.Text(c, transcriptToolVerb(c, card)).FontSize(14 * textScale(c)).
			TextColor(hint).SingleLine().Shrink(0)
	}
	transcriptToolSummary(c, card, hint, hovered, o)
	switch card.Status {
	case "failed":
		ui.Text(c, msg(c, "transcript.tool.failedStatus", nil)).FontSize(14 * textScale(c)).
			TextColor(t.Danger).SingleLine().Shrink(0)
	case "stopped":
		ui.Text(c, msg(c, "transcript.stopped", nil)).FontSize(14 * textScale(c)).
			TextColor(t.TextMuted).SingleLine().Shrink(0)
	}
}

// transcriptToolLabel names a tool row for assistive technology and tests:
// the verb, the target, and the failure state.
func transcriptToolLabel(c *ui.Context, card *ToolCard) string {
	label := transcriptToolVerb(c, card)
	switch card.Family {
	case ToolShell:
		label += " " + commandSummary(card.Command)
	case ToolRead, ToolWrite, ToolEdit:
		label += " " + card.Path
	case ToolSearch:
		label += " " + card.Query
	case ToolQuestion:
		label += " " + transcriptQuestionSummaryText(c, card)
	case ToolSkill, ToolSubagent:
		if card.Name != "" {
			label += " " + card.Name
		}
	default:
		if card.Title != "" {
			label += " " + card.Title
		}
	}
	switch card.Status {
	case "failed":
		label += " " + msg(c, "transcript.tool.failedStatus", nil)
	case "stopped":
		label += " " + msg(c, "transcript.stopped", nil)
	}
	return strings.TrimSpace(label)
}

// transcriptToolIcon picks the call's glyph.
func transcriptToolIcon(card *ToolCard) *ui.SVG {
	switch card.Family {
	case ToolShell:
		return icons.Terminal
	case ToolRead:
		return icons.Search
	case ToolWrite, ToolEdit:
		return icons.Pencil
	case ToolSearch:
		return icons.Search
	case ToolTodo:
		return icons.ListChecks
	case ToolQuestion:
		return icons.CircleHelp
	case ToolSkill:
		return icons.Sparkles
	case ToolSubagent:
		return icons.Bot
	}
	return icons.Wrench
}

// transcriptToolVerb is the summary's verb: the running or finished word
// for the tool's family.
func transcriptToolVerb(c *ui.Context, card *ToolCard) string {
	running := card.Running()
	key := ""
	switch card.Family {
	case ToolShell:
		key = pick(running, "transcript.tool.running", "transcript.tool.ran")
	case ToolRead:
		key = pick(running, "transcript.tool.reading", "transcript.tool.read")
	case ToolWrite:
		key = pick(running, "transcript.tool.writing", "transcript.tool.wrote")
	case ToolEdit:
		key = pick(running, "transcript.tool.editing", "transcript.tool.edited")
	case ToolSearch:
		key = pick(running, "transcript.tool.searching", "transcript.tool.searched")
	case ToolTodo:
		key = pick(running, "transcript.tool.todoUpdating", "transcript.tool.todoUpdated")
	case ToolQuestion:
		key = pick(running, "transcript.tool.asking", "transcript.tool.asked")
	case ToolSkill:
		key = pick(running, "transcript.tool.runningSkill", "transcript.tool.ranSkill")
	case ToolSubagent:
		key = pick(running, "transcript.tool.runningSubagent", "transcript.tool.ranSubagent")
	default:
		key = pick(running, "transcript.tool.using", "transcript.tool.used")
	}
	return msg(c, key, nil)
}

// pick chooses between two catalog keys.
func pick(condition bool, yes, no string) string {
	if condition {
		return yes
	}
	return no
}

// transcriptToolSummary writes the call's target after its verb. The hint
// is the summary row's animated muted color: it brightens on hover.
func transcriptToolSummary(c *ui.Context, card *ToolCard, hint ui.Color, hovered bool, o TranscriptOptions) {
	t := c.Theme()
	scale := textScale(c)
	text := func(value string, color ui.Color) {
		if value == "" {
			return
		}
		ui.Text(c, value).FontSize(14 * scale).TextColor(color).SingleLine().Shrink(1)
	}
	switch card.Family {
	case ToolShell:
		color := TextSubtle(t)
		if hovered {
			color = hint
		}
		// ZCode's summary renders the whole command in a single-line truncated
		// element (CSS collapses newlines to spaces); firstLine alone could
		// hide the real command behind a leading `cd dir` line.
		command := commandSummary(card.Command)
		if command == "" {
			command = card.Title
		}
		text(command, color)
	case ToolRead:
		onOpen := o.OnOpenFile
		if !toolFileLinkEnabled(card, o) {
			onOpen = nil
		}
		transcriptFileSummary(c, card.Path, scale, t.Text, onOpen, o.Density)
		if card.LineStart > 0 {
			rangeText := ":" + itoa(card.LineStart)
			if card.LineEnd >= card.LineStart {
				rangeText = ":" + itoa(card.LineStart) + "-" + itoa(card.LineEnd)
			}
			ui.Text(c, rangeText).Font("monospace").FontSize(12).
				TextColor(hint).SingleLine().Shrink(0)
		}
	case ToolWrite, ToolEdit:
		onOpen := o.OnOpenFile
		if !toolFileLinkEnabled(card, o) {
			onOpen = nil
		}
		transcriptFileSummary(c, card.Path, scale, t.Text, onOpen, o.Density)
		transcriptDiffCount(c, card)
	case ToolSearch:
		text(card.Query, t.Text)
	case ToolTodo:
		if card.TodoTotal > 0 {
			text(itoa(card.TodoDone)+"/"+itoa(card.TodoTotal), hint)
		}
	case ToolQuestion:
		// The collapsed ask names its scope, not its first question: the
		// prompt count once answers exist, the no-answer line when they do
		// not.
		text(transcriptQuestionSummaryText(c, card), hint)
	case ToolSkill, ToolSubagent:
		if card.Name != "" {
			text(card.Name, t.Text)
		} else {
			text(firstLine(card.Prompt), hint)
		}
	default:
		if card.Title != "" {
			text(card.Title, hint)
		} else {
			text(card.Tool, hint)
		}
	}
}

// transcriptFileSummary is the reference's compact file chip: a file icon
// and the leaf name, with the complete path available in the tooltip. With
// onOpen non-nil it is ZCode's ReadFileChip button: pointer cursor and an
// underline on hover, and its own click never toggles the fold.
func transcriptFileSummary(c *ui.Context, path string, scale float32, color ui.Color, onOpen func(string), density Density) {
	if path == "" {
		return
	}
	if onOpen == nil {
		ui.Row(c).Gap(Space4).AlignItems(ui.Center).Shrink(1).Children(func() {
			ui.Icon(c, icons.FileText).FontSize(16).TextColor(color).Shrink(0)
			leaf := ui.Text(c, pathLeaf(path)).FontSize(14 * scale).TextColor(color).
				SingleLine().Shrink(1)
			Tooltip(c, leaf, path)
		})
		return
	}
	chipH := float32(24)
	if density == DensityComfortable {
		chipH = 44
	}
	chip := ui.ButtonBase(c.Key("file-link")).Height(chipH).AlignItems(ui.Center).
		Gap(Space4).Padding(0, 0, 0, 0).Shrink(1).Cursor(ui.CursorPointer).
		Label(msg(c, "transcript.tool.openFile", map[string]any{"path": path}))
	Tooltip(c, chip, path)
	chip.Children(func() {
		ui.Icon(c, icons.FileText).FontSize(16).TextColor(color).Shrink(0)
		leaf := ui.Text(c, pathLeaf(path)).FontSize(14 * scale).TextColor(color).
			SingleLine().Shrink(1)
		if chip.Hovered() {
			leaf.Underline()
		}
	})
	if chip.Clicked() {
		onOpen(path)
	}
}

// pathLeaf keeps a file summary readable while the tooltip carries its path.
func pathLeaf(path string) string {
	trimmed := strings.TrimRight(path, "/\\")
	if trimmed == "" {
		return path
	}
	if index := strings.LastIndexAny(trimmed, "/\\"); index >= 0 {
		return trimmed[index+1:]
	}
	return trimmed
}

// transcriptDiffCount writes a change's added and removed line counts.
func transcriptDiffCount(c *ui.Context, card *ToolCard) {
	t := c.Theme()
	if card.DiffAdded <= 0 && card.DiffRemoved <= 0 {
		return
	}
	ui.Row(c).Gap(Space4).AlignItems(ui.Center).Shrink(0).Children(func() {
		if card.DiffAdded > 0 {
			ui.Text(c, "+"+itoa(card.DiffAdded)).Font("monospace").FontSize(12).
				TextColor(t.Success).SingleLine()
		}
		if card.DiffRemoved > 0 {
			ui.Text(c, "-"+itoa(card.DiffRemoved)).Font("monospace").FontSize(12).
				TextColor(t.Danger).SingleLine()
		}
	})
}

// transcriptToolDetail unfolds the call: the failure, then the family's own
// body.
func transcriptToolDetail(c *ui.Context, card *ToolCard) {
	t := c.Theme()
	column := ui.Column(c).FillWidth().AlignItems(ui.Stretch).Gap(Space8)
	column.Children(func() {
		if card.Error != "" {
			errColor := t.Danger
			if card.Status == "stopped" {
				errColor = t.TextMuted
			}
			ui.Text(c, card.Error).FontSize(13 * textScale(c)).TextColor(errColor).Selectable()
		}
		switch card.Family {
		case ToolShell:
			if strings.TrimSpace(card.Command) != "" {
				transcriptCodeCard(c, card.Command, true)
			} else if card.Input != "" {
				transcriptCodeCard(c, card.Input, false)
			}
			transcriptOutputCard(c, card.Output, card.Running())
		case ToolRead:
			transcriptOutputCard(c, stripReadHeader(card.Output), false)
		case ToolWrite:
			if strings.TrimSpace(card.Content) != "" {
				transcriptDiffCard(c, "", card.Content)
			} else if card.Input != "" {
				transcriptCodeCard(c, card.Input, false)
			}
		case ToolEdit:
			if card.OldString == "" && card.NewString == "" {
				if card.Input != "" {
					transcriptCodeCard(c, card.Input, false)
				}
			} else {
				transcriptDiffCard(c, card.OldString, card.NewString)
			}
		case ToolTodo:
			transcriptTodoCard(c, card)
			transcriptOutputCard(c, card.Output, card.Running())
		case ToolQuestion:
			// The prompts and their answers are the result; the answered
			// text would say the same thing twice.
			transcriptQuestionCard(c, card)
		case ToolSearch, ToolSkill, ToolSubagent:
			transcriptOutputCard(c, card.Output, card.Running())
		default:
			if card.Input != "" {
				transcriptCodeCard(c, card.Input, false)
			}
			transcriptOutputCard(c, card.Output, card.Running())
		}
	})
}

// transcriptTodoCard is a todo update's list: one row per item with its
// state, as the reference's todo renderer.
func transcriptTodoCard(c *ui.Context, card *ToolCard) {
	if len(card.TodoLines) == 0 {
		return
	}
	t := c.Theme()
	ui.Column(c).FillWidth().Gap(Space4).Children(func() {
		for _, line := range card.TodoLines {
			done := line.Status == "completed" || line.Status == "done" || line.Status == "cancelled"
			ui.Row(c).Gap(Space8).AlignItems(ui.Center).Children(func() {
				if done {
					ui.Icon(c, icons.CheckCircle).FontSize(14).TextColor(t.TextMuted)
				} else {
					color := t.TextMuted
					if line.Status == "in_progress" {
						color = t.Warning
					}
					ui.Box(c).Width(10).Height(10).Radius(5).BorderWidth(1).BorderColor(color)
				}
				text := ui.Text(c, line.Content).FontSize(13 * textScale(c)).TextColor(t.Text).
					Selectable()
				if done {
					text.TextColor(t.TextMuted)
				}
			})
		}
	})
}

// transcriptQuestionSummaryText is a settled ask's collapsed scope: the
// prompt count when any answer stands, else the no-answer line, as the
// reference's ask card does.
func transcriptQuestionSummaryText(c *ui.Context, card *ToolCard) string {
	for _, answer := range card.QuestionAnswers {
		if len(answer) > 0 {
			return msg(c, "transcript.tool.questionCount",
				map[string]any{"count": len(card.QuestionPrompts)})
		}
	}
	return msg(c, "transcript.tool.noAnswer", nil)
}

// transcriptQuestionCard is an ask's prompts and their answers: one
// question line and its answer per prompt, inside the reference's left
// rail.
func transcriptQuestionCard(c *ui.Context, card *ToolCard) {
	if len(card.QuestionPrompts) == 0 {
		return
	}
	t := c.Theme()
	scale := textScale(c)
	ui.Row(c).FillWidth().AlignItems(ui.Start).Children(func() {
		ui.Box(c.Key("question-rail")).Width(1).Background(t.Border)
		ui.Column(c).Grow(1).Padding(0, 0, 0, Space16).Gap(Space8).Children(func() {
			for i, prompt := range card.QuestionPrompts {
				ui.Column(c).Gap(Space4).Children(func() {
					ui.Text(c, prompt.Question).FontSize(14 * scale).FontWeight(500).
						TextColor(t.Text).Selectable().Wrap()
					ui.Text(c, transcriptQuestionAnswerText(c, card, i)).FontSize(14 * scale).
						TextColor(TextSubtle(t)).Selectable().Wrap()
				})
			}
		})
	})
}

// transcriptQuestionAnswerText is one prompt's answer line: its answers
// joined, or the no-answer line.
func transcriptQuestionAnswerText(c *ui.Context, card *ToolCard, index int) string {
	if index < len(card.QuestionAnswers) && len(card.QuestionAnswers[index]) > 0 {
		return strings.Join(card.QuestionAnswers[index], ", ")
	}
	return msg(c, "transcript.tool.noAnswer", nil)
}

// transcriptCodeCard is a monochrome, copyable code block inside a tool
// detail: the command or the fallback input. The reference wraps the
// command instead of scrolling it sideways (ExecuteCommand's
// whitespace-pre-wrap), so the body is a vertically bounded scroll whose
// lines wrap at the card's own width.
func transcriptCodeCard(c *ui.Context, text string, command bool) {
	if strings.TrimSpace(text) == "" {
		return
	}
	t := c.Theme()
	card := ui.Column(c).FillWidth().Padding(Space12, Space16).Gap(Space8).
		Background(t.Surface).BorderWidth(1).BorderColor(t.Border).Radius(ToolDetailRadius)
	card.Children(func() {
		ui.Row(c).AlignItems(ui.Center).Children(func() {
			ui.Text(c, pick(command, msg(c, "transcript.tool.command", nil), msg(c, "transcript.tool.input", nil))).
				FontSize(11).TextColor(t.TextMuted).SingleLine()
			ui.Spacer(c)
			if ui.Button(c, msg(c, "transcript.copy", nil)).
				Label(msg(c, "transcript.copyCommand", nil)).Clicked() {
				c.WriteClipboard(text)
			}
		})
		ui.Scroll(c).MaxHeight(ToolDetailMaxHeight).Padding(0, ScrollbarLane, 0, 0).Children(func() {
			ui.Text(c, text).Font("monospace").FontSize(12).LineHeight(1.5).
				TextColor(t.Text).Selectable()
		})
	})
}

// transcriptOutputCard is a tool result: bounded, scrollable, monospace.
// The card chrome sits on a plain column and the body is a vertical scroll
// (the reference's ExecuteOutput keeps the viewport width-bounded and
// wraps), so long lines wrap inside the card instead of painting past it.
func transcriptOutputCard(c *ui.Context, text string, running bool) {
	if strings.TrimSpace(text) == "" {
		if !running {
			ui.Text(c, msg(c, "transcript.tool.noOutput", nil)).FontSize(13).
				TextColor(c.Theme().TextMuted)
		}
		return
	}
	t := c.Theme()
	ui.Column(c).FillWidth().Gap(Space8).Children(func() {
		ui.Row(c).AlignItems(ui.Center).Children(func() {
			ui.Text(c, msg(c, "transcript.output", nil)).FontSize(11).TextColor(t.TextMuted).SingleLine()
			ui.Spacer(c)
			if ui.Button(c, msg(c, "transcript.copy", nil)).
				Label(msg(c, "transcript.copyOutput", nil)).Clicked() {
				c.WriteClipboard(text)
			}
		})
		ui.Column(c).FillWidth().Padding(Space12, Space16).
			Background(t.Surface).BorderWidth(1).BorderColor(t.Border).Radius(8).Children(func() {
			ui.Scroll(c).MaxHeight(ToolDetailMaxHeight).Padding(0, ScrollbarLane, 0, 0).Children(func() {
				ui.Text(c, text).Font("monospace").FontSize(12).LineHeight(1.5).
					TextColor(t.Text).Selectable()
			})
		})
	})
}

// transcriptDiffCard writes a change as a unified line diff.
func transcriptDiffCard(c *ui.Context, before, after string) {
	t := c.Theme()
	lines := DiffLines(before, after)
	if len(lines) == 0 {
		return
	}
	ui.Column(c).FillWidth().Gap(Space8).Children(func() {
		ui.Row(c).AlignItems(ui.Center).Children(func() {
			ui.Text(c, msg(c, "transcript.diff", nil)).FontSize(11).TextColor(t.TextMuted).SingleLine()
			ui.Spacer(c)
			if ui.Button(c, msg(c, "transcript.copy", nil)).
				Label(msg(c, "transcript.copyDiff", nil)).Clicked() {
				c.WriteClipboard(diffText(lines))
			}
		})
		ui.ScrollBoth(c).MaxHeight(ToolDetailMaxHeight).FillWidth().
			Padding(Space8, ScrollbarLane, Space8, 0).
			Background(t.Surface).BorderWidth(1).BorderColor(t.Border).Radius(8).Children(func() {
			ui.Column(c).Gap(0).Children(func() {
				for _, line := range lines {
					transcriptDiffLine(c, line)
				}
			})
		})
	})
}

// transcriptDiffLine draws one diff line with its marker and color.
func transcriptDiffLine(c *ui.Context, line DiffLine) {
	t := c.Theme()
	color := t.TextMuted
	marker := " "
	switch line.Kind {
	case '-':
		color = t.Danger
		marker = "-"
	case '+':
		color = t.Success
		marker = "+"
	}
	ui.Row(c).FillWidth().Gap(Space8).Padding(Space2, Space12).Children(func() {
		ui.Text(c, marker).Font("monospace").FontSize(12).TextColor(color).SingleLine().Shrink(0)
		ui.Text(c, line.Text).Font("monospace").FontSize(12).LineHeight(1.4).
			TextColor(color).Selectable().SingleLine()
	})
}

// transcriptToolSummaryPreviewHeader renders a tool row inside a running
// consecutive group's collapsed header preview (ZCode's SummaryPreviewContext):
// icon, shimmering verb without rewriting the tool's own status, command
// summary, and failure tag. No detail body or auto-open state.
func transcriptToolSummaryPreviewHeader(c *ui.Context, row TranscriptRow, o TranscriptOptions, hint ui.Color) {
	card := row.Card
	if card == nil {
		return
	}
	t := c.Theme()
	ui.Icon(c, transcriptToolIcon(card)).FontSize(16).TextColor(hint)
	transcriptShimmerText(c, "tool-verb-"+row.ID, transcriptToolVerb(c, card),
		14*textScale(c), t.Text, 0)
	transcriptToolSummary(c, card, hint, false, o)
	switch card.Status {
	case "failed":
		ui.Text(c, msg(c, "transcript.tool.failedStatus", nil)).FontSize(14 * textScale(c)).
			TextColor(t.Danger).SingleLine().Shrink(0)
	case "stopped":
		ui.Text(c, msg(c, "transcript.stopped", nil)).FontSize(14 * textScale(c)).
			TextColor(t.TextMuted).SingleLine().Shrink(0)
	}
}

// commandSummary collapses whitespace runs (including newlines) to single
// spaces, matching HTML's whitespace collapse in ZCode's truncated command.
func commandSummary(command string) string {
	return strings.Join(strings.Fields(command), " ")
}

// stripReadHeader removes a read result's "Read file ..." header, leaving
// the numbered text the detail shows.
func stripReadHeader(output string) string {
	if !strings.HasPrefix(output, "Read file ") {
		return output
	}
	if _, rest, found := strings.Cut(output, "\n"); found {
		return rest
	}
	return ""
}

// firstLine returns a text's first line, for a summary.
func firstLine(text string) string {
	text = strings.TrimSpace(text)
	if line, _, found := strings.Cut(text, "\n"); found {
		return line
	}
	return text
}

// itoa writes an int without importing strconv at every call site.
func itoa(value int) string {
	return strconv.Itoa(value)
}

// diffText writes a diff as plain text for copying.
func diffText(lines []DiffLine) string {
	var b strings.Builder
	for _, line := range lines {
		b.WriteByte(line.Kind)
		b.WriteString(line.Text)
		b.WriteByte('\n')
	}
	return b.String()
}

// DiffLine is one line of a unified diff.
type DiffLine struct {
	Kind byte // ' ' unchanged, '-' removed, '+' added
	Text string
}

// DiffLines writes a line-based unified diff of a replacement. The longest
// common subsequence keeps unchanged lines out of both sides; a
// pathologically large pair falls back to a whole-block change.
func DiffLines(before, after string) []DiffLine {
	a, b := splitLines(before), splitLines(after)
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	if len(a)*len(b) > 4_000_000 {
		return blockDiff(a, b)
	}
	dp := make([][]int32, len(a)+1)
	for i := range dp {
		dp[i] = make([]int32, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	out := make([]DiffLine, 0, len(a)+len(b))
	for i, j := 0, 0; i < len(a) || j < len(b); {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			out = append(out, DiffLine{Kind: ' ', Text: a[i]})
			i++
			j++
		case j >= len(b) || (i < len(a) && dp[i+1][j] >= dp[i][j+1]):
			out = append(out, DiffLine{Kind: '-', Text: a[i]})
			i++
		default:
			out = append(out, DiffLine{Kind: '+', Text: b[j]})
			j++
		}
	}
	return out
}

// blockDiff writes a change without a common subsequence.
func blockDiff(before, after []string) []DiffLine {
	out := make([]DiffLine, 0, len(before)+len(after))
	for _, line := range before {
		out = append(out, DiffLine{Kind: '-', Text: line})
	}
	for _, line := range after {
		out = append(out, DiffLine{Kind: '+', Text: line})
	}
	return out
}
