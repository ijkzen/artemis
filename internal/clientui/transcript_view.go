package clientui

import (
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"github.com/ijkzen/artemis/internal/clienttext"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// TranscriptMarkdown is the assistant prose for the current theme,
// measured from the reference: 14-DIP body at 1.75 line height, 12-DIP
// code, and heading sizes that step from 18 to 14 with the weight carrying
// the lower levels.
func TranscriptMarkdown(c *ui.Context) markdown.Options {
	t := c.Theme()
	base := markdown.DefaultTheme(t)
	th := *base
	th.FontSize = 14 * textScale(c)
	th.LineHeight = 1.75
	th.CodeSize = 0.857
	th.InlineCodeSize = 0.857
	th.CodeBlockRadius = 12
	th.CodeBlockBackground = t.Surface
	th.CodeBlockBorder = t.Border
	th.Headings = [6]markdown.HeadingStyle{
		{Size: 1.29, Weight: 600, Top: 1.71, Bottom: 0.57},
		{Size: 1.14, Weight: 600, Top: 1.43, Bottom: 0.57},
		{Size: 1, Weight: 600, Top: 1.14, Bottom: 0.43},
		{Size: 1, Weight: 600, Top: 1.14, Bottom: 0.43},
		{Size: 1, Weight: 500, Top: 1, Bottom: 0.43},
		{Size: 1, Weight: 400, Top: 1, Bottom: 0.43},
	}
	return markdown.Options{Theme: &th}
}

// msg says one catalog message in the context's language.
func msg(c *ui.Context, key string, args map[string]any) string {
	return clienttext.Msg(c, key, args)
}

// The transcript's shared look, measured from ZCode's conversation
// timeline. Each shell owns the scroll surface — the desktop virtualizes,
// the phone scrolls as one page — and this file owns the rows both show.

// TranscriptOptions carries the state a turn's rows need across frames.
type TranscriptOptions struct {
	// Density adapts the rows to pointer or touch.
	Density Density
	// Markdown renders assistant and reasoning text; nil uses the defaults.
	Markdown *markdown.Options
	// Now is the frame's clock for relative times and running durations.
	Now time.Time
	// ActionsAlways shows message and row actions without hover, as touch
	// layouts need.
	ActionsAlways bool
	// Open returns a row's disclosure state, creating it with defaultOpen
	// the first time the row is built.
	Open func(key string, defaultOpen bool) *bool
	// Scroll returns a scroll container's state, creating it on first use, so
	// a streaming thought follows its newest text and its opened body follows
	// its end. Nil leaves those containers where they start.
	Scroll func(key string) *ui.ScrollState
	// Copied reports that a row's copy just succeeded, so its button shows
	// the confirmation.
	Copied func(id string) bool
	// OnCopy writes a row's text and starts the confirmation.
	OnCopy func(id, text string)
}

// open returns one disclosure flag, falling back to a fresh closed flag
// when a caller forgot to supply state.
func (o TranscriptOptions) open(key string, defaultOpen bool) *bool {
	if o.Open != nil {
		return o.Open(key, defaultOpen)
	}
	closed := defaultOpen
	return &closed
}

// scroll returns one container's scroll state, nil when the caller keeps
// none: the container then keeps whatever place it starts at.
func (o TranscriptOptions) scroll(key string) *ui.ScrollState {
	if o.Scroll != nil {
		return o.Scroll(key)
	}
	return nil
}

// TranscriptTurnView builds one turn: the prompt, the folded work history,
// the turn's last reply, and the running row.
func TranscriptTurnView(c *ui.Context, turn *TranscriptTurn, o TranscriptOptions) ui.Element {
	root := ui.Column(c.Key("turn-" + turn.ID)).FillWidth().Gap(TranscriptTurnGap)
	top := float32(0)
	if turn.User != nil {
		top = TranscriptTurnTopGap
	}
	root.Padding(top, 0, TranscriptTurnBottomGap, 0)
	hovered := root.Hovered() || root.FocusWithin() || o.ActionsAlways
	root.Children(func() {
		if turn.User != nil {
			transcriptPromptRow(c, turn.User, hovered, o)
		}
		transcriptWorkHistory(c, turn, hovered, o)
		if turn.Text != nil {
			transcriptReplyRow(c, turn.Text, hovered, o)
		}
		if turn.Running {
			transcriptLoadingRow(c, turn.DurationMS, o)
		}
	})
	return root
}

// transcriptPromptRow is the user's prompt: attachments above a right-ended
// bubble, then its quiet copy action under it.
func transcriptPromptRow(c *ui.Context, row *TranscriptRow, hovered bool, o TranscriptOptions) {
	t := c.Theme()
	scale := textScale(c)
	ui.Column(c.Key("user-" + row.ID)).FillWidth().AlignItems(ui.End).Gap(UserBubbleGap).Children(func() {
		if len(row.Attachments) > 0 {
			ui.Row(c).Gap(UserBubbleGap).Justify(ui.End).Wrap().MaxWidth(UserBubbleMaxWidth).Children(func() {
				for i, attachment := range row.Attachments {
					transcriptAttachmentChip(c, row.ID, i, attachment, t)
				}
			})
		}
		if strings.TrimSpace(row.Text) == "" {
			return
		}
		bubble := ui.Column(c.Key("bubble-"+row.ID)).MaxWidth(UserBubbleMaxWidth).
			Padding(UserBubbleInsetY, UserBubbleInsetX).Gap(UserBubbleGap).
			Background(t.Surface).BorderWidth(1).BorderColor(t.Border).
			Radius(UserBubbleRadius, UserBubbleCorner, UserBubbleRadius, UserBubbleRadius).
			Role(ui.RoleGroup).Label(msg(c, "transcript.promptLabel", nil))
		bubble.Children(func() {
			open := o.open("prompt:"+row.ID, false)
			collapsible := transcriptPromptCollapses(row.Text)
			if collapsible && !*open {
				ui.Text(c, row.Text).FontSize(14 * scale).LineHeight(1.5).
					TextColor(t.Text).Selectable().MaxHeight(UserBubbleCollapse).Clip()
				if ui.Button(c, msg(c, "transcript.showMore", nil)).Label(msg(c, "transcript.showMoreHint", nil)).Clicked() {
					*open = true
				}
			} else {
				ui.Text(c, row.Text).FontSize(14 * scale).LineHeight(1.5).
					TextColor(t.Text).Selectable()
				if collapsible {
					if ui.Button(c, msg(c, "transcript.showLess", nil)).Label(msg(c, "transcript.showLessHint", nil)).Clicked() {
						*open = false
					}
				}
			}
		})
		actions := ui.Row(c).Gap(2).AlignItems(ui.Center).Justify(ui.End)
		target := float32(0)
		if hovered || o.ActionsAlways {
			target = 1
		}
		actions.Opacity(actions.Animate("actions-"+row.ID, target, 150*time.Millisecond))
		actions.Children(func() {
			transcriptCopyAction(c, "copy:"+row.ID, msg(c, "transcript.copy", nil), row.Text, o)
		})
	})
}

// transcriptPromptCollapses reports whether a prompt is long enough to fold
// under the bubble's 120-DIP preview.
func transcriptPromptCollapses(text string) bool {
	return countLines(text) > 6 || len([]rune(text)) > 360
}

// transcriptAttachmentChip names one attachment of a prompt.
func transcriptAttachmentChip(c *ui.Context, rowID string, index int, attachment TranscriptAttachment, t *ui.Theme) {
	name := attachment.Name
	if name == "" {
		name = attachment.Mime
	}
	ui.Row(c.Key("attachment-"+rowID+"-"+strconv.Itoa(index))).Gap(Space4).AlignItems(ui.Center).
		Padding(Space4, Space8).Radius(6).Background(t.Surface).BorderWidth(1).BorderColor(t.Border).
		Children(func() {
			ui.Icon(c, icons.File).FontSize(14).TextColor(t.TextMuted)
			ui.Text(c, name).FontSize(12).TextColor(t.TextMuted).SingleLine()
		})
}

// transcriptReplyRow is one assistant text: the full markdown column with
// its copy action and message time.
func transcriptReplyRow(c *ui.Context, row *TranscriptRow, hovered bool, o TranscriptOptions) {
	t := c.Theme()
	column := ui.Column(c.Key("reply-" + row.ID)).FillWidth()
	column.Children(func() {
		if row.Streaming {
			markdown.Stream(c, row.Text, o.Markdown)
		} else {
			markdown.View(c, row.Text, o.Markdown)
		}
		if len(row.Attachments) > 0 {
			ui.Row(c).Gap(UserBubbleGap).Wrap().Children(func() {
				for i, attachment := range row.Attachments {
					transcriptAttachmentChip(c, row.ID, i, attachment, t)
				}
			})
		}
		if !row.Streaming && row.Text != "" {
			actions := ui.Row(c).Gap(Space8).AlignItems(ui.Center).Padding(Space4, 0)
			target := float32(0)
			if hovered || o.ActionsAlways {
				target = 1
			}
			actions.Opacity(actions.Animate("actions-"+row.ID, target, 150*time.Millisecond))
			actions.Children(func() {
				transcriptCopyAction(c, "copy:"+row.ID, msg(c, "transcript.copy", nil), row.Text, o)
				if row.Created > 0 {
					ui.Text(c, transcriptMessageTime(c, row.Created, o.Now)).FontSize(12).
						TextColor(t.TextMuted).SingleLine()
				}
			})
		}
	})
}

// transcriptWorkHistory builds the folded history: the header naming what
// the assistant did, and the work itself while open. A running turn keeps
// its work open without the header, as the reference does; so does a turn
// without a prompt — an assistant-only entry, such as a background notice.
func transcriptWorkHistory(c *ui.Context, turn *TranscriptTurn, hovered bool, o TranscriptOptions) {
	if len(turn.Work) == 0 {
		return
	}
	prompted := turn.User != nil
	if !prompted {
		// An assistant-only entry is its own story: no prompt to fold it
		// under, so it shows its work without a header.
		transcriptWorkRows(c, turn, hovered, o)
		return
	}
	defaultOpen := turn.Running || turn.Failed || turn.Interrupted
	open := o.open("history:"+turn.ID, defaultOpen)
	if turn.Running {
		// While the turn runs its work is the story: show it without a
		// header, as the reference does.
		transcriptWorkRows(c, turn, hovered, o)
		return
	}
	label := transcriptHistoryLabel(c, turn, o.Now)
	transcriptDisclosure(c, "history-"+turn.ID, label, open, o,
		func(hint ui.Color, _ bool) {
			ui.Text(c, label).FontSize(14 * textScale(c)).TextColor(hint).SingleLine()
		},
		func() {
			// The reference separates the header from the work content
			// twice: the header's own 8-DIP bottom padding and hairline,
			// then the history column's mt-5 (20) on the content that
			// follows it.
			ui.Column(c).FillWidth().AlignItems(ui.Stretch).Padding(Space20, 0, 0, 0).Children(func() {
				transcriptWorkRows(c, turn, hovered, o)
			})
		}, true)
}

// transcriptDisclosure is one folding row: a full-width trigger whose
// header ends at the line, and a body that fades and slides in while the
// arrow turns. Motion stays on opacity and transform (MOT-01), so the fold
// never animates layout.
//
// The trigger and the body live in a gap-less wrapper: the disclosure owns
// the whole distance between its header and its expanded content, so a
// parent's Gap cannot leak in between them and double that distance.
func transcriptDisclosure(c *ui.Context, key, label string, open *bool, o TranscriptOptions,
	header func(hint ui.Color, hovered bool), body func(), rule bool) {
	t := c.Theme()
	fold := ui.Column(c.Key("fold-" + key)).FillWidth().AlignItems(ui.Stretch)
	fold.Children(func() {
		trigger := ui.ButtonBase(c.Key("disclosure-"+key)).FillWidth().AlignItems(ui.Center).
			Justify(ui.Start).Gap(Space8).Padding(0, 0, 0, 0).Label(label)
		if rule {
			trigger.Padding(0, 0, Space8, 0).BorderWidth(0, 0, 1, 0).BorderColor(t.Border)
		}
		target := float32(0)
		if *open {
			target = 1
		}
		progress := trigger.Animate("disclosure-"+key, target, 160*time.Millisecond)
		// Summary rows brighten their muted text and icon to the primary
		// text color on hover, as the reference's summary-hover-text does.
		hint := t.TextMuted
		if trigger.Hovered() {
			hint = t.Text
		}
		tint := trigger.AnimateColor("tint-"+key, hint,
			ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut})
		visible := float32(0)
		if *open || trigger.Hovered() || o.ActionsAlways {
			visible = 1
		}
		chevron := trigger.Animate("chevron-"+key, visible, 150*time.Millisecond)
		trigger.Children(func() {
			header(tint, trigger.Hovered())
			ui.Icon(c, icons.ChevronRight).FontSize(16).TextColor(tint).
				Rotate(90 * progress).Opacity(chevron)
		})
		if trigger.Clicked() {
			*open = !*open
		}
		if *open || progress > 0.001 {
			panel := ui.Column(c).FillWidth().AlignItems(ui.Stretch).
				Opacity(progress).Translate(0, (1-progress)*4)
			panel.Children(body)
		}
	})
}

// transcriptHistoryLabel is the folded history's header: what the assistant
// did and how long it took.
func transcriptHistoryLabel(c *ui.Context, turn *TranscriptTurn, now time.Time) string {
	switch {
	case turn.Failed, turn.Interrupted:
		return msg(c, "transcript.stopped", nil)
	case turn.DurationMS > 0:
		return msg(c, "transcript.workedFor", map[string]any{"duration": transcriptDuration(c, turn.DurationMS)})
	default:
		return msg(c, "transcript.worked", nil)
	}
}

// transcriptWorkRows lays a turn's work groups four DIPs apart. Only the
// last group of a running turn is still working; earlier groups are done.
func transcriptWorkRows(c *ui.Context, turn *TranscriptTurn, hovered bool, o TranscriptOptions) {
	groups := GroupTranscriptWork(turn.Work)
	ui.Column(c).FillWidth().AlignItems(ui.Stretch).Gap(TranscriptWorkGap).Children(func() {
		for i, group := range groups {
			running := turn.Running && i == len(groups)-1
			transcriptWorkGroup(c, turn, group, running, hovered, o)
		}
	})
}

// transcriptWorkGroup renders one work group: a single row, or a run folded
// into one summary line with its rows under a rail.
func transcriptWorkGroup(c *ui.Context, turn *TranscriptTurn, group TranscriptWorkGroup, running, hovered bool, o TranscriptOptions) {
	if len(group.Rows) == 1 {
		transcriptWorkRow(c, turn, group.Rows[0], hovered, o)
		return
	}
	t := c.Theme()
	open := o.open("workgroup:"+group.Key, false)
	stats := transcriptGroupStats(c, group, running)
	transcriptDisclosure(c, "workgroup-"+group.Key, stats, open, o, func(hint ui.Color, _ bool) {
		ui.Icon(c, transcriptGroupIcon(group)).FontSize(16).TextColor(hint)
		if running {
			// The reference keeps an unfinished group's statistics
			// scanning, since the group is still doing work.
			transcriptShimmerText(c, "group-"+group.Key, stats, 14*textScale(c), t.Text, 1)
			return
		}
		ui.Text(c, stats).FontSize(14 * textScale(c)).TextColor(hint).SingleLine().Shrink(1)
	}, func() {
		// The reference's group content starts 8 DIPs below its summary
		// row and indents the rows behind one rail.
		ui.Column(c).FillWidth().Padding(Space8, 0, 0, 0).Children(func() {
			ui.Scroll(c).MaxHeight(ToolGroupMaxHeight).Children(func() {
				ui.Column(c).FillWidth().AlignItems(ui.Stretch).Gap(Space8).Margin(0, 0, 0, ReasoningIndent).
					Padding(0, 0, 0, Space16).BorderWidth(0, 0, 0, 1).BorderColor(t.Border).
					Children(func() {
						for _, row := range group.Rows {
							transcriptWorkRow(c, turn, row, hovered, o)
						}
					})
			})
		})
	}, false)
}

// transcriptWorkRow renders one reasoning, tool, or earlier assistant text
// row of a turn's history.
func transcriptWorkRow(c *ui.Context, turn *TranscriptTurn, row TranscriptRow, hovered bool, o TranscriptOptions) {
	switch row.Kind {
	case TranscriptReasoning:
		transcriptReasoningRow(c, row, o)
	case TranscriptAssistant:
		// An earlier assistant text of the same turn folds with the work.
		if row.Streaming {
			markdown.Stream(c, row.Text, o.Markdown)
		} else {
			markdown.View(c, row.Text, o.Markdown)
		}
	case TranscriptTool:
		if row.Card != nil {
			transcriptToolRow(c, row, o)
		}
	}
}

// transcriptReasoningRow is one thought: a one-line disclosure that unfolds
// the plain text, as the reference's Reasoning row. Only the row still
// arriving says Thinking; a finished one names itself and how long it took,
// and keeps its newest line in view while it streams.
func transcriptReasoningRow(c *ui.Context, row TranscriptRow, o TranscriptOptions) {
	t := c.Theme()
	open := o.open("reason:"+row.ID, false)
	label := msg(c, "transcript.thought", nil)
	if row.Streaming {
		label = msg(c, "transcript.thinking", nil)
	}
	transcriptDisclosure(c, "reason-"+row.ID, label, open, o, func(hint ui.Color, hovered bool) {
		ui.Icon(c, icons.Brain).FontSize(16).TextColor(hint)
		// The label is one unit that never shrinks, so a long preview takes
		// the room it leaves, as the reference's shrink-0 label does.
		ui.Row(c).Gap(Space8).AlignItems(ui.Center).Shrink(0).Children(func() {
			if row.Streaming {
				// A thought that is still arriving scans, as the reference's
				// thinking label does.
				transcriptShimmerText(c, "thinking-"+row.ID, label, 14*textScale(c), t.Text, 0)
				return
			}
			ui.Text(c, label).FontSize(14 * textScale(c)).TextColor(hint).SingleLine()
			if duration := transcriptThoughtDuration(c, row.DurationMS); duration != "" {
				// The duration is dimmer at rest and brightens with the label
				// on hover, as the reference's summary-hover-text does.
				color := TextSubtle(t)
				if hovered {
					color = hint
				}
				text := ui.Text(c, duration).FontSize(14 * textScale(c)).SingleLine()
				text.TextColor(text.AnimateColor("thought-duration-"+row.ID, color,
					ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut}))
			}
		})
		if row.Streaming && !*open {
			if line := lastLine(row.Text); line != "" {
				transcriptStreamingPreview(c, "preview-"+row.ID, line, o)
			}
		}
	}, func() {
		ui.Column(c).FillWidth().AlignItems(ui.Stretch).Margin(0, 0, 0, ReasoningIndent).Padding(Space12, 0, 0, ReasoningRule).
			BorderWidth(0, 0, 0, 1).BorderColor(t.Border).Children(func() {
			body := ui.Scroll(c).MaxHeight(ReasoningMaxHeight)
			if state := o.scroll("reason-scroll:" + row.ID); state != nil {
				body.TrackScroll(state)
				if row.Streaming && state.Y >= state.MaxY {
					// While the thought arrives its newest line stays in view,
					// unless the reader scrolled up from it.
					state.Y = math.MaxFloat32
				}
			}
			body.Children(func() {
				ui.Text(c, row.Text).FontSize(14 * textScale(c)).LineHeight(1.5).
					TextColor(t.TextMuted).Selectable()
			})
		})
	}, false)
}

// transcriptStreamingPreview is the one-line tail of a thought still
// arriving: the line scrolls to its end as it grows, so the newest text shows
// instead of its first words, as the reference's streaming summary does. A
// line wider than the row fades at both edges, which is how the reference
// marks what the viewport cuts.
func transcriptStreamingPreview(c *ui.Context, key, line string, o TranscriptOptions) {
	state := o.scroll(key)
	if state != nil {
		state.X = math.MaxFloat32
	}
	container := ui.ScrollHorizontal(c.Key(key)).Shrink(1).Clip()
	if state != nil {
		container.TrackScroll(state)
	}
	container.Scrollbars(false).Children(func() {
		ui.Text(c, line).FontSize(14 * textScale(c)).TextColor(TextSubtle(c.Theme())).NoWrap()
	})
	// The mask is in the container's own box: 16 DIPs of fade at each edge,
	// as the reference's 16px mask, and it shows only over a line the
	// viewport cuts.
	if bounds := container.Bounds(); bounds.W > 2*ReasoningPreviewFade && state != nil && state.MaxX > 0.5 {
		fade := ReasoningPreviewFade / bounds.W
		black := ui.RGB(0, 0, 0)
		container.MaskLinearGradient(ui.LinearGradient{Angle: 90, Stops: []ui.GradientStop{
			{Color: ui.Transparent, At: 0},
			{Color: black, At: fade},
			{Color: black, At: 1 - fade},
			{Color: ui.Transparent, At: 1},
		}})
	}
}

// transcriptThoughtDuration is a finished thought's tail: how long it took, or
// the reference's few-seconds wording when the wire carried no timing.
func transcriptThoughtDuration(c *ui.Context, ms int64) string {
	if ms <= 0 {
		return msg(c, "transcript.thoughtFewSeconds", nil)
	}
	seconds := (ms + 999) / 1000
	if seconds < 1 {
		seconds = 1
	}
	return msg(c, "transcript.thoughtDuration", map[string]any{"seconds": strconv.FormatInt(seconds, 10)})
}

// transcriptLoadingRow is the running turn's status: the reference's orb,
// the scanning working word, and the elapsed time.
func transcriptLoadingRow(c *ui.Context, elapsedMS int64, o TranscriptOptions) {
	t := c.Theme()
	row := ui.Row(c.Key("transcript-loading")).Gap(Space8).AlignItems(ui.Center).
		Role(ui.RoleStatus).Label(msg(c, "transcript.working", nil))
	phase := row.Loop("transcript-orb", 8240*time.Millisecond, ui.Linear)
	row.Children(func() {
		transcriptOrb(c, phase, t.Accent)
		transcriptShimmerText(c, "loading", msg(c, "transcript.workingWord", nil),
			14*textScale(c), t.Text, 1)
		if elapsedMS > 0 {
			ui.Text(c, transcriptDuration(c, elapsedMS)).Font("monospace").FontSize(12).
				TextColor(t.TextMuted).SingleLine()
		}
	})
}

// TranscriptNoticeView renders one system marker between turns.
func TranscriptNoticeView(c *ui.Context, notice *TranscriptNotice, o TranscriptOptions) {
	t := c.Theme()
	text := notice.Fallback
	if notice.Key != "" {
		text = msg(c, notice.Key, nil)
	}
	ui.Row(c.Key("notice-"+notice.ID)).FillWidth().AlignItems(ui.Center).Gap(Space12).
		Padding(Space8, Space16).Children(func() {
		ui.Box(c).Height(1).Grow(1).Background(t.Border)
		ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, icons.Archive).FontSize(14).TextColor(t.TextMuted)
			ui.Text(c, text).FontSize(14 * textScale(c)).TextColor(t.TextMuted).
				Role(ui.RoleStatus).Label(text)
		})
		ui.Box(c).Height(1).Grow(1).Background(t.Border)
	})
}

// TranscriptEmptyView is the transcript before its first message.
func TranscriptEmptyView(c *ui.Context) {
	t := c.Theme()
	ui.Column(c.Key("transcript-empty")).Grow(1).Justify(ui.Center).AlignItems(ui.Center).Gap(Space8).
		Children(func() {
			ui.Text(c, msg(c, "transcript.empty.title", nil)).Bold().FontSize(15)
			ui.Text(c, msg(c, "transcript.empty.hint", nil)).TextColor(t.TextMuted).FontSize(14)
		})
}

// TranscriptNavigator is the query map at the transcript's left: one mark
// per turn, each showing the prompt and reply on hover.
func TranscriptNavigator(c *ui.Context, turns []*TranscriptTurn, active int, onJump func(int), o TranscriptOptions) {
	t := c.Theme()
	column := ui.Column(c.Key("transcript-rail")).Width(TranscriptRailWidth).FillHeight().
		AlignItems(ui.Center).Justify(ui.Center).Gap(Space2)
	column.Children(func() {
		for i, turn := range turns {
			index := i
			button := ui.ButtonBase(c.Key("rail-" + turn.ID)).Width(TranscriptRailBarWidth).
				Height(TranscriptRailItemHeight).Center().Radius(4).
				Label(msg(c, "transcript.jumpToTurn", map[string]any{"index": i + 1})).
				Tooltip(transcriptRailHint(c, turn))
			color := t.TextMuted
			if index == active {
				color = t.Text
			}
			if button.Hovered() {
				color = t.Text
			}
			button.Children(func() {
				ui.Box(c).Width(TranscriptRailBarWidth).Height(TranscriptRailBarHeight).
					Radius(1).Background(color)
			})
			if button.Clicked() {
				onJump(index)
			}
		}
	})
}

// transcriptRailHint names a turn for the query map's hover.
func transcriptRailHint(c *ui.Context, turn *TranscriptTurn) string {
	user := turn.UserPreview
	if user == "" {
		user = msg(c, "transcript.untitledTurn", nil)
	}
	assistant := turn.AssistantPreview
	if assistant == "" {
		assistant = msg(c, "transcript.emptyAssistant", nil)
	}
	return user + "\n" + assistant
}

// transcriptCopyAction is one quiet copy button with its confirmation.
func transcriptCopyAction(c *ui.Context, key, label, text string, o TranscriptOptions) {
	t := c.Theme()
	copied := o.Copied != nil && o.Copied(key)
	if copied {
		label = msg(c, "transcript.copied", nil)
	}
	icon := icons.Copy
	if copied {
		icon = icons.Check
	}
	button := ui.ButtonBase(c.Key(key)).Width(IconControlSize).Height(IconControlSize).
		Center().Radius(6).Label(label).Tooltip(label)
	if button.Hovered() {
		button.Background(t.SurfaceHover)
	}
	button.Children(func() {
		ui.Icon(c, icon).FontSize(14).TextColor(t.TextMuted)
	})
	if button.Clicked() {
		if o.OnCopy != nil {
			o.OnCopy(key, text)
		} else {
			c.WriteClipboard(text)
		}
	}
}

// transcriptGroupIcon picks the icon of a folded run: the first tool's own,
// or the thought icon when the run is only reasoning.
func transcriptGroupIcon(group TranscriptWorkGroup) *ui.SVG {
	for _, row := range group.Rows {
		if row.Kind == TranscriptTool && row.Card != nil {
			return transcriptToolIcon(row.Card)
		}
	}
	return icons.Brain
}

// transcriptGroupStats names a folded run's work, as the reference's
// summary group does.
func transcriptGroupStats(c *ui.Context, group TranscriptWorkGroup, running bool) string {
	stats := group.Stats()
	suffix := ""
	if !running {
		suffix = ".completed"
	}
	var parts []string
	if stats.Explore > 0 {
		parts = append(parts, msg(c, pluralKey("transcript.group.explore", stats.Explore, suffix), map[string]any{"count": stats.Explore}))
	}
	if stats.Run > 0 {
		parts = append(parts, msg(c, pluralKey("transcript.group.run", stats.Run, suffix), map[string]any{"count": stats.Run}))
	}
	if stats.Change > 0 {
		parts = append(parts, msg(c, pluralKey("transcript.group.change", stats.Change, suffix), map[string]any{"count": stats.Change}))
	}
	if stats.Unresolved > 0 {
		parts = append(parts, msg(c, pluralKey("transcript.group.unresolved", stats.Unresolved, suffix), map[string]any{"count": stats.Unresolved}))
	}
	if len(parts) == 0 {
		return msg(c, "transcript.group.reasoning", nil)
	}
	return strings.Join(parts, msg(c, "transcript.group.separator", nil))
}

// pluralKey picks the one or other catalog key.
func pluralKey(base string, count int, suffix string) string {
	if count == 1 {
		return base + ".one" + suffix
	}
	return base + ".other" + suffix
}

// transcriptDuration writes a duration with the two largest units, as the
// reference's work header does.
func transcriptDuration(c *ui.Context, ms int64) string {
	seconds := int((ms + 500) / 1000)
	if seconds < 1 {
		seconds = 1
	}
	days := seconds / 86_400
	hours := (seconds % 86_400) / 3_600
	minutes := (seconds % 3_600) / 60
	rest := seconds % 60
	type unit struct {
		value  int
		suffix string
	}
	units := []unit{
		{days, "transcript.duration.day"},
		{hours, "transcript.duration.hour"},
		{minutes, "transcript.duration.minute"},
		{rest, "transcript.duration.second"},
	}
	var parts []string
	unitSep := ""
	if strings.HasPrefix(c.Locale(), "zh") {
		// The reference separates a Chinese count from its unit.
		unitSep = " "
	}
	for _, u := range units {
		if u.value == 0 {
			continue
		}
		parts = append(parts, strconv.Itoa(u.value)+unitSep+msg(c, u.suffix, nil))
		if len(parts) == 2 {
			break
		}
	}
	if len(parts) == 0 {
		parts = append(parts, "1"+msg(c, "transcript.duration.second", nil))
	}
	return strings.Join(parts, " ")
}

// transcriptMessageTime writes a message's time, with the day only when it
// is not today.
func transcriptMessageTime(c *ui.Context, created int64, now time.Time) string {
	if created <= 0 {
		return ""
	}
	at := time.UnixMilli(created).Local()
	if now.IsZero() {
		now = time.Now()
	}
	now = now.Local()
	zh := strings.HasPrefix(c.Locale(), "zh")
	year, month, day := at.Date()
	nowYear, nowMonth, nowDay := now.Date()
	switch {
	case year == nowYear && month == nowMonth && day == nowDay:
		return at.Format("15:04")
	case sameDay(at, now.AddDate(0, 0, -1)):
		return msg(c, "transcript.yesterday", map[string]any{"time": at.Format("15:04")})
	case year == nowYear && zh:
		return at.Format("1月2日 15:04")
	case year == nowYear:
		return at.Format("Jan 2 15:04")
	case zh:
		return at.Format("2006年1月2日 15:04")
	default:
		return at.Format("2006-01-02 15:04")
	}
}

// sameDay reports whether two times share a calendar day.
func sameDay(left, right time.Time) bool {
	ly, lm, ld := left.Date()
	ry, rm, rd := right.Date()
	return ly == ry && lm == rm && ld == rd
}

// lastLine returns a text's last non-empty line, the streaming summary the
// reference shows while a thought arrives.
func lastLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return line
		}
	}
	return ""
}

// transcriptOrb draws the reference's working indicator: a dot sphere that
// turns into a Z and back, 105 points on a 20-DIP frame.
func transcriptOrb(c *ui.Context, phase float32, color ui.Color) {
	box := ui.Box(c).Width(20).Height(20).Shrink(0)
	box.Children(func() {
		for _, dot := range orbDots(phase) {
			if dot.opacity <= 0 {
				continue
			}
			ui.Box(c).Absolute().Left(dot.x).Top(dot.y).Width(1.2).Height(1.2).
				Radius(0.6).Background(color).Opacity(dot.opacity)
		}
	})
}

// orbDot is one point of the working indicator.
type orbDot struct {
	x, y    float32
	opacity float32
}

// orbSphere is the dot distribution on the sphere, a Fibonacci lattice.
var orbSphere = func() [][3]float32 {
	out := make([][3]float32, orbPointCount)
	for i := range out {
		y := 1 - (float32(i)/float32(orbPointCount-1))*2
		radius := sqrt32(max32(0, 1-y*y))
		theta := float32(3.141592653589793) * (3 - 1.7320508) * float32(i)
		out[i] = [3]float32{cos32(theta) * radius, y, sin32(theta) * radius}
	}
	return out
}()

// orbZPoints is the Z the sphere morphs into, on the 20-DIP frame.
var orbZPoints = [][2]float32{
	{3, 4}, {5, 4}, {7, 4}, {9, 4}, {13, 4}, {15, 4}, {17, 4},
	{11, 6}, {13, 6}, {15, 6},
	{9, 8}, {11, 8}, {13, 8},
	{9, 10}, {11, 10},
	{7, 12}, {9, 12}, {11, 12},
	{5, 14}, {7, 14}, {9, 14},
	{3, 16}, {5, 16}, {7, 16}, {11, 16}, {13, 16}, {15, 16}, {17, 16},
}

// orbPointCount is the reference's dot count.
const orbPointCount = 105

// orbZTargets maps a dot to its Z position, as the reference distributes
// the 28 glyph points across 105 dots.
var orbZTargets = func() map[int][2]float32 {
	out := map[int][2]float32{}
	for i, point := range orbZPoints {
		out[(i*orbPointCount)/len(orbZPoints)] = point
	}
	return out
}()

// orbDots places the indicator's dots for one phase, 0 to 1, following the
// reference's 8240 ms sphere, morph, and Z cycle.
func orbDots(phase float32) []orbDot {
	elapsed := phase * 8240
	var morph float32
	switch {
	case elapsed < 5000:
		morph = 0
	case elapsed < 6296:
		morph = easeOrb((elapsed - 5000) / 1296)
	case elapsed < 7160:
		morph = 1
	case elapsed < 7952:
		morph = 1 - easeOrb((elapsed-7160)/792)
	default:
		morph = 0
	}
	angle := phase * (8240.0 / 2500.0) * 2 * 3.141592653589793
	cos, sin := cos32(angle), sin32(angle)
	out := make([]orbDot, 0, orbPointCount)
	for index, sphere := range orbSphere {
		x, y, z := sphere[0], sphere[1], sphere[2]
		orbX := 10 + 8.5*(x*cos+z*sin)
		orbY := 10 - 8.5*y
		depth := (-x*sin + z*cos + 1) / 2
		opacity := float32(0)
		if index%3 == 0 {
			opacity = 0.35 + 0.6*depth
		}
		target, hasTarget := orbZTargets[index]
		zx, zy := orbX, orbY
		if hasTarget {
			zx, zy = target[0], target[1]
		}
		stagger := morph
		if morph != 0 && morph != 1 {
			stagger = clamp01(morph + (float32(index)/float32(orbPointCount)-0.5)*0.06)
		}
		dx, dy := zx-orbX, zy-orbY
		length := sqrt32(dx*dx+dy*dy) + 0.0001
		arc := sin32(3.141592653589793*stagger) * 0.45
		if index%2 == 1 {
			arc = -arc
		}
		opacity += (float32(boolToInt(hasTarget)) - opacity) * stagger
		out = append(out, orbDot{
			x:       orbX + dx*stagger - (dy/length)*arc - 0.6,
			y:       orbY + dy*stagger + (dx/length)*arc - 0.6,
			opacity: opacity,
		})
	}
	return out
}

// easeOrb is the reference's cubic in-out morph easing.
func easeOrb(t float32) float32 {
	if t < 0.5 {
		return 4 * t * t * t
	}
	u := -2*t + 2
	return 1 - (u*u*u)/2
}

// boolToInt is 1 for true, 0 for false.
func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

// clamp01 bounds a value to [0, 1].
func clamp01(value float32) float32 {
	if value < 0 {
		return 0
	}
	if value > 1 {
		return 1
	}
	return value
}

// The math wrappers keep the orb free of float64 conversions at its call
// sites; the package only draws at DIP precision.
func sqrt32(v float32) float32 { return float32(math.Sqrt(float64(v))) }
func cos32(v float32) float32  { return float32(math.Cos(float64(v))) }
func sin32(v float32) float32  { return float32(math.Sin(float64(v))) }
func max32(a, b float32) float32 {
	if a > b {
		return a
	}
	return b
}
