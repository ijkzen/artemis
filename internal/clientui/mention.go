package clientui

import (
	"embed"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
)

// The prompt-mention tokens a prompt carries: a `$skill` the model activates
// through the skill tool, and the `/command` the server expanded. The token
// look is the reference ZCode's inline mention (mentionChip.ts,
// ConversationUserInputContent.tsx): colored medium text with a leading
// glyph, no background, border or radius.

const (
	// PromptGlyphSize is a token's glyph box, the reference's size-4 icon
	// and the composer mask's 1rem (mentionIconDom.ts:132-133).
	PromptGlyphSize float32 = 16
	// PromptIconGap is the room between a token's glyph and its label,
	// the reference's gap-1 (mentionChip.ts:9).
	PromptIconGap float32 = 4
	// PromptTokenMargin is the room a bubble token keeps to its
	// neighbors, the reference's mx-0.5 (ConversationUserInputContent.tsx:70).
	PromptTokenMargin float32 = 2
	// PromptTokenWeight is the token text's weight, the reference's
	// font-medium (mentionChip.ts:9).
	PromptTokenWeight = 500
)

// SkillTokenColor is a skill token's text color, the reference's
// --color-skill-node-foreground (styles.css:787 in .theme-zai-light,
// styles.css:953 in .theme-zai-dark).
func SkillTokenColor(dark bool) ui.Color {
	if dark {
		return ui.Hex("#bda5e6")
	}
	return ui.Hex("#7453b0")
}

// CommandTokenColor is a command token's text color, the reference's
// --color-command-node-foreground (styles.css:790 in .theme-zai-light,
// styles.css:956 in .theme-zai-dark).
func CommandTokenColor(dark bool) ui.Color {
	if dark {
		return ui.Hex("#b5c0cc")
	}
	return ui.Hex("#566270")
}

// PromptTokenKind names what a prompt segment is.
type PromptTokenKind uint8

const (
	// PromptTokenText is a plain text segment.
	PromptTokenText PromptTokenKind = iota
	// PromptSkillToken is a `$skill` the model activates through the
	// skill tool.
	PromptSkillToken
	// PromptCommandToken is the `/command` the server expanded the prompt
	// from.
	PromptCommandToken
)

// sigil returns the character a token's canonical text starts with.
func (k PromptTokenKind) sigil() string {
	if k == PromptSkillToken {
		return "$"
	}
	return "/"
}

// Tag builds the run mark a token's label carries, as the composer's
// document stores it and PromptTokenOfTag reads it back.
func (k PromptTokenKind) Tag(id string) string {
	if k == PromptSkillToken {
		return "skill:" + id
	}
	return "command:" + id
}

// PromptTokenOfTag reads the tag a token run carries; ok is false when the
// tag is not a mention token's.
func PromptTokenOfTag(tag string) (kind PromptTokenKind, id string, ok bool) {
	if id, ok := strings.CutPrefix(tag, "skill:"); ok && id != "" {
		return PromptSkillToken, id, true
	}
	if id, ok := strings.CutPrefix(tag, "command:"); ok && id != "" {
		return PromptCommandToken, id, true
	}
	return PromptTokenText, "", false
}

// PromptTokenColor is a token kind's text color in the appearance t.
func PromptTokenColor(kind PromptTokenKind, t *ui.Theme) ui.Color {
	if kind == PromptSkillToken {
		return SkillTokenColor(t.Dark)
	}
	return CommandTokenColor(t.Dark)
}

// The glyphs, ZCode's own Lucide icon nodes (mentionIconDom.ts:14-28,
// 97-105): paths in a 24×24 viewBox, stroked 1.5 units, round caps and
// joins, which is StrokePath's default. Lucide v0.525.0, ISC licensed.
var promptGlyphs = map[PromptTokenKind][]string{
	PromptSkillToken: {
		"m21.64 3.64-1.28-1.28a1.21 1.21 0 0 0-1.72 0L2.36 18.64a1.21 1.21 0 0 0 0 1.72l1.28 1.28a1.2 1.2 0 0 0 1.72 0L21.64 5.36a1.2 1.2 0 0 0 0-1.72",
		"m14 7 3 3",
		"M5 6v4",
		"M19 14v4",
		"M10 2v2",
		"M7 8H3",
		"M21 16h-4",
		"M11 3H9",
	},
	PromptCommandToken: {
		"M21 5v14a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2Z",
		"m9 15 6-6",
	},
}

var promptGlyphPaths = map[PromptTokenKind][]*ui.Path{}

func init() {
	for kind, data := range promptGlyphs {
		for _, d := range data {
			promptGlyphPaths[kind] = append(promptGlyphPaths[kind], ui.MustParsePath(d))
		}
	}
}

// promptGlyphs.png carries the same glyphs pre-rasterized at 2× in the
// four theme colors: the composer's attachment draw runs inside the text's
// own rasterization, where a nested path job paints nothing, so the draw
// blits a bitmap instead (the bubble's objects and this draw share it).
//
//go:embed icons/prompt/*.png
var promptGlyphPNG embed.FS

type promptGlyphKey struct {
	kind PromptTokenKind
	dark bool
}

var promptGlyphBitmaps = map[promptGlyphKey]*ui.Bitmap{}

// promptGlyphPaint serializes drawing the shared glyph bitmaps: MyGo's
// Painter.Image builds a bitmap's downsampled level lazily on first use, so
// two parallel testers painting the same glyph would race on the bitmap.
var promptGlyphPaint sync.Mutex

func init() {
	for kind := range promptGlyphs {
		for _, dark := range []bool{false, true} {
			data, err := promptGlyphPNG.ReadFile("icons/prompt/" + glyphFile(kind, dark))
			if err != nil {
				panic("clientui: prompt glyph bitmap: " + err.Error())
			}
			bitmap, err := ui.DecodeBitmap(data)
			if err != nil {
				panic("clientui: prompt glyph bitmap: " + err.Error())
			}
			promptGlyphBitmaps[promptGlyphKey{kind, dark}] = bitmap
		}
	}
}

// PaintPromptGlyph paints a token's glyph with its top left at x, y: the
// pre-rasterized bitmap in the appearance p paints in, at 16 DIP.
func PaintPromptGlyph(p *ui.Painter, x, y float32, kind PromptTokenKind, color ui.Color) {
	bitmap := promptGlyphBitmaps[promptGlyphKey{kind, p.Theme().Dark}]
	if bitmap == nil {
		return
	}
	promptGlyphPaint.Lock()
	defer promptGlyphPaint.Unlock()
	p.Image(bitmap, ui.Rect{X: x, Y: y, W: PromptGlyphSize, H: PromptGlyphSize}, ui.Contain)
}

// PromptPart is one segment of a prompt's text: a plain run, or a mention
// token the prompt names by label.
type PromptPart struct {
	Kind PromptTokenKind
	// Text is the segment's own text, or a token's label without its
	// sigil.
	Text string
}

// Token reports whether the part is a mention token.
func (p PromptPart) Token() bool { return p.Kind != PromptTokenText }

// ParsePromptMentions splits a prompt's text into its plain segments and
// the tokens the reference's parser finds in it (mentionMarkdown.ts:5-6,
// 184-223): a token starts the text or follows whitespace and ends before
// whitespace or the text's end, its ID made of letters, digits, dots,
// underscores and dashes. `$review` is a skill token wherever it stands;
// a slash token is the command only when commands says so, which the
// transcript reserves for the invocation the server recorded and a
// draft's restore for the text's leading word — a `/path` inside expanded
// text is never one.
func ParsePromptMentions(text string, commands bool) []PromptPart {
	var parts []PromptPart
	cursor := 0
	for cursor < len(text) {
		start, kind := nextToken(text, cursor, commands)
		if start < 0 {
			break
		}
		end := start + 1
		for end < len(text) && promptTokenRune(text[end]) {
			end++
		}
		if start > cursor {
			parts = append(parts, PromptPart{Kind: PromptTokenText, Text: text[cursor:start]})
		}
		parts = append(parts, PromptPart{Kind: kind, Text: text[start+1 : end]})
		cursor = end
	}
	if cursor < len(text) {
		parts = append(parts, PromptPart{Kind: PromptTokenText, Text: text[cursor:]})
	}
	return parts
}

// nextToken returns the byte offset of the next token's sigil from, or -1.
func nextToken(text string, from int, commands bool) (int, PromptTokenKind) {
	for i := from; i < len(text); i++ {
		switch c := text[i]; {
		case c == '$':
			if !tokenBounded(text, i) {
				continue
			}
			return i, PromptSkillToken
		case c == '/' && commands && i == 0:
			if !tokenBounded(text, i) {
				continue
			}
			return i, PromptCommandToken
		}
	}
	return -1, PromptTokenText
}

// tokenBounded reports whether the sigil at i opens a token: the first
// character after it is a token character, and the run stops at
// whitespace or the text's end, as the reference's look-ahead does.
func tokenBounded(text string, i int) bool {
	if i+1 >= len(text) || !promptTokenRune(text[i+1]) {
		return false
	}
	end := i + 1
	for end < len(text) && promptTokenRune(text[end]) {
		end++
	}
	return end == len(text) || promptIsSpace(text[end])
}

// promptTokenRune reports whether c may appear in a token's ID, the
// reference's [a-zA-Z0-9._-]+.
func promptTokenRune(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
		c == '.' || c == '_' || c == '-'
}

// promptIsSpace is the reference's whitespace class for token bounds.
func promptIsSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

// FormatSkillMentionLabel turns a skill slug into the bubble's readable
// title, the reference's formatSkillMentionDisplayLabel
// (mentionMarkdown.ts:167-181): `code-review` becomes `Code Review`; a
// phrase that already holds a space and no dash or underscore stands.
func FormatSkillMentionLabel(label string) string {
	t := strings.TrimSpace(label)
	if t == "" {
		return label
	}
	if strings.Contains(t, " ") && !strings.ContainsAny(t, "-_") {
		return t
	}
	words := strings.FieldsFunc(t, func(r rune) bool { return r == '-' || r == '_' })
	if len(words) == 0 {
		return label
	}
	var b strings.Builder
	for _, w := range words {
		if w == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		r, size := utf8.DecodeRuneInString(w)
		b.WriteRune(unicode.ToUpper(r))
		b.WriteString(strings.ToLower(w[size:]))
	}
	return b.String()
}

// NormalizeCommandMentionLabel is the reference's normalizeCommandMentionLabel
// (ConversationUserInputContent.tsx:63-65): trimmed, without its leading
// slashes, lowercased.
func NormalizeCommandMentionLabel(label string) string {
	return strings.ToLower(strings.TrimLeft(strings.TrimSpace(label), "/"))
}

// CapitalizeCommandLabel is the command variant's CSS capitalize: the first
// letter of each whitespace-separated word uppercases.
func CapitalizeCommandLabel(label string) string {
	words := strings.Fields(label)
	for i, w := range words {
		r, size := utf8.DecodeRuneInString(w)
		if size < len(w) {
			words[i] = string(unicode.ToUpper(r)) + w[size:]
		}
	}
	return strings.Join(words, " ")
}

// glyphFile names one glyph bitmap: the token's kind in one appearance.
func glyphFile(kind PromptTokenKind, dark bool) string {
	name := "square-slash"
	if kind == PromptSkillToken {
		name = "wand-sparkles"
	}
	if dark {
		name += "-dark"
	} else {
		name += "-light"
	}
	return name + ".png"
}
