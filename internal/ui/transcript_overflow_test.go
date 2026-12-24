package ui

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientui"
)

// wideOutputLine is one output line far wider than the reading column, as
// a grep's output carries.
func wideOutputLine() string {
	return strings.Repeat("docs/adr/0011-usage-aware-lb-ordering.md:9: 虚拟模型 LB 策略 需要组内排序。", 30)
}

// wireToolOverflow builds a finished session shaped like a real long one:
// earlier turns feed the query map, the last turn's work group holds five
// shell calls whose first output carries lines far wider than the reading
// column, and an edit closes the group.
func wireToolOverflow() string {
	now := time.Now().UnixMilli()
	long := wideOutputLine()
	calls := ``
	for i := range 5 {
		calls += fmt.Sprintf(`{"toolCallID":"call_ov_shell_%d","tool":"shell","input":{"command":"grep -rn \"pattern%d\" docs/ .scratch"},"status":"success",
	        "content":[{"type":"text","text":"%s"}],"durationMs":2400},`, i, i, long)
	}
	earlier := ``
	for i := range 4 {
		earlier += fmt.Sprintf(`{"id":"msg_ov_e%d","role":"user","text":"earlier question %d","status":"complete","created":%d},
	    {"id":"msg_ov_b%d","role":"assistant","status":"complete","created":%d,"text":"earlier answer %d"},`,
			i, i, now-600000+int64(i)*60000, i, now-590000+int64(i)*60000, i)
	}
	return fmt.Sprintf(`{
	  "session": {"id":"%s","workspaceID":"%s","directory":"/repo",
	    "title":"Overflow repro","status":"idle","agentID":"build","model":"openai/gpt-test","depth":0,"created":%d,"updated":%d},
	  "watermark": 100,
	  "messages": [
	    %s
	    {"id":"msg_ov_u1","role":"user","text":"run the grep","status":"complete","created":%d},
	    {"id":"msg_ov_a1","role":"assistant","status":"complete","created":%d,"text":"",
	     "reasoning":[{"text":"check the docs first"}],
	     "toolCalls":[%s
	       {"toolCallID":"call_ov_edit","tool":"edit","input":{"path":"docs/x.md","oldString":"a","newString":"b"},"status":"success",
	        "content":[{"type":"text","text":"Edited docs/x.md"}],"durationMs":30}
	     ]},
	    {"id":"msg_ov_a1_reply","role":"assistant","status":"complete","created":%d,
	     "text":"done"}
	  ],
	  "inbox": [], "questions": [], "todos": [], "compactions": []
	}`, wireSession, wireWorkspace, now-900000, now-30000,
		earlier, now-240000, now-180000, calls, now-60000)
}

// TestToolOutputStaysInsideTheReadingColumn unfolds a finished turn's
// history, work group, and tool call in the real shell and holds the
// expanded detail inside the conversation column. The reference keeps the
// output viewport width-bounded and wrapping (ExecuteOutput's
// min-w-0 max-w-full with a whitespace-pre-wrap pre); an expanded card
// whose box or glyphs reach past the column paints over the transcript's
// gutter and, on narrower windows, off the window.
func TestToolOutputStaysInsideTheReadingColumn(t *testing.T) {
	for _, width := range []int{1508, 2000} {
		t.Run(fmt.Sprintf("%d", width), func(t *testing.T) {
			h := newDesktopHarnessWith(t, wireToolOverflow())
			tt := h.tt
			tt.SetSize(width, 900)
			if runtime.GOOS == "darwin" {
				tt.SetTitleBar(macTrafficLights())
			}
			settle := func() {
				for range 12 {
					tt.Advance(20 * time.Millisecond)
					tt.Frame()
				}
			}
			settle()
			if !tt.HasText("Worked for") {
				t.Fatalf("fixture never rendered: %q", tt.Texts())
			}
			// Open every fold in order: the history, then its work group,
			// then the tool row. Each fold's label only exists once the one
			// above it opened. The history's label spans the reading column,
			// so its box later gives the column's right edge whatever the
			// rail's inset is.
			historyLabel := ""
			for step := range 3 {
				want := "Worked for"
				if step == 1 {
					for _, s := range tt.Texts() {
						if strings.Contains(s, "Ran ") || strings.Contains(s, "Explored") {
							want = s
							break
						}
					}
				} else if step == 2 {
					want = "Ran grep"
				}
				found := ""
				for _, s := range tt.Texts() {
					if strings.Contains(s, want) {
						found = s
						// Step 0 targets the newest turn's Worked header; pure-text
						// turns above it also carry status headers now.
						if step == 0 {
							continue
						}
						break
					}
				}
				if found == "" {
					t.Fatalf("cannot find %q among %v", want, tt.Texts())
				}
				if step == 0 {
					historyLabel = found
				}
				if err := tt.Click(found); err != nil {
					t.Fatalf("open %q: %v", found, err)
				}
				settle()
			}
			button, ok := tt.Find("Copy output")
			if !ok {
				t.Fatal("find the output copy button")
			}
			header, ok := tt.Find(historyLabel)
			if !ok {
				t.Fatal("find the history header, which spans the reading column")
			}
			// The reading column's content stops at the list's right inset,
			// and the group's own scroll keeps its scrollbar lane clear on
			// the right: the cards and their copy buttons must end there.
			colRight := header.X + header.W
			limit := colRight - clientui.ScrollbarLane
			if button.X+button.W > limit {
				t.Fatalf("output copy button = %+v, wants to end within %.0f (scrollbar lane clear)", button, limit)
			}
			// Each card adds 16 DIPs of padding and a 1-DIP border around
			// its content, so its box ends 17 past the content's right
			// edge: the command button sits inside its card, and the output
			// text sits inside the output card. Both boxes must fit the
			// column, and the output text additionally keeps the card's own
			// inner scrollbar lane clear.
			if command, ok := tt.Find("Copy command"); ok {
				if right := command.X + command.W + 17; right > limit {
					t.Fatalf("command card box ends at %.0f, wants within %.0f (scrollbar lane clear)", right, limit)
				}
			}
			if text, ok := tt.Find(wideOutputLine()); ok {
				if right := text.X + text.W; right > limit-17-clientui.ScrollbarLane {
					t.Fatalf("output text right edge at %.0f, wants within %.0f (the inner scrollbar lane stays clear inside the card)", right, limit-17-clientui.ScrollbarLane)
				}
				if right := text.X + text.W + 17; right > limit {
					t.Fatalf("output card box ends at %.0f, wants within %.0f (scrollbar lane clear)", right, limit)
				}
			}
			// The painted frame agrees: in the dark theme the gutter right of
			// the column holds at most the transcript scroll's gray thumb, so
			// any bright glyph pixel there is output text escaping its card.
			tt.SetDark(true)
			settle()
			img := tt.Image()
			scale := float32(img.Bounds().Dx()) / float32(width)
			bright := 0
			firstX := 0
			for y := int(button.Y * scale); y < int((button.Y+340)*scale) && y < img.Bounds().Dy(); y++ {
				for x := int(colRight*scale) + 2; x < img.Bounds().Dx(); x++ {
					if c := img.RGBAAt(x, y); c.R > 200 && c.G > 200 && c.B > 200 {
						if bright == 0 {
							firstX = x
						}
						bright++
					}
				}
			}
			if bright > 0 {
				t.Fatalf("%d bright pixels paint past the reading column's edge (%.0f), first at x=%d: output glyphs escape their card",
					bright, colRight, firstX)
			}
		})
	}
}
