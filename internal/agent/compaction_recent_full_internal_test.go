package agent

import (
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// Invariant: tool outputs inside <recent-context> (the kept segment after a
// compaction) are preserved verbatim and never cut at the 1,250-rune summary
// preview limit, while the chosen window still respects the keep budget.
func TestSplitConversationKeepsRecentToolOutputsWhole(t *testing.T) {
	t.Parallel()

	sentinel := "UNIQUE_TAIL_SENTINEL_98765"
	bigOutput := strings.Repeat("x", 6000) + sentinel
	messages := []state.Message{
		userMessage("u_old", "old question"),
		assistantMessage("a_old", "old answer"),
		userMessage("u_recent", "recent question"),
		assistantMessage("a_tool", ""),
	}
	exchanges := []state.ToolExchange{{
		MessageID: "a_tool", ToolCallID: "c1", Tool: "shell", Input: []byte(`{"command":"cat big.log"}`),
		Status: "completed", Content: []protocol.ToolContentPart{{Type: "text", Text: bigOutput}},
	}}
	snapshot := &conversationSnapshot{
		messages: messages, exchanges: exchanges,
		seqs: map[string]int64{}, notices: map[string]string{},
	}
	r := &Runtime{}

	fullSize := estimateTextTokens(bigOutput)
	keep := fullSize + 500
	split := r.splitConversation(snapshot, r.activeHistory(snapshot), keep)
	if split == nil {
		t.Fatal("splitConversation returned nil")
	}
	if !strings.Contains(split.recent, sentinel) {
		t.Fatalf("recent-context tool output was truncated (len=%d, want tail sentinel present)", len(split.recent))
	}
	if got := estimateTextTokens(split.recent); got > keep {
		t.Errorf("recent-context token estimate %d exceeds keep budget %d", got, keep)
	}

	// With a budget smaller than the big output, the whole exchange moves to
	// olderItems instead of being cut mid-result into <recent-context>.
	tinyKeep := int64(40)
	tight := r.splitConversation(snapshot, r.activeHistory(snapshot), tinyKeep)
	if tight == nil {
		t.Fatal("tight splitConversation returned nil")
	}
	if strings.Contains(tight.recent, "\n[truncated]") {
		t.Errorf("recent-context still contains truncated tool output: %q", tight.recent)
	}
}
