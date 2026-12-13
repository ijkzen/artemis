package clientui_test

import (
	"testing"

	"github.com/go-faster/jx"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/protocol"
)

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
	if second == nil || second.Text == nil || second.Text.Text != "streaming half a reply" || !second.Text.Streaming {
		t.Errorf("streaming turn = %+v", second)
	}
	if !second.Running {
		t.Errorf("a streaming turn is not running")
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
	if len(turn.Work) != 6 {
		t.Fatalf("work rows = %d, want 6", len(turn.Work))
	}
	shell := turn.Work[0].Card
	if shell.Family != clientui.ToolShell || shell.Command != "go test ./..." {
		t.Errorf("shell = %+v", shell)
	}
	read := turn.Work[1].Card
	if read.Family != clientui.ToolRead || read.Path != "main.go" || read.LineStart != 3 || read.LineEnd != 9 {
		t.Errorf("read = %+v", read)
	}
	edit := turn.Work[2].Card
	if edit.Family != clientui.ToolEdit || edit.DiffAdded != 1 || edit.DiffRemoved != 0 {
		t.Errorf("edit = %+v, want one added line", edit)
	}
	write := turn.Work[3].Card
	if write.Family != clientui.ToolWrite || write.DiffAdded != 3 {
		t.Errorf("write = %+v, want three added lines", write)
	}
	search := turn.Work[4].Card
	if search.Family != clientui.ToolSearch || search.Query != "reconnect" {
		t.Errorf("search = %+v", search)
	}
	todo := turn.Work[5].Card
	if todo.Family != clientui.ToolTodo || todo.TodoDone != 1 || todo.TodoTotal != 2 {
		t.Errorf("todo = %+v", todo)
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
