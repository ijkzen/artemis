package ui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/richtext"

	"github.com/ijkzen/artemis/internal/clientui"
)

// TestComposerEditorGrowsWithMultilineText protects the ZCode prompt
// ContentEditable contract on the desktop shell (CMP-04a): the editor is
// 40 DIP for one or two 20-DIP lines, grows by 20 per line from line 3 up to
// the 160 DIP cap, scrolls internally past eight lines, shrinks back when
// lines are deleted, and keeps the 12 DIP gap above the action row.
func TestComposerEditorGrowsWithMultilineText(t *testing.T) {
	t.Parallel()
	h := newComposerHarness()
	tt := h.tester(t)
	h.c.input.Focus()
	tt.Frame()

	cases := []struct {
		lines int
		wantH float32
	}{
		{1, 40},
		{2, 40},
		{3, 60},
		{5, 100},
		{8, 160},
		{12, 160},
	}
	for _, tc := range cases {
		rows := make([]string, tc.lines)
		for i := range rows {
			rows[i] = fmt.Sprintf("line %d of the prompt", i+1)
		}
		h.c.doc.SetText(richtext.NewText(strings.Join(rows, "\n")))
		h.c.doc.SetSelection(0, 0)
		tt.Frame()
		tt.Frame()

		ed := composerEditor(t, tt).Bounds
		if ed.H != tc.wantH {
			t.Errorf("%d lines: editor height = %.1f, want %.1f", tc.lines, ed.H, tc.wantH)
		}
		// Action row stays 12 DIP below the grown editor (ZCode well gap-3).
		if btn, ok := tt.Find("Add attachment"); ok {
			if gap := btn.Y - (ed.Y + ed.H); gap < 11.5 || gap > 12.5 {
				t.Errorf("%d lines: action row gap = %.1f, want 12", tc.lines, gap)
			}
		} else {
			t.Fatalf("Add attachment button missing")
		}
	}

	// Deleting lines shrinks the well back to the resting 40 DIP box.
	h.c.doc.SetText(richtext.NewText("just one"))
	tt.Frame()
	tt.Frame()
	if got := composerEditor(t, tt).Bounds.H; got != 40 {
		t.Errorf("shrunk editor height = %.1f, want 40", got)
	}
}

// TestComposerShiftEnterNewlineGrowsAndMeasures20DIPLines protects both the
// keyboard path into multi-line drafts (Shift+Enter stays a newline, Enter
// sends) and the painted 20 DIP caret line height at the ZCode leading-5
// step rather than the old 21 DIP step.
func TestComposerShiftEnterNewlineGrowsAndMeasures20DIPLines(t *testing.T) {
	t.Parallel()
	h := newComposerHarness()
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.Frame()
	tt.Type("first")
	tt.Key(ui.Shift, ui.KeyEnter)
	tt.Type("second")
	tt.Key(ui.Shift, ui.KeyEnter)
	tt.Type("third")
	tt.Frame()
	tt.Frame()

	if got := composerEditor(t, tt).Bounds.H; got != 60 {
		t.Errorf("three typed lines editor height = %.1f, want 60", got)
	}
	if got := h.c.prompt(); got != "first\nsecond\nthird" {
		t.Errorf("draft text = %q, want three newline-joined lines", got)
	}

	// Move the caret to the start and to the start of line 2; their painted
	// caret rectangles measure the on-screen line box height and pitch.
	doc := h.c.doc
	doc.SetSelection(0, 0)
	tt.Frame()
	c0, ok := tt.TextCaret()
	if !ok {
		t.Fatal("no caret at document start")
	}
	line2Start := len([]rune("first")) + 1
	doc.SetSelection(line2Start, line2Start)
	tt.Frame()
	c1, ok := tt.TextCaret()
	if !ok {
		t.Fatal("no caret at line 2")
	}
	if c0.H != 20 || c1.H != 20 {
		t.Errorf("caret heights = %.1f, %.1f, want 20", c0.H, c1.H)
	}
	if dy := c1.Y - c0.Y; dy != 20 {
		t.Errorf("line 1 to line 2 caret distance = %.1f, want 20", dy)
	}
}

// TestComposerEditorWithMentionTokensKeepsLinePitch protects multi-line
// prompts containing inline mention tokens: their 16 DIP glyph attachments
// do not push a line box above ZCode's 20 DIP leading-5.
func TestComposerEditorWithMentionTokensKeepsLinePitch(t *testing.T) {
	t.Parallel()
	h := newComposerHarness()
	h.c.doc.SetText(richtext.TextOf(
		richtext.Paragraph{Runs: append(clientui.PromptTokenRuns(clientui.PromptSkillToken, "go-review"), richtext.Run{Text: " alpha"})},
		richtext.Paragraph{Runs: []richtext.Run{{Text: "plain tail"}}},
	))
	tt := h.tester(t)
	h.c.input.Focus()
	tt.Frame()
	if got := composerEditor(t, tt).Bounds.H; got != 40 {
		t.Errorf("two token lines height = %.1f, want 40", got)
	}
	boxes := h.c.doc.VisibleParagraphs()
	if len(boxes) != 2 || boxes[0].Height != 20 || boxes[1].Top-boxes[0].Top != 20 {
		t.Errorf("token paragraph boxes = %+v, want two 20-high paragraphs 20 apart", boxes)
	}
}
