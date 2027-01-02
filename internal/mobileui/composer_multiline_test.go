package mobileui

import (
	"fmt"
	"strings"
	"testing"
)

// TestMobileComposerEditorGrowsWithMultilineText protects CMP-04a on the
// mobile shell: the shared prompt editor grows from 40 DIP (1–2 lines of
// 20 DIP) through 60/100 up to 160 DIP and caps there with internal scroll,
// then shrinks back when lines are removed, on narrow and standard phones.
func TestMobileComposerEditorGrowsWithMultilineText(t *testing.T) {
	t.Parallel()
	h := newMobileHarness(t)
	h.m.openDraft(wireWorkspace)
	h.tt.Frame()

	for _, width := range []int{320, 390} {
		h.tt.SetSize(width, 844)
		h.tt.Frame()
		cases := []struct {
			lines int
			wantH float32
		}{
			{1, 40},
			{2, 40},
			{3, 60},
			{5, 100},
			{8, 160},
			{12, 160},
		}
		for _, tc := range cases {
			rows := make([]string, tc.lines)
			for i := range rows {
				rows[i] = fmt.Sprintf("line %d of a mobile prompt", i+1)
			}
			h.m.composer.setPrompt(strings.Join(rows, "\n"))
			h.tt.Frame()
			h.tt.Frame()

			ed, ok := h.tt.Access("Message the agent…")
			if !ok {
				t.Fatalf("mobile composer editor missing at %d width", width)
			}
			if ed.Bounds.H != tc.wantH {
				t.Errorf("width %d, %d lines: editor height = %.1f, want %.1f", width, tc.lines, ed.Bounds.H, tc.wantH)
			}
		}
		h.m.composer.setPrompt("one line")
		h.tt.Frame()
		h.tt.Frame()
		if ed, ok := h.tt.Access("Message the agent…"); ok && ed.Bounds.H != 40 {
			t.Errorf("width %d: shrunk editor height = %.1f, want 40", width, ed.Bounds.H)
		}
	}
}
