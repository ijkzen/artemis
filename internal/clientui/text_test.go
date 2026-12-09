package clientui_test

import (
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/clientui"
)

// TestSessionExcerpt protects the provisional session title: one line,
// whitespace collapsed, truncated at a rune boundary with an ellipsis.
func TestSessionExcerpt(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "whitespace only", in: " \n\t ", want: ""},
		{name: "collapses whitespace", in: "  fix\n\tthe   bug  ", want: "fix the bug"},
		{name: "short stays whole", in: "inspect the relay reconnect loop", want: "inspect the relay reconnect loop"},
		{name: "exactly the bound", in: strings.Repeat("a", 60), want: strings.Repeat("a", 60)},
		{name: "over the bound", in: strings.Repeat("a", 61), want: strings.Repeat("a", 60) + "…"},
		{name: "CJK truncates by runes", in: strings.Repeat("会", 61), want: strings.Repeat("会", 60) + "…"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := clientui.SessionExcerpt(tc.in); got != tc.want {
				t.Errorf("SessionExcerpt(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
