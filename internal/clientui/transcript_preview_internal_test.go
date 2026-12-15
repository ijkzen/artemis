package clientui

import (
	"strings"
	"testing"
)

// The hover preview caps at the reference's 220 characters over two
// paragraphs: a longer prompt must not grow the card, and the cap counts
// characters, not bytes, so CJK truncates at the same visual length.
// (Reference: buildPreviewText's DEFAULT_MAX_PREVIEW_CHARS and
// DEFAULT_MAX_PREVIEW_PARAGRAPHS.)
func TestTranscriptPreviewCapsLikeTheReference(t *testing.T) {
	t.Parallel()
	exact := strings.Repeat("字", 220)
	if got := transcriptPreview(exact); got != exact {
		t.Errorf("a 220-character prompt changed: %d characters", len([]rune(got)))
	}
	over := strings.Repeat("字", 221)
	want := strings.Repeat("字", 217) + "..."
	if got := transcriptPreview(over); got != want {
		t.Errorf("truncated = %d characters, want %d + ellipsis", len([]rune(got)), 217)
	}
	// Trailing whitespace trims before the ellipsis.
	spaced := strings.Repeat("a", 219) + "  x"
	if got := transcriptPreview(spaced); !strings.HasSuffix(got, "...") || strings.HasSuffix(got, " ...") {
		t.Errorf("trailing whitespace did not trim: %q", got[len(got)-6:])
	}
	// Two paragraphs keep their break; the cap cuts the second paragraph
	// mid-run the moment 220 characters pass, as the reference's loop does.
	paragraphs := strings.Repeat("a", 150) + "\n\n" + strings.Repeat("b", 150)
	if got := transcriptPreview(paragraphs); got != strings.Repeat("a", 150)+"\n"+strings.Repeat("b", 66)+"..." {
		t.Errorf("paragraphs truncated wrong: %d characters", len([]rune(got)))
	}
	// A third paragraph drops whole at its break: the reference returns
	// once the paragraph count passes the cap.
	short := "first\n\nsecond\n\nthird"
	if got := transcriptPreview(short); got != "first\nsecond" {
		t.Errorf("paragraph fold = %q", got)
	}
	// Whitespace folds to single spaces and leading whitespace drops.
	if got := transcriptPreview("  spaced   out\n\tprompt "); got != "spaced out prompt" {
		t.Errorf("whitespace fold = %q", got)
	}
}
