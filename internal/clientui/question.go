package clientui

import (
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The question card follows ZCode's ElicitationDialog: a dock card that
// shows one prompt at a time — the header chip and question, the numbered
// single-select or checkbox multi-select rows with their inline
// descriptions, and the always-present free-text row after them — plus the
// skip note and the hint-and-actions footer. A single choice advances on
// the spot; a multi-select waits for Enter or the button, and a page
// stepper walks the prompts. The shells own the draft, the cursor, and the
// reply path; this file owns the layout and the answer assembly.

// QuestionDraft is one ask's caller-owned input state: the per-prompt
// selections and free texts, the skip note, and the page the card shows.
type QuestionDraft struct {
	// chosen marks, per prompt index, the option indexes picked.
	chosen map[int]map[int]bool
	// free holds one free text per prompt index.
	free []string
	// Note is the skip's optional message.
	Note string
	// page is the prompt the card shows.
	page int
}

// Reset clears the draft for a new ask of prompts prompts.
func (d *QuestionDraft) Reset(prompts int) {
	d.chosen = make(map[int]map[int]bool, prompts)
	d.free = make([]string, prompts)
	for i := range prompts {
		d.chosen[i] = map[int]bool{}
	}
	d.Note = ""
	d.page = 0
}

// QuestionFocusCard is the focus field's value that names the card itself:
// the shell assigns it so the keyboard starts on the card, as the
// reference's tabIndex-0 container does.
const QuestionFocusCard = -1

// QuestionCardOptions carries the card's caller-owned state and callbacks.
type QuestionCardOptions struct {
	// Draft is the ask's input state, one per pending question.
	Draft *QuestionDraft
	// Density picks the desktop or touch metrics: the touch card leaves
	// out the desktop keyboard hint and takes 44-DIP hit targets, as the
	// approval card does.
	Density Density
	// Embedded renders the card chromeless for hosting inside a sheet
	// surface: the host supplies the surface and padding, so the card
	// drops its own background, border, radius, and outer padding (a
	// sheet never nests a card inside itself, DESIGN.md LAY-04).
	Embedded bool
	// Cursor points at the row the keyboard marks, one-based over the
	// page's options and then its free-text row. Zero marks nothing — the
	// reference starts with no option marked, so a hover face is not
	// mistaken for a choice.
	Cursor *int
	// Focus, when set, is the desktop's roving-focus field: rows bind to
	// 1..n in it and the keyboard moves it with the cursor. Zero means
	// nothing holds focus.
	Focus *int
	// Replying holds the actions still while a reply is in flight.
	Replying bool
	// Err shows the retry line under the rows.
	Err string
	// SourceLabel names the subagent session an aggregated ask belongs to;
	// empty for asks from the open session itself.
	SourceLabel string
	// OnAnswer submits the index-aligned answers.
	OnAnswer func(answers [][]string)
	// OnDismiss skips the ask; the trimmed note rides the reply.
	OnDismiss func(note string)
}

// QuestionCard renders one ask as the reference's dock card. The shell
// places the returned card; the card is not dismissible — an ask leaves
// pending only through an answer, a skip, or the server's own resolution.
func QuestionCard(c *ui.Context, prompts []clientcore.QuestionPrompt, o QuestionCardOptions) ui.Element {
	t := c.Theme()
	scale := textScale(c)
	card := ui.Column(c.Key("question-card")).FillWidth().Gap(QuestionCardGap)
	if o.Embedded {
		// The sheet's host bounds the sheet to its max detent: let the
		// embedded card shrink there instead of keeping its content minimum,
		// which used to push the footer past the sheet's bottom edge once
		// platform font metrics made the rows a pixel taller, clipping the
		// footer actions under the 44-DIP touch target.
		card.MinHeight(0)
	}
	if !o.Embedded {
		card.Background(InputSurface(t)).BorderWidth(1).BorderColor(t.Border).
			Radius(QuestionCardRadius).Padding(QuestionCardPadding)
	}
	if o.Focus != nil {
		// The card takes the focus while no row is marked, as the
		// reference's tabIndex-0 container does: the keyboard starts on
		// the card, and Tab enters the rows from there.
		card.FocusBind(o.Focus, QuestionFocusCard)
	}
	card.Children(func() {
		if o.Draft == nil || len(prompts) == 0 {
			return
		}
		if o.Draft.chosen == nil {
			o.Draft.chosen = map[int]map[int]bool{}
		}
		page := min(max(o.Draft.page, 0), len(prompts)-1)
		prompt := prompts[page]
		// The header, rows, and error line scroll within the card's cap
		// bounded by the window's room; the note and the footer hold their
		// ground outside the scroll.
		ui.Scroll(c.Key("question-body")).MaxHeight(questionBodyMaxHeight(c, o, scale)).Shrink(1).MinHeight(0).Children(func() {
			ui.Column(c).FillWidth().Gap(QuestionCardGap).Children(func() {
				if o.SourceLabel != "" {
					ui.Text(c, o.SourceLabel).FontSize(12 * scale).TextColor(t.TextMuted).SingleLine()
				}
				ui.Row(c).AlignItems(ui.Start).Gap(QuestionRowGapX).Wrap().Children(func() {
					// The header chip is the prompt's short label, capped
					// at 160 and truncated, as the reference's max-w-40
					// badge is.
					ui.Row(c).Shrink(0).Padding(QuestionChipInsetY, QuestionChipInsetX).
						Radius(Space10).BorderWidth(1).BorderColor(t.Border).Children(func() {
						ui.Text(c, prompt.Header).FontSize(14 * scale).FontWeight(500).
							TextColor(t.Text).SingleLine().
							MaxWidth((QuestionChipMaxWidth - 2*QuestionChipInsetX) * scale)
					})
					ui.Text(c, prompt.Question).FontSize(14 * scale).FontWeight(500).
						TextColor(t.Text).Wrap().Grow(1)
					if len(prompts) > 1 {
						ui.Spacer(c)
						questionStepper(c, len(prompts), page, prompts, o)
					}
				})
				list := ui.Column(c.Key("question-options")).Gap(QuestionRowGap).
					Role(ui.RoleListBox).Label(prompt.Header)
				list.Children(func() {
					for j := range prompt.Options {
						questionOptionRow(c, page, j, prompts, prompt, o)
					}
					questionOtherRow(c, page, len(prompt.Options), prompt, prompts, o)
				})
				if o.Focus != nil {
					card.OnShortcut(0, ui.KeyUp, func() { o.moveCursor(len(prompt.Options), -1) })
					card.OnShortcut(0, ui.KeyDown, func() { o.moveCursor(len(prompt.Options), 1) })
					list.OnShortcut(0, ui.KeyLeft, func() { o.moveCursor(len(prompt.Options), -1) })
					list.OnShortcut(0, ui.KeyRight, func() { o.moveCursor(len(prompt.Options), 1) })
					list.OnShortcut(0, ui.KeySpace, func() { o.pressKey(prompts, len(prompt.Options)) })
					card.OnShortcut(0, ui.KeyEnter, func() { o.enterKey(prompts, len(prompt.Options)) })
					card.OnShortcut(0, ui.KeyEscape, func() { o.escape(prompts) })
				}
				if o.Err != "" {
					ui.Text(c, o.Err).FontSize(13 * textScale(c)).TextColor(t.Danger).
						Role(ui.RoleAlert).Label(o.Err)
				}
			})
		})
		questionNoteRow(c, o)
		questionFooter(c, len(prompts), page, prompts, o)
	})
	return card
}

// questionBodyMaxHeight bounds the scrolling body to the reference's
// 42rem cap and to the room the window leaves for the fixed note and
// footer, so a long option list never pushes the primary action offscreen.
func questionBodyMaxHeight(c *ui.Context, o QuestionCardOptions, scale float32) float32 {
	_, winH := c.Size()
	if o.Density == DensityComfortable {
		sheetH := MobileSheetMaxContentHeight(c, defaultMobileSheetMaxDetent) - Space16 - Space24
		chrome := 2*QuestionCardGap + questionNoteHeight + ApprovalTouchRowMinHeight + Space16
		return min(QuestionBodyMaxHeight*scale, max(120, sheetH-chrome))
	}
	// Reserve the card's padding/gaps/note/footer plus dock padding, the
	// window header band, and a breathing margin above the dock.
	chrome := 2*QuestionCardPadding + 2*QuestionCardGap + questionNoteHeight + QuestionButtonMinHeight +
		2*Space12 + Space48 + Space20
	return min(QuestionBodyMaxHeight*scale, max(120, winH-chrome))
}

// questionNoteHeight is the skip note input's natural line-plus-padding
// height, budgeted in questionBodyMaxHeight.
const questionNoteHeight = 30

// questionStepper is the page controls: the previous and next targets and
// the counter between them, shown when more than one prompt is pending.
func questionStepper(c *ui.Context, count, page int, prompts []clientcore.QuestionPrompt, o QuestionCardOptions) {
	t := c.Theme()
	scale := textScale(c)
	target := pickDensity(o.Density, 28, ApprovalTouchRowMinHeight)
	row := ui.Row(c).Gap(Space4).AlignItems(ui.Center).Shrink(0)
	row.Children(func() {
		prev := ui.ButtonBase(c.Key("question-prev")).Size(target, target).MinWidth(target).Shrink(0).
			AlignItems(ui.Center).Justify(ui.Center).Radius(QuestionCheckboxRadius).
			Role(ui.RoleButton).Label(msg(c, "question.prev", nil))
		if page == 0 {
			prev.Disabled(true)
		}
		prev.Children(func() {
			ui.Icon(c, icons.ChevronLeft).FontSize(QuestionPageIconSize).TextColor(t.TextMuted)
		})
		if prev.Clicked() {
			o.back(prompts)
		}
		ui.Text(c, msg(c, "question.page", map[string]any{"page": page + 1, "count": count})).
			MinWidth(QuestionPageCounterWidth * scale).FontSize(14 * scale).FontWeight(500).
			TextColor(TextSubtlest(t)).SingleLine()
		next := ui.ButtonBase(c.Key("question-next")).Size(target, target).MinWidth(target).Shrink(0).
			AlignItems(ui.Center).Justify(ui.Center).Radius(QuestionCheckboxRadius).
			Role(ui.RoleButton).Label(msg(c, "question.next", nil))
		if page >= count-1 {
			next.Disabled(true)
		}
		next.Children(func() {
			ui.Icon(c, icons.ChevronRight).FontSize(QuestionPageIconSize).TextColor(t.TextMuted)
		})
		if next.Clicked() {
			o.stepForward(prompts)
		}
	})
}

// questionOptionRow is one row: the checkbox or the numbered index, the
// label, and its inline description, with the shared hover, cursor, and
// chosen faces.
func questionOptionRow(c *ui.Context, page, index int, prompts []clientcore.QuestionPrompt,
	prompt clientcore.QuestionPrompt, o QuestionCardOptions) {
	t := c.Theme()
	scale := textScale(c)
	chosen := o.Draft.chosen[page][index]
	marked := o.cursor() == index+1
	option := prompt.Options[index]
	row := ui.ButtonBase(c.Key("question-option-"+strconv.Itoa(page)+"-"+strconv.Itoa(index))).FillWidth().
		AlignItems(ui.Center).Gap(QuestionRowGapX).
		Padding(QuestionRowInsetY, QuestionRowInsetX).Radius(QuestionCardRadius).
		Role(ui.RoleOption).PositionInSet(index+1, len(prompt.Options)).Selected(chosen).
		MinHeight(pickDensity(o.Density, 0, ApprovalTouchRowMinHeight)).
		Label(option.Label)
	switch {
	case chosen:
		row.Background(t.SurfacePressed)
	case marked, row.Hovered():
		row.Background(t.SurfaceHover)
	case row.Pressed():
		row.Background(t.SurfacePressed)
	}
	if o.Focus != nil {
		row.FocusBind(o.Focus, index+1)
	}
	row.Children(func() {
		if prompt.Multiple {
			questionCheckbox(c, chosen, t)
		} else {
			indexColor := TextSubtlest(t)
			if chosen {
				indexColor = t.Text
			}
			ui.Text(c, strconv.Itoa(index+1)+".").Width(QuestionIndexWidth * scale).Shrink(0).
				FontSize(14 * scale).FontWeight(500).TextColor(indexColor)
		}
		body := ui.Row(c).Grow(1).Wrap().Gap(QuestionRowGapX).AlignItems(ui.Start)
		body.Children(func() {
			ui.Text(c, option.Label).FontSize(14 * scale).FontWeight(500).TextColor(t.Text)
			if description := option.Description.Or(""); description != "" {
				ui.Text(c, description).FontSize(14 * scale).TextColor(t.TextMuted).Grow(1)
			}
		})
	})
	if row.Clicked() {
		o.optionClicked(prompts, page, index, prompt)
	}
}

// questionOtherRow is the free-text row that always follows the options:
// the checkbox or the continuing number, and the borderless input. The
// roving focus lands on the input itself, so the cursor's arrival puts
// typing straight into it, as the reference's active-index effect does.
func questionOtherRow(c *ui.Context, page, index int, prompt clientcore.QuestionPrompt,
	prompts []clientcore.QuestionPrompt, o QuestionCardOptions) {
	t := c.Theme()
	scale := textScale(c)
	marked := o.cursor() == index+1
	free := &o.Draft.free[page]
	filled := strings.TrimSpace(*free) != ""
	row := ui.ButtonBase(c.Key("question-other")).FillWidth().
		AlignItems(ui.Center).Gap(QuestionRowGapX).
		Padding(QuestionRowInsetY, QuestionRowInsetX).Radius(QuestionCardRadius).
		Role(ui.RoleOption).PositionInSet(index+1, index+1).Selected(marked).
		MinHeight(pickDensity(o.Density, 0, ApprovalTouchRowMinHeight)).
		Label(msg(c, "question.otherAria", nil))
	switch {
	case marked, row.Hovered():
		row.Background(t.SurfaceHover)
	case row.Pressed():
		row.Background(t.SurfacePressed)
	}
	row.Children(func() {
		if prompt.Multiple {
			questionCheckbox(c, filled, t)
		} else {
			ui.Text(c, strconv.Itoa(index+1)+".").Width(QuestionIndexWidth * scale).Shrink(0).
				FontSize(14 * scale).FontWeight(500).TextColor(TextSubtlest(t))
		}
		input := ui.TextInputBase(c, free).Grow(1).
			Placeholder(msg(c, "question.otherPlaceholder", nil)).
			Label(msg(c, "question.otherAria", nil)).
			// The row's Selected(true) sets AccentText; keep the input on
			// the theme foreground (see approvalFeedbackRow).
			FontSize(14 * scale).FontWeight(500).TextColor(t.Text).
			OnTextKey(func(k ui.TextKey) bool {
				switch k.Key {
				case ui.KeyEnter:
					o.advance(prompts)
					return true
				case ui.KeyEscape:
					o.escape(prompts)
					return true
				}
				if k.Mods == 0 && !isTextNavigationKey(k.Key) && !prompt.Multiple {
					// Typing a custom answer clears the choice, as the
					// reference's updateCustomAnswer does.
					o.clearChoices(page)
				}
				return false
			})
		if o.Focus != nil {
			input.FocusBind(o.Focus, index+1)
		}
		if input.Clicked() {
			o.setCursor(index + 1)
		}
	})
	if row.Clicked() {
		o.setCursor(index + 1)
	}
}

// questionCheckbox is the multi-select marker: a 16-DIP rounded square
// that fills with the accent and carries the check once chosen, as the
// reference's size-4 box does.
func questionCheckbox(c *ui.Context, chosen bool, t *ui.Theme) {
	box := ui.Box(c).Width(QuestionCheckboxSize).Height(QuestionCheckboxSize).
		Radius(QuestionCheckboxRadius).BorderWidth(1).Shrink(0)
	if chosen {
		box.Background(t.Accent).BorderColor(t.Accent)
		box.Children(func() {
			ui.Icon(c, icons.Check).FontSize(QuestionCheckSize).TextColor(t.AccentText)
		})
		return
	}
	box.BorderColor(t.Border)
}

// questionNoteRow is the skip's optional message, the note the reference
// has no room for and Artemis keeps.
func questionNoteRow(c *ui.Context, o QuestionCardOptions) {
	ui.TextInput(c, &o.Draft.Note).FillWidth().Shrink(0).
		Placeholder(msg(c, "sheet.noteSkip", nil)).
		Label(msg(c, "sheet.whyNot", nil)).
		FontSize(13 * textScale(c)).
		OnTextKey(func(k ui.TextKey) bool {
			if k.Key == ui.KeyEscape {
				if o.Focus != nil {
					*o.Focus = QuestionFocusCard
				}
				return true
			}
			return false
		})
}

// questionFooter carries the keyboard hint and the two actions: the skip
// and the answer that advances or submits.
func questionFooter(c *ui.Context, count, page int, prompts []clientcore.QuestionPrompt, o QuestionCardOptions) {
	t := c.Theme()
	footer := ui.Row(c).AlignItems(ui.Center).Gap(Space8).Padding(0, QuestionRowInsetY).Shrink(0)
	buttonHeight := pickDensity(o.Density, QuestionButtonMinHeight, ApprovalTouchRowMinHeight)
	footer.Children(func() {
		if o.Density != DensityComfortable {
			ui.Icon(c, icons.Info).FontSize(16).TextColor(t.TextMuted).Shrink(0)
			ui.Text(c, msg(c, "question.hint", nil)).FontSize(13 * textScale(c)).
				TextColor(t.TextMuted).Wrap().Grow(1)
		}
		ui.Spacer(c)
		dismiss := ui.Button(c, msg(c, "sheet.dismiss", nil)).Height(buttonHeight).MinHeight(buttonHeight)
		if o.Replying {
			dismiss.Disabled(true)
		}
		if dismiss.Clicked() {
			o.dismiss()
		}
		primary := ui.PrimaryButton(c, msg(c, footerActionKey(count, page), nil)).Height(buttonHeight).MinHeight(buttonHeight)
		if o.Replying {
			primary.Disabled(true)
		}
		if primary.Clicked() {
			o.advance(prompts)
		}
	})
}

// footerActionKey names the footer's primary action: the advance while
// prompts remain, the submit on the last one.
func footerActionKey(count, page int) string {
	if page < count-1 {
		return "sheet.continue"
	}
	return "sheet.submit"
}

// cursor reports the marked row from the shell's own state.
func (o QuestionCardOptions) cursor() int {
	if o.Cursor == nil {
		return 0
	}
	return *o.Cursor
}

// setCursor marks one row and, with a focus field bound, moves the real
// focus with it. Unmarking returns the focus to the card, as the
// reference's container keeps it between rows.
func (o QuestionCardOptions) setCursor(index int) {
	if o.Cursor != nil {
		*o.Cursor = index
	}
	if o.Focus != nil {
		if index > 0 {
			*o.Focus = index
		} else {
			*o.Focus = QuestionFocusCard
		}
	}
}

// moveCursor moves the mark one row, wrapping through the free-text row
// the way the reference's arrows do; from nothing, Down enters at the
// first row and Up at the last.
func (o QuestionCardOptions) moveCursor(count, delta int) {
	selectable := count + 1
	from := o.cursor()
	var to int
	if from == 0 {
		if delta > 0 {
			to = 1
		} else {
			to = selectable
		}
	} else {
		to = ((from-1+delta)%selectable+selectable)%selectable + 1
	}
	o.setCursor(to)
}

// pressKey activates the marked row with Space: a single choice picks it
// and advances, a multi-select toggles it.
func (o QuestionCardOptions) pressKey(prompts []clientcore.QuestionPrompt, count int) {
	if o.Replying || o.Draft == nil {
		return
	}
	if o.cursor() > 0 && o.cursor() <= count {
		index := o.cursor() - 1
		if prompt := prompts[o.Draft.page]; prompt.Multiple {
			o.toggle(o.Draft.page, index)
			return
		} else {
			o.choose(o.Draft.page, index)
			o.advance(prompts)
		}
	}
}

// enterKey activates the marked row with Enter: a single choice picks it
// and advances, a multi-select confirms the page as it stands.
func (o QuestionCardOptions) enterKey(prompts []clientcore.QuestionPrompt, count int) {
	if o.Replying || o.Draft == nil {
		return
	}
	if o.cursor() > 0 && o.cursor() <= count {
		index := o.cursor() - 1
		if prompt := prompts[o.Draft.page]; !prompt.Multiple {
			o.choose(o.Draft.page, index)
		}
	}
	o.advance(prompts)
}

// optionClicked is a row's click: a single choice picks it and advances,
// a multi-select toggles it.
func (o QuestionCardOptions) optionClicked(prompts []clientcore.QuestionPrompt, page, index int,
	prompt clientcore.QuestionPrompt) {
	if o.Replying {
		return
	}
	if prompt.Multiple {
		o.toggle(page, index)
		return
	}
	o.choose(page, index)
	o.advance(prompts)
}

// choose marks one single-select answer, replacing the page's choice.
func (o QuestionCardOptions) choose(page, index int) {
	if o.Draft == nil {
		return
	}
	o.Draft.chosen[page] = map[int]bool{index: true}
	o.setCursor(index + 1)
}

// toggle flips one multi-select answer.
func (o QuestionCardOptions) toggle(page, index int) {
	if o.Draft == nil {
		return
	}
	if o.Draft.chosen[page] == nil {
		o.Draft.chosen[page] = map[int]bool{}
	}
	o.Draft.chosen[page][index] = !o.Draft.chosen[page][index]
	o.setCursor(index + 1)
}

// clearChoices drops a page's selections, the way typing a custom answer
// does on a single-select prompt.
func (o QuestionCardOptions) clearChoices(page int) {
	if o.Draft == nil {
		return
	}
	o.Draft.chosen[page] = map[int]bool{}
}

// advance moves to the next prompt, or submits the whole ask on the last
// one. Empty answers are valid — the user may continue without choosing.
func (o QuestionCardOptions) advance(prompts []clientcore.QuestionPrompt) {
	if o.Replying || o.Draft == nil {
		return
	}
	if o.Draft.page < len(prompts)-1 {
		o.Draft.page++
		o.setCursor(0)
		return
	}
	if o.OnAnswer != nil {
		o.OnAnswer(QuestionAnswers(prompts, o.Draft))
	}
}

// back returns to the previous prompt.
func (o QuestionCardOptions) back(prompts []clientcore.QuestionPrompt) {
	if o.Replying || o.Draft == nil {
		return
	}
	if o.Draft.page > 0 {
		o.Draft.page--
		o.setCursor(0)
	}
}

// stepForward is the next control: the reference's auto-selected drafts
// commit a focused, unconfirmed single-select choice first.
func (o QuestionCardOptions) stepForward(prompts []clientcore.QuestionPrompt) {
	if o.Replying || o.Draft == nil {
		return
	}
	page := min(o.Draft.page, len(prompts)-1)
	prompt := prompts[page]
	if !prompt.Multiple && len(o.Draft.chosen[page]) == 0 &&
		o.cursor() > 0 && o.cursor() <= len(prompt.Options) {
		o.choose(page, o.cursor()-1)
	}
	o.advance(prompts)
}

// escape steps back a prompt, and dismisses the ask on the first one.
func (o QuestionCardOptions) escape(prompts []clientcore.QuestionPrompt) {
	if o.Replying {
		return
	}
	if o.Draft != nil && o.Draft.page > 0 {
		o.back(prompts)
		return
	}
	o.dismiss()
}

// dismiss sends the skip; the note rides the reply.
func (o QuestionCardOptions) dismiss() {
	if o.Replying || o.OnDismiss == nil {
		return
	}
	var note string
	if o.Draft != nil {
		note = strings.TrimSpace(o.Draft.Note)
	}
	o.OnDismiss(note)
}

// isTextNavigationKey reports whether a key moves through the text without
// editing it, so it cannot stand for typing a custom answer.
func isTextNavigationKey(key ui.Key) bool {
	switch key {
	case ui.KeyLeft, ui.KeyRight, ui.KeyUp, ui.KeyDown, ui.KeyHome, ui.KeyEnd:
		return true
	}
	return false
}

// QuestionAnswers assembles the reply's index-aligned answer arrays from
// the draft: a single-select answers with its choice when one stands, else
// with its free text; a multi-select appends the free text after its
// choices.
func QuestionAnswers(prompts []clientcore.QuestionPrompt, draft *QuestionDraft) [][]string {
	out := make([][]string, len(prompts))
	if draft == nil {
		return out
	}
	for i, prompt := range prompts {
		var values []string
		for j, option := range prompt.Options {
			if draft.chosen[i][j] {
				values = append(values, option.Label)
			}
		}
		var free string
		if i < len(draft.free) {
			free = strings.TrimSpace(draft.free[i])
		}
		switch {
		case !prompt.Multiple:
			if len(values) == 0 && free != "" {
				values = []string{free}
			}
		case free != "":
			values = append(values, free)
		}
		out[i] = values
	}
	return out
}
