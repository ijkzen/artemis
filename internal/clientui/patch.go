package clientui

import (
	"strings"

	"github.com/egoist/mygo/ui"
)

// The unified diff renderer the review pane's inline diffs and the shell's
// staged-revert diff share. It reads a git patch's text, colors the
// additions, deletions, hunk headers, and file headers, and caps the
// rendered lines so one build cannot lay out thousands of rows.

// PatchView renders one file's unified diff section. Lines past
// ReviewLineCap fold under a note; the counts on the review row still
// cover the whole change.
func PatchView(c *ui.Context, patch string) {
	t := c.Theme()
	lines := strings.Split(strings.TrimSuffix(patch, "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return
	}
	shown := lines
	rest := 0
	if len(lines) > ReviewLineCap {
		shown, rest = lines[:ReviewLineCap], len(lines)-ReviewLineCap
	}
	ui.Column(c.Key("patch")).FillWidth().Children(func() {
		for _, line := range shown {
			color := t.Text
			switch {
			case line == "":
				color = t.TextMuted
			case strings.HasPrefix(line, "diff --git "), strings.HasPrefix(line, "index "),
				strings.HasPrefix(line, "--- "), strings.HasPrefix(line, "+++ "),
				strings.HasPrefix(line, "Binary files"):
				color = t.TextMuted
			case strings.HasPrefix(line, "@@"):
				color = t.Accent
			case strings.HasPrefix(line, "+"):
				color = t.Success
			case strings.HasPrefix(line, "-"):
				color = t.Danger
			case strings.HasPrefix(line, "\\"):
				color = t.TextMuted
			}
			ui.Row(c).FillWidth().Gap(Space8).Padding(Space2, Space12).Children(func() {
				ui.Text(c, line).Font("monospace").FontSize(12 * textScale(c)).LineHeight(1.4).
					TextColor(color).Selectable().SingleLine()
			})
		}
		if rest > 0 {
			ui.Text(c, msg(c, "review.diffClipped", map[string]any{"count": rest})).
				FontSize(11).TextColor(t.TextMuted).Padding(Space4, Space12)
		}
	})
}
