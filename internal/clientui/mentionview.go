package clientui

import (
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/richtext"
)

// The bubble's token rendering: one RichText whose spans alternate plain
// text and mention tokens, each token a glyph object followed by its
// colored label, as the reference's ConversationUserInputContent renders
// a parsed prompt.

// bubbleIconBox is a bubble token's glyph object width: the token's
// leading mx-0.5 with the glyph inside it (ConversationUserInputContent.tsx:70).
const bubbleIconBox = PromptTokenMargin + PromptGlyphSize

// PromptBubbleGlyph is one object a bubble's RichText carries, with where
// its glyph paints inside the object's box.
type PromptBubbleGlyph struct {
	Kind   PromptTokenKind
	Color  ui.Color
	GlyphX float32
}

// PromptBubbleSpans builds the spans of a user prompt's text: the
// authoritative command badge first, then the `$skill` tokens the
// reference's parser finds. A prompt without any token returns no objects
// and renders as the plain text it always was.
func PromptBubbleSpans(t *ui.Theme, text, command string) ([]ui.Span, map[int]PromptBubbleGlyph) {
	parts := ParsePromptMentions(text, false)
	if command != "" {
		badge := PromptPart{Kind: PromptCommandToken, Text: NormalizeCommandMentionLabel(command)}
		if text != "" && !promptStartsSpaced(parts) {
			parts = append([]PromptPart{badge, {Kind: PromptTokenText, Text: " "}}, parts...)
		} else {
			parts = append([]PromptPart{badge}, parts...)
		}
	}
	token := false
	for _, part := range parts {
		token = token || part.Token()
	}
	if !token {
		return nil, nil
	}
	var spans []ui.Span
	objects := map[int]PromptBubbleGlyph{}
	at := 0
	for _, part := range parts {
		if !part.Token() {
			spans = append(spans, ui.Span{Text: part.Text})
			at += utf8.RuneCountInString(part.Text)
			continue
		}
		color := PromptTokenColor(part.Kind, t)
		spans = append(spans, ui.Span{
			Text:         string(richtext.ObjectReplacement),
			ObjectWidth:  bubbleIconBox,
			ObjectHeight: PromptGlyphSize,
		})
		objects[at] = PromptBubbleGlyph{Kind: part.Kind, Color: color, GlyphX: PromptTokenMargin}
		at++
		spans = append(spans, ui.Span{
			Text:   promptBubbleLabel(part),
			Weight: PromptTokenWeight,
			Color:  color,
			// The token's own margins: two at each side, plus the gap the
			// glyph's box leaves — the label starts two further in.
			PaddingX:     PromptTokenMargin,
			PaddingStart: PromptIconGap - PromptTokenMargin,
		})
		at += utf8.RuneCountInString(promptBubbleLabel(part))
	}
	return spans, objects
}

// promptStartsSpaced reports whether the text's first segment opens with
// whitespace, so the badge needs no space of its own.
func promptStartsSpaced(parts []PromptPart) bool {
	for _, part := range parts {
		if part.Token() {
			return false
		}
		if part.Text != "" {
			return promptIsSpace(part.Text[0])
		}
	}
	return false
}

// promptBubbleLabel is a token's display label: a skill slug title-cases,
// a command lowercases, drops its slash and capitalizes, as the
// reference's two label paths do (mentionMarkdown.ts:167-181,
// ConversationUserInputContent.tsx:63-65).
func promptBubbleLabel(part PromptPart) string {
	if part.Kind == PromptFileToken {
		return part.Text
	}
	if part.Kind == PromptSkillToken {
		return FormatSkillMentionLabel(part.Text)
	}
	return CapitalizeCommandLabel(NormalizeCommandMentionLabel(part.Text))
}
