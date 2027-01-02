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
	return markdown.Options{
		Theme: &th,
		// Link hints keep ZCode's tooltip look instead of MyGo's default.
		Preview: func(c *ui.Context, dest string) func(ui.Element) {
			if strings.HasPrefix(dest, "#") {
				return nil
			}
			return func(tip ui.Element) { TooltipContent(c, tip, dest) }
		},
	}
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
	// BodySize is the conversation text's size in DIP, the desktop's 14
	// when zero (TYP-06: a touch layout passes 16). The prompt bubble and
	// its collapse measure follow it; the markdown body carries its own
	// size through Markdown.
	BodySize float32
	// Markdown renders assistant text; nil uses the defaults.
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
	// OnOpenAttachment opens one prompt attachment's viewer: a picture in
	// the lightbox, a text-like file in the text preview. Nil leaves the
	// attachment chips still, as the reference leaves a chip no viewer
	// covers.
	OnOpenAttachment func(rowID string, att TranscriptAttachment)
	// Images caches decoded Markdown and attachment thumbnails; nil renders
	// the thumbnail placeholders without starting background loads.
	Images *ImageStore
	// OnOpenImage opens one Markdown image group's lightbox at index.
	OnOpenImage func(images []TranscriptImage, index int)
	// OnOpenFile opens a tool summary's file path in a read-only file
	// preview tab. Nil leaves the filename chips plain text.
	OnOpenFile func(path string)
}

// bodySize is the conversation text's size: the option, or the desktop's
// 14 a caller left at zero.
func (o TranscriptOptions) bodySize() float32 {
	if o.BodySize > 0 {
		return o.BodySize
	}
	return 14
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

// TranscriptTurnView builds one turn: the prompt, the process work, a finished
// turn's trailing reply, and the running status line while eligible.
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
			transcriptPromptRow(c, turn.User, o)
		} else if turn.Background != nil {
			transcriptBackgroundResultRow(c, turn, o)
		}
		transcriptWorkHistory(c, turn, hovered, o)
		if !turn.Running && turn.Text != nil && (turn.Text.Text != "" || len(turn.Text.Attachments) > 0) {
			transcriptReplyRow(c, turn, hovered, o)
		}
		if turn.Loading {
			transcriptLoadingRow(c, turn, o)
		}
	})
	return root
}

// transcriptBackgroundResultRow renders a background shell or subagent
// completion turn's quiet inline header (ZCode's backgroundResult title) in
// place of a user bubble.
func transcriptBackgroundResultRow(c *ui.Context, turn *TranscriptTurn, o TranscriptOptions) {
	t := c.Theme()
	scale := textScale(c)
	label := msg(c, "transcript.backgroundResultLabel", nil)
	icon := icons.Terminal
	if turn.Background.Subagent {
		label = msg(c, "transcript.subagentResultLabel", nil)
		icon = icons.Bot
	}
	title := strings.TrimSpace(turn.Background.Title)
	ui.Row(c.Key("bg-result-"+turn.ID)).FillWidth().AlignItems(ui.Center).Gap(Space8).
		Padding(Space4, 0).Role(ui.RoleGroup).Label(label).Children(func() {
		ui.Icon(c, icon).FontSize(14 * scale).TextColor(t.TextMuted).Shrink(0)
		if title != "" {
			ui.Text(c, title).FontSize(13 * scale).TextColor(t.TextMuted).SingleLine().Shrink(1)
		}
	})
}

// transcriptPromptRow is the user's prompt: attachments above a right-ended
// bubble, then its quiet copy action under it.
// designlint:allow raw-color: 蒙版渐变黑端点 stop，非调色板 token；2026-12-23 确认
func transcriptPromptRow(c *ui.Context, row *TranscriptRow, o TranscriptOptions) {
	t := c.Theme()
	scale := textScale(c)
	prompt := ui.Column(c.Key("user-" + row.ID)).FillWidth().AlignItems(ui.End)
	hovered := prompt.Hovered() || prompt.FocusWithin() || o.ActionsAlways
	prompt.Children(func() {
		hasText := strings.TrimSpace(row.Text) != ""
		if row.Automation {
			origin := ui.Row(c.Key("user-origin-"+row.ID)).Gap(Space4).AlignItems(ui.Center).
				Padding(0, 0, Space4, 0)
			origin.Children(func() {
				ui.Icon(c, icons.Clock).FontSize(14 * scale).TextColor(t.TextMuted)
				ui.Text(c, msg(c, "chat.message.sentByScheduledTask", nil)).FontSize(12 * scale).TextColor(t.TextMuted)
			})
		}
		if len(row.Attachments) > 0 {
			images, others := transcriptImageAttachments(row.Attachments)
			if len(images) > 0 {
				thumbRow := ui.Row(c.Key("prompt-images-" + row.ID)).Gap(UserBubbleGap).
					Justify(ui.End).Wrap().MaxWidth(UserBubbleMaxWidth)
				if hasText || len(others) > 0 {
					thumbRow.Padding(0, 0, UserBubbleGap, 0)
				}
				thumbRow.Children(func() {
					for i, att := range row.Attachments {
						if AttachmentViewOf(att.Name, att.Mime) != AttachmentViewImage {
							continue
						}
						transcriptAttachmentThumb(c, "attachment-"+row.ID+"-"+strconv.Itoa(i), row.ID, att, o)
					}
				})
			}
			if len(others) > 0 {
				attachments := ui.Row(c.Key("prompt-files-" + row.ID)).Gap(UserBubbleGap).Justify(ui.End).Wrap().MaxWidth(UserBubbleMaxWidth)
				if hasText {
					attachments.Padding(0, 0, UserBubbleGap, 0)
				}
				attachments.Children(func() {
					for i, attachment := range row.Attachments {
						if AttachmentViewOf(attachment.Name, attachment.Mime) == AttachmentViewImage {
							continue
						}
						transcriptAttachmentChip(c, row.ID, i, attachment, o)
					}
				})
			}
		}
		if hasText {
			bubble := ui.Column(c.Key("bubble-"+row.ID)).MaxWidth(UserBubbleMaxWidth).
				Padding(UserBubbleInsetY, UserBubbleInsetX).Gap(UserBubbleGap).
				Background(t.Surface).BorderWidth(1).BorderColor(t.Border).
				Radius(UserBubbleRadius, UserBubbleCorner, UserBubbleRadius, UserBubbleRadius).
				Role(ui.RoleGroup).Label(msg(c, "transcript.promptLabel", nil))
			bubble.Children(func() {
				open := o.open("prompt:"+row.ID, false)
				width := bubble.Bounds().W - 2*UserBubbleInsetX - 2*Hairline
				if width <= 0 {
					width = UserBubbleMaxWidth - 2*UserBubbleInsetX - 2*Hairline
				}
				collapsible := transcriptPromptCollapses(c, row.Text, width, scale, o.bodySize())
				text := func() ui.Element {
					return promptBubbleText(c, row, scale, o.bodySize())
				}
				if !collapsible {
					text()
					return
				}
				body := ui.Column(c).FillWidth()
				body.Children(func() {
					content := text()
					if !*open {
						content.MaxHeight(UserBubbleCollapse).Clip().MaskLinearGradient(ui.LinearGradient{
							Angle: 180,
							Stops: []ui.GradientStop{
								{Color: ui.RGB(0, 0, 0), At: 0},
								{Color: ui.RGB(0, 0, 0), At: 0.7},
								{Color: ui.Transparent, At: 1},
							},
						})
					}
					toggle := ui.Row(c).FillWidth().Justify(ui.Center)
					if *open {
						toggle.Padding(Space8, 0, 0, 0)
					} else {
						toggle.Absolute().Bottom(0)
					}
					toggle.Children(func() { transcriptPromptToggle(c, o.Density, row.ID, open) })
				})
			})
		}
		actions := ui.Row(c).Gap(Space4).AlignItems(ui.Center).Justify(ui.End).Padding(Space4, 0, 0, 0)
		target := float32(0)
		if hovered {
			target = 1
		}
		actions.Opacity(actions.Animate("actions-"+row.ID, target, 150*time.Millisecond))
		actions.Children(func() {
			transcriptCopyAction(c, "copy:"+row.ID, msg(c, "transcript.copy", nil), row.Text, o)
		})
	})
}

// promptBubbleText builds the prompt's body: a prompt with mention tokens
// renders as one RichText whose tokens carry the reference's badge look,
// and a plain prompt keeps the single text it always was.
func promptBubbleText(c *ui.Context, row *TranscriptRow, scale, bodySize float32) ui.Element {
	t := c.Theme()
	spans, glyphs := PromptBubbleSpans(t, row.Text, row.Command)
	if len(glyphs) == 0 {
		return ui.Text(c, row.Text).FontSize(bodySize * scale).LineHeight(1.5).
			TextColor(t.Text).Selectable()
	}
	el := ui.RichText(c, spans...).FontSize(bodySize * scale).LineHeight(1.5).
		TextColor(t.Text).Selectable()
	el.DrawObjects(func(p *ui.Painter, at int, r ui.Rect) {
		glyph, ok := glyphs[at]
		if !ok {
			return
		}
		PaintPromptGlyph(p, r.X+glyph.GlyphX, r.Y, glyph.Kind, glyph.Color)
	})
	return el
}

// transcriptPromptCollapses measures the wrapped text at its actual width,
// with the reference's one-pixel overflow tolerance.
func transcriptPromptCollapses(c *ui.Context, text string, width, scale, bodySize float32) bool {
	_, height := c.MeasureText(width, ui.Span{Text: text, Size: bodySize * scale})
	return height > UserBubbleCollapse+1
}

// transcriptPromptToggle is the circular disclosure control floating over a
// collapsed prompt's fade, or sitting below its expanded text.
// designlint:allow raw-color: 黑 α chip 阴影效果层，非调色板 token；2026-12-23 确认
func transcriptPromptToggle(c *ui.Context, d Density, rowID string, open *bool) {
	t := c.Theme()
	label := msg(c, "transcript.showMore", nil)
	hint := msg(c, "transcript.showMoreHint", nil)
	rotation := float32(90)
	if *open {
		label = msg(c, "transcript.showLess", nil)
		hint = msg(c, "transcript.showLessHint", nil)
		rotation = -90
	}
	size, iconSize, _ := quietActionMetrics(d)
	// The toggle stays circular: half its side, as the desktop chip always was.
	button := ui.ButtonBase(c.Key("prompt-toggle-"+rowID)).Width(size).Height(size).
		Center().Radius(size/2).Background(t.Background).
		BorderWidth(1).BorderColor(t.Border).Shadow(0, 1, 3, 0, ui.RGBA(0, 0, 0, 0.12)).
		Label(label)
	Tooltip(c, button, hint)
	button.Children(func() {
		ui.Icon(c, icons.ChevronRight).FontSize(iconSize).TextColor(t.TextMuted).Rotate(rotation)
	})
	if button.Clicked() {
		*open = !*open
	}
}

// transcriptAttachmentChip names one attachment of a prompt. A chip a
// viewer covers is a button — hover lifts the fill and the border, and
// pointer, Enter and Space open it, as the reference's openable chips do;
// one no viewer covers stays the still row.
func transcriptAttachmentChip(c *ui.Context, rowID string, index int, attachment TranscriptAttachment, o TranscriptOptions) {
	t := c.Theme()
	name := attachment.Name
	if name == "" {
		name = attachment.Mime
	}
	key := "attachment-" + rowID + "-" + strconv.Itoa(index)
	openable := o.OnOpenAttachment != nil &&
		AttachmentViewOf(attachment.Name, attachment.Mime) != AttachmentViewNone
	if openable {
		kind := AttachmentViewOf(attachment.Name, attachment.Mime)
		openLabel := msg(c, "attachment.openText", nil)
		if kind == AttachmentViewImage {
			openLabel = msg(c, "attachment.openImage", nil)
		}
		row := ui.ButtonBase(c.Key(key)).Label(openLabel).Gap(Space4).AlignItems(ui.Center).
			Padding(Space4, Space8).Radius(6).Background(t.Surface).BorderWidth(1).BorderColor(t.Border)
		switch {
		case row.Pressed():
			row.Background(t.SurfacePressed)
		case row.Hovered():
			row.Background(t.SurfaceHover)
			row.BorderColor(BorderHoverColor(t))
		}
		row.Children(func() {
			ui.Icon(c, icons.File).FontSize(14).TextColor(t.TextMuted)
			ui.Text(c, name).FontSize(12).TextColor(t.TextMuted).SingleLine()
		})
		if row.Clicked() {
			o.OnOpenAttachment(rowID, attachment)
		}
		return
	}
	ui.Row(c.Key(key)).Gap(Space4).AlignItems(ui.Center).
		Padding(Space4, Space8).Radius(6).Background(t.Surface).BorderWidth(1).BorderColor(t.Border).
		Children(func() {
			ui.Icon(c, icons.File).FontSize(14).TextColor(t.TextMuted)
			ui.Text(c, name).FontSize(12).TextColor(t.TextMuted).SingleLine()
		})
}

// transcriptReplyRow is one assistant text: the full markdown column, with
// copy and time actions only after the turn stops running.
func transcriptReplyRow(c *ui.Context, turn *TranscriptTurn, hovered bool, o TranscriptOptions) {
	row := turn.Text
	t := c.Theme()
	column := ui.Column(c.Key("reply-" + row.ID)).FillWidth()
	column.Children(func() {
		transcriptAssistantBody(c, *row, o)
		if !turn.Running && !row.Streaming && row.Text != "" {
			actions := ui.Row(c).Gap(Space4).AlignItems(ui.Center).Padding(Space4, 0, 0, 0)
			target := float32(0)
			if hovered || o.ActionsAlways {
				target = 1
			}
			actions.Opacity(actions.Animate("actions-"+row.ID, target, 150*time.Millisecond))
			actions.Children(func() {
				copyText := turn.CopyText
				if copyText == "" {
					copyText = row.Text
				}
				transcriptCopyAction(c, "copy:"+row.ID, msg(c, "transcript.copy", nil), copyText, o)
				if row.Created > 0 {
					ui.Text(c, transcriptMessageTime(c, row.Created, o.Now)).FontSize(12).
						TextColor(TextSubtle(t)).SingleLine()
				}
			})
		}
	})
}

// transcriptWorkHistory builds the process disclosure. A running turn keeps
// all of its work expanded in row order without a header (ZCode's
// ConversationWorkSegmentFlow). Finished turns show the status header; failed,
// interrupted, and work-without-final-reply turns are locked open (no chevron,
// click does not fold). A finished pure-text turn also carries the status
// header with an empty body, as the reference does.
func transcriptWorkHistory(c *ui.Context, turn *TranscriptTurn, hovered bool, o TranscriptOptions) {
	prompted := turn.User != nil
	if !prompted || turn.Running {
		if len(turn.Work) > 0 {
			transcriptWorkRows(c, turn, hovered, o)
		}
		return
	}
	if turn.Text == nil && len(turn.Work) == 0 && !turn.Interrupted {
		return
	}
	locked := turn.Failed || turn.Interrupted || (turn.Text == nil && len(turn.Work) > 0)
	open := o.open("history:"+turn.ID, false)
	label := transcriptHistoryLabel(c, turn)
	transcriptDisclosure(c, "history-"+turn.ID, label, open, o, locked,
		func(hint ui.Color, _ bool) {
			ui.Text(c, label).FontSize(14 * textScale(c)).TextColor(hint).SingleLine()
		},
		func() {
			if len(turn.Work) == 0 {
				// The reference's pure-text turn header has no history items,
				// so toggling it mounts no body and adds zero vertical space.
				return
			}
			// The reference separates the header from the work content
			// twice: the header's own 8-DIP bottom padding and hairline,
			// then the history column's mt-5 (20) on the content that
			// follows it.
			ui.Column(c).FillWidth().AlignItems(ui.Stretch).Padding(Space20, 0, 0, 0).Children(func() {
				transcriptWorkRows(c, turn, hovered, o)
			})
		}, true, false)
}

// transcriptDisclosure is one folding row: a full-width trigger whose
// header ends at the line, and a body that fades and slides in while the
// arrow turns. Motion stays on opacity and transform (MOT-01), so the fold
// never animates layout. Locked disclosures always show their body, draw no
// chevron, and ignore clicks.
//
// The trigger and the body live in a gap-less wrapper: the disclosure owns
// the whole distance between its header and its expanded content, so a
// parent's Gap cannot leak in between them and double that distance.
//
// groupHeader marks the trigger as a RoleGroup container rather than a button
// so a clickable file chip inside its header is not pruned as presentational
// by the accessibility tree (and remains a distinct hit target from the fold
// trigger).
func transcriptDisclosure(c *ui.Context, key, label string, open *bool, o TranscriptOptions, locked bool,
	header func(hint ui.Color, hovered bool), body func(), rule bool, groupHeader bool) {
	t := c.Theme()
	fold := ui.Column(c.Key("fold-" + key)).FillWidth().AlignItems(ui.Stretch)
	fold.Children(func() {
		trigger := ui.ButtonBase(c.Key("disclosure-"+key)).FillWidth().AlignItems(ui.Center).
			Justify(ui.Start).Gap(Space8).Padding(0, 0, 0, 0).Label(label)
		if groupHeader {
			trigger.Role(ui.RoleGroup)
		}
		if rule {
			trigger.Padding(0, 0, Space8, 0).BorderWidth(0, 0, 1, 0).BorderColor(t.Border.Alpha(0.5))
		}
		target := float32(0)
		if *open || locked {
			target = 1
		}
		progress := float32(1)
		if !locked {
			progress = trigger.Animate("disclosure-"+key, target, 200*time.Millisecond)
		}
		// Summary rows brighten their muted text and icon to the primary
		// text color on hover. The history status keeps its quiet label.
		hint := t.TextMuted
		if trigger.Hovered() && !rule {
			hint = t.Text
		}
		tint := trigger.AnimateColor("tint-"+key, hint,
			ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut})
		visible := float32(0)
		if rule || target > 0.5 || trigger.Hovered() || o.ActionsAlways {
			visible = 1
		}
		trigger.Children(func() {
			header(tint, trigger.Hovered())
			if !locked {
				chevron := trigger.Animate("chevron-"+key, visible, 200*time.Millisecond)
				if rule {
					chevron *= 0.7
				}
				ui.Icon(c, icons.ChevronRight).FontSize(16).TextColor(TextSubtle(t)).
					Rotate(90 * progress).Opacity(chevron)
			}
		})
		if trigger.Clicked() && !locked {
			*open = !*open
		}
		if locked || *open || progress > 0.001 {
			if locked {
				body()
				return
			}
			panel := ui.Column(c).FillWidth().AlignItems(ui.Stretch).
				Opacity(progress).Translate(0, (1-progress)*4)
			panel.Children(body)
		}
	})
}

// transcriptHistoryLabel is the process status header: `Stopped` only for an
// interrupted turn; `Worked for {duration}` when a duration fact exists (a
// failed turn included), else `Worked`.
func transcriptHistoryLabel(c *ui.Context, turn *TranscriptTurn) string {
	switch {
	case turn.Interrupted:
		return msg(c, "transcript.stopped", nil)
	case turn.DurationKnown || turn.DurationMS > 0:
		return msg(c, "transcript.workedFor", map[string]any{"duration": transcriptDuration(c, turn.DurationMS)})
	default:
		return msg(c, "transcript.worked", nil)
	}
}

// transcriptWorkRows lays a turn's work groups sixteen DIPs apart. Only the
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
		transcriptWorkRow(c, turn, group.Rows[0], hovered, false, o)
		return
	}
	t := c.Theme()
	open := o.open("workgroup:"+group.Key, false)
	stats := transcriptGroupStats(c, group, running)
	var active *TranscriptRow
	if running {
		for i := len(group.Rows) - 1; i >= 0; i-- {
			row := &group.Rows[i]
			if row.Kind == TranscriptReasoning && row.Streaming ||
				row.Kind == TranscriptTool && row.Card != nil && row.Card.Running() {
				active = row
				break
			}
		}
	}
	previewHasLink := false
	if running && !*open {
		current := &group.Rows[len(group.Rows)-1]
		if active != nil {
			current = active
		}
		previewHasLink = current.Kind == TranscriptTool && toolFileLinkEnabled(current.Card, o)
	}
	transcriptDisclosure(c, "workgroup-"+group.Key, stats, open, o, false, func(hint ui.Color, _ bool) {
		if running && !*open {
			// ZCode's ConsecutiveSummaryGroup while groupRunning && !open renders
			// current = active ?? last's row summary in SummaryPreviewContext —
			// never aggregate statistics. Without an active item (model thinking
			// or a step gap between commands), the last concrete command stays
			// visible so the reader still sees what ran.
			current := &group.Rows[len(group.Rows)-1]
			if active != nil {
				current = active
			}
			switch current.Kind {
			case TranscriptTool:
				if current.Card != nil {
					transcriptToolSummaryPreviewHeader(c, *current, o, hint)
				}
			case TranscriptReasoning:
				transcriptReasoningGroupPreview(c, *current, o, hint)
			}
			return
		}
		ui.Icon(c, transcriptGroupIcon(group)).FontSize(16).TextColor(hint)
		if transcriptCollapsedChangeSummary(c, group, running, running && active == nil, hint) {
			return
		}
		if running && active == nil {
			// Open running group header keeps its statistics scanning.
			transcriptShimmerText(c, "group-"+group.Key, stats, 14*textScale(c), t.Text, 1)
			return
		}
		ui.Text(c, stats).FontSize(14 * textScale(c)).TextColor(hint).SingleLine().Shrink(1)
	}, func() {
		// The reference's group content starts 8 DIPs below its summary
		// row and indents the rows behind one rail. The scroll body keeps
		// the scrollbar's lane clear on the right (MyGo's overlay bars sit
		// 9 DIPs in from the box edge, 12 wide): without it the thumb
		// covers the cards' right edge and the copy buttons.
		ui.Column(c).FillWidth().Padding(Space8, 0, 0, 0).Children(func() {
			ui.Scroll(c).MaxHeight(ToolGroupMaxHeight).Padding(0, ScrollbarLane, 0, 0).Children(func() {
				// No FillWidth here: MyGo's FillWidth takes the parent's full
				// width and the left Margin then translates the box without
				// shrinking it (FillWidth+Margin = +8 past the parent), while
				// the flex cross-stretch sizes an auto-width column to the
				// parent minus its margins.
				ui.Column(c).AlignItems(ui.Stretch).Gap(Space8).Margin(0, 0, 0, ReasoningIndent).
					Padding(0, 0, 0, Space16).BorderWidth(0, 0, 0, 1).BorderColor(t.Border).
					Children(func() {
						for _, row := range group.Rows {
							transcriptWorkRow(c, turn, row, hovered, true, o)
						}
					})
			})
		})
	}, false, previewHasLink)
}

// transcriptReasoningGroupPreview lends a running group's header the thought
// summary: while arriving it scans Thinking with the newest line; once that
// thought has ended it shows Thought with its duration under a preview scan,
// without rewriting its state.
func transcriptReasoningGroupPreview(c *ui.Context, row TranscriptRow, o TranscriptOptions, hint ui.Color) {
	if row.Streaming {
		transcriptReasoningPreview(c, row, o, hint)
		return
	}
	t := c.Theme()
	ui.Icon(c, icons.Brain).FontSize(16).TextColor(hint)
	label := msg(c, "transcript.thought", nil)
	ui.Row(c).Gap(Space8).AlignItems(ui.Center).Shrink(0).Children(func() {
		transcriptShimmerText(c, "group-thought-"+row.ID, label, 14*textScale(c), t.Text, 0)
		if duration := transcriptThoughtDuration(c, row.DurationMS); duration != "" {
			ui.Text(c, duration).FontSize(14 * textScale(c)).TextColor(TextSubtle(t)).SingleLine()
		}
	})
}

// transcriptReasoningPreview lends a running group's header the thought that
// is still arriving, including its newest line.
func transcriptReasoningPreview(c *ui.Context, row TranscriptRow, o TranscriptOptions, hint ui.Color) {
	t := c.Theme()
	ui.Icon(c, icons.Brain).FontSize(16).TextColor(hint)
	label := msg(c, "transcript.thinking", nil)
	ui.Row(c).Gap(Space8).AlignItems(ui.Center).Shrink(0).Children(func() {
		transcriptShimmerText(c, "group-thinking-"+row.ID, label, 14*textScale(c), t.Text, 0)
	})
	if line := lastLine(row.Text); line != "" {
		transcriptStreamingPreview(c, "group-preview-"+row.ID, line, o)
	}
}

// transcriptCollapsedChangeSummary renders a pure one-file change group as
// the reference does: the change label, its file chip, and its diff counts.
func transcriptCollapsedChangeSummary(c *ui.Context, group TranscriptWorkGroup, running, shimmer bool, hint ui.Color) bool {
	stats := group.Stats()
	if stats.Change != 1 || stats.Unresolved != 0 || len(stats.Files) != 1 {
		return false
	}
	path := stats.Files[0]
	card := ToolCard{Path: path}
	for _, row := range group.Rows {
		if row.Kind == TranscriptReasoning {
			continue
		}
		if row.Kind != TranscriptTool || row.Card == nil ||
			(row.Card.Family != ToolEdit && row.Card.Family != ToolWrite) {
			return false
		}
		if row.Card.Path == path {
			card.DiffAdded += row.Card.DiffAdded
			card.DiffRemoved += row.Card.DiffRemoved
		}
	}
	suffix := ".completed"
	if running {
		suffix = ""
	}
	label := msg(c, pluralKey("transcript.group.change", 1, suffix), map[string]any{"count": 1})
	if shimmer {
		transcriptShimmerText(c, "group-change-"+group.Key, label, 14*textScale(c), c.Theme().Text, 1)
	} else {
		ui.Text(c, label).FontSize(14 * textScale(c)).TextColor(hint).SingleLine().Shrink(0)
	}
	transcriptFileSummary(c, path, textScale(c), c.Theme().Text, nil, DensityCompact)
	transcriptDiffCount(c, &card)
	return true
}

// transcriptWorkRow renders one reasoning, tool, or earlier assistant text
// row of a turn's history. Rows inside a summary group's rail omit their own
// leading icon, as ZCode's group content CSS hides data-summary-leading-icon.
func transcriptWorkRow(c *ui.Context, turn *TranscriptTurn, row TranscriptRow, hovered bool, inGroup bool, o TranscriptOptions) {
	switch row.Kind {
	case TranscriptReasoning:
		transcriptReasoningRow(c, row, inGroup, o)
	case TranscriptAssistant:
		transcriptAssistantBody(c, row, o)
	case TranscriptTool:
		if row.Card != nil {
			transcriptToolRowIn(c, row, o, inGroup)
		}
	}
}

// transcriptAssistantBody is the shared markdown and attachment body for one
// assistant text segment, carrying one element key whether it sits in the
// process flow or is the turn's trailing reply.
func transcriptAssistantBody(c *ui.Context, row TranscriptRow, o TranscriptOptions) ui.Element {
	body := ui.Column(c.Key("assistant-text-" + row.ID)).FillWidth()
	body.Children(func() {
		transcriptAssistantMarkdown(c, row, o)
		if len(row.Attachments) > 0 {
			images, others := transcriptImageAttachments(row.Attachments)
			if len(images) > 0 {
				thumbRow := ui.Row(c.Key("reply-images-"+row.ID)).Gap(UserBubbleGap).Wrap().Padding(Space8, 0, 0, 0)
				if len(others) > 0 {
					thumbRow.Padding(Space8, 0, UserBubbleGap, 0)
				}
				thumbRow.Children(func() {
					for i, att := range row.Attachments {
						if AttachmentViewOf(att.Name, att.Mime) != AttachmentViewImage {
							continue
						}
						transcriptAttachmentThumb(c, "reply-attachment-"+row.ID+"-"+strconv.Itoa(i), row.ID, att, o)
					}
				})
			}
			if len(others) > 0 {
				ui.Row(c.Key("reply-files-" + row.ID)).Gap(UserBubbleGap).Wrap().Children(func() {
					for i, attachment := range row.Attachments {
						if AttachmentViewOf(attachment.Name, attachment.Mime) == AttachmentViewImage {
							continue
						}
						transcriptAttachmentChip(c, row.ID, i, attachment, o)
					}
				})
			}
		}
	})
	return body
}

// transcriptReasoningRow is one thought: a one-line disclosure that unfolds
// the plain text. While streaming and collapsed it says Thinking with a
// shimmer and its newest line; when the reader opens it while streaming it
// switches to a quiet Thought label with live ticking seconds, as ZCode's
// Reasoning does. A finished thought names its duration.
func transcriptReasoningRow(c *ui.Context, row TranscriptRow, inGroup bool, o TranscriptOptions) {
	t := c.Theme()
	open := o.open("reason:"+row.ID, false)
	label := msg(c, "transcript.thought", nil)
	liveOpen := row.Streaming && *open
	if row.Streaming && !*open {
		label = msg(c, "transcript.thinking", nil)
	}
	if liveOpen {
		c.After(time.Second)
	}
	transcriptDisclosure(c, "reason-"+row.ID, label, open, o, false, func(hint ui.Color, hovered bool) {
		if !inGroup {
			ui.Icon(c, icons.Brain).FontSize(16).TextColor(hint)
		}
		// The label is one unit that never shrinks, so a long preview takes
		// the room it leaves, as the reference's shrink-0 label does.
		ui.Row(c).Gap(Space8).AlignItems(ui.Center).Shrink(0).Children(func() {
			if row.Streaming && !liveOpen {
				// A thought that is still arriving scans, as the reference's
				// thinking label does.
				transcriptShimmerText(c, "thinking-"+row.ID, label, 14*textScale(c), t.Text, 0)
				return
			}
			ui.Text(c, label).FontSize(14 * textScale(c)).TextColor(hint).SingleLine()
			ms := row.DurationMS
			if liveOpen {
				now := c.Now()
				if now.IsZero() {
					now = time.Now()
				}
				if plausibleEpoch(row.Created) {
					if live := now.UnixMilli() - row.Created; live > 0 {
						ms = live
					}
				}
				if ms < 1 {
					ms = 1
				}
			}
			if duration := transcriptThoughtDuration(c, ms); duration != "" {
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
		// In-group bodies share the group's single rail (no second border or
		// indent, 4-DIP top gap per ZCode's group reasoning CSS reset). Standalone
		// rows keep their own left rule and 12-DIP top gap. Auto width, not
		// FillWidth: FillWidth+Margin translates the box past its parent.
		bodyColumn := ui.Column(c).AlignItems(ui.Stretch)
		if inGroup {
			bodyColumn.Padding(Space4, 0, 0, 0)
		} else {
			bodyColumn.Margin(0, 0, 0, ReasoningIndent).Padding(Space12, 0, 0, ReasoningRule).
				BorderWidth(0, 0, 0, 1).BorderColor(t.Border)
		}
		bodyColumn.Children(func() {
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
	}, false, false)
}

// transcriptStreamingPreview is the one-line tail of a thought still
// arriving: the line scrolls to its end as it grows, so the newest text shows
// instead of its first words, as the reference's streaming summary does. A
// line wider than the row fades at both edges, which is how the reference
// marks what the viewport cuts.
// designlint:allow raw-color: 蒙版渐变黑端点 stop，非调色板 token；2026-12-23 确认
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

// transcriptLoadingRow is the running turn's status: the scanning working
// word and elapsed time on one stable line, without a leading animated icon.
// The row drives its own 1-second frame via c.After, independent of SSE events
// and shimmer motion, so silent tool runs or model pauses still tick smoothly.
func transcriptLoadingRow(c *ui.Context, turn *TranscriptTurn, o TranscriptOptions) {
	t := c.Theme()
	c.After(time.Second)
	now := c.Now()
	if now.IsZero() {
		now = time.Now()
	}
	elapsedMS := turn.DurationMS
	if plausibleEpoch(turn.StartedAt) {
		if live := now.UnixMilli() - turn.StartedAt; live > elapsedMS {
			elapsedMS = live
		}
	}
	if elapsedMS < 0 {
		elapsedMS = 0
	}
	row := ui.Row(c.Key("transcript-loading")).Gap(Space8).AlignItems(ui.Center).MinHeight(Space20).
		Role(ui.RoleStatus).Label(msg(c, "transcript.working", nil))
	row.Children(func() {
		transcriptShimmerText(c, "loading", msg(c, "transcript.workingWord", nil),
			14*textScale(c), t.Text, 1)
		ui.Text(c, transcriptRunningDuration(c, elapsedMS)).Font("monospace").FontSize(12).
			TextColor(t.TextMuted).SingleLine()
	})
}

// transcriptRunningDuration formats a running duration like ZCode's
// formatRunningWorkDuration (workDuration.ts:77-93): floored whole seconds
// starting at 0s, hours then minutes (0m included once hours exist) then
// seconds, with a space between number and unit in Chinese only.
func transcriptRunningDuration(c *ui.Context, ms int64) string {
	var totalSeconds int64
	if ms > 0 {
		totalSeconds = ms / 1000
	}
	hours := totalSeconds / 3600
	minutes := (totalSeconds % 3600) / 60
	seconds := totalSeconds % 60
	unitSep := ""
	if strings.HasPrefix(c.Locale(), "zh") {
		unitSep = " "
	}
	unit := func(value int64, key string) string {
		return strconv.FormatInt(value, 10) + unitSep + msg(c, key, nil)
	}
	parts := make([]string, 0, 3)
	if hours > 0 {
		parts = append(parts, unit(hours, "transcript.duration.hour"))
	}
	if hours > 0 || minutes > 0 {
		parts = append(parts, unit(minutes, "transcript.duration.minute"))
	}
	parts = append(parts, unit(seconds, "transcript.duration.second"))
	return strings.Join(parts, " ")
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
		ui.Box(c).Height(1).Grow(1).Background(t.Border.Alpha(0.5))
		if notice.Running {
			label := ui.Row(c).Gap(4).AlignItems(ui.Center).Role(ui.RoleStatus).Label(text)
			label.Children(func() {
				transcriptShimmerTextWeighted(c, "notice-"+notice.ID, text,
					14*textScale(c), t.Text, 500, 1)
			})
		} else {
			ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, icons.Archive).FontSize(14).TextColor(t.TextMuted)
				ui.Text(c, text).FontSize(14 * textScale(c)).TextColor(t.TextMuted).
					Role(ui.RoleStatus).Label(text)
			})
		}
		ui.Box(c).Height(1).Grow(1).Background(t.Border.Alpha(0.5))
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

// railBarSubtle is the query map's bar color in its quiet tones: the
// reference's foreground-subtlest, half the muted text step's alpha (zai
// light neutral-900 at 0.40, dark neutral-300 at 0.30, styles.css
// .theme-zai-{light,dark}).
func railBarSubtle(t *ui.Theme) ui.Color {
	if t.Dark {
		return t.TextMuted.Alpha(0.5)
	}
	return t.Text.Alpha(0.40)
}

// railMarkLook is one mark's hover-mountain look by its distance from the
// mark under the pointer: width, opacity, and whether the bar shows in the
// foreground color. The reference's resolveConversationTurnNavigatorBarVisualState
// puts the peak at scaleX 2.6 opacity 1, the neighbors at 1.7/0.86 and
// 1.25/0.72, and everything else at the idle 0.58; the view multiplies the
// scales by 1.5 (clamped to 3) on the 8px base. With no mark under the
// pointer the scroll-tracked active bar shows in the foreground color at
// 0.9, and a running turn's newest mark keeps the 0.72 floor.
func railMarkLook(distance int, hasHover, active, running bool) (float32, float32, bool) {
	if !hasHover {
		width, opacity, focus := TranscriptRailBarIdle, TranscriptRailOpacityIdle, false
		if active {
			return width, TranscriptRailOpacityActive, true
		}
		if running {
			opacity = TranscriptRailOpacityMid
		}
		return width, opacity, focus
	}
	switch d := distance; {
	case d <= 0:
		return TranscriptRailBarPeak, 1, true
	case d == 1:
		return TranscriptRailBarNear, TranscriptRailOpacityNear, false
	case d == 2:
		return TranscriptRailBarMid, TranscriptRailOpacityMid, false
	default:
		if running {
			return TranscriptRailBarIdle, TranscriptRailOpacityMid, false
		}
		return TranscriptRailBarIdle, TranscriptRailOpacityIdle, false
	}
}

// railBar paints one mark's bar: the height-2 rounded line whose width,
// color and opacity follow the hover mountain over the reference's 150ms
// ease-out.
func railBar(c *ui.Context, id string, width float32, color ui.Color, opacity float32) ui.Element {
	bar := ui.Box(c.Key("rail-bar-" + id))
	tone := ui.Animation{Duration: TranscriptRailBarDuration}
	bar.Width(bar.AnimateWith("rail-width", width, TranscriptRailBarDuration, ui.EaseOut)).
		Height(TranscriptRailBarHeight).Radius(1).
		Background(bar.AnimateColor("rail-color", color, tone)).
		Opacity(bar.AnimateWith("rail-opacity", opacity, TranscriptRailBarDuration, ui.EaseOut))
	return bar
}

// railMark builds one mark: the 24×10 hit row (ZCode h-2.5 w-6, rounded-sm)
// carrying the bar left-aligned and centered, its 6px fading entrance
// (zcode-turn-navigator-enter), and the prompt-and-reply preview card 8
// right of it (HoverCardContent side right sideOffset 8).
func railMark(c *ui.Context, turn *TranscriptTurn, index int, width float32, color ui.Color, opacity float32, onJump func(int)) {
	button := ui.ButtonBase(c.Key("rail-" + turn.ID)).Width(TranscriptRailWidth).
		Height(TranscriptRailPitch).Radius(2).
		Label(msg(c, "transcript.jumpToTurn", map[string]any{"index": index + 1}))
	button.Children(func() {
		holder := ui.Box(c.Key("rail-enter-" + turn.ID)).Fill()
		entered := ui.Local(holder, "rail-entered", func() bool { return false })
		pose := ui.Pose{}
		if !*entered {
			pose, *entered = ui.Pose{X: -6, Fade: 1}, true
			c.Invalidate()
		}
		holder.AnimatePose(pose, ui.Animation{Duration: TranscriptRailEnterDuration})
		holder.Children(func() {
			ui.Box(c).Fill().Children(func() {
				railBar(c, turn.ID, width, color, opacity).Absolute().
					Top((TranscriptRailPitch - TranscriptRailBarHeight) / 2).Left(0)
			})
		})
	})
	ui.TooltipBase(c, button, func(tip ui.Element) {
		t := c.Theme()
		// The card rides right of the mark with their tops aligned (side
		// right, align start, sideOffset 8), on the popover surface: w-80
		// at p-3 with space-y-2, rounded-lg.
		tip.AttachTo(button, ui.AnchorTopRight, ui.AnchorTopLeft).MarginStart(TranscriptHoverCardOffset).
			Width(TranscriptHoverCardWidth).Padding(TranscriptHoverCardPadding).
			Radius(TranscriptHoverCardRadius)
		ComposerPanelSurface(t, tip, TranscriptHoverCardRadius)
		AnimateHoverCard(tip)
		tip.Gap(TranscriptHoverCardGap).Children(func() {
			user := turn.UserPreview
			if user == "" {
				user = msg(c, "transcript.untitledTurn", nil)
			}
			// The prompt: two lines at most, medium (ZCode line-clamp-2
			// font-medium, text-ui-base at leading-5).
			ui.Text(c, user).FontSize(14).FontWeight(500).LineHeight(20.0 / 14.0).
				TextColor(t.Text).MaxLines(2)
			// The reply: three lines at most (line-clamp-3); a reply still
			// working or with no text yet shows in the subtle step.
			assistant := turn.AssistantPreview
			quiet := t.TextMuted
			if assistant == "" {
				if turn.Running {
					assistant = msg(c, "transcript.runningAssistant", nil)
				} else {
					assistant = msg(c, "transcript.emptyAssistant", nil)
				}
			} else {
				quiet = t.Text.Alpha(0.80)
			}
			ui.Text(c, assistant).FontSize(14).LineHeight(20.0 / 14.0).
				TextColor(quiet).MaxLines(3)
		})
	})
	if button.Clicked() {
		onJump(index)
	}
}

// TranscriptNavigator is the query map at the transcript's left: one mark
// per turn, each showing the prompt and reply on hover (ZCode's
// ConversationTurnNavigator). The rail floats over the transcript root's
// left edge 12 in (left-3), 24 wide (w-6), capped 48 from the root's top
// and bottom (max-h calc(100%-6rem)) — height is the root's measured
// height — one 10-high hit row per turn (the rail's estimateSize 10), and
// it slides in with a fade when it appears. The mark under the pointer
// raises a mountain: the pointer's row grows to the full 24 in the
// foreground color while the neighbors rise to 20.4 and 15 at 0.86 and
// 0.72, and the rail scrolls as little as keeps the active mark whole.
func TranscriptNavigator(c *ui.Context, turns []*TranscriptTurn, active int, height float32, rail *ui.ScrollState, onJump func(int), o TranscriptOptions) {
	t := c.Theme()
	count := len(turns)
	if count < 2 || height < 2*TranscriptRailMargin+TranscriptRailPitch {
		// The reference hides the rail under two queries, and the caller
		// gates the wide breakpoint; an unmeasured root waits a frame.
		return
	}
	contentH := 2*TranscriptRailPadding + float32(count)*TranscriptRailPitch
	boxH, top := contentH, (height-contentH)/2
	if maxH := height - 2*TranscriptRailMargin; contentH > maxH {
		boxH, top = maxH, TranscriptRailMargin
	}
	// Follow the active mark as the reference's scrollToIndex(align auto):
	// scroll as little as shows it whole, and only when it is not.
	if active >= 0 {
		markTop := TranscriptRailPadding + float32(active)*TranscriptRailPitch
		y := rail.Y
		if markTop < y || markTop+TranscriptRailPitch > y+boxH {
			rail.Y = max(0, min(markTop+TranscriptRailPitch-boxH, markTop))
		}
	}
	shell := ui.Column(c.Key("transcript-rail")).Absolute().
		Left(TranscriptRailLeft).Top(top).
		Width(TranscriptRailWidth).Height(boxH).
		Role(ui.RoleNavigation).Label(msg(c, "transcript.railLabel", nil))
	// The rail's own entrance: an 8px slide with a fade over 150ms (ZCode's
	// transition-[opacity,transform,visibility] duration-150 on the nav).
	railEntered := ui.Local(shell, "rail-entered", func() bool { return false })
	pose := ui.Pose{}
	if !*railEntered {
		pose, *railEntered = ui.Pose{X: -8, Fade: 1}, true
		c.Invalidate()
	}
	shell.AnimatePose(pose, ui.Animation{Duration: TranscriptRailShellDuration})
	shell.Children(func() {
		scroller := ui.Scroll(c).TrackScroll(rail).Scrollbars(false).Grow(1)
		// The mark under the pointer, from the rail's own pointer: the rows
		// are contiguous 10-high slots, as the reference's hit zones are.
		_, py, inside := scroller.PointerPosition()
		hover := -1
		if inside {
			hover = max(0, min(int((py+rail.Y-TranscriptRailPadding)/TranscriptRailPitch), count-1))
		}
		scroller.Children(func() {
			ui.Column(c).Width(TranscriptRailWidth).Padding(TranscriptRailPadding, 0).Children(func() {
				for i, turn := range turns {
					// The mountain grades on the absolute distance, as the
					// reference's Math.abs does: both sides of the mark
					// under the pointer rise alike.
					distance := hover - i
					if distance < 0 {
						distance = -distance
					}
					width, opacity, focus := railMarkLook(distance, hover >= 0, i == active, turn.Running)
					color := railBarSubtle(t)
					if focus {
						color = t.Text
					}
					railMark(c, turn, i, width, color, opacity, onJump)
				}
			})
		})
	})
}

// transcriptCopyAction is one quiet copy button with its confirmation.
func transcriptCopyAction(c *ui.Context, key, label, text string, o TranscriptOptions) {
	t := c.Theme()
	copied := o.Copied != nil && o.Copied(key)
	if copied {
		label = msg(c, "transcript.copied", nil)
	}
	icon := icons.Copy
	color := t.TextMuted
	if copied {
		icon = icons.Check
		color = t.Success
	}
	size, iconSize, radius := quietActionMetrics(o.Density)
	button := ui.ButtonBase(c.Key(key)).Width(size).Height(size).
		Center().Radius(radius).Label(label)
	Tooltip(c, button, label)
	if button.Hovered() {
		button.Background(t.SurfaceHover)
	}
	button.Children(func() {
		ui.Icon(c, icon).FontSize(iconSize).TextColor(color)
	})
	if button.Clicked() {
		if o.OnCopy != nil {
			o.OnCopy(key, text)
		} else {
			c.WriteClipboard(text)
		}
	}
}

// transcriptGroupIcon picks the folded run's representative icon by the
// reference's priority: a change, then a command, then exploration.
func transcriptGroupIcon(group TranscriptWorkGroup) *ui.SVG {
	selected := (*ui.SVG)(nil)
	priority := len(group.Rows) + 1
	for _, row := range group.Rows {
		if row.Kind != TranscriptTool || row.Card == nil {
			continue
		}
		candidate := 2
		switch row.Card.Family {
		case ToolEdit, ToolWrite:
			candidate = 0
		case ToolShell:
			candidate = 1
		}
		if candidate < priority {
			selected = transcriptToolIcon(row.Card)
			priority = candidate
		}
	}
	if selected != nil {
		return selected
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
