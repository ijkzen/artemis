package clientui

import "strings"

// sessionExcerptRunes bounds a prompt-derived provisional session title.
const sessionExcerptRunes = 60

// SessionExcerpt condenses a prompt into the one-line provisional title a
// session row shows until its generated title arrives: whitespace collapses
// to single spaces, and long text truncates at a rune boundary with an
// ellipsis. Empty or whitespace-only text yields empty.
func SessionExcerpt(text string) string {
	joined := strings.Join(strings.Fields(text), " ")
	if joined == "" {
		return ""
	}
	runes := []rune(joined)
	if len(runes) <= sessionExcerptRunes {
		return joined
	}
	return string(runes[:sessionExcerptRunes]) + "…"
}
