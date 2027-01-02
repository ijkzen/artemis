package clientui

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/richtext"
)

// The chat prompt editor's type and box metrics, from ZCode's
// LexicalChatInput ContentEditable: text-ui-base leading-5 (14px on 20px,
// mobileTextInput.ts:117, styles.css:94,269), paragraph margin m-0
// (LexicalChatInput.tsx:1701-1703), min-h-10 max-h-40 overflow-y-auto and a
// text-foreground-subtlest placeholder (LexicalChatInput.tsx:1810-1830).
const (
	ComposerEditorMinHeight  float32 = 40
	ComposerEditorMaxHeight  float32 = 160
	ComposerEditorFontSize   float32 = 14
	ComposerEditorLineHeight float32 = 20
)

// ComposerEditorFont returns the 14/20 prompt text font. A 20px line box puts
// two lines inside min-h-10 (40px) without scrolling and eight lines inside
// max-h-40 (160px).
func ComposerEditorFont() ui.Font {
	return ui.Font{
		Size:       ComposerEditorFontSize,
		LineHeight: ComposerEditorLineHeight / ComposerEditorFontSize,
	}
}

// ComposerEditorHeight returns the height ZCode's block ContentEditable
// takes: the document's laid-out height clamped to [40, 160]. Before the
// first layout reports a height, it estimates from explicit newlines so a
// restored multi-line draft already opens tall instead of flashing 40 DIP;
// ComposerEditorBase's DrawOver settles any soft-wrap difference next frame.
func ComposerEditorHeight(doc *richtext.Document) float32 {
	if h, ok := doc.ContentHeight(); ok {
		return clampComposerEditorHeight(h)
	}
	lines := strings.Count(doc.Text().String(), "\n") + 1
	return clampComposerEditorHeight(float32(lines) * ComposerEditorLineHeight)
}

func clampComposerEditorHeight(h float32) float32 {
	return min(max(h, ComposerEditorMinHeight), ComposerEditorMaxHeight)
}

// ComposerEditorBase builds the prompt editor shared by the desktop and
// mobile wells. MyGo's richtext.EditorBase is a plain Box with no intrinsic
// content height, so it is given the clamped ContentHeight explicitly; its
// own vertical scroll and caret reveal handle overflow past 160 DIP.
func ComposerEditorBase(c *ui.Context, doc *richtext.Document, opts richtext.EditorOptions, focus *ui.Handle) ui.Element {
	th := richtext.Theme{Muted: TextSubtlest(c.Theme())}
	if opts.Theme != nil {
		th = *opts.Theme
		th.Muted = TextSubtlest(c.Theme())
	}
	opts.Theme = &th
	opts.Font = ComposerEditorFont()
	return richtext.EditorBase(c, doc, opts).
		FillWidth().Height(ComposerEditorHeight(doc)).
		MinHeight(ComposerEditorMinHeight).MaxHeight(ComposerEditorMaxHeight).
		Bind(focus).
		DrawOver(func(_ *ui.Painter, r ui.Rect) {
			// After paint the document has laid out at this frame's width, so
			// a width change (window resize, soft wrap) that changed the text
			// height gets one immediate follow-up frame with the exact Height.
			if ch, ok := doc.ContentHeight(); !ok || abs32(clampComposerEditorHeight(ch)-r.H) > 0.5 {
				c.Invalidate()
			}
		})
}

func abs32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}
