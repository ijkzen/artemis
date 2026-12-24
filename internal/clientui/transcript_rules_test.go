package clientui_test

import (
	"strings"
	"testing"
	"time"

	"github.com/go-faster/jx"
	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/protocol"
)

// While running, assistant text between tool calls stays inside Work as a group
// boundary: the two tool runs on either side never merge across it and split.
func TestBuildTranscriptDoesNotMergeGroupsAcrossRunningText(t *testing.T) {
	t.Parallel()
	proj := clientcore.SessionProjection{
		Messages: []protocol.Message{
			{
				ID: "u1", Role: "user", Text: "check", Status: "complete", Created: 1700000000000,
			},
			{
				ID: "a1", Role: "assistant", Text: "", Status: "complete", Created: 1700000001000,
				ToolCalls: []protocol.ToolCall{{
					ToolCallID: "c1", Tool: "read", Status: "success",
					Input: protocol.NewOptToolCallInput(protocol.ToolCallInput{"path": jx.Raw(`"a.go"`)}),
				}},
			},
			{
				ID: "a2", Role: "assistant", Text: "prose between two tools", Status: "streaming", Created: 1700000002000,
				ToolCalls: []protocol.ToolCall{{
					ToolCallID: "c2", Tool: "read", Status: "running",
					Input: protocol.NewOptToolCallInput(protocol.ToolCallInput{"path": jx.Raw(`"b.go"`)}),
				}},
			},
		},
		Execution: &protocol.ExecutionState{ID: "exec1", Status: protocol.ExecutionStatusRunning, Started: 1700000000000},
	}
	turn := clientui.BuildTranscript(&proj)[0].Turn
	if turn.Text != nil || !turn.Running {
		t.Fatalf("running turn = Text:%+v Running:%v, want all text in Work", turn.Text, turn.Running)
	}
	groups := clientui.GroupTranscriptWork(turn.Work)
	// Work is [tool c1, text, tool c2]: three separate rows/groups. If text were
	// hoisted to turn.Text, Work would be [tool c1, tool c2] and collapse into
	// one two-tool summary group — the flicker this guards against.
	if len(groups) != 3 {
		t.Fatalf("groups = %d (%+v), want [tool, text, tool] without merging across text", len(groups), groups)
	}
	ids := make([]string, len(turn.Work))
	for i, r := range turn.Work {
		ids[i] = r.ID
	}
	if strings.Join(ids, ",") != "a1:tool:c1,a2,a2:tool:c2" {
		t.Fatalf("row order = %v, want tool, text, following tool in row order", ids)
	}
}

// Per-turn TurnTimings drive Running, Failed, StartedAt and DurationMS: two
// turns inside one execution do not borrow execution-level start times, and a
// trailing notice after the running turn never steals Running.
func TestBuildTranscriptAttributesTurnTimingsPerTurn(t *testing.T) {
	t.Parallel()
	nowMS := time.Now().UnixMilli()
	t0 := nowMS - 30_000
	proj := clientcore.SessionProjection{
		Messages: []protocol.Message{
			{ID: "u1", Role: "user", Text: "one", Status: "complete", Created: t0},
			{ID: "a1", Role: "assistant", Text: "reply one", Status: "complete", Created: t0 + 1000},
			{ID: "u2", Role: "user", Text: "two", Status: "complete", Created: t0 + 20_000},
			{ID: "a2", Role: "assistant", Text: "partial two", Status: "complete", Created: t0 + 21_000},
		},
		Execution: &protocol.ExecutionState{ID: "exec1", Status: protocol.ExecutionStatusRunning, Started: t0},
		TurnTimings: map[string]protocol.TurnTiming{
			"u1": {ItemID: "u1", MessageID: "u1", Status: protocol.ExecutionStatusSucceeded,
				Started: t0, Ended: protocol.NewOptInt64(t0 + 12_345)},
			"u2": {ItemID: "u2", MessageID: "u2", Status: protocol.ExecutionStatusRunning, Started: t0 + 20_000},
		},
		Compactions: []protocol.Compaction{{
			ID: "cmp1", Created: nowMS - 100, Summary: "compact",
		}},
	}
	entries := clientui.BuildTranscript(&proj)
	var first, second *clientui.TranscriptTurn
	lastIsNotice := false
	for i, e := range entries {
		if e.Turn != nil {
			switch e.Turn.ID {
			case "u1":
				first = e.Turn
			case "u2":
				second = e.Turn
			}
			lastIsNotice = false
		} else if e.Notice != nil {
			lastIsNotice = true
		}
		_ = i
	}
	if first == nil || second == nil {
		t.Fatalf("turns missing from entries %+v", entries)
	}
	if first.Running || first.DurationMS != 12_345 || !first.DurationKnown || first.Text == nil || first.Text.Text != "reply one" {
		t.Errorf("first turn = %+v, want closed 12.345s turn with reply outside work", first)
	}
	if !second.Running || !second.Loading || second.StartedAt != t0+20_000 {
		t.Errorf("second turn = %+v, want running timing turn even with notice after it", second)
	}
	if second.DurationMS < 5_000 || second.DurationMS > 15_000 {
		t.Errorf("second turn duration = %dms, want ~10s from its own start (not exec start's 30s)", second.DurationMS)
	}
	if !lastIsNotice {
		t.Errorf("expected trailing compaction notice after the turns to exercise notice-at-end case")
	}
}

// The bottom Working indicator is suppressed by pending permissions, pending
// questions, and active compaction, while the turn stays Running. Once the ask
// clears, Loading returns with full wall-clock elapsed (ZCode does not pause).
func TestTranscriptLoadingHiddenDuringAsksAndCompaction(t *testing.T) {
	t.Parallel()
	start := time.Now().Add(-15 * time.Second).UnixMilli()
	base := func() clientcore.SessionProjection {
		return clientcore.SessionProjection{
			Messages: []protocol.Message{
				{ID: "u1", Role: "user", Text: "work", Status: "complete", Created: start},
			},
			TurnTimings: map[string]protocol.TurnTiming{
				"u1": {ItemID: "u1", MessageID: "u1", Status: protocol.ExecutionStatusRunning, Started: start},
			},
		}
	}
	for _, tc := range []struct {
		name        string
		mutate      func(*clientcore.SessionProjection)
		wantLoading bool
	}{
		{"running and unblocked", func(p *clientcore.SessionProjection) {}, true},
		{"permission pending", func(p *clientcore.SessionProjection) {
			p.Permissions = []protocol.PermissionRequest{{ToolCallID: "call_1"}}
		}, false},
		{"question pending", func(p *clientcore.SessionProjection) {
			p.Questions = []protocol.Question{{ID: "q1"}}
		}, false},
		{"compaction active", func(p *clientcore.SessionProjection) {
			p.Compacting = &clientcore.ActiveCompaction{Started: start}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			proj := base()
			tc.mutate(&proj)
			turn := clientui.BuildTranscript(&proj)[0].Turn
			if !turn.Running {
				t.Fatalf("turn dropped Running while asks/compaction active: %+v", turn)
			}
			if turn.Loading != tc.wantLoading {
				t.Fatalf("Loading = %v, want %v", turn.Loading, tc.wantLoading)
			}
			if turn.DurationMS < 14_000 {
				t.Fatalf("DurationMS = %d, want full wall clock including any wait", turn.DurationMS)
			}
		})
	}
}

// A tool whose permission ask is still open breaks consecutive work groups and
// is marked PendingApproval on its card.
func TestGroupTranscriptWorkBreaksOnPendingApproval(t *testing.T) {
	t.Parallel()
	proj := clientcore.SessionProjection{
		Messages: []protocol.Message{
			{ID: "u1", Role: "user", Text: "run", Status: "complete", Created: 1700000000000},
			{ID: "a1", Role: "assistant", Status: "complete", Created: 1700000001000,
				ToolCalls: []protocol.ToolCall{
					{ToolCallID: "c1", Tool: "shell", Status: "success"},
					{ToolCallID: "c2", Tool: "shell", Status: "running"},
					{ToolCallID: "c3", Tool: "shell", Status: "success"},
				}},
		},
		Permissions: []protocol.PermissionRequest{{ToolCallID: "c2"}},
	}
	turn := clientui.BuildTranscript(&proj)[0].Turn
	groups := clientui.GroupTranscriptWork(turn.Work)
	if len(groups) != 3 {
		t.Fatalf("groups = %d, want pending-approval tool to break three shells apart", len(groups))
	}
	if !turn.Work[1].Card.PendingApproval || turn.Work[0].Card.PendingApproval {
		t.Fatalf("PendingApproval flags not set on the asked tool alone: %+v", turn.Work)
	}
}
