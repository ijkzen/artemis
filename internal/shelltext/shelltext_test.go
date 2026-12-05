package shelltext_test

import (
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/shelltext"
)

func TestNormalizeTerminalText(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"plain", "hi\n", "hi\n"},
		{"ansi color", "\x1b[31mred\x1b[0m\n", "red\n"},
		{"cr progress", "progress 10%\rprogress 20%\n", "progress 20%\n"},
		{"crlf", "a\r\nb\r\n", "a\nb\n"},
		{"nul dropped", "a\x00b\n", "ab\n"},
		{"invalid utf8", "a\xffb\n", "a\uFFFDb\n"},
		{"no trailing newline", "last", "last"},
		{"osc title", "\x1b]0;title\x07text\n", "text\n"},
		{"unterminated escape", "\x1b[31", ""},
	}
	for _, tc := range cases {
		if got := shelltext.Normalize([]byte(tc.in)); got != tc.want {
			t.Errorf("%s: Normalize(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestNormalizeStreamAcrossByteBoundaries(t *testing.T) {
	t.Parallel()
	input := "\x1b[31mred\x1b[0m\r\nprogress 10%\rprogress 20%\né\n"
	want := shelltext.Normalize([]byte(input))
	var out strings.Builder
	writer := shelltext.NewWriter(&out)
	for i := 0; i < len(input); i++ {
		if _, err := writer.Write([]byte{input[i]}); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}
	if err := writer.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if out.String() != want {
		t.Fatalf("streamed = %q, want %q", out.String(), want)
	}
}

func TestNormalizeClampsLongLines(t *testing.T) {
	t.Parallel()
	got := shelltext.Normalize([]byte(strings.Repeat("a", 2500) + "\n"))
	if !strings.Contains(got, "... (line truncated to 2000 chars)") {
		t.Fatalf("output lacks the clamp marker: %q", got)
	}
	prefix, _, _ := strings.Cut(got, "... (line truncated")
	if strings.Count(prefix, "a") != 2000 {
		t.Fatalf("clamped line has %d runes, want 2000", strings.Count(prefix, "a"))
	}
}

func TestClampLine(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", 2100)
	if got := shelltext.ClampLine(long, false); !strings.HasSuffix(got, "... (line truncated to 2000 chars)") {
		t.Fatalf("ClampLine did not clamp: %q", got)
	}
	if got := shelltext.ClampLine("short", false); got != "short" {
		t.Fatalf("ClampLine changed a short line: %q", got)
	}
}
