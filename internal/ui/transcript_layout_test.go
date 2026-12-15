package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// The transcript's geometry follows the ZCode measurements: a turn opens 56
// DIPs below the header, the prompt bubble keeps the reference's 12/16
// padding and 2-DIP top-right corner, the reading column caps at 1152, and
// the folded history's header spans the same column. While the query map
// shows, the reading column sits at the reference's rail-driven 48-DIP
// inset (--conversation-inset), not the in-flow rail column it replaced.
func TestTranscriptLayoutFollowsMeasuredSpec(t *testing.T) {
	h := newDesktopHarnessWith(t, wireTranscriptReview())
	tt := h.tt
	h.d.mu.Lock()
	h.d.paneOpen = false
	h.d.mu.Unlock()
	for _, width := range []int{1280, 1600} {
		tt.SetSize(width, 900)
		for range 4 {
			tt.Frame()
		}
		h.d.transcript.list.ScrollTo(0, ui.Start)
		tt.Frame()

		windowWidth := float32(width)
		contentWidth := windowWidth - sidebarWidth
		readingWidth := min(contentWidth, clientui.TranscriptMaxWidth)
		readingLeft := sidebarWidth + (contentWidth-readingWidth)/2
		itemLeft := readingLeft + clientui.TranscriptRailInset
		itemRight := readingLeft + readingWidth - clientui.TranscriptRailInset
		itemWidth := itemRight - itemLeft

		bubble := layoutRect(t, tt, ui.RoleGroup, "Your message")
		prompt := layoutRect(t, tt, ui.RoleText,
			"Walk through the failing relay reconnect test and fix the backoff.")
		// The bubble's border and padding put the text 17 in from its left
		// and 13 down from its top; the right edge sits on the reading
		// column's inset.
		requireNear(t, "prompt left inset", prompt.X-bubble.X, clientui.UserBubbleInsetX+clientui.Hairline)
		requireNear(t, "prompt top inset", prompt.Y-bubble.Y, clientui.UserBubbleInsetY+clientui.Hairline)
		requireNear(t, "prompt bubble right", bubble.X+bubble.W, itemRight)
		// A turn opens 56 below the 48-DIP header band.
		requireNear(t, "turn top gap", bubble.Y, headerHeight+clientui.TranscriptTurnTopGap)

		header := layoutRect(t, tt, ui.RoleButton, "Worked for 1m")
		requireNear(t, "history header left", header.X, itemLeft)
		requireNear(t, "history header width", header.W, itemWidth)
		// The prompt's 28-DIP action row has a 4-DIP top margin, followed
		// by the turn's 20-DIP flow gap: 52 in total.
		requireGap(t, "prompt to history", bubble, header,
			clientui.Space4+clientui.IconControlSize+clientui.TranscriptTurnGap)
		if readingWidth > clientui.TranscriptMaxWidth {
			t.Fatalf("the reading column grew past its cap: %.1f", readingWidth)
		}
	}
}
