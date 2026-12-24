package clientui_test

import (
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/go-faster/jx"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/protocol"
)

// TestBuildTranscriptCarriesACommandBadge proves the transcript's user row
// carries the command the server expanded the prompt from: the stored text
// is the expansion, so the badge reads the projection's source map.
func TestBuildTranscriptCarriesACommandBadge(t *testing.T) {
	t.Parallel()
	proj := transcriptProjection()
	proj.CommandSources = map[protocol.ID]string{"u1": "review"}
	entries := clientui.BuildTranscript(&proj)
	turn := entries[0].Turn
	if turn == nil || turn.User == nil || turn.User.Command != "review" {
		t.Fatalf("first turn = %+v, want the command badge source", entries[0])
	}
	// A message the server did not expand carries none.
	if turn := entries[2].Turn; turn == nil || turn.User == nil || turn.User.Command != "" {
		t.Fatalf("second turn = %+v, want no badge source", entries[2])
	}
}

// An automation prompt source marks the row as scheduled rather than a slash
// command, and the prompt row renders the scheduled-task origin above the text.
func TestBuildTranscriptMarksAutomationSourceAndRendersOrigin(t *testing.T) {
	t.Parallel()
	proj := transcriptProjection()
	proj.CommandSources = map[protocol.ID]string{
		"u1": clientcore.AutomationSourcePrefix + "aut_1:1700000000000",
	}
	entries := clientui.BuildTranscript(&proj)
	turn := entries[0].Turn
	if turn == nil || turn.User == nil || !turn.User.Automation || turn.User.Command != "" {
		t.Fatalf("first turn = %+v, want an automation source without a command badge", entries[0])
	}
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(clientui.ThemeFor(false))
		clientui.TranscriptTurnView(c, &clientui.TranscriptTurn{
			ID: "msg_auto",
			User: &clientui.TranscriptRow{
				ID: "msg_auto", Kind: clientui.TranscriptUser, Text: "Scheduled prompt",
				Automation: true,
			},
		}, clientui.TranscriptOptions{})
	}, 400, 200)
	tt.Frame()
	if !tt.HasText("Sent by scheduled task") {
		t.Fatalf("automation origin badge missing: %q", tt.Texts())
	}
	origin, ok := tt.Access("Sent by scheduled task")
	if !ok {
		t.Fatalf("automation origin is not accessible: %q", tt.Texts())
	}
	prompt, ok := tt.Access("Scheduled prompt")
	if !ok {
		t.Fatalf("prompt bubble missing: %q", tt.Texts())
	}
	if origin.Bounds.Y >= prompt.Bounds.Y {
		t.Errorf("origin %+v is not above the prompt bubble %+v", origin.Bounds, prompt.Bounds)
	}
}

// The prompt bubble renders its mention tokens: the skill's title-cased
// label shows, and a plain prompt keeps its text alone.
func TestTranscriptPromptRendersMentionTokens(t *testing.T) {
	t.Parallel()
	turn := &clientui.TranscriptTurn{
		ID: "msg_1",
		User: &clientui.TranscriptRow{
			ID:   "msg_1",
			Kind: clientui.TranscriptUser,
			Text: "$go-review fix it",
		},
	}
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(clientui.ThemeFor(false))
		clientui.TranscriptTurnView(c, turn, clientui.TranscriptOptions{})
	}, 400, 200)
	tt.Frame()
	if !tt.HasText("Go Review") {
		t.Fatalf("the skill token is missing its title: %q", tt.Texts())
	}
	if !tt.HasText("fix it") {
		t.Fatalf("the text around the token is missing: %q", tt.Texts())
	}
}

// transcriptProjection builds one projection with two turns: the first
// carries reasoning, a read, and an earlier text that must fold; the second
// is the streaming turn.
func transcriptProjection() clientcore.SessionProjection {
	input := protocol.ToolCallInput{"path": jx.Raw(`"tracked.txt"`)}
	return clientcore.SessionProjection{
		Messages: []protocol.Message{
			{ID: "u1", Role: "user", Text: "inspect the fixture", Status: "complete", Created: 1000},
			{ID: "a1", Role: "assistant", Text: "first draft", Status: "complete", Created: 1500,
				Reasoning: []protocol.MessageReasoning{{Text: "the failure is here"}},
				ToolCalls: []protocol.ToolCall{{
					ToolCallID: "call_read", Tool: "read", Status: "success",
					Input:      protocol.NewOptToolCallInput(input),
					Content:    []protocol.ToolContent{{Type: "text", Text: protocol.NewOptString("Read file tracked.txt, lines 1-1\n1: original")}},
					DurationMs: protocol.NewOptInt64(12),
					Title:      protocol.NewOptString("Read tracked.txt"),
				}},
			},
			{ID: "a2", Role: "assistant", Text: "done: inspected", Status: "complete", Created: 2000},
			{ID: "u2", Role: "user", Text: "summarize the change", Status: "complete", Created: 3000},
			{ID: "a3", Role: "assistant", Status: "streaming", Created: 4000},
		},
		Streaming: &protocol.ActiveMessage{MessageID: "a3", Text: "streaming half a reply"},
		Compactions: []protocol.Compaction{{
			ID: "cmp1", FirstKeptMessageID: "u2", SummarizedThroughMessageID: "a1",
		}},
	}
}

// While a compaction runs the transcript appends the running marker the
// reference renders as a divider with a shimmering "Compressing context"
// label (no completed icon).
func TestBuildTranscriptShowsRunningCompactionNotice(t *testing.T) {
	t.Parallel()

	proj := clientcore.SessionProjection{
		Messages: []protocol.Message{
			{ID: "u1", Role: "user", Text: "compact me", Status: "complete", Created: 1000},
			{ID: "a1", Role: "assistant", Text: "done", Status: "complete", Created: 1500},
		},
		Compacting: &clientcore.ActiveCompaction{Trigger: protocol.CompactionTriggerManual, Started: 2000},
	}
	entries := clientui.BuildTranscript(&proj)
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want the turn and the running notice", len(entries))
	}
	notice := entries[1].Notice
	if notice == nil || !notice.Running || notice.Key != "transcript.compacting" || notice.ID != "cmp:active" {
		t.Fatalf("running notice = %+v, want the compacting notice", notice)
	}

	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(clientui.ThemeFor(false))
		clientui.TranscriptNoticeView(c, notice, clientui.TranscriptOptions{})
	}, 480, 120)
	tt.Frame()
	if !tt.HasText("Compressing context") {
		t.Fatalf("the running notice text is missing: %q", tt.Texts())
	}
	if _, ok := tt.AccessByRole(ui.RoleStatus, "Compressing context"); !ok {
		t.Errorf("the running notice is not a status named Compressing context: %+v", tt.AccessAll())
	}
}

// A manual compaction that runs after the latest exchange renders its
// completed marker at the end of the transcript, where the running marker
// was, rather than back at the summarized boundary off screen.
func TestBuildTranscriptPlacesCompletedCompactionAtTriggerTime(t *testing.T) {
	t.Parallel()

	proj := clientcore.SessionProjection{
		Messages: []protocol.Message{
			{ID: "u1", Role: "user", Text: "first", Status: "complete", Created: 1000},
			{ID: "a1", Role: "assistant", Text: "first answer", Status: "complete", Created: 1500},
			{ID: "u2", Role: "user", Text: "second", Status: "complete", Created: 2000},
			{ID: "a2", Role: "assistant", Text: "second answer", Status: "complete", Created: 2500},
		},
		Compactions: []protocol.Compaction{{
			ID:                         "cmp_manual",
			Trigger:                    protocol.CompactionTriggerManual,
			FirstKeptMessageID:         "u2",
			SummarizedThroughMessageID: "a1",
			Created:                    3000,
		}},
	}
	entries := clientui.BuildTranscript(&proj)
	if len(entries) != 3 {
		t.Fatalf("entries = %d, want two turns and the completed marker", len(entries))
	}
	last := entries[2]
	if last.ID != "cmp:cmp_manual" || last.Notice == nil || last.Notice.Key != "transcript.compacted" {
		t.Fatalf("last entry = %+v, want the completed compaction marker at the trigger point", last)
	}
}

// A turn folds its earlier assistant text, reasoning, and tool calls into
// the work, keeps only the latest text outside it, and places the
// compaction marker after the turn that holds its anchor.
func TestBuildTranscriptFoldsTurns(t *testing.T) {
	proj := transcriptProjection()
	entries := clientui.BuildTranscript(&proj)
	if len(entries) != 3 {
		t.Fatalf("entries = %d, want two turns and one notice", len(entries))
	}
	turn := entries[0].Turn
	if turn == nil || turn.ID != "u1" || turn.User == nil || turn.User.Text != "inspect the fixture" {
		t.Fatalf("first turn = %+v", entries[0])
	}
	if turn.Text == nil || turn.Text.Text != "done: inspected" {
		t.Fatalf("turn text = %+v, want the latest reply", turn.Text)
	}
	if turn.CopyText != "first draft\n\ndone: inspected" {
		t.Errorf("copy text = %q, want every assistant segment in row order", turn.CopyText)
	}
	if len(turn.Work) != 3 {
		t.Fatalf("work rows = %d, want the reasoning, the earlier text, and the call", len(turn.Work))
	}
	if turn.Work[0].Kind != clientui.TranscriptReasoning || turn.Work[0].Text != "the failure is here" {
		t.Errorf("reasoning row = %+v", turn.Work[0])
	}
	if turn.Work[1].Kind != clientui.TranscriptAssistant || turn.Work[1].Text != "first draft" {
		t.Errorf("earlier text = %+v, want it folded where it was written", turn.Work[1])
	}
	if turn.Work[2].Kind != clientui.TranscriptTool || turn.Work[2].Card == nil ||
		turn.Work[2].Card.Path != "tracked.txt" {
		t.Errorf("tool row = %+v, want the call after the text", turn.Work[2])
	}
	if entries[1].Notice == nil || entries[1].Notice.Label != "Compaction" {
		t.Errorf("marker = %+v, want the compaction notice", entries[1])
	}
	second := entries[2].Turn
	// While running, the streaming text stays in Work in row order (ZCode keeps
	// all running segment rows inside the open history flow, not hoisted out).
	if second == nil || second.Text != nil || len(second.Work) != 1 ||
		second.Work[0].Kind != clientui.TranscriptAssistant || second.Work[0].Text != "streaming half a reply" || !second.Work[0].Streaming {
		t.Errorf("streaming turn = %+v, want its text in Work and Text nil", second)
	}
	if !second.Running || !second.Loading {
		t.Errorf("streaming turn = %+v, want Running and Loading", second)
	}
}

// Text written between tool calls keeps the position it had in the turn:
// every step's prose sits before that step's calls, and only the turn's last
// text stays outside the folded work.
func TestBuildTranscriptKeepsTextBetweenToolCalls(t *testing.T) {
	proj := clientcore.SessionProjection{Messages: []protocol.Message{
		{ID: "u1", Role: "user", Text: "investigate", Status: "complete", Created: 1000},
		{ID: "a1", Role: "assistant", Text: "first I look", Status: "complete", Created: 1500,
			ToolCalls: []protocol.ToolCall{{
				ToolCallID: "call_a", Tool: "shell", Status: "success",
				Input: protocol.NewOptToolCallInput(protocol.ToolCallInput{"command": jx.Raw(`"ls"`)}),
			}}},
		{ID: "a2", Role: "assistant", Text: "then I check", Status: "complete", Created: 2000,
			ToolCalls: []protocol.ToolCall{{
				ToolCallID: "call_b", Tool: "read", Status: "success",
				Input: protocol.NewOptToolCallInput(protocol.ToolCallInput{"path": jx.Raw(`"main.go"`)}),
			}}},
		{ID: "a3", Role: "assistant", Text: "the answer", Status: "complete", Created: 2500},
	}}
	turn := clientui.BuildTranscript(&proj)[0].Turn
	if turn.Text == nil || turn.Text.Text != "the answer" {
		t.Fatalf("turn text = %+v, want the last reply outside the work", turn.Text)
	}
	want := []struct {
		kind clientui.TranscriptKind
		text string
	}{
		{clientui.TranscriptAssistant, "first I look"},
		{clientui.TranscriptTool, ""},
		{clientui.TranscriptAssistant, "then I check"},
		{clientui.TranscriptTool, ""},
	}
	if len(turn.Work) != len(want) {
		t.Fatalf("work rows = %d (%+v), want %d", len(turn.Work), turn.Work, len(want))
	}
	for i, expected := range want {
		if turn.Work[i].Kind != expected.kind || (expected.text != "" && turn.Work[i].Text != expected.text) {
			t.Errorf("work row %d = %+v, want %+v", i, turn.Work[i], expected)
		}
	}
}

// Tool fields come from the model's own input, since the wire carries no
// display title: a shell's command, a read's path and page, an edit's diff
// counts, and a todo call's counts.
func TestToolCardFields(t *testing.T) {
	makeCall := func(tool string, input protocol.ToolCallInput, content string) protocol.ToolCall {
		return protocol.ToolCall{
			ToolCallID: "call_" + tool, Tool: tool, Status: "success",
			Input:   protocol.NewOptToolCallInput(input),
			Content: []protocol.ToolContent{{Type: "text", Text: protocol.NewOptString(content)}},
		}
	}
	proj := clientcore.SessionProjection{Messages: []protocol.Message{{
		ID: "a1", Role: "assistant", Text: "done", Status: "complete",
		ToolCalls: []protocol.ToolCall{
			makeCall("shell", protocol.ToolCallInput{"command": jx.Raw(`"go test ./..."`)}, "ok"),
			makeCall("read", protocol.ToolCallInput{"path": jx.Raw(`"main.go"`)},
				"Read file main.go, lines 3-9\n3: package main"),
			makeCall("edit", protocol.ToolCallInput{
				"path":      jx.Raw(`"main.go"`),
				"oldString": jx.Raw(`"a\nb"`),
				"newString": jx.Raw(`"a\nx\nb"`),
			}, "Edited main.go"),
			makeCall("write", protocol.ToolCallInput{
				"path": jx.Raw(`"new.go"`), "content": jx.Raw(`"one\ntwo\nthree"`),
			}, "Wrote new.go"),
			makeCall("docs_search", protocol.ToolCallInput{"query": jx.Raw(`"reconnect"`)}, "hits"),
			makeCall("todo", protocol.ToolCallInput{
				"todos": jx.Raw(`[{"status":"completed"},{"status":"pending"}]`),
			}, "Updated"),
		},
	}}}
	turn := clientui.BuildTranscript(&proj)[0].Turn
	// The message's text opens the work, above the calls it introduced.
	// The todo call builds no row at all: the composer's capsule is the
	// todo tool's only surface, as the reference hides its stream cards
	// behind a setting this client does not carry.
	if len(turn.Work) != 6 || turn.Work[0].Kind != clientui.TranscriptAssistant {
		t.Fatalf("work rows = %d (%+v), want the text and five calls", len(turn.Work), turn.Work)
	}
	shell := turn.Work[1].Card
	if shell.Family != clientui.ToolShell || shell.Command != "go test ./..." {
		t.Errorf("shell = %+v", shell)
	}
	read := turn.Work[2].Card
	if read.Family != clientui.ToolRead || read.Path != "main.go" || read.LineStart != 3 || read.LineEnd != 9 {
		t.Errorf("read = %+v", read)
	}
	edit := turn.Work[3].Card
	if edit.Family != clientui.ToolEdit || edit.DiffAdded != 1 || edit.DiffRemoved != 0 {
		t.Errorf("edit = %+v, want one added line", edit)
	}
	write := turn.Work[4].Card
	if write.Family != clientui.ToolWrite || write.DiffAdded != 3 {
		t.Errorf("write = %+v, want three added lines", write)
	}
	search := turn.Work[5].Card
	if search.Family != clientui.ToolSearch || search.Query != "reconnect" {
		t.Errorf("search = %+v", search)
	}
	for _, row := range turn.Work {
		if row.Card != nil && row.Card.Family == clientui.ToolTodo {
			t.Errorf("todo card = %+v, want every todo row omitted from the stream", row.Card)
		}
	}
}

// Consecutive reasoning and tool rows fold into one group; a tool without a
// summary verb starts its own group.
func TestGroupTranscriptWork(t *testing.T) {
	rows := []clientui.TranscriptRow{
		{ID: "r0", Kind: clientui.TranscriptReasoning, Text: "thought"},
		{ID: "t0", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{Family: clientui.ToolRead, Path: "a.go"}},
		{ID: "t1", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{Family: clientui.ToolRead, Path: "a.go"}},
		{ID: "t2", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{Family: clientui.ToolShell, Command: "go test"}},
		{ID: "t3", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{Family: clientui.ToolEdit, Path: "a.go"}},
		{ID: "t4", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{Family: clientui.ToolTodo}},
	}
	groups := clientui.GroupTranscriptWork(rows)
	if len(groups) != 2 {
		t.Fatalf("groups = %d, want the run and the todo row", len(groups))
	}
	if len(groups[0].Rows) != 5 {
		t.Errorf("run rows = %d, want 5", len(groups[0].Rows))
	}
	stats := groups[0].Stats()
	if stats.Reasoning != 1 || stats.Explore != 2 || stats.Run != 1 || stats.Change != 1 {
		t.Errorf("stats = %+v, want one thought, two reads, one run, one changed file", stats)
	}
	if len(stats.Files) != 1 || stats.Files[0] != "a.go" {
		t.Errorf("files = %v, want the deduplicated path", stats.Files)
	}
}

// A line diff keeps unchanged lines and marks the replaced one.
func TestDiffLines(t *testing.T) {
	lines := clientui.DiffLines("a\nb\nc", "a\nx\nc")
	want := []clientui.DiffLine{
		{Kind: ' ', Text: "a"},
		{Kind: '-', Text: "b"},
		{Kind: '+', Text: "x"},
		{Kind: ' ', Text: "c"},
	}
	if len(lines) != len(want) {
		t.Fatalf("lines = %v, want %v", lines, want)
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Errorf("line %d = %+v, want %+v", i, lines[i], want[i])
		}
	}
}

// Only the thought the live stream is still writing is streaming: a finished
// step's recorded parts are done and carry how long they took, so a running
// turn never scans its earlier thoughts.
func TestBuildTranscriptMarksOnlyTheLiveThoughtStreaming(t *testing.T) {
	t.Parallel()

	proj := clientcore.SessionProjection{
		Messages: []protocol.Message{
			{ID: "u1", Role: "user", Text: "look", Status: "complete", Created: 1000},
			{ID: "a1", Role: "assistant", Status: "complete", Created: 1500,
				Reasoning: []protocol.MessageReasoning{{
					Text: "first thought", DurationMs: protocol.NewOptInt64(4200),
				}}},
			{ID: "a2", Role: "assistant", Status: "streaming", Created: 3000},
		},
		Streaming: &protocol.ActiveMessage{MessageID: "a2", Reasoning: protocol.NewOptString("second thought")},
	}
	entries := clientui.BuildTranscript(&proj)
	if len(entries) != 1 || entries[0].Turn == nil {
		t.Fatalf("entries = %+v, want one turn", entries)
	}
	turn := entries[0].Turn
	if !turn.Running {
		t.Fatalf("the streaming execution did not mark the turn running")
	}
	var reasons []clientui.TranscriptRow
	for _, row := range turn.Work {
		if row.Kind == clientui.TranscriptReasoning {
			reasons = append(reasons, row)
		}
	}
	if len(reasons) != 2 {
		t.Fatalf("reasoning rows = %+v, want the finished step's and the live one", reasons)
	}
	if reasons[0].ID != "a1:rsn:0" || reasons[0].Streaming || reasons[0].DurationMS != 4200 {
		t.Errorf("finished reasoning = %+v, want a done row with its duration", reasons[0])
	}
	if reasons[1].ID != "a2:rsn:0" || !reasons[1].Streaming || reasons[1].DurationMS != 0 {
		t.Errorf("live reasoning = %+v, want the streaming row under the first part's key", reasons[1])
	}

	// Once the message streams its text the thought has ended, though the
	// message is still open: the row stops scanning.
	proj.Streaming.Text = "an answer is arriving"
	turn = clientui.BuildTranscript(&proj)[0].Turn
	for _, row := range turn.Work {
		if row.ID == "a2:rsn:0" && row.Streaming {
			t.Errorf("a thought still scans after the message moved on to its text: %+v", row)
		}
	}
}

// A step's preamble keeps its place in the work while the turn runs: the text
// stays above the call it introduced and new text never replaces it at the
// tail slot; only once the turn stops does its last text lift out as the reply.
func TestBuildTranscriptKeepsAPreambleInItsPlace(t *testing.T) {
	t.Parallel()

	proj := clientcore.SessionProjection{
		Messages: []protocol.Message{
			{ID: "u1", Role: "user", Text: "look", Status: "complete", Created: 1000},
			{ID: "a1", Role: "assistant", Text: "reading the loop first", Status: "complete", Created: 1500,
				ToolCalls: []protocol.ToolCall{{
					ToolCallID: "call_read", Tool: "read", Status: "success",
					Input: protocol.NewOptToolCallInput(protocol.ToolCallInput{"path": jx.Raw(`"a.go"`)}),
				}}},
			{ID: "a2", Role: "assistant", Status: "streaming", Created: 3000},
		},
		Streaming: &protocol.ActiveMessage{MessageID: "a2", Text: "now the tests"},
	}
	turn := clientui.BuildTranscript(&proj)[0].Turn
	if turn.Text != nil {
		t.Fatalf("running turn hoisted text outside work: %+v", turn.Text)
	}
	if len(turn.Work) != 3 || turn.Work[0].Text != "reading the loop first" ||
		turn.Work[1].Kind != clientui.TranscriptTool || turn.Work[2].Text != "now the tests" {
		t.Fatalf("running work = %+v, want preamble, its call, then the streaming text in order", turn.Work)
	}
	if !turn.Running {
		t.Fatalf("streaming turn is not running")
	}

	// Step 2 finishes its message and starts a tool call while the turn runs:
	// the first three rows keep their order and none of them lift out.
	proj.Streaming = nil
	proj.Messages[2].Status = "complete"
	proj.Messages[2].Text = "now the tests"
	proj.Messages[2].ToolCalls = []protocol.ToolCall{{
		ToolCallID: "call_shell", Tool: "shell", Status: "running",
		Input: protocol.NewOptToolCallInput(protocol.ToolCallInput{"command": jx.Raw(`"go test"`)}),
	}}
	proj.Execution = &protocol.ExecutionState{ID: "exec1", Status: protocol.ExecutionStatusRunning, Started: 1000}
	turn = clientui.BuildTranscript(&proj)[0].Turn
	if turn.Text != nil || len(turn.Work) != 4 || turn.Work[2].ID != "a2" || turn.Work[3].Kind != clientui.TranscriptTool {
		t.Fatalf("work after step boundary = %+v, text=%+v; want all four rows still in Work", turn.Work, turn.Text)
	}
	if !turn.Running {
		t.Fatal("turn stopped running between message completion and tool call")
	}

	// Once the execution terminates on a trailing tool row, no text is lifted
	// out (ZCode keeps history default-open when the last flow row is not text).
	proj.Execution.Status = protocol.ExecutionStatusSucceeded
	proj.Execution.Ended = protocol.NewOptInt64(4500)
	proj.Messages[2].ToolCalls[0].Status = "success"
	turn = clientui.BuildTranscript(&proj)[0].Turn
	if turn.Running || turn.Text != nil || len(turn.Work) != 4 {
		t.Fatalf("tool-ending finished turn = %+v, text=%+v; want all rows in Work and Text nil", turn, turn.Text)
	}

	// A final assistant text after the last tool is the finished turn's reply.
	proj.Messages = append(proj.Messages, protocol.Message{
		ID: "a3", Role: "assistant", Text: "all green", Status: "complete", Created: 4600,
	})
	turn = clientui.BuildTranscript(&proj)[0].Turn
	if turn.Text == nil || turn.Text.Text != "all green" || len(turn.Work) != 4 {
		t.Fatalf("finished turn reply = %+v, want only final text outside work", turn.Text)
	}
}

// A streaming message with reasoning but no visible text must not create an
// empty assistant row: that row is invisible but still affects turn spacing.
func TestBuildTranscriptSkipsEmptyStreamingText(t *testing.T) {
	proj := clientcore.SessionProjection{
		Messages: []protocol.Message{
			{ID: "u1", Role: "user", Text: "inspect", Status: "complete", Created: 1000},
			{ID: "a1", Role: "assistant", Status: "streaming", Created: 1500},
		},
		Streaming: &protocol.ActiveMessage{MessageID: "a1", Reasoning: protocol.NewOptString("still thinking")},
	}
	turn := clientui.BuildTranscript(&proj)[0].Turn
	if turn.Text != nil {
		t.Fatalf("empty streaming text became a reply row: %+v", turn.Text)
	}
	if len(turn.Work) != 1 || turn.Work[0].Kind != clientui.TranscriptReasoning {
		t.Fatalf("work rows = %+v, want only the live reasoning", turn.Work)
	}
}
