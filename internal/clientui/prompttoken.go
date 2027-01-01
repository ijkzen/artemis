package clientui

import (
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/richtext"
)

// The prompt document the composer edits: a token is its glyph attachment
// followed by the tagged label run, so the display — a colored mention the
// reference draws with an icon and no sigil — is not the text. Every path
// that reads the draft as a prompt goes through CanonicalPrompt, the
// reference's own split of display label and canonical markdown
// (LexicalChatInput.tsx, mentionMarkdown.ts).

// PromptIconData marks a glyph attachment as a mention token's. It is
// memory-only: a document that traveled through JSON is re-bound from its
// label's tag by ReattachPromptTokens.
type PromptIconData struct {
	Kind PromptTokenKind
	ID   string
}

// PromptTokenRuns returns the runs a token's display occupies: its glyph
// attachment and its tagged label. The trailing space is not here: a
// restored prompt's own text carries the space that followed the token,
// and only the panel's completion appends one, as the reference's
// insertion does (SlashCommandPlugin.tsx:320-323). The label's text is
// the token's ID as the user chose it, without a sigil — the glyph
// stands where the sigil was.
func PromptTokenRuns(kind PromptTokenKind, id string) []richtext.Run {
	icon := &richtext.Attachment{
		Width:  PromptGlyphSize + PromptIconGap,
		Height: PromptGlyphSize,
		// Name stands for the attachment in plain text, so a selection
		// that includes it copies the token's canonical form.
		Name: kind.sigil() + id,
		Data: PromptIconData{Kind: kind, ID: id},
		Draw: func(p *ui.Painter, r ui.Rect) {
			PaintPromptGlyph(p, r.X, r.Y, kind, PromptTokenColor(kind, p.Theme()))
		},
	}
	return []richtext.Run{
		{Text: string(richtext.ObjectReplacement), Attributes: richtext.Attributes{Attachment: icon}},
		{Text: id, Attributes: richtext.Attributes{Tag: kind.Tag(id)}},
	}
}

// PromptTokenDoc is the text the panel's completion inserts in place of
// the trigger word: the token and the space its arguments follow.
func PromptTokenDoc(kind PromptTokenKind, id string) richtext.Text {
	runs := append(PromptTokenRuns(kind, id), richtext.Run{Text: " "})
	return richtext.TextOf(richtext.Paragraph{Runs: runs})
}

// PromptTokenRunes is how many runes PromptTokenDoc holds.
func PromptTokenRunes(kind PromptTokenKind, id string) int {
	return 1 + utf8.RuneCountInString(id) + 1
}

// PromptFileTokenRuns builds the display runs for an `@file` mention: a file
// glyph attachment followed by the base-name label tagged with its target
// path (`file:<target>`).
func PromptFileTokenRuns(label, target string) []richtext.Run {
	if label == "" {
		label = target
	}
	icon := &richtext.Attachment{
		Width:  PromptGlyphSize + PromptIconGap,
		Height: PromptGlyphSize,
		Name:   BuildFileMentionMarkdown(label, target),
		Data:   PromptIconData{Kind: PromptFileToken, ID: target},
		Draw: func(p *ui.Painter, r ui.Rect) {
			PaintPromptGlyph(p, r.X, r.Y, PromptFileToken, PromptTokenColor(PromptFileToken, p.Theme()))
		},
	}
	return []richtext.Run{
		{Text: string(richtext.ObjectReplacement), Attributes: richtext.Attributes{Attachment: icon}},
		{Text: label, Attributes: richtext.Attributes{Tag: PromptFileToken.Tag(target)}},
	}
}

// PromptFileTokenDoc is the text an `@file` picker inserts at the trigger word.
func PromptFileTokenDoc(label, target string) richtext.Text {
	runs := append(PromptFileTokenRuns(label, target), richtext.Run{Text: " "})
	return richtext.TextOf(richtext.Paragraph{Runs: runs})
}

// PromptFileTokenRunes is how many runes PromptFileTokenDoc holds.
func PromptFileTokenRunes(label string) int {
	return 1 + utf8.RuneCountInString(label) + 1
}

// PromptDocument turns a canonical prompt into the composer's text: the
// leading `/command` and every bounded `$skill` become token runs, as the
// reference's prefill helpers build (LexicalChatInput.tsx:349-411).
func PromptDocument(text string) richtext.Text {
	parts := ParsePromptMentions(text, true)
	token := false
	for _, part := range parts {
		token = token || part.Token()
	}
	if !token {
		return richtext.NewText(text)
	}
	var runs []richtext.Run
	for _, part := range parts {
		if part.Kind == PromptFileToken {
			runs = append(runs, PromptFileTokenRuns(part.Text, part.Target)...)
			continue
		}
		if part.Token() {
			runs = append(runs, PromptTokenRuns(part.Kind, part.Text)...)
			continue
		}
		runs = append(runs, richtext.Run{Text: part.Text})
	}
	return richtext.TextOf(richtext.Paragraph{Runs: runs})
}

// CanonicalPrompt renders the document as the prompt the server admits:
// a glyph attachment stands for nothing and its tagged label takes the
// sigil back, so the draft the client stores, sends, recalls and edits is
// the string the user's words name.
func CanonicalPrompt(t richtext.Text) string {
	var b strings.Builder
	for start, paragraph := range t.Paragraphs() {
		if start > 0 {
			b.WriteByte('\n')
		}
		for _, run := range paragraph.Runs {
			if run.Attributes.Attachment != nil {
				continue
			}
			if kind, tokenID, ok := PromptTokenOfTag(run.Attributes.Tag); ok {
				if kind == PromptFileToken {
					b.WriteString(BuildFileMentionMarkdown(run.Text, tokenID))
					continue
				}
				b.WriteString(kind.sigil())
			}
			b.WriteString(run.Text)
		}
	}
	return b.String()
}

// PromptSpan is one token in a document: its glyph character through its
// label's last character, and the trailing space a deletion takes too.
type PromptSpan struct {
	Kind PromptTokenKind
	ID   string
	// Start is the glyph's rune offset; End is one past the label's last
	// rune; EndWithSpace counts the trailing space when the run after the
	// label starts with one.
	Start, End, EndWithSpace int
}

// PromptSpans returns every token's span in the text: a glyph attachment
// whose tagged label follows. A label that lost its tag to an edit is no
// token; its attachment is an orphan the canonical form drops. The match
// is by structure alone, so a document read back from JSON finds its
// tokens before ReattachPromptTokens re-binds them.
func PromptSpans(t richtext.Text) []PromptSpan {
	var out []PromptSpan
	pendingAt := -1
	for offset, run := range t.Runs(0, t.Len()) {
		switch {
		case run.Attributes.Attachment != nil:
			pendingAt = offset
		case pendingAt >= 0:
			icon := pendingAt
			pendingAt = -1
			if kind, id, ok := PromptTokenOfTag(run.Attributes.Tag); ok && run.Text != "" {
				end := offset + utf8.RuneCountInString(run.Text)
				endWithSpace := end
				if next, ok := runAt(t, end); ok && strings.HasPrefix(next.Text, " ") {
					endWithSpace++
				}
				out = append(out, PromptSpan{
					Kind: kind, ID: id, Start: icon, End: end, EndWithSpace: endWithSpace,
				})
			}
		}
	}
	return out
}

// runAt reads one run at the rune offset at.
func runAt(t richtext.Text, at int) (richtext.Run, bool) {
	for _, run := range t.Runs(at, at+1) {
		return run, true
	}
	return richtext.Run{}, false
}

// ReattachPromptTokens rebuilds the glyph attachments a document carries
// after JSON travel: their geometry and names serialize, their draw
// closures and marks do not.
func ReattachPromptTokens(t richtext.Text) richtext.Text {
	for _, span := range PromptSpans(t) {
		t = t.Format(span.Start, span.Start+1, func(a *richtext.Attributes) {
			if a.Attachment == nil {
				return
			}
			kind, id := span.Kind, span.ID
			a.Attachment.Data = PromptIconData{Kind: kind, ID: id}
			a.Attachment.Draw = func(p *ui.Painter, r ui.Rect) {
				PaintPromptGlyph(p, r.X, r.Y, kind, PromptTokenColor(kind, p.Theme()))
			}
		})
	}
	return t
}

// PromptDeletionRange widens the range a Backspace is about to delete to
// the whole of every token it touches, trailing spaces included, as the
// reference deletes a mention token and the space it inserted in one
// stroke (LexicalChatInput.tsx:900-950). ok is false when no token is in
// reach: the editor deletes the range as it stands.
func PromptDeletionRange(t richtext.Text, start, end int) (int, int, bool) {
	a, z, hit := start, end, false
	for _, span := range PromptSpans(t) {
		switch {
		case start == end:
			// An empty selection: a caret right after a token — with or
			// without its trailing space — or inside one deletes the
			// whole of it.
			if (start > span.Start && start <= span.End) || start == span.EndWithSpace {
				a, z, hit = span.Start, span.EndWithSpace, true
			}
		case start < span.EndWithSpace && end > span.Start:
			// A selection reaching into a token covers the whole of it.
			a, z, hit = min(a, span.Start), max(z, span.EndWithSpace), true
		}
	}
	return a, z, hit
}
