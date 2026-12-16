package clientui

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/protocol"
)

// The ask's card carries every prompt and its answer: the input's full
// question array parses in order, and the answers ride the result's
// metadata, falling back to the answered text for older results.
// (Reference: packages/ui/src/lib/askUserQuestion.ts reads the answers
// back out of the tool output the same way.)
func TestQuestionCardParsesEveryPromptAndAnswer(t *testing.T) {
	t.Parallel()
	input := []byte(`{"questions":[` +
		`{"header":"Deploy","question":"Ship to staging now?","options":[{"label":"Ship it","description":"deploy now"},{"label":"Hold"}],"multiple":false},` +
		`{"header":"Tag","question":"Name the release?","options":[{"label":"v1"},{"label":"v2"}],"multiple":true}]}`)
	var fields protocol.ToolCallInput
	if err := json.Unmarshal(input, &fields); err != nil {
		t.Fatalf("decode input: %v", err)
	}
	// The wire's metadata maps "answers" to the index-aligned array.
	inner, err := json.Marshal([][]string{{"Ship it"}, {"v1", "v2"}})
	if err != nil {
		t.Fatalf("encode answers: %v", err)
	}
	call := clientcore.ToolCall{
		Tool:     "question",
		Status:   "success",
		Input:    protocol.NewOptToolCallInput(fields),
		Metadata: protocol.NewOptToolCallMetadata(protocol.ToolCallMetadata{"answers": inner}),
	}
	card := buildToolCard(call)
	if len(card.QuestionPrompts) != 2 {
		t.Fatalf("prompts = %d, want 2", len(card.QuestionPrompts))
	}
	first := card.QuestionPrompts[0]
	if first.Header != "Deploy" || first.Question != "Ship to staging now?" || first.Multiple {
		t.Errorf("the first prompt lost its shape: %+v", first)
	}
	if len(first.Options) != 2 || first.Options[0] != "Ship it" {
		t.Errorf("the first prompt lost its options: %v", first.Options)
	}
	if !card.QuestionPrompts[1].Multiple {
		t.Errorf("the second prompt lost its multi-select flag")
	}
	if len(card.QuestionAnswers) != 2 || strings.Join(card.QuestionAnswers[1], ",") != "v1,v2" {
		t.Errorf("the answers lost their split: %v", card.QuestionAnswers)
	}

	// An old result carries its answers in the text instead.
	call.Metadata = protocol.OptToolCallMetadata{}
	call.Content = []protocol.ToolContent{{Type: "text", Text: protocol.NewOptString(
		"User has answered your questions: \"Ship to staging now?\"=\"Ship it\", " +
			"\"Name the release?\"=\"v1, say \\\"v2\\\"\".\nYou can now continue.")}}
	card = buildToolCard(call)
	if len(card.QuestionAnswers) != 2 {
		t.Fatalf("text answers = %d, want 2", len(card.QuestionAnswers))
	}
	if got := strings.Join(card.QuestionAnswers[1], ","); got != "v1, say \"v2\"" {
		t.Errorf("the escaped answer did not unquote: %q", got)
	}

	// A dismissed ask carries no answers anywhere: the row says so.
	call.Content = []protocol.ToolContent{{Type: "text", Text: protocol.NewOptString(
		"The user dismissed the question.")}}
	card = buildToolCard(call)
	if card.QuestionAnswers != nil {
		t.Errorf("a dismissed ask grew answers: %v", card.QuestionAnswers)
	}
}

// The transcript row holds still while the ask waits: the reference's ask
// row cannot unfold until it settles, and closes as the count.
func TestQuestionToolRowHoldsStillWhileRunning(t *testing.T) {
	card := &ToolCard{
		Family: ToolQuestion, Tool: "question", Status: "running",
		QuestionPrompts: []QuestionPromptCard{
			{Header: "Deploy", Question: "Ship to staging now?", Options: []string{"Ship it"}},
		},
	}
	tt := ui.NewTester(func(c *ui.Context) {
		transcriptToolRow(c, TranscriptRow{ID: "call_1", Kind: TranscriptTool, Card: card}, TranscriptOptions{})
	}, 640, 120)
	tt.Frame()
	if err := tt.Click("Asking"); err != nil {
		t.Fatalf("click the running row: %v", err)
	}
	tt.Frame()
	if tt.HasText("Ship to staging now?") {
		t.Errorf("the running ask row unfolded: %q", tt.Texts())
	}
	if tt.HasText("2 questions") {
		t.Errorf("the running ask row shows a settled count: %q", tt.Texts())
	}
}

// transcriptTestOptions keeps disclosure state across frames, as the
// shell's own store does.
func transcriptTestOptions() TranscriptOptions {
	opens := map[string]*bool{}
	return TranscriptOptions{
		Open: func(key string, defaultOpen bool) *bool {
			if opens[key] == nil {
				value := defaultOpen
				opens[key] = &value
			}
			return opens[key]
		},
	}
}

// A settled ask's row folds to the prompt count and unfolds to one
// question and answer line per prompt, inside the reference's left rail.
func TestQuestionTranscriptCardShowsEveryAnswer(t *testing.T) {
	card := &ToolCard{
		Family: ToolQuestion, Tool: "question", Status: "success",
		QuestionPrompts: []QuestionPromptCard{
			{Header: "Deploy", Question: "Ship to staging now?", Options: []string{"Ship it"}},
			{Header: "Tag", Question: "Name the release?", Options: []string{"v1"}, Multiple: true},
		},
		QuestionAnswers: [][]string{{"Ship it"}, {"v1", "v2"}},
	}
	o := transcriptTestOptions()
	tt := ui.NewTester(func(c *ui.Context) {
		transcriptToolRow(c, TranscriptRow{ID: "call_1", Kind: TranscriptTool, Card: card}, o)
	}, 640, 320)
	tt.Frame()
	if !tt.HasText("2 questions") {
		t.Errorf("the settled row lost its count: %q", tt.Texts())
	}
	if err := tt.Click("Asked 2 questions"); err != nil {
		t.Fatalf("unfold the ask: %v", err)
	}
	// The unfold animates; advance it before reading the body.
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	for _, want := range []string{"Ship to staging now?", "Ship it", "Name the release?", "v1, v2"} {
		if !tt.HasText(want) {
			t.Errorf("the unfolded card lost %q: %q", want, tt.Texts())
		}
	}
}

// An ask that ended without answers reads as unanswered, in the fold and
// per prompt.
func TestQuestionTranscriptCardReadsUnanswered(t *testing.T) {
	card := &ToolCard{
		Family: ToolQuestion, Tool: "question", Status: "failed",
		QuestionPrompts: []QuestionPromptCard{
			{Header: "Deploy", Question: "Ship to staging now?", Options: []string{"Ship it"}},
		},
	}
	o := transcriptTestOptions()
	tt := ui.NewTester(func(c *ui.Context) {
		transcriptToolRow(c, TranscriptRow{ID: "call_1", Kind: TranscriptTool, Card: card}, o)
	}, 640, 240)
	tt.Frame()
	if !tt.HasText("No answer given") {
		t.Errorf("the dismissed row lost its no-answer line: %q", tt.Texts())
	}
	if err := tt.Click("Asked No answer given Failed"); err != nil {
		t.Fatalf("unfold the ask: %v", err)
	}
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	if !tt.HasText("No answer given") {
		t.Errorf("the unfolded card lost its no-answer line: %q", tt.Texts())
	}
}
