package ui

import (
	"encoding/json"
	"fmt"
	"image/color"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

func historyTriggerCount(tt *ui.Tester) int {
	count := 0
	for _, item := range tt.AccessAll() {
		if item.Role == ui.RoleButton && strings.HasPrefix(item.Name, "Worked") {
			count++
		}
	}
	return count
}

// A running turn's process and intermediate body stay unfolded and visible
// through step transitions and trailing notices; on normal completion the
// process folds under Worked and a manual open afterwards is never overwritten.
func TestTranscriptRunningTurnNeverFoldsBody(t *testing.T) {
	startMS := time.Now().Add(-time.Hour).UnixMilli() // plausible epoch for per-turn start
	decode := func(status, ended, extraMessages string) clientcore.SessionProjection {
		body := fmt.Sprintf(`{
		  "messages": [
		    {"id":"u1","role":"user","text":"排查一下","status":"complete","created":%d},
		    {"id":"a1","role":"assistant","text":"先检查配置","status":"complete","created":%d,
		     "toolCalls":[{"toolCallID":"call_read","tool":"read","status":"success","input":{"path":"alpha.txt"}}]},
		    {"id":"a2","role":"assistant","text":"再运行测试","status":"streaming","created":%d}%s
		  ],
		  "turnTimings": {"u1": {"itemID":"u1","messageID":"u1","executionID":"e1","status":"%s","started":%d%s}},
		  "execution": {"id":"e1","status":"running","started":%d}
		}`, startMS, startMS+1000, startMS+2000, extraMessages, status, startMS, ended, startMS)
		var proj clientcore.SessionProjection
		if err := json.Unmarshal([]byte(body), &proj); err != nil {
			t.Fatalf("decode projection: %v", err)
		}
		return proj
	}

	tr := newTranscript()
	apply := func(proj clientcore.SessionProjection) {
		live := clientui.BuildTranscript(&proj)
		tr.syncHistoryFolding(live)
		tr.SetEntries(live)
	}
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 1400,
		ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	settle := func() {
		for i := 0; i < 16; i++ {
			tt.Advance(100 * time.Millisecond)
			tt.Frame()
		}
	}

	apply(decode("running", "", ""))
	settle()
	p1, ok := tt.Find("先检查配置")
	if !ok {
		t.Fatalf("step 1 text not visible while running: %q", tt.Texts())
	}
	if !tt.HasText("再运行测试") || historyTriggerCount(tt) != 0 {
		t.Fatalf("running turn folded or showed a history header: %q", tt.Texts())
	}

	// Next message streams text and tool calls while the turn stays running.
	extra := fmt.Sprintf(`,{"id":"a3","role":"assistant","text":"最后给出结论","status":"streaming","created":%d}`, startMS+3000)
	apply(decode("running", "", extra))
	settle()
	p1After, ok := tt.Find("先检查配置")
	if !ok {
		t.Fatalf("step 1 text disappeared on step 2: %q", tt.Texts())
	}
	if math.Abs(float64(p1After.Y-p1.Y)) > 1 {
		t.Fatalf("step 1 text moved %.2f DIP when new rows arrived (before=%+v after=%+v)", p1After.Y-p1.Y, p1, p1After)
	}
	if !tt.HasText("再运行测试") || !tt.HasText("最后给出结论") || historyTriggerCount(tt) != 0 {
		t.Fatalf("running turn hid text or showed Worked header at step 2: %q", tt.Texts())
	}
	p2, _ := tt.Find("再运行测试")
	p3, _ := tt.Find("最后给出结论")
	if !(p1After.Y < p2.Y && p2.Y < p3.Y) {
		t.Fatalf("row order inverted while running: %v %v %v", p1After.Y, p2.Y, p3.Y)
	}

	// Turn completes: history folds under Worked leaving the last text out.
	proj := decode("succeeded", fmt.Sprintf(`,"ended":%d`, startMS+12000), extra)
	apply(proj)
	settle()
	if historyTriggerCount(tt) != 1 || !tt.HasText("Worked for 12s") {
		t.Fatalf("finished turn header = %q, want Worked for 12s", tt.Texts())
	}
	if _, found := tt.Find("先检查配置"); found {
		t.Fatalf("finished turn left intermediate text unfolded: %q", tt.Texts())
	}
	if !tt.HasText("最后给出结论") || tt.HasText("再运行测试") {
		t.Fatalf("finished turn reply fold wrong (want only a3 outside): %q", tt.Texts())
	}

	// User opens the process after completion: subsequent rebuilds keep it open.
	if err := tt.Click("Worked for 12s"); err != nil {
		t.Fatalf("open history after completion: %v", err)
	}
	tt.Advance(250 * time.Millisecond)
	tt.Frame()
	if !tt.HasText("先检查配置") {
		t.Fatalf("manual open after completion did not expand work: %q", tt.Texts())
	}
	apply(proj)
	tt.Advance(100 * time.Millisecond)
	tt.Frame()
	if !tt.HasText("先检查配置") {
		t.Fatalf("rebuild overwrote the user's post-completion open: %q", tt.Texts())
	}
}

// Failed turns label Worked for and stay locked open; interrupted turns label
// Stopped without duration and stay locked open; work without a trailing reply
// also stays locked open. Clicking any of their headers never folds the body.
func TestTranscriptForcedOpenTurnsCannotCollapse(t *testing.T) {
	for _, tc := range []struct {
		name      string
		turn      clientui.TranscriptTurn
		label     string
		wantLabel string
	}{
		{
			name: "failed says Worked for and locks open",
			turn: clientui.TranscriptTurn{
				ID: "t1", Failed: true, DurationMS: 3200, DurationKnown: true,
				User: &clientui.TranscriptRow{ID: "u1", Kind: clientui.TranscriptUser, Text: "fix"},
				Work: []clientui.TranscriptRow{{ID: "w1", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
					Family: clientui.ToolShell, Tool: "shell", Command: "make check", Status: "failed",
				}}},
				Text: &clientui.TranscriptRow{ID: "a1", Kind: clientui.TranscriptAssistant, Text: "failed partial reply"},
			},
			label: "Worked for 3s", wantLabel: "Ran",
		},
		{
			name: "interrupted says Stopped without duration and locks open",
			turn: clientui.TranscriptTurn{
				ID: "t2", Interrupted: true, DurationMS: 5000, DurationKnown: true,
				User: &clientui.TranscriptRow{ID: "u1", Kind: clientui.TranscriptUser, Text: "fix"},
				Work: []clientui.TranscriptRow{{ID: "w1", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
					Family: clientui.ToolShell, Tool: "shell", Command: "make check", Status: "success",
				}}},
				Text: &clientui.TranscriptRow{ID: "a1", Kind: clientui.TranscriptAssistant, Text: "partial reply"},
			},
			label: "Stopped", wantLabel: "Ran",
		},
		{
			name: "no trailing reply locks open",
			turn: clientui.TranscriptTurn{
				ID: "t3", DurationMS: 4000, DurationKnown: true,
				User: &clientui.TranscriptRow{ID: "u1", Kind: clientui.TranscriptUser, Text: "fix"},
				Work: []clientui.TranscriptRow{{ID: "w1", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
					Family: clientui.ToolShell, Tool: "shell", Command: "make check", Status: "success",
				}}},
			},
			label: "Worked for 4s", wantLabel: "Ran",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := clientui.TranscriptEntry{ID: tc.turn.ID, Turn: &tc.turn}
			tr := newTranscript()
			tr.SetEntries([]clientui.TranscriptEntry{entry})
			tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 700,
				ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
			tt.Frame()
			workBefore, ok := tt.Find(tc.wantLabel)
			if !ok {
				t.Fatalf("locked-open body not visible initially: %q", tt.Texts())
			}
			if !tt.HasText(tc.label) {
				t.Fatalf("header label %q missing: %q", tc.label, tt.Texts())
			}
			if tc.turn.Interrupted && tt.HasText("5s") {
				t.Fatalf("interrupted header showed a duration: %q", tt.Texts())
			}
			if err := tt.Click(tc.label); err != nil {
				t.Fatalf("click header: %v", err)
			}
			tt.Advance(300 * time.Millisecond)
			tt.Frame()
			workAfter, ok := tt.Find(tc.wantLabel)
			if !ok {
				t.Fatalf("click folded a locked-open body: %q", tt.Texts())
			}
			if workAfter.Y != workBefore.Y || workAfter.H != workBefore.H {
				t.Fatalf("locked-open body moved on click: %+v -> %+v", workBefore, workAfter)
			}
			if flag := tr.open["history:"+tc.turn.ID]; flag != nil && *flag {
				t.Fatal("locked disclosure mutated the open flag on click")
			}
		})
	}
}

// A finished pure-text turn shows its Worked status header with a rotating
// chevron, but clicking it never inserts body height or moves the reply.
func TestTranscriptPureTextTurnShowsStatusHeaderWithoutBodyGap(t *testing.T) {
	tr := newTranscript()
	turn := &clientui.TranscriptTurn{
		ID: "pt1", DurationMS: 2000, DurationKnown: true,
		User: &clientui.TranscriptRow{ID: "u", Kind: clientui.TranscriptUser, Text: "只说结论"},
		Text: &clientui.TranscriptRow{ID: "a", Kind: clientui.TranscriptAssistant, Text: "纯文本最终回复"},
	}
	tr.SetEntries([]clientui.TranscriptEntry{{ID: turn.ID, Turn: turn}})
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 600,
		ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()
	before, ok := tt.Find("纯文本最终回复")
	if !ok {
		t.Fatalf("reply missing: %q", tt.Texts())
	}
	if !tt.HasText("Worked for 2s") {
		t.Fatalf("pure-text turn did not show Worked for header: %q", tt.Texts())
	}
	for i := 0; i < 2; i++ {
		if err := tt.Click("Worked for 2s"); err != nil {
			t.Fatalf("click pure-text history header: %v", err)
		}
		tt.Advance(300 * time.Millisecond)
		tt.Frame()
		after, ok := tt.Find("纯文本最终回复")
		if !ok {
			t.Fatal("reply vanished after toggling pure-text history header")
		}
		if after != before {
			t.Fatalf("pure-text header toggle moved reply: before=%+v after=%+v", before, after)
		}
	}
}

// Opening a streaming thought replaces the shimmer Thinking label and tail
// preview with a quiet Thought label and a live per-second duration.
func TestTranscriptStreamingThoughtExpandedShowsLiveDuration(t *testing.T) {
	start := time.UnixMilli(1_800_000_000_000)
	tr := newTranscript()
	tr.SetEntries([]clientui.TranscriptEntry{{
		ID: "m0",
		Turn: &clientui.TranscriptTurn{
			ID: "m0", Running: true,
			User: &clientui.TranscriptRow{ID: "u", Kind: clientui.TranscriptUser, Text: "look"},
			Work: []clientui.TranscriptRow{{
				ID: "m0:rsn:0", Kind: clientui.TranscriptReasoning,
				Text: "first line\nnewest thought line", Streaming: true, Created: start.UnixMilli(),
			}},
		},
	}})
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 700,
		ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}, Now: start})
	tt.Frame()
	if !tt.HasText("Thinking") || !tt.HasText("newest thought line") {
		t.Fatalf("collapsed streaming thought lacks Thinking label or preview: %q", tt.Texts())
	}
	if err := tt.Click("Thinking"); err != nil {
		t.Fatalf("open streaming thought: %v", err)
	}
	tt.Advance(2*time.Second + 200*time.Millisecond)
	tt.Frame()
	if _, found := tt.Find("Thinking"); found {
		t.Fatalf("expanded streaming thought still shows Thinking label: %q", tt.Texts())
	}
	if !tt.HasText("Thought") || !tt.HasText("3 seconds") {
		t.Fatalf("expanded streaming thought lacks Thought label and live duration: %q", tt.Texts())
	}
	if err := tt.Click("Thought"); err != nil {
		t.Fatalf("collapse streaming thought: %v", err)
	}
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	if !tt.HasText("Thinking") || !tt.HasText("newest thought line") {
		t.Fatalf("re-collapsing thought did not restore Thinking preview: %q", tt.Texts())
	}
}

// Inside an expanded summary group, child rows share the single group rail:
// no leading icon indents their text past the group header's text, and an
// unfolded thought's body starts flush with its header without a second rule.
func TestTranscriptGroupChildrenShareRailWithoutDuplicateIcons(t *testing.T) {
	tr := newTranscript()
	tr.SetEntries([]clientui.TranscriptEntry{{
		ID: "g0",
		Turn: &clientui.TranscriptTurn{
			ID: "g0", DurationMS: 2000, DurationKnown: true,
			User: &clientui.TranscriptRow{ID: "u", Kind: clientui.TranscriptUser, Text: "look"},
			Work: []clientui.TranscriptRow{
				{ID: "g0:rsn:0", Kind: clientui.TranscriptReasoning, Text: "inner thought body text", DurationMS: 1500},
				{ID: "g0:tool:1", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
					Family: clientui.ToolRead, Tool: "read", Path: "pkg/foo.go", Status: "success",
				}},
			},
			Text: &clientui.TranscriptRow{ID: "reply", Kind: clientui.TranscriptAssistant, Text: "done"},
		},
	}})
	// Open the history first, then the work group.
	tr.openState("history:g0", false)
	*tr.open["history:g0"] = true
	tr.openState("workgroup:g0:rsn:0", false)
	*tr.open["workgroup:g0:rsn:0"] = true
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 900,
		ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()

	// Child reasoning sits before a standalone reasoning row so both render.
	tr.SetEntries([]clientui.TranscriptEntry{
		tr.entries[0],
		{
			ID: "g1",
			Turn: &clientui.TranscriptTurn{
				ID: "g1", DurationMS: 2000, DurationKnown: true,
				User: &clientui.TranscriptRow{ID: "u2", Kind: clientui.TranscriptUser, Text: "look again"},
				Work: []clientui.TranscriptRow{
					{ID: "g1:rsn:0", Kind: clientui.TranscriptReasoning, Text: "standalone thought body", DurationMS: 1500},
				},
				Text: &clientui.TranscriptRow{ID: "reply2", Kind: clientui.TranscriptAssistant, Text: "done again"},
			},
		},
	})
	*tr.openState("history:g1", false) = true
	tt.Frame()

	var groupThoughtBtn, soloThoughtBtn ui.Rect
	buttons := 0
	for _, item := range tt.AccessAll() {
		if item.Role == ui.RoleButton && item.Name == "Thought" {
			switch buttons {
			case 0:
				groupThoughtBtn = item.Bounds
			case 1:
				soloThoughtBtn = item.Bounds
			}
			buttons++
		}
	}
	if buttons != 2 {
		t.Fatalf("expected group child thought and standalone thought buttons, got %d", buttons)
	}
	groupBtn, ok := tt.AccessByRole(ui.RoleButton, "Explored 1 item")
	if !ok {
		t.Fatal("group trigger missing")
	}
	// Tool child verb is unique inner text (its button label is "Read pkg/foo.go").
	toolVerb, ok := tt.Find("Read")
	if !ok {
		t.Fatal("child tool verb missing")
	}
	// Group header text sits at groupLeft + icon(16) + gap(8) = +24; child rows
	// sit inside rail at margin(8)+border(1)+pad(16) = +25 from groupLeft. An
	// icon on the child row would push its text a further 24 DIP right.
	wantChildTextX := groupBtn.Bounds.X + 25
	if math.Abs(float64(toolVerb.X-wantChildTextX)) > 1 {
		t.Fatalf("child tool verb X=%v, want %v (no leading icon)", toolVerb.X, wantChildTextX)
	}

	img := tt.Image()
	// In-group child header has no icon and therefore no 8px blank gap after an
	// icon slot; the standalone row (positive control) does have that gap.
	if hasBlankVerticalBand(img, int(groupThoughtBtn.X)+1, int(groupThoughtBtn.X)+34, int(groupThoughtBtn.Y)+3, int(groupThoughtBtn.Y+groupThoughtBtn.H)-3, 7) {
		t.Fatal("in-group child thought still paints an icon followed by an 8px gap")
	}
	if !hasBlankVerticalBand(img, int(soloThoughtBtn.X)+1, int(soloThoughtBtn.X)+34, int(soloThoughtBtn.Y)+3, int(soloThoughtBtn.Y+soloThoughtBtn.H)-3, 7) {
		t.Fatalf("standalone control thought lacks its icon-to-label 8px gap: solo=%+v", soloThoughtBtn)
	}

	if err := tt.Click("Thought"); err != nil {
		t.Fatalf("expand child thought: %v", err)
	}
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	body, ok := tt.Find("inner thought body text")
	if !ok {
		t.Fatalf("expanded child thought body not found: %q", tt.Texts())
	}
	// Body sits flush under its header without the standalone inner rule/indent.
	if math.Abs(float64(body.X-groupThoughtBtn.X)) > 1 {
		t.Fatalf("in-group thought body indented a second time: body.X=%v trigger.X=%v", body.X, groupThoughtBtn.X)
	}
}

func hasBlankVerticalBand(img interface{ At(x, y int) color.Color }, x0, x1, y0, y1, bandW int) bool {
	if y1 <= y0 || x1 <= x0+bandW {
		return false
	}
	bg := img.At(2, 2)
	r0, g0, b0, a0 := bg.RGBA()
	same := func(x, y int) bool {
		r, g, b, a := img.At(x, y).RGBA()
		return r == r0 && g == g0 && b == b0 && a == a0
	}
	for x := x0; x+bandW <= x1; x++ {
		blank := true
		for dx := 0; dx < bandW && blank; dx++ {
			for y := y0; y < y1; y++ {
				if !same(x+dx, y) {
					blank = false
					break
				}
			}
		}
		if blank {
			return true
		}
	}
	return false
}

// A collapsed running consecutive group with no active item (model thinking or
// step gap between commands) still shows the last command's concrete summary
// (never bare aggregate stats); once a new command starts it lends the header
// to that active command; once text follows the group it closes to stats.
func TestTranscriptRunningGroupWithoutActiveItemShowsLastCommand(t *testing.T) {
	tr := newTranscript()
	entry := turnEntry("m0", "run checks", "")
	entry.Turn.Running = true
	entry.Turn.Loading = true
	entry.Turn.Text = nil
	entry.Turn.Work = []clientui.TranscriptRow{
		{ID: "s1", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolShell, Tool: "shell", Command: "echo first", Status: "success",
		}},
		{ID: "s2", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolShell, Tool: "shell", Command: "cd pkg\ngo test ./...", Status: "success",
		}},
	}
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 600,
		ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()

	exactCount := func(text string) int {
		count := 0
		for _, s := range tt.Texts() {
			if s == text {
				count++
			}
		}
		return count
	}
	// Aggregate stats only exists as the trigger's accessible label, not a
	// visible text node while closed and running.
	if got := exactCount("Run 2 commands"); got != 1 {
		t.Fatalf("aggregate occurrences while closed running = %d, want only a11y label: %q", got, tt.Texts())
	}
	if !tt.HasText("cd pkg go test ./...") {
		t.Fatalf("last command summary not visible in collapsed running group: %q", tt.Texts())
	}
	if tt.HasText("echo first") {
		t.Fatalf("non-active earlier command rendered in collapsed group header: %q", tt.Texts())
	}

	// A new command starts: active command replaces last command in preview.
	entry.Turn.Work = append(entry.Turn.Work, clientui.TranscriptRow{
		ID: "s3", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolShell, Tool: "shell", Command: "make verify", Status: "running",
		},
	})
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	tt.Frame()
	if !tt.HasText("make verify") || tt.HasText("cd pkg go test ./...") {
		t.Fatalf("active command did not replace last command in group header: %q", tt.Texts())
	}
}

// When an assistant text follows a consecutive work group while the turn is
// still running, the earlier group is no longer the turn's tail group and its
// collapsed header switches to completed statistics immediately.
func TestTranscriptRunningGroupClosesToStatsWhenTextFollows(t *testing.T) {
	tr := newTranscript()
	entry := turnEntry("m0", "run then write", "")
	entry.Turn.Running = true
	entry.Turn.Loading = true
	entry.Turn.Text = nil
	entry.Turn.Work = []clientui.TranscriptRow{
		{ID: "s1", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolShell, Tool: "shell", Command: "echo one", Status: "success",
		}},
		{ID: "s2", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolShell, Tool: "shell", Command: "make deploy-step", Status: "success",
		}},
		{ID: "txt", Kind: clientui.TranscriptAssistant, Text: "writing results now", Streaming: true},
	}
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 600,
		ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()
	if !tt.HasText("Ran 2 commands") {
		t.Fatalf("non-tail running-turn group did not show completed stats: %q", tt.Texts())
	}
	if tt.HasText("make deploy-step") {
		t.Fatalf("non-tail collapsed group leaked its last command into header: %q", tt.Texts())
	}
}
