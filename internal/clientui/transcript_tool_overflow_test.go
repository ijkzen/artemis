package clientui_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// longOutput is one line far wider than the reading column, as a grep's
// output carries.
func longOutput() string {
	return strings.Repeat("docs/adr/0011-usage-aware-lb-ordering.md:9: 需要组内排序的长输出行。", 30)
}

// toolTurn builds one running turn whose single shell call is expanded.
func toolTurn() *clientui.TranscriptTurn {
	return &clientui.TranscriptTurn{
		ID:      "t1",
		Running: true,
		Work: []clientui.TranscriptRow{{
			ID:   "call1",
			Kind: clientui.TranscriptTool,
			Card: &clientui.ToolCard{
				Family:  clientui.ToolShell,
				Status:  "success",
				Command: "grep -rn \"pattern\" docs/ .scratch",
				Output:  longOutput(),
			},
		}},
	}
}

// finishedToolTurn builds a finished turn whose history fold, work-group
// fold, and tool fold all stay open, with enough sibling calls that the
// group's bounded scroll actually scrolls.
func finishedToolTurn() *clientui.TranscriptTurn {
	work := []clientui.TranscriptRow{
		{
			ID: "r1", Kind: clientui.TranscriptReasoning,
			Text: "a thought", DurationMS: 38_000,
		},
		{
			ID:   "call1",
			Kind: clientui.TranscriptTool,
			Card: &clientui.ToolCard{
				Family:  clientui.ToolShell,
				Status:  "success",
				Command: "grep -rn \"pattern\" docs/ .scratch",
				Output:  longOutput(),
			},
		},
	}
	for i := range 4 {
		work = append(work, clientui.TranscriptRow{
			ID:   fmt.Sprintf("call%d", i+2),
			Kind: clientui.TranscriptTool,
			Card: &clientui.ToolCard{
				Family:  clientui.ToolShell,
				Status:  "success",
				Command: fmt.Sprintf("echo filler %d", i),
				Output:  strings.Repeat("filler line\n", 20),
			},
		})
	}
	return &clientui.TranscriptTurn{
		ID:         "t1",
		DurationMS: 198_000,
		User: &clientui.TranscriptRow{
			ID: "u1", Kind: clientui.TranscriptUser, Text: "the prompt",
		},
		Work: work,
	}
}

// expanded returns options that unfold every disclosure.
func expanded() clientui.TranscriptOptions {
	return clientui.TranscriptOptions{
		Open: func(string, bool) *bool {
			open := true
			return &open
		},
	}
}

// checkToolDetailWidths asserts the expanded detail's copy buttons, the
// output text, and the cards' own boxes lay inside width: each card adds a
// 16-DIP padding and a 1-DIP border around its content, so its box ends 17
// past the content's right edge. The reference's ExecuteOutput keeps the
// viewport width-bounded and wraps, so no part of the detail may reach
// past the conversation column.
func checkToolDetailWidths(t *testing.T, tt *ui.Tester, width, outerLane float32) {
	t.Helper()
	limit := width - outerLane
	for _, label := range []string{"Copy command", "Copy output"} {
		button, ok := tt.Find(label)
		if !ok {
			t.Fatalf("%s button is missing", label)
		}
		if button.X+button.W > limit {
			t.Fatalf("%s button = %+v, wants to end within %.0f (outer lane %.0f clear of the scrollbar)", label, button, limit, outerLane)
		}
	}
	command, ok := tt.Find("Copy command")
	if !ok {
		t.Fatal("the command copy button is missing")
	}
	// Each card adds 16 DIPs of padding and a 1-DIP border around its
	// content, so its box ends 17 past the content's right edge.
	if right := command.X + command.W + 17; right > limit {
		t.Fatalf("command card box ends at %.0f, wants within %.0f (outer lane %.0f): the card overflows its column", right, limit, outerLane)
	}
	text, ok := tt.Find(longOutput())
	if !ok {
		t.Fatal("the output text is missing")
	}
	// The text sits inside the card's own scroll, whose content keeps the
	// scrollbar's lane clear on the right too.
	if right := text.X + text.W; right > limit-17-clientui.ScrollbarLane {
		t.Fatalf("output text = %+v, right edge %.0f wants within %.0f: the inner scroll's scrollbar lane (%.0f) must stay clear inside the card", text, right, limit-17-clientui.ScrollbarLane, clientui.ScrollbarLane)
	}
	if right := text.X + text.W + 17; right > limit {
		t.Fatalf("output card box ends at %.0f, wants within %.0f (outer lane %.0f): the card overflows its column", right, limit, outerLane)
	}
	// The line is far wider than the column, so the painted text must have
	// wrapped into several rows; one row's height means it still lays out
	// at its own width and clips sideways.
	if text.H < 54 {
		t.Fatalf("output text = %+v, wants at least three wrapped rows (54 DIPs tall)", text)
	}
}

// TestToolDetailStaysInsideItsColumn protects the expanded tool detail's
// width: the command and output cards fill the conversation column and wrap
// long lines inside their own boxes; they must not lay out at the text's
// natural width and paint past the column's edge.
func TestToolDetailStaysInsideItsColumn(t *testing.T) {
	t.Parallel()
	const width = float32(800)
	tt := ui.NewTester(func(c *ui.Context) {
		clientui.TranscriptTurnView(c, toolTurn(), expanded())
	}, int(width), 600)
	tt.Frame()
	// In a running turn the rows sit directly in the turn, with no group
	// scroll around them: the outer lane is 0, the inner lane still applies.
	checkToolDetailWidths(t, tt, width, 0)
}

// TestToolDetailStaysInsideAScrollingGroup pins the same invariant while the
// work group's bounded vertical scroll is actually scrolling, as a tall
// run of commands is.
func TestToolDetailStaysInsideAScrollingGroup(t *testing.T) {
	t.Parallel()
	const width = float32(1000)
	tt := ui.NewTester(func(c *ui.Context) {
		clientui.TranscriptTurnView(c, finishedToolTurn(), expanded())
	}, int(width), 600)
	tt.Frame()
	checkToolDetailWidths(t, tt, width, clientui.ScrollbarLane)
}

// TestToolDetailStaysInsideTheListHost repeats the check through the shell's
// real host chain: a virtualized list inside the capped, centered content
// row, as transcript.view hosts the turns.
func TestToolDetailStaysInsideTheListHost(t *testing.T) {
	t.Parallel()
	const width = float32(1000)
	turn := finishedToolTurn()
	entries := []clientui.TranscriptEntry{{ID: "t1", Turn: turn}}
	var state ui.ListState
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Grow(1).Fill().Children(func() {
			content := ui.Row(c).Grow(1).FillWidth().MaxWidth(clientui.TranscriptMaxWidth).
				AlignSelf(ui.Center)
			content.Children(func() {
				ui.Column(c).Grow(1).FillHeight().Children(func() {
					ui.List(c, &state, len(entries), func(i int) {
						clientui.TranscriptTurnView(c, entries[i].Turn, expanded())
					}).Grow(1)
				})
			})
		})
	}, int(width), 600)
	tt.Frame()
	checkToolDetailWidths(t, tt, width, clientui.ScrollbarLane)
}

// TestToolOutputClippedInsideItsCard samples the painted frame: with the
// reading column capped and centered inside a wider host, no output glyph
// may paint outside the output card's right border.
func TestToolOutputClippedInsideItsCard(t *testing.T) {
	t.Parallel()
	const width, height = 1400, 700
	turn := finishedToolTurn()
	entries := []clientui.TranscriptEntry{{ID: "t1", Turn: turn}}
	var state ui.ListState
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(clientui.SidebarTheme(clientui.ThemeFor(true)))
		ui.Column(c).Grow(1).Fill().Children(func() {
			content := ui.Row(c).Grow(1).FillWidth().MaxWidth(clientui.TranscriptMaxWidth).
				AlignSelf(ui.Center)
			content.Children(func() {
				ui.Column(c).Grow(1).FillHeight().Children(func() {
					ui.List(c, &state, len(entries), func(i int) {
						clientui.TranscriptTurnView(c, entries[i].Turn, expanded())
					}).Grow(1)
				})
			})
		})
	}, width, height)
	tt.Frame()
	button, ok := tt.Find("Copy output")
	if !ok {
		t.Fatal("the output copy button is missing")
	}
	cardRight := button.X + button.W + 16 // the label row's right padding
	img := tt.Image()
	scale := float32(img.Bounds().Dx()) / width
	// The theme's window background; anything painted past the column edge
	// at the output's rows is overflow.
	bg := img.RGBAAt(10, 10)
	painted := 0
	for y := int((button.Y - 8) * scale); y < int((button.Y+80)*scale) && y < img.Bounds().Dy(); y++ {
		for x := int(cardRight*scale) + 4; x < img.Bounds().Dx(); x++ {
			if c := img.RGBAAt(x, y); c != bg {
				painted++
			}
		}
	}
	if painted > 0 {
		t.Fatalf("%d pixels paint past the card's right edge (%.0f): the output escapes its clip",
			painted, cardRight)
	}
}
