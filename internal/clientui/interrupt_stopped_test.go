package clientui_test

import (
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/protocol"
)

func renderTurn(t *testing.T, turn *clientui.TranscriptTurn) *ui.Tester {
	t.Helper()
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(clientui.ThemeFor(false))
		clientui.TranscriptTurnView(c, turn, clientui.TranscriptOptions{})
	}, 720, 320)
	tt.Frame()
	return tt
}

// Invariant: a stopped turn keeps its user bubble in BuildTranscript (item
// consumed, so QueuedInbox is false), skips hidden interrupt marker messages,
// and renders the Stopped header without duration even with partial reply.
func TestBuildTranscriptKeepsStoppedBubbleAndHidesMarker(t *testing.T) {
	t.Parallel()
	proj := clientcore.SessionProjection{
		Messages: []protocol.Message{
			{ID: "u_stop", Role: protocol.MessageRoleUser, Text: "keep this prompt", Status: protocol.MessageStatusComplete},
			{ID: "a_stop", Role: protocol.MessageRoleAssistant, Text: "partial answer text", Status: protocol.MessageStatusComplete},
			{ID: "m_marker", Role: protocol.MessageRoleUser, Text: "[Request interrupted by user]",
				Notice: protocol.NewOptString(protocol.MessageNoticeInterrupt), Status: protocol.MessageStatusComplete},
		},
		TurnTimings: map[string]protocol.TurnTiming{
			"u_stop": {ItemID: "i1", MessageID: "u_stop", Status: protocol.ExecutionStatusInterrupted,
				Started: 1000, Ended: protocol.NewOptInt64(1450)},
		},
	}
	entries := clientui.BuildTranscript(&proj)
	var turns []*clientui.TranscriptTurn
	for _, e := range entries {
		if e.Turn != nil {
			turns = append(turns, e.Turn)
		}
	}
	if len(turns) != 1 {
		t.Fatalf("turns = %d, want 1 (marker message creates no turn)", len(turns))
	}
	turn := turns[0]
	if turn.User == nil || turn.User.Text != "keep this prompt" || !turn.Interrupted || turn.Running {
		t.Fatalf("stopped turn = %+v, want Interrupted non-running with original user bubble", turn)
	}
	tt := renderTurn(t, turn)
	if !tt.HasText("Stopped") || !tt.HasText("keep this prompt") || !tt.HasText("partial answer text") {
		t.Errorf("stopped turn missing rendered label/prompt/reply: %q", tt.Texts())
	}
	if tt.HasText("Worked for") {
		t.Errorf("interrupted history header carried a Worked-for duration: %q", tt.Texts())
	}
}

// Invariant (ZCode ConversationTurnGroup empty-work status): a turn stopped
// before any assistant output still shows Stopped under its user bubble.
func TestStoppedTurnWithZeroAssistantOutputShowsStoppedHeader(t *testing.T) {
	t.Parallel()
	proj := clientcore.SessionProjection{
		Messages: []protocol.Message{
			{ID: "u_zero", Role: protocol.MessageRoleUser, Text: "stop me instantly", Status: protocol.MessageStatusComplete},
		},
		TurnTimings: map[string]protocol.TurnTiming{
			"u_zero": {ItemID: "i1", MessageID: "u_zero", Status: protocol.ExecutionStatusInterrupted,
				Started: 1000, Ended: protocol.NewOptInt64(1010)},
		},
	}
	entries := clientui.BuildTranscript(&proj)
	if len(entries) != 1 || entries[0].Turn == nil {
		t.Fatalf("entries = %+v, want single turn", entries)
	}
	tt := renderTurn(t, entries[0].Turn)
	if !tt.HasText("Stopped") {
		t.Fatalf("zero-output interrupted turn did not render Stopped: %q", tt.Texts())
	}
}

// Invariant (ZCode toolCallRowAdapter cancelled→stopped): a stopped tool card
// renders Stopped and never the red Failed status tag.
func TestStoppedToolCardShowsStoppedNotFailed(t *testing.T) {
	t.Parallel()
	turn := &clientui.TranscriptTurn{
		ID:          "u_t",
		User:        &clientui.TranscriptRow{ID: "u_t", Kind: clientui.TranscriptUser, Text: "run tool"},
		Interrupted: true,
		Work: []clientui.TranscriptRow{{
			ID: "t1", Kind: clientui.TranscriptTool,
			Card: &clientui.ToolCard{
				Family: clientui.ToolShell, Tool: "bash", Command: "sleep 5",
				Status: "stopped", Error: "The tool call was cancelled.",
			},
		}},
	}
	tt := renderTurn(t, turn)
	if !tt.HasText("Stopped") || tt.HasText("Failed") {
		t.Errorf("stopped tool card text = %q, want Stopped and no Failed tag", tt.Texts())
	}
}
