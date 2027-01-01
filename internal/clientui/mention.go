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
	// PromptFileToken is an `@` file mention carrying a target path (a
	// markdown `[label](path)` link in the canonical prompt).
	PromptFileToken
)

// sigil returns the character a token's canonical text starts with.
func (k PromptTokenKind) sigil() string {
	if k == PromptSkillToken {
		return "$"
	}
	if k == PromptFileToken {
		return ""
	}
	return "/"
}

// Tag builds the run mark a token's label carries, as the composer's
// document stores it and PromptTokenOfTag reads it back.
func (k PromptTokenKind) Tag(id string) string {
	if k == PromptSkillToken {
		return "skill:" + id
	}
	if k == PromptFileToken {
		return "file:" + id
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
	if id, ok := strings.CutPrefix(tag, "file:"); ok && id != "" {
		return PromptFileToken, id, true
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
	PromptFileToken: {
		"M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7Z",
		"M14 2v4a2 2 0 0 0 2 2h4",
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
	// Text is the segment's own text, a token's label without its sigil, or
	// for PromptFileToken the file's display label (base name).
	Text string
	// Target is the file mention's destination path (relative to the
	// session cwd for cwd-root files, absolute for other project roots).
	Target string
}

// Token reports whether the part is a mention token.
func (p PromptPart) Token() bool { return p.Kind != PromptTokenText }

// ParsePromptMentions splits a prompt's text into its plain segments and
// mention tokens: bounded `$skill` tokens (including namespaced `root/name`
// IDs), a leading `/command` when commands is true (including `root/name`
// IDs), and local markdown file links `[label](path)` (never http/https URLs).
func ParsePromptMentions(text string, commands bool) []PromptPart {
	var parts []PromptPart
	cursor := 0
	appendText := func(s string) {
		if s != "" {
			parts = append(parts, PromptPart{Kind: PromptTokenText, Text: s})
		}
	}
	for i := 0; i < len(text); {
		switch {
		case text[i] == '$' && tokenBoundedRun(text, i, promptSkillTokenRune):
			end := tokenRunEnd(text, i+1, promptSkillTokenRune)
			appendText(text[cursor:i])
			parts = append(parts, PromptPart{Kind: PromptSkillToken, Text: text[i+1 : end]})
			cursor, i = end, end
		case text[i] == '/' && commands && i == 0 && tokenBoundedRun(text, i, promptCommandTokenRune):
			end := tokenRunEnd(text, i+1, promptCommandTokenRune)
			appendText(text[cursor:i])
			parts = append(parts, PromptPart{Kind: PromptCommandToken, Text: text[i+1 : end]})
			cursor, i = end, end
		case text[i] == '[' && (i == 0 || promptIsSpace(text[i-1])):
			label, dest, end, ok := parseFileMentionLink(text, i)
			if !ok {
				i++
				continue
			}
			appendText(text[cursor:i])
			parts = append(parts, PromptPart{Kind: PromptFileToken, Text: label, Target: dest})
			cursor, i = end, end
		default:
			i++
		}
	}
	appendText(text[cursor:])
	return parts
}

// BuildFileMentionMarkdown renders one file mention token as the canonical
// `[label](path)` markdown (mentionMarkdown.ts:61-68). Relative destinations
// that are not `./` or `../` get a `./` prefix so markdown renderers do not
// mistake a folder name for a URL scheme.
func BuildFileMentionMarkdown(label, target string) string {
	dest := normalizeMentionDestination(strings.TrimSpace(target))
	labelEsc := strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`).Replace(label)
	destEsc := strings.NewReplacer(`\`, `\\`, `>`, `\>`).Replace(dest)
	return "[" + labelEsc + "](" + destEsc + ")"
}

func normalizeMentionDestination(dest string) string {
	if strings.HasSuffix(dest, "/") && len(dest) > 1 {
		dest = strings.TrimRight(dest, "/") + "/"
	}
	if dest == "" || strings.HasPrefix(dest, "/") || strings.HasPrefix(dest, "./") ||
		strings.HasPrefix(dest, "../") || strings.HasPrefix(dest, "#") || mentionHasScheme(dest) {
		return dest
	}
	return "./" + dest
}

func mentionHasScheme(dest string) bool {
	if len(dest) < 2 || !isMentionAlphaByte(dest[0]) {
		return false
	}
	for i := 1; i < len(dest); i++ {
		c := dest[i]
		if c == ':' {
			return i > 0
		}
		if !isMentionSchemeByte(c) {
			return false
		}
	}
	return false
}

func isMentionAlphaByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func isMentionSchemeByte(c byte) bool {
	return isMentionAlphaByte(c) || c >= '0' && c <= '9' || c == '+' || c == '.' || c == '-'
}

// parseFileMentionLink parses `[label](dest)` starting at text[start] == '['.
// Only local file destinations (no :// URL scheme, no mailto:) match.
func parseFileMentionLink(text string, start int) (string, string, int, bool) {
	j := start + 1
	for j < len(text) {
		if text[j] == '\\' && j+1 < len(text) {
			j += 2
			continue
		}
		if text[j] == '\n' || text[j] == '\r' {
			return "", "", 0, false
		}
		if text[j] == ']' {
			break
		}
		j++
	}
	if j <= start+1 || j+1 >= len(text) || text[j] != ']' || text[j+1] != '(' {
		return "", "", 0, false
	}
	rawLabel := text[start+1 : j]
	openParen := j + 2
	k := openParen
	for k < len(text) {
		if text[k] == '\\' && k+1 < len(text) {
			k += 2
			continue
		}
		if text[k] == '\n' || text[k] == '\r' {
			return "", "", 0, false
		}
		if text[k] == ')' {
			break
		}
		k++
	}
	if k >= len(text) || text[k] != ')' {
		return "", "", 0, false
	}
	rawDest := text[openParen:k]
	if rawDest == "" {
		return "", "", 0, false
	}
	lowerDest := strings.ToLower(rawDest)
	if strings.Contains(lowerDest, "://") || strings.HasPrefix(lowerDest, "mailto:") {
		return "", "", 0, false
	}
	label := unescapeMentionText(rawLabel)
	dest := unescapeMentionText(rawDest)
	return label, dest, k + 1, true
}

func unescapeMentionText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			b.WriteByte(s[i+1])
			i++
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// promptTokenRune reports whether c may appear in a token's ID: letters,
// digits, dots, underscores, and dashes.
func promptTokenRune(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
		c == '.' || c == '_' || c == '-'
}

func promptIsSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

func tokenRunEnd(text string, from int, runeOK func(byte) bool) int {
	end := from
	for end < len(text) && runeOK(text[end]) {
		end++
	}
	return end
}

func tokenBoundedRun(text string, i int, runeOK func(byte) bool) bool {
	if i+1 >= len(text) || !promptTokenRune(text[i+1]) {
		return false
	}
	end := tokenRunEnd(text, i+1, runeOK)
	return end == len(text) || promptIsSpace(text[end])
}

func promptSkillTokenRune(c byte) bool {
	return promptTokenRune(c) || c == '/'
}

func promptCommandTokenRune(c byte) bool {
	return promptTokenRune(c) || c == '/'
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
	if strings.Contains(t, "/") {
		return t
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
	var name string
	switch kind {
	case PromptSkillToken:
		name = "wand-sparkles"
	case PromptFileToken:
		name = "file"
	default:
		name = "square-slash"
	}
	if dark {
		name += "-dark"
	} else {
		name += "-light"
	}
	return name + ".png"
}
