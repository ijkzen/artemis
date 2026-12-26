package ui

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// TestTranscriptScrollsWithoutScrollbar protects the desktop session reading
// surface: the transcript list paints no overlay scrollbar indicator (proven
// with a sentinel magenta theme scrollbar color on hover over the list and
// its right edge and while scrolling), while wheel scrolling still moves the
// list and the right inset keeps messages clear of the session pane edge.
func TestTranscriptScrollsWithoutScrollbar(t *testing.T) {
	for _, width := range []float32{1000, 600} {
		t.Run(fmt.Sprintf("%.0f", width), func(t *testing.T) {
			tr := newTranscript()
			entries := make([]clientui.TranscriptEntry, 0, 80)
			for i := 0; i < 40; i++ {
				entries = append(entries,
					turnEntry(fmt.Sprintf("u%d", i), fmt.Sprintf("question %d", i), fmt.Sprintf("reply %d", i)))
			}
			tr.SetEntries(entries)

			const sentinelR, sentinelG, sentinelB = 255, 0, 255
			tt := ui.NewTester(func(c *ui.Context) {
				th := clientui.ThemeFor(false)
				th.Scrollbar = ui.RGB(sentinelR, sentinelG, sentinelB)
				c.SetTheme(th)
				tr.view(c, width, nil, nil)
			}, int(width), 560)
			tt.SetPreferences(ui.Preferences{ReduceMotion: true})
			tt.Frame()
			if !tr.list.AtEnd() {
				tr.list.ScrollToEnd()
				tt.Frame()
			}
			if !tr.list.AtEnd() {
				t.Fatalf("transcript did not start at its newest end")
			}

			magentaPixels := func() int {
				img := tt.Image()
				n := 0
				for y := 0; y < img.Bounds().Dy(); y++ {
					for x := 0; x < img.Bounds().Dx(); x++ {
						c := img.RGBAAt(x, y)
						if c.R == sentinelR && c.G == sentinelG && c.B == sentinelB {
							n++
						}
					}
				}
				return n
			}

			inset := clientui.TranscriptInset
			if width >= clientui.TranscriptWideMin {
				inset = clientui.TranscriptRailInset
			}
			// Hover over the list body and along its right inset strip.
			for _, x := range []float32{width / 2, width - inset/2, width - inset - 4} {
				tt.Move(x, 300)
				tt.Frame()
				tt.Advance(250 * time.Millisecond)
				tt.Frame()
				if n := magentaPixels(); n != 0 {
					t.Fatalf("scrollbar painted on hover at x=%.0f: %d sentinel pixels", x, n)
				}
			}

			// Wheel scrolling still moves the list and paints no indicator.
			beforeFirst, _ := tr.list.Visible()
			tt.Move(width/2, 300)
			tt.Scroll(width/2, 300, 0, -1200)
			tt.Frame()
			afterFirst, _ := tr.list.Visible()
			if afterFirst >= beforeFirst && tr.list.AtEnd() {
				t.Fatalf("transcript did not scroll away from the end: first row %d -> %d, atEnd=%v",
					beforeFirst, afterFirst, tr.list.AtEnd())
			}
			if n := magentaPixels(); n != 0 {
				t.Fatalf("scrollbar painted while scrolling: %d sentinel pixels", n)
			}
		})
	}
}
