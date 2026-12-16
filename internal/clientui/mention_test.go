package clientui_test

import (
	"encoding/json"
	"image"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/richtext"

	"github.com/ijkzen/artemis/internal/clientui"
)

// A token opens at the text's start or after whitespace and closes before
// whitespace or the text's end: `$review` and `/deploy` are tokens there,
// a `$rev.`, `($rev)` or `/$rev` is not, and a slash inside expanded text
// is never a command the transcript would badge.
func TestParsePromptMentionsRespectsTokenBounds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		text     string
		commands bool
		want     []string
	}{
		{"leading skill", "$review fix it", false, []string{"review"}},
		{"trailing skill", "fix it $review", false, []string{"review"}},
		{"mid skill", "run $review now", false, []string{"review"}},
		{"punctuated", "call $review, then", false, nil},
		{"parenthesised", "see ($review) here", false, nil},
		{"dotted id", "$my.skill_2-x ok", false, []string{"my.skill_2-x"}},
		{"bare sigil", "$ fix it", false, nil},
		{"slash in text", "read /usr/bin for me", false, nil},
		{"leading command", "/deploy now", true, []string{"deploy"}},
		{"mid command", "run /deploy now", true, nil},
		{"both", "$go-review /deploy", true, []string{"go-review"}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			parts := clientui.ParsePromptMentions(tt.text, tt.commands)
			var got []string
			for _, part := range parts {
				if part.Token() {
					got = append(got, part.Text)
				}
			}
			if strings.Join(got, "|") != strings.Join(tt.want, "|") {
				t.Fatalf("tokens = %v, want %v", got, tt.want)
			}
		})
	}
}

// The bubble reads a slug as a title, the way the reference formats skill
// labels, and reads a command ID lowercased with its first word capitalized.
func TestMentionLabelsTransformForDisplay(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want string }{
		{"code-review", "Code Review"},
		{"my_skill-name", "My Skill Name"},
		{"already spaced", "already spaced"},
		{"has space-and-dash", "Has space And Dash"},
		{"", ""},
	}
	for _, tt := range cases {
		if got := clientui.FormatSkillMentionLabel(tt.in); got != tt.want {
			t.Errorf("FormatSkillMentionLabel(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
	if got := clientui.NormalizeCommandMentionLabel("/Ops/Deploy"); got != "ops/deploy" {
		t.Errorf("command label = %q, want ops/deploy", got)
	}
	if got := clientui.CapitalizeCommandLabel("ops/deploy"); got != "Ops/deploy" {
		t.Errorf("capitalized command = %q, want Ops/deploy", got)
	}
}

// The document is the prompt's only truth: canonical text in, tokens out,
// canonical text back — the display never changes what the server admits.
func TestPromptDocumentRoundTripsItsCanonicalText(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"$code-review fix it",
		"/deploy now",
		"$go-review and $refactor together",
		"no tokens here",
		"$lead and plain /mid and $tail",
		"two lines\n$review second",
		"/ops/deploy with args",
	} {
		doc := clientui.PromptDocument(text)
		if got := clientui.CanonicalPrompt(doc); got != text {
			t.Fatalf("canonical(%q) = %q", text, got)
		}
	}
}

// A document that traveled through JSON keeps its tokens by structure and
// re-binds the draw closures the serialization could not carry.
func TestPromptDocumentRestoresItsTokensFromJSON(t *testing.T) {
	t.Parallel()
	doc := clientui.PromptDocument("$code-review fix it")
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var restored richtext.Text
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	spans := clientui.PromptSpans(restored)
	if len(spans) != 1 || spans[0].ID != "code-review" || spans[0].Kind != clientui.PromptSkillToken {
		t.Fatalf("spans after restore = %+v", spans)
	}
	restored = clientui.ReattachPromptTokens(restored)
	if clientui.CanonicalPrompt(restored) != "$code-review fix it" {
		t.Fatalf("canonical after reattach = %q", clientui.CanonicalPrompt(restored))
	}
	spans = clientui.PromptSpans(restored)
	attachment, ok := runAttachmentAt(restored, spans[0].Start)
	if !ok || attachment.Data != (clientui.PromptIconData{Kind: clientui.PromptSkillToken, ID: "code-review"}) {
		t.Fatalf("reattached data = %+v, ok %v", attachment, ok)
	}
	if attachment.Draw == nil {
		t.Fatal("reattached attachment carries no draw")
	}
}

// runAttachmentAt reads the attachment of the run at a rune offset.
func runAttachmentAt(t richtext.Text, at int) (*richtext.Attachment, bool) {
	for offset, run := range t.Runs(at, at+1) {
		_ = offset
		return run.Attributes.Attachment, run.Attributes.Attachment != nil
	}
	return nil, false
}

// A Backspace beside a token deletes the token and the space it inserted
// in one stroke, and a selection reaching into a token covers the whole
// of it.
func TestPromptDeletionRangeCoversWholeTokens(t *testing.T) {
	t.Parallel()
	doc := clientui.PromptDocument("$code-review fix it")
	// "$code-review fix it": glyph 1 rune, label 11 runes, space 1, args at 13.
	span := clientui.PromptSpans(doc)[0]
	if span.Start != 0 || span.End != 12 || span.EndWithSpace != 13 {
		t.Fatalf("span = %+v, want glyph+label+space bounds", span)
	}
	cases := []struct {
		name       string
		start, end int
		wantA, wz  int
	}{
		{"caret after the space", 13, 13, 0, 13},
		{"caret after the label", 12, 12, 0, 13},
		{"caret inside the label", 7, 7, 0, 13},
		{"caret before the token", 0, 0, 0, 0},
		{"selection into the token", 5, 20, 0, 20},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			a, z, ok := clientui.PromptDeletionRange(doc, tt.start, tt.end)
			if !ok && tt.wantA != tt.start {
				t.Fatalf("no expansion, want [%d,%d)", tt.wantA, tt.wz)
			}
			if ok && (a != tt.wantA || z != tt.wz) {
				t.Fatalf("range = [%d,%d), want [%d,%d)", a, z, tt.wantA, tt.wz)
			}
		})
	}
	// A plain prompt expands nothing.
	if _, _, ok := clientui.PromptDeletionRange(richtext.NewText("plain"), 3, 3); ok {
		t.Fatal("a plain prompt expanded a deletion")
	}
}

// The bubble's spans carry the badge look: a glyph object, then a colored
// medium label, with the command badge ahead of the text and a skill slug
// title-cased.
func TestPromptBubbleSpansBuildTokenRuns(t *testing.T) {
	t.Parallel()
	dark := ui.Theme{Dark: true}
	spans, glyphs := clientui.PromptBubbleSpans(&dark, "$code-review fix it", "")
	if len(glyphs) != 1 {
		t.Fatalf("glyphs = %d, want one", len(glyphs))
	}
	glyph, ok := glyphs[0]
	if !ok || glyph.Kind != clientui.PromptSkillToken {
		t.Fatalf("glyph at 0 = %+v ok %v", glyph, ok)
	}
	if glyph.Color != clientui.SkillTokenColor(true) {
		t.Errorf("skill color = %v, want the dark token color", glyph.Color)
	}
	var label ui.Span
	found := false
	for _, span := range spans {
		if span.Weight == clientui.PromptTokenWeight && span.Text == "Code Review" {
			label, found = span, true
		}
	}
	if !found {
		t.Fatalf("spans = %+v, want a Code Review label", spans)
	}
	if label.Color != clientui.SkillTokenColor(true) {
		t.Errorf("label color = %v, want the token color", label.Color)
	}
	if label.PaddingX != clientui.PromptTokenMargin || label.PaddingStart != clientui.PromptIconGap-clientui.PromptTokenMargin {
		t.Errorf("label padding = %v/%v, want the token margin and the gap's remainder", label.PaddingX, label.PaddingStart)
	}

	// The command badge opens the text with a space of its own.
	spans, glyphs = clientui.PromptBubbleSpans(&dark, "check the build", "review")
	if len(glyphs) != 1 || glyphs[0].Kind != clientui.PromptCommandToken {
		t.Fatalf("command badge glyphs = %+v", glyphs)
	}
	if spans[0].Text != string(rune(richtext.ObjectReplacement)) {
		t.Fatalf("first span = %+v, want the glyph object", spans[0])
	}
	if spans[1].Text != "Review" {
		t.Fatalf("badge label = %q, want Review", spans[1].Text)
	}
	if spans[2].Text != " " {
		t.Fatalf("badge separator = %q, want a space", spans[2].Text)
	}

	// A plain prompt renders as it always did.
	if spans, glyphs := clientui.PromptBubbleSpans(&dark, "plain words", ""); glyphs != nil || spans != nil {
		t.Fatalf("plain prompt = %d spans, %d glyphs, want none", len(spans), len(glyphs))
	}
}

// promptInk scans a rendered frame for a pixel near a color.
func promptInk(img *image.RGBA, r image.Rectangle, want ui.Color, slack uint8) bool {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			c := img.RGBAAt(x, y)
			if abs8(int(c.R)-int(want.R)) <= int(slack) && abs8(int(c.G)-int(want.G)) <= int(slack) &&
				abs8(int(c.B)-int(want.B)) <= int(slack) {
				return true
			}
		}
	}
	return false
}

// near reports whether two color channels are within slack.
func near(a, b uint8, slack int) bool {
	d := int(a) - int(b)
	return d >= -slack && d <= slack
}

func abs8(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func rectFrom(ui ui.Rect) image.Rectangle {
	return image.Rect(int(ui.X), int(ui.Y), int(ui.X+ui.W), int(ui.Y+ui.H))
}

// TestPromptBubbleTokensPaintTheBadgeLook renders a token prompt and proves
// the painted numbers: the label's ink is the skill token color, the glyph's
// ink stands left of it in the same color, and the plain text beside the
// token keeps the ordinary text color.
func TestPromptBubbleTokensPaintTheBadgeLook(t *testing.T) {
	t.Parallel()
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(clientui.ThemeFor(false))
		spans, glyphs := clientui.PromptBubbleSpans(c.Theme(), "$code-review fix it", "")
		if len(glyphs) == 0 {
			t.Fatal("no tokens to render")
		}
		ui.RichText(c, spans...).FontSize(14).LineHeight(1.5).TextColor(c.Theme().Text).
			DrawObjects(func(p *ui.Painter, at int, r ui.Rect) {
				glyph, ok := glyphs[at]
				if !ok {
					return
				}
				clientui.PaintPromptGlyph(p, r.X+glyph.GlyphX, r.Y, glyph.Kind, glyph.Color)
			}).
			Label("prompt")
	}, 320, 80)
	tt.Frame()
	box, ok := tt.Access("prompt")
	if !ok || box.Bounds.W == 0 {
		t.Fatalf("the prompt rendered nowhere: %v", ok)
	}
	uiBox := box.Bounds
	img := tt.Image()
	skill := clientui.SkillTokenColor(false)
	text := clientui.ThemeFor(false).Text
	// The glyph and its label share the token color; the rest of the text
	// does not.
	if !promptInk(img, rectFrom(uiBox), skill, 30) {
		t.Error("no skill-colored ink in the token prompt")
	}
	glyphArea := rectFrom(ui.Rect{X: uiBox.X, Y: uiBox.Y, W: bubbleGlyphX + clientui.PromptGlyphSize + 4, H: uiBox.H})
	if !promptInk(img, glyphArea, skill, 30) {
		t.Error("no glyph ink left of the label")
	}
	// The token's leading margin is the reference's mx-0.5: the glyph's
	// ink starts two DIPs into the element, within the glyph's own
	// insetting.
	leftmost := -1
	for x := int(uiBox.X); x < int(uiBox.X+uiBox.W); x++ {
		for y := int(uiBox.Y); y < int(uiBox.Y+uiBox.H); y++ {
			c := img.RGBAAt(x, y)
			if near(c.R, skill.R, 30) && near(c.G, skill.G, 30) && near(c.B, skill.B, 30) {
				leftmost = x
			}
			if leftmost >= 0 {
				break
			}
		}
		if leftmost >= 0 {
			break
		}
	}
	if d := leftmost - int(uiBox.X); d < 1 || d > 6 {
		t.Errorf("leftmost token ink is %d DIP into the element, want the 2 DIP margin", d)
	}
	if !promptInk(img, rectFrom(uiBox), text, 30) {
		t.Error("the plain words lost the text color")
	}
}

// bubbleGlyphX is where a bubble glyph paints inside its object box.
const bubbleGlyphX = clientui.PromptTokenMargin
