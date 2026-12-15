package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// railSettle advances past the marks' entrance pose (180ms and the frame it
// asks for) and any hover transitions the last pointer move started.
func railSettle(tt *ui.Tester) {
	for range 15 {
		tt.Advance(20 * time.Millisecond)
		tt.Frame()
	}
}

// railPixel reads the painted red channel at one point; the bars are gray,
// so one channel carries the whole color.
func railPixel(t *testing.T, tt *ui.Tester, x, y float32) int {
	t.Helper()
	r, _, _, _ := tt.Image().At(int(x), int(y)).RGBA()
	return int(r >> 8)
}

// railBarRow is a bar's center row: full height except the rounded ends.
func railBarRow(mark ui.Rect) float32 { return mark.Y + 5 }

// railBarExtent measures how far a mark's bar paints from its left edge:
// the last column at the bar's center row still holding a bar tone. The
// card's shadow and the page stay well above the bar tones, so the scan
// reads the bar alone.
func railBarExtent(t *testing.T, tt *ui.Tester, mark ui.Rect) float32 {
	t.Helper()
	last := float32(0)
	for x := float32(0); x < mark.W; x++ {
		if railPixel(t, tt, mark.X+x, railBarRow(mark)) < 200 {
			last = x + 1
		}
	}
	return last
}

// wireRailRunningSync is a two-turn session whose newest turn is still
// streaming: the query map shows while the reply works.
func wireRailRunningSync() string {
	return `{
	  "session": {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	    "title":"Wire test","status":"busy","agentID":"build","model":"openai/gpt-test","depth":0,"created":5,"updated":9},
	  "watermark": 100,
	  "messages": [
	    {"id":"msg_rail_u0","role":"user","text":"first fix","status":"complete","created":5},
	    {"id":"msg_rail_a0","role":"assistant","text":"first reply","status":"complete","created":6},
	    {"id":"msg_rail_u1","role":"user","text":"second fix","status":"complete","created":7},
	    {"id":"msg_rail_a1","role":"assistant","text":"","status":"streaming","created":8}
	  ],
	  "inbox": [],
	  "questions": [],
	  "todos": [],
	  "compactions": [],
	  "streaming": {"messageID":"msg_rail_a1","text":"streaming half a reply"}
	}`
}

// wireRailLongPromptSync puts a 300-character prompt in the second turn so
// the hover card meets the reference's 220-character cap.
func wireRailLongPromptSync() string {
	long := strings.Repeat("字", 300)
	return `{
	  "session": {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	    "title":"Wire test","status":"idle","depth":0,"created":5,"updated":9},
	  "watermark": 100,
	  "messages": [
	    {"id":"msg_rail_u0","role":"user","text":"first fix","status":"complete","created":5},
	    {"id":"msg_rail_a0","role":"assistant","text":"first reply","status":"complete","created":6},
	    {"id":"msg_rail_u1","role":"user","text":"` + long + `","status":"complete","created":7},
	    {"id":"msg_rail_a1","role":"assistant","text":"second reply","status":"complete","created":8}
	  ],
	  "inbox": [],
	  "questions": [],
	  "todos": [],
	  "compactions": []
	}`
}

// The query map rides over the transcript's left edge, not in a reserved
// column: the marks sit 12 in from the transcript root (left-3) on 10-high
// hit rows (h-2.5, the rail's estimateSize 10), the idle bar is the 8-wide
// subtlest line at 0.58 (effective #171717 at 0.232 over the page), and the
// scroll-tracked active bar shows in the foreground color at 0.9. Scrolled
// to the top, the first turn is the active one.
// (Reference: ConversationTurnNavigator.tsx:150-157,255-274 and
// resolveConversationTurnNavigatorBarVisualState's idle and muted tones.)
func TestTranscriptRailAnchorsIdleAndActiveBars(t *testing.T) {
	h := newDesktopHarnessWith(t, wireManyMessagesSync(12))
	tt := h.tt
	railSettle(tt)
	h.d.transcript.list.ScrollTo(0, ui.Start)
	railSettle(tt)

	first, ok := tt.Find("Jump to query 1")
	if !ok {
		t.Fatal("the first mark is missing")
	}
	second, ok := tt.Find("Jump to query 2")
	if !ok {
		t.Fatal("the second mark is missing")
	}
	// The mark rides 12 in from the root's left edge; the root spans the
	// content column beside the sidebar.
	rootLeft := float32(sidebarWidth)
	if d := first.X - (rootLeft + clientui.TranscriptRailLeft); d < -0.5 || d > 0.5 {
		t.Errorf("mark x = %.1f, want %.1f (left-3 over the root)", first.X, rootLeft+clientui.TranscriptRailLeft)
	}
	if first.W != clientui.TranscriptRailWidth || first.H != clientui.TranscriptRailPitch {
		t.Errorf("mark hit row = %.1f×%.1f, want 24×10 (w-6 h-2.5)", first.W, first.H)
	}
	if d := second.Y - first.Y; d != clientui.TranscriptRailPitch {
		t.Errorf("mark pitch = %.1f, want 10", d)
	}

	// The active mark, in the foreground color at 0.9.
	active := railPixel(t, tt, first.X+4, railBarRow(first))
	if active < 41 || active > 50 {
		t.Errorf("active bar red = %d, want ~46 (#171717 at 0.9)", active)
	}
	// The idle mark, the subtlest line at 0.58: #171717 at 0.232 over the
	// page.
	idle := railPixel(t, tt, second.X+4, railBarRow(second))
	if idle < 192 || idle > 200 {
		t.Errorf("idle bar red = %d, want ~196 (#171717 at 0.40×0.58)", idle)
	}
	// The idle bar ends at 8 wide; the rounded ends' half-covered columns
	// read past the tone, so the extent lands a column short.
	if extent := railBarExtent(t, tt, second); extent < 6.5 || extent > 9.5 {
		t.Errorf("idle bar extent = %.1f, want 8 (w-2)", extent)
	}
	// The rail-driven inset reserves the rail's hit zone: the message
	// column sits at 48, not the old 72.
	if got := h.d.transcript.inset; got != clientui.TranscriptRailInset {
		t.Errorf("rail-visible inset = %.0f, want 48 (--conversation-inset)", got)
	}

	// The dark theme's tones: the muted step at half alpha over the
	// near-black page (zai dark neutral-300 at 0.30), and the active bar in
	// the near-white foreground at 0.9.
	tt.SetDark(true)
	railSettle(tt)
	first, ok = tt.Find("Jump to query 1")
	if !ok {
		t.Fatal("the first mark is missing in the dark theme")
	}
	second, ok = tt.Find("Jump to query 2")
	if !ok {
		t.Fatal("the second mark is missing in the dark theme")
	}
	darkActive := railPixel(t, tt, first.X+4, railBarRow(first))
	if darkActive < 218 || darkActive > 228 {
		t.Errorf("dark active bar red = %d, want ~223 (#f5f5f5 at 0.9)", darkActive)
	}
	darkIdle := railPixel(t, tt, second.X+4, railBarRow(second))
	if darkIdle < 51 || darkIdle > 61 {
		t.Errorf("dark idle bar red = %d, want ~56 (#d4d4d4 at 0.30×0.58)", darkIdle)
	}
}

// wireRailPreambleSync opens the session with an assistant message before
// any prompt: a subagent result or a background notice forming a turn of
// its own.
func wireRailPreambleSync() string {
	return `{
	  "session": {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	    "title":"Wire test","status":"idle","depth":0,"created":5,"updated":9},
	  "watermark": 100,
	  "messages": [
	    {"id":"msg_rail_pre","role":"assistant","text":"background notice","status":"complete","created":4},
	    {"id":"msg_rail_u0","role":"user","text":"first fix","status":"complete","created":5},
	    {"id":"msg_rail_a0","role":"assistant","text":"first reply","status":"complete","created":6},
	    {"id":"msg_rail_u1","role":"user","text":"second fix","status":"complete","created":7},
	    {"id":"msg_rail_a1","role":"assistant","text":"second reply","status":"complete","created":8}
	  ],
	  "inbox": [],
	  "questions": [],
	  "todos": [],
	  "compactions": []
	}`
}

// The query map marks the user's queries only: a turn that opens the
// session without a prompt (a subagent result or a background notice) is
// no query and gets no mark, as the reference's directory builds its items
// from realUser rows alone.
// (Reference: buildConversationTurnNavigatorItems's realUserInputs filter.)
func TestTranscriptRailMarksOnlyUserQueries(t *testing.T) {
	h := newDesktopHarnessWith(t, wireRailPreambleSync())
	tt := h.tt
	railSettle(tt)
	if _, ok := tt.Find("Jump to query 1"); !ok {
		t.Fatal("the first query's mark is missing")
	}
	if _, ok := tt.Find("Jump to query 2"); !ok {
		t.Fatal("the second query's mark is missing")
	}
	if _, ok := tt.Find("Jump to query 3"); ok {
		t.Fatal("the assistant-only opening turn got a mark")
	}
}

// A single-turn session keeps the query map hidden until the second turn,
// and its inset stays at the reference's resting 16.
func TestTranscriptRailWaitsForTwoTurns(t *testing.T) {
	h := newDesktopHarnessWith(t, wireManyMessagesSync(1))
	tt := h.tt
	railSettle(tt)
	if _, ok := tt.Find("Jump to query 1"); ok {
		t.Fatal("the query map showed for a single-turn session")
	}
	if got := h.d.transcript.inset; got != clientui.TranscriptInset {
		t.Errorf("resting inset = %.0f, want 16", got)
	}
}

// The mark under the pointer raises the reference's mountain: its bar
// grows to the full 24 in the foreground color, the neighbor at distance 1
// to 20.4 at 0.86 (effective 0.344), the one at distance 2 to 15 at 0.72
// (effective 0.288), and everything past distance 3 idles. The hover card
// shows over the hovered mark, so its shadow rides the neighbors' rows:
// the tone windows here carry room for it.
// (Reference: ConversationTurnNavigator.tsx:172-178,266-274 and the bar
// visual state's peak, near and mid tones.)
func TestTranscriptRailRaisesTheHoverMountain(t *testing.T) {
	h := newDesktopHarnessWith(t, wireManyMessagesSync(12))
	tt := h.tt
	railSettle(tt)
	h.d.transcript.list.ScrollTo(0, ui.Start)
	railSettle(tt)
	third, ok := tt.Find("Jump to query 3")
	if !ok {
		t.Fatal("the third mark is missing")
	}
	tt.Move(third.X+third.W/2, third.Y+third.H/2)
	railSettle(tt)

	// The peak: the full 24-wide bar in the foreground color.
	peak := railPixel(t, tt, third.X+4, railBarRow(third))
	if peak < 19 || peak > 27 {
		t.Errorf("peak bar red = %d, want ~23 (#171717 at 1)", peak)
	}
	if extent := railBarExtent(t, tt, third); extent < 22.5 || extent > 25.5 {
		t.Errorf("peak bar extent = %.1f, want 24 (scaleX 3)", extent)
	}
	// The near neighbors at distance 1 on both sides, 20.4 wide at 0.86
	// over the subtlest color; the card's shadow deepens the sampled pixel
	// a step.
	near, ok := tt.Find("Jump to query 2")
	if !ok {
		t.Fatal("the second mark is missing")
	}
	nearBar := railPixel(t, tt, near.X+8, railBarRow(near))
	if nearBar < 163 || nearBar > 177 {
		t.Errorf("near bar red = %d, want ~171 (#171717 at 0.40×0.86)", nearBar)
	}
	if extent := railBarExtent(t, tt, near); extent < 19 || extent > 22 {
		t.Errorf("near bar extent = %.1f, want 20.4 (scaleX 2.55)", extent)
	}
	nearRight, ok := tt.Find("Jump to query 4")
	if !ok {
		t.Fatal("the fourth mark is missing")
	}
	if extent := railBarExtent(t, tt, nearRight); extent < 19 || extent > 22 {
		t.Errorf("right near extent = %.1f, want 20.4", extent)
	}
	// The mid neighbors at distance 2, 15 wide at 0.72.
	mid, ok := tt.Find("Jump to query 5")
	if !ok {
		t.Fatal("the fifth mark is missing")
	}
	midBar := railPixel(t, tt, mid.X+6, railBarRow(mid))
	if midBar < 177 || midBar > 189 {
		t.Errorf("mid bar red = %d, want ~183 (#171717 at 0.40×0.72)", midBar)
	}
	if extent := railBarExtent(t, tt, mid); extent < 13.5 || extent > 16.5 {
		t.Errorf("mid bar extent = %.1f, want 15 (scaleX 1.875)", extent)
	}
	// Distance 3 and past idle: the subtlest 0.58 line, still 8 wide.
	far, ok := tt.Find("Jump to query 7")
	if !ok {
		t.Fatal("the seventh mark is missing")
	}
	farBar := railPixel(t, tt, far.X+4, railBarRow(far))
	if farBar < 190 || farBar > 202 {
		t.Errorf("distance-4 bar red = %d, want ~196 (idle)", farBar)
	}
	if extent := railBarExtent(t, tt, far); extent < 6.5 || extent > 10.5 {
		t.Errorf("distance-4 bar extent = %.1f, want 8 (idle)", extent)
	}
}

// The hover card rides 8 right of the mark on the popover surface, and a
// prompt past the reference's 220 characters ends with the ellipsis.
// (Reference: HoverCardContent side right sideOffset 8, w-80 p-3, and
// buildPreviewText's cap.)
func TestTranscriptRailHoverCardPreviewsTheQuery(t *testing.T) {
	h := newDesktopHarnessWith(t, wireRailLongPromptSync())
	tt := h.tt
	railSettle(tt)
	mark, ok := tt.Find("Jump to query 2")
	if !ok {
		t.Fatal("the second mark is missing")
	}
	tt.Move(mark.X+mark.W/2, mark.Y+mark.H/2)
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if !tt.HasText("second reply") {
		t.Fatalf("the card never showed the reply: %q", tt.Texts())
	}
	// The 300-character prompt truncates at 220 with the ellipsis: the
	// card's own text node is exactly the capped form (the conversation
	// bubble renders the full prompt, so HasText alone cannot tell them
	// apart).
	long := strings.Repeat("字", 217)
	truncated := false
	for _, text := range tt.Texts() {
		if text == long+"..." {
			truncated = true
			break
		}
	}
	if !truncated {
		t.Errorf("the card did not cap the prompt at 220 characters with the ellipsis")
	}
	user, ok := tt.Find(long + "...")
	if !ok {
		t.Fatal("the card's prompt text is missing")
	}
	// The text sits 12 inside a card whose left edge is 8 right of the
	// mark: 24+8+12 in from the mark.
	want := mark.X + mark.W + clientui.TranscriptHoverCardOffset + clientui.TranscriptHoverCardPadding
	if d := user.X - want; d < -1 || d > 1 {
		t.Errorf("card text x = %.1f, want %.1f (sideOffset 8 at p-3)", user.X, want)
	}
	// The card carries its own opaque surface, a step off the page: the
	// popover's white against the near-white page (the reference's
	// bg-popover).
	surface := railPixel(t, tt, mark.X+mark.W+clientui.TranscriptHoverCardOffset+clientui.TranscriptHoverCardWidth-12, mark.Y+6)
	if surface < 253 {
		t.Errorf("card surface red = %d, want the popover's ~255 over the page's 248", surface)
	}
}

// The marks enter with the reference's pose: the frame the rail mounts,
// its bars are still faded out (opacity 0, 6 left of their place), and
// they ride in over the following frames. (Reference: the
// zcode-turn-navigator-enter animation, 180ms ease-out.)
func TestTranscriptRailMarksEnterWithAPose(t *testing.T) {
	h := newDesktopHarnessWith(t, wireManyMessagesSync(12))
	tt := h.tt
	tt.Frame()
	mark, ok := tt.Find("Jump to query 2")
	if !ok {
		t.Fatal("the second mark is missing on the rail's first frame")
	}
	if got := railPixel(t, tt, mark.X+4, railBarRow(mark)); got < 244 {
		t.Errorf("the bar painted on the mount frame: red %d, want the page's ~248 (fade 1)", got)
	}
	railSettle(tt)
	mark, ok = tt.Find("Jump to query 2")
	if !ok {
		t.Fatal("the second mark is missing after the entrance")
	}
	if got := railPixel(t, tt, mark.X+4, railBarRow(mark)); got > 240 {
		t.Errorf("the bar never faded in: red %d, want a tone off the page", got)
	}
}

// A running turn's newest mark keeps the 0.72 opacity floor while it idles:
// #171717 at 0.40×0.72 over the page, a step above the idle 0.58.
// (Reference: ConversationTurnNavigator.tsx:266-271's running branch.)
func TestTranscriptRailRunningMarkKeepsTheFloor(t *testing.T) {
	h := newDesktopHarnessWith(t, wireRailRunningSync())
	tt := h.tt
	railSettle(tt)
	idle, ok := tt.Find("Jump to query 1")
	if !ok {
		t.Fatal("the first mark is missing")
	}
	running, ok := tt.Find("Jump to query 2")
	if !ok {
		t.Fatal("the second mark is missing")
	}
	floor := railPixel(t, tt, running.X+4, railBarRow(running))
	if floor < 179 || floor > 187 {
		t.Errorf("running mark red = %d, want ~183 (0.40×0.72 floor)", floor)
	}
	// With every turn in view the first one is the scroll-tracked active
	// mark: the foreground color at 0.9, above the running floor.
	rest := railPixel(t, tt, idle.X+4, railBarRow(idle))
	if rest < 41 || rest > 50 {
		t.Errorf("active mark red = %d, want ~46 (#171717 at 0.9)", rest)
	}
}

// A rail click lands the turn at the viewport's top: an unmounted turn
// scrolls straight there (the reference mounts it without animation
// first), and a mounted one glides until it settles there.
// (Reference: ConversationTimeline.tsx:1509-1548.)
func TestTranscriptRailJumpsToTheTurn(t *testing.T) {
	h := newDesktopHarnessWith(t, wireManyMessagesSync(12))
	tt := h.tt
	railSettle(tt)
	if err := tt.Click("Jump to query 1"); err != nil {
		t.Fatalf("click the first mark: %v", err)
	}
	railSettle(tt)
	if first, _ := h.d.transcript.list.Visible(); first != 0 {
		t.Fatalf("the first visible entry after the jump = %d, want 0", first)
	}

	// A mounted target lands the same way: MyGo's List has no smooth scroll
	// of its own (its ListState scrolls by rows at once, an element's
	// reveal glide does not move a List, and a tracked scroll write during
	// the build is reset), so the jump matches the reference's reduced-
	// motion path and lands straight there.
	if err := tt.Click("Jump to query 3"); err != nil {
		t.Fatalf("click the third mark: %v", err)
	}
	railSettle(tt)
	if first, _ := h.d.transcript.list.Visible(); first != 2 {
		t.Fatalf("the jump to the third turn landed on %d, want 2", first)
	}
}

// The rail taller than its 96-DIP-capped box scrolls, and it follows the
// active mark as little as shows it whole: pinned to the newest turn the
// rail sits scrolled down, and a jump to the oldest mark walks it back.
// (Reference: ConversationTurnNavigator.tsx:125-137's scrollToIndex.)
func TestTranscriptRailFollowsTheActiveMark(t *testing.T) {
	h := newDesktopHarnessWith(t, wireManyMessagesSync(120))
	tt := h.tt
	railSettle(tt)
	if y := h.d.transcript.railScroll.Y; y <= 0 {
		t.Fatalf("the rail did not scroll to the active mark: Y = %.1f", y)
	}
	h.d.transcript.jumpToTurn(0)
	railSettle(tt)
	if y := h.d.transcript.railScroll.Y; y != 0 {
		t.Errorf("the rail did not walk back to the oldest mark: Y = %.1f", y)
	}
}
