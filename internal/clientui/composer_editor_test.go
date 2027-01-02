package clientui_test

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/richtext"

	"github.com/ijkzen/artemis/internal/clientui"
)

func composerEditorAccess(t *testing.T, tt *ui.Tester) ui.AccessInfo {
	t.Helper()
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleTextField {
			return info
		}
	}
	t.Fatalf("prompt editor missing: %q", tt.Texts())
	return ui.AccessInfo{}
}

// TestComposerEditorBaseSizesToContentOnTheFirstFrame protects the ZCode
// ContentEditable geometry contract (min-h-10 max-h-40) on the shared prompt
// editor: an explicit-newline draft opens at its grown height on the very
// first rendered frame, never flashing a 40 DIP box and correcting later.
func TestComposerEditorBaseSizesToContentOnTheFirstFrame(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		text string
		want float32
	}{
		{"empty", "", 40},
		{"one line", "alpha", 40},
		{"two lines fill the 40 minimum", "alpha\nbeta", 40},
		{"three lines grow past 40", "alpha\nbeta\ngamma", 60},
		{"five lines", "1\n2\n3\n4\n5", 100},
		{"eight lines reach max-h-40", "1\n2\n3\n4\n5\n6\n7\n8", 160},
		{"twelve lines cap at 160", "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n12", 160},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc := richtext.NewDocument(richtext.NewText(tc.text))
			var focus ui.Handle
			tt := ui.NewTester(func(c *ui.Context) {
				clientui.ComposerEditorBase(c, doc, richtext.EditorOptions{Placeholder: "Ask"}, &focus)
			}, 600, 400)
			if got := composerEditorAccess(t, tt).Bounds.H; got != tc.want {
				t.Fatalf("first-frame editor height = %.1f, want %.1f", got, tc.want)
			}
		})
	}
}

// TestComposerEditorLinePitchStays20WithTokensAndWraps protects the 20 DIP
// line box (leading-5) in rendered caret geometry, proves a 16 DIP mention
// glyph attachment never inflates a line, and proves DrawOver re-settles the
// editor height after a window-width change without a text edit.
func TestComposerEditorLinePitchStays20WithTokensAndWraps(t *testing.T) {
	t.Parallel()
	var runs []richtext.Run
	runs = append(runs, clientui.PromptTokenRuns(clientui.PromptSkillToken, "go-review")...)
	runs = append(runs, richtext.Run{Text: " alpha"})
	doc := richtext.NewDocument(richtext.TextOf(
		richtext.Paragraph{Runs: runs},
		richtext.Paragraph{Runs: []richtext.Run{{Text: "second paragraph"}}},
	))
	var focus ui.Handle
	tt := ui.NewTester(func(c *ui.Context) {
		clientui.ComposerEditorBase(c, doc, richtext.EditorOptions{}, &focus)
	}, 360, 400)
	focus.Focus()
	tt.Frame()

	doc.SetSelection(0, 0)
	tt.Frame()
	c0, ok := tt.TextCaret()
	if !ok {
		t.Fatal("no caret at paragraph 0")
	}
	p1Start := len([]rune(string(richtext.ObjectReplacement)+"go-review alpha")) + 1
	doc.SetSelection(p1Start, p1Start)
	tt.Frame()
	c1, ok := tt.TextCaret()
	if !ok {
		t.Fatal("no caret at paragraph 1")
	}
	if c0.H != 20 || c1.H != 20 {
		t.Errorf("caret heights = %.1f, %.1f, want 20 each", c0.H, c1.H)
	}
	if dy := c1.Y - c0.Y; dy != 20 {
		t.Errorf("rendered paragraph pitch = %.1f DIP, want 20", dy)
	}

	// Width-driven soft wrap: the editor re-measures after SetSize and
	// converges to the laid-out height at the new width without text edits.
	wrapDoc := richtext.NewDocument(richtext.NewText(strings.Repeat("alpha beta gamma delta ", 30)))
	focus2 := ui.Handle{}
	tt2 := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).FillWidth().Children(func() {
			clientui.ComposerEditorBase(c, wrapDoc, richtext.EditorOptions{}, &focus2)
		})
	}, 300, 600)
	tt2.Frame()
	tt2.Frame()
	narrowH := composerEditorAccess(t, tt2).Bounds.H
	narrowContent, _ := wrapDoc.ContentHeight()
	wantNarrow := min(max(narrowContent, 40), 160)
	if narrowH != wantNarrow || narrowH <= 40 {
		t.Fatalf("narrow wrapped editor height = %.1f (content %.1f), want %.1f", narrowH, narrowContent, wantNarrow)
	}
	tt2.SetSize(1400, 600)
	tt2.Frame()
	tt2.Frame()
	tt2.Frame()
	wideH := composerEditorAccess(t, tt2).Bounds.H
	wideContent, _ := wrapDoc.ContentHeight()
	wantWide := min(max(wideContent, 40), 160)
	if wideH != wantWide {
		t.Fatalf("resized editor height = %.1f, want %.1f (content %.1f at the new width)", wideH, wantWide, wideContent)
	}
	if wideH >= narrowH {
		t.Fatalf("widening did not shrink wrapped text: narrow %.1f, wide %.1f", narrowH, wideH)
	}
}
