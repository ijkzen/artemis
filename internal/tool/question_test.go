package tool_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/question"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// fakeQuestionAsker records the requests it receives and returns a scripted
// outcome.
type fakeQuestionAsker struct {
	requests []question.AskRequest
	reply    *protocol.QuestionRepliedData
	err      error
}

func (f *fakeQuestionAsker) Ask(_ context.Context, req question.AskRequest) (*protocol.QuestionRepliedData, error) {
	f.requests = append(f.requests, req)
	if f.err != nil {
		return nil, f.err
	}
	return f.reply, nil
}

func questionInput(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode question input: %v", err)
	}
	return string(raw)
}

func twoQuestions() map[string]any {
	return map[string]any{
		"questions": []any{
			map[string]any{
				"header":   "Database",
				"question": "Which database?",
				"options": []any{
					map[string]any{"label": "Postgres", "description": "managed"},
					map[string]any{"label": "SQLite"},
				},
			},
			map[string]any{
				"header":   "When",
				"question": "Migrate now?",
				"multiple": true,
				"options":  []any{map[string]any{"label": "Now"}, map[string]any{"label": "Later"}},
			},
		},
	}
}

func TestQuestionRejectsInvalidInputBeforeAnyCheck(t *testing.T) {
	t.Parallel()

	longText := strings.Repeat("x", 2001)
	cases := []struct {
		name  string
		input string
	}{
		{name: "missing questions", input: `{}`},
		{name: "empty questions", input: `{"questions":[]}`},
		{name: "null questions", input: `{"questions":null}`},
		{name: "unknown field", input: `{"questions":[{"header":"H","question":"Q","other":1}]}`},
		{name: "empty header", input: `{"questions":[{"header":" ","question":"Q"}]}`},
		{name: "long header", input: `{"questions":[{"header":"` + strings.Repeat("h", 31) + `","question":"Q"}]}`},
		{name: "long question", input: questionInput(t, map[string]any{"questions": []any{
			map[string]any{"header": "H", "question": longText},
		}})},
		{name: "empty label", input: `{"questions":[{"header":"H","question":"Q","options":[{"label":" "}]}]}`},
		{name: "long label", input: `{"questions":[{"header":"H","question":"Q","options":[{"label":"` + strings.Repeat("l", 61) + `"}]}]}`},
		{name: "long description", input: `{"questions":[{"header":"H","question":"Q","options":[{"label":"A","description":"` + strings.Repeat("d", 201) + `"}]}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gate := &fakeGate{}
			asker := &fakeQuestionAsker{}
			runtime := tool.NewRuntime(tool.Options{Gate: gate, Questions: asker})
			env, _ := newEnv(t)
			_, failure := runtime.Execute(context.Background(), env, tool.Call{
				ID: "call_1", Name: "question", Input: json.RawMessage(tc.input),
			})
			if failure == nil || failure.Type != "invalid_tool_input" {
				t.Fatalf("failure = %+v, want invalid_tool_input", failure)
			}
			if len(gate.requests) != 0 || len(asker.requests) != 0 {
				t.Errorf("invalid input reached the gate or asker: %+v %+v", gate.requests, asker.requests)
			}
		})
	}
}

func TestQuestionChecksPermissionAndFormatsAnswers(t *testing.T) {
	t.Parallel()

	gate := &fakeGate{}
	asker := &fakeQuestionAsker{reply: &protocol.QuestionRepliedData{
		QuestionID: protocol.NewID(protocol.PrefixQuestion),
		SessionID:  "ses_1",
		Answers:    [][]string{{"Postgres"}, {}},
	}}
	env, _ := newEnv(t)
	env.MessageID = "msg_1"
	runtime := tool.NewRuntime(tool.Options{Gate: gate, Questions: asker})

	result, failure := runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_1", Name: "question", Input: json.RawMessage(questionInput(t, twoQuestions())),
	})
	if failure != nil {
		t.Fatalf("Execute: %+v", failure)
	}
	if len(gate.requests) != 1 {
		t.Fatalf("gate requests = %+v", gate.requests)
	}
	check := gate.requests[0].Checks[0]
	if check.Action != permission.ActionQuestion || check.Resource != "*" {
		t.Errorf("check = %+v, want question:*", check)
	}
	if len(asker.requests) != 1 {
		t.Fatalf("asker requests = %+v", asker.requests)
	}
	asked := asker.requests[0]
	if asked.SessionID != "ses_1" || asked.ToolCallID != "call_1" || asked.MessageID != "msg_1" ||
		len(asked.Questions) != 2 || !asked.Questions[1].Multiple {
		t.Errorf("ask request = %+v", asked)
	}

	text := resultText(t, result)
	if !strings.Contains(text, `"Which database?"="Postgres"`) || !strings.Contains(text, `"Migrate now?"="(no answer)"`) {
		t.Errorf("result text = %q", text)
	}
	var metadata struct {
		Answers [][]string `json:"answers"`
	}
	if err := json.Unmarshal(result.Metadata, &metadata); err != nil {
		t.Fatalf("decode metadata: %v", err)
	}
	if len(metadata.Answers) != 2 || len(metadata.Answers[1]) != 0 {
		t.Errorf("metadata = %+v", metadata)
	}
}

func TestQuestionDismissedIsAToolFailure(t *testing.T) {
	t.Parallel()

	asker := &fakeQuestionAsker{err: &question.DismissedError{Message: "not now"}}
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}, Questions: asker})
	env, _ := newEnv(t)
	_, failure := runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_1", Name: "question", Input: json.RawMessage(questionInput(t, twoQuestions())),
	})
	if failure == nil || failure.Type != "question_dismissed" {
		t.Fatalf("failure = %+v, want question_dismissed", failure)
	}
	if !strings.Contains(failure.Message, "The user dismissed the question.") ||
		!strings.Contains(failure.Message, "not now") {
		t.Errorf("failure message = %q", failure.Message)
	}
}

func TestQuestionCancellationReasonsBecomeTypedFailures(t *testing.T) {
	t.Parallel()

	cases := []struct {
		reason   string
		failType string
	}{
		{question.CancelInterrupted, "aborted"},
		{question.CancelShutdown, "shutdown"},
		{question.CancelTimeout, "question_timeout"},
	}
	for _, tc := range cases {
		t.Run(tc.reason, func(t *testing.T) {
			asker := &fakeQuestionAsker{err: &question.CancelledError{Reason: tc.reason}}
			runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}, Questions: asker})
			env, _ := newEnv(t)
			// Even when ctx was already cancelled before Execute ran, the
			// broker's typed cancellation alone decides Type and Control.
			cancelledCtx, cancel := context.WithCancel(context.Background())
			cancel()
			for _, ctx := range []context.Context{context.Background(), cancelledCtx} {
				_, failure := runtime.Execute(ctx, env, tool.Call{
					ID: "call_1", Name: "question", Input: json.RawMessage(questionInput(t, twoQuestions())),
				})
				if failure == nil || failure.Type != tc.failType {
					t.Fatalf("failure = %+v, want %s (ctx err %v)", failure, tc.failType, ctx.Err())
				}
				if failure.Control != nil {
					t.Fatalf("cancelled question carried Control = %v, want nil", failure.Control)
				}
			}
		})
	}
}

func TestQuestionWithoutBrokerFailsClosed(t *testing.T) {
	t.Parallel()

	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	env, _ := newEnv(t)
	_, failure := runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_1", Name: "question", Input: json.RawMessage(questionInput(t, twoQuestions())),
	})
	if failure == nil || failure.Type != "internal_error" {
		t.Fatalf("failure = %+v, want internal_error", failure)
	}
}

// Question and option arrays carry no maxItems in the tool schema, and the
// model-facing description names no question or option count limit (V2
// alignment #19); minItems 1 and the semantic hints remain.
func TestQuestionSchemaOmitsCountLimits(t *testing.T) {
	t.Parallel()

	var schema struct {
		Properties struct {
			Questions struct {
				MinItems    *int `json:"minItems"`
				MaxItems    *int `json:"maxItems"`
				Description string
				Items       struct {
					Properties struct {
						Options struct {
							MaxItems *int `json:"maxItems"`
						} `json:"options"`
					} `json:"properties"`
				} `json:"items"`
			} `json:"questions"`
		} `json:"properties"`
	}
	q := &tool.Question{}
	if err := json.Unmarshal(q.InputSchema(), &schema); err != nil {
		t.Fatalf("decode schema: %v", err)
	}
	qs := schema.Properties.Questions
	if qs.MinItems == nil || *qs.MinItems != 1 {
		t.Errorf("questions minItems = %v, want 1", qs.MinItems)
	}
	if qs.MaxItems != nil || qs.Items.Properties.Options.MaxItems != nil {
		t.Errorf("schema still caps counts: questions maxItems=%v options maxItems=%v",
			qs.MaxItems, qs.Items.Properties.Options.MaxItems)
	}
	for _, banned := range []string{"four", "1-4", "1..4", "maxItems"} {
		if strings.Contains(q.Description(), banned) || strings.Contains(qs.Description, banned) {
			t.Errorf("description still mentions %q: %q", banned, q.Description())
		}
	}
	for _, want := range []string{"multiple", "(Recommended)", "free-text"} {
		if !strings.Contains(q.Description(), want) {
			t.Errorf("description dropped %q semantics: %q", want, q.Description())
		}
	}
}

// Invariant (V2 alignment #19): >4 questions and >4 options pass parse and
// the permission gate, and answers map index-aligned q0..qN into both the
// model text and metadata. Field rune caps and the 32 KiB input cap stay.
func TestQuestionAcceptsManyQuestionsAndOptions(t *testing.T) {
	t.Parallel()

	questions := make([]map[string]any, 7)
	replyAnswers := make([][]string, 7)
	wantParts := make([]string, 7)
	for i := range questions {
		options := make([]map[string]any, 12)
		for j := range options {
			options[j] = map[string]any{"label": fmt.Sprintf("Choice-%d-%d", i, j)}
		}
		multiple := i == 1
		if multiple {
			questions[i] = map[string]any{
				"header": fmt.Sprintf("Topic %d", i), "question": fmt.Sprintf("Pick many %d?", i),
				"options": options, "multiple": true,
			}
			replyAnswers[i] = []string{"Choice-1-9", "Choice-1-11"}
			wantParts[i] = fmt.Sprintf(`"Pick many %d?"="Choice-1-9, Choice-1-11"`, i)
		} else {
			questions[i] = map[string]any{
				"header": fmt.Sprintf("Topic %d", i), "question": fmt.Sprintf("Pick one %d?", i),
				"options": options,
			}
			label := fmt.Sprintf("Choice-%d-11", i)
			replyAnswers[i] = []string{label}
			wantParts[i] = fmt.Sprintf(`"Pick one %d?"="%s"`, i, label)
		}
	}
	asker := &fakeQuestionAsker{reply: &protocol.QuestionRepliedData{
		QuestionID: protocol.NewID(protocol.PrefixQuestion),
		SessionID:  "ses_1",
		Answers:    replyAnswers,
	}}
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}, Questions: asker})
	env, _ := newEnv(t)

	result, failure := runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_many", Name: "question", Input: json.RawMessage(questionInput(t, map[string]any{"questions": questions})),
	})
	if failure != nil {
		t.Fatalf("Execute: %+v", failure)
	}
	if len(asker.requests) != 1 || len(asker.requests[0].Questions) != 7 {
		t.Fatalf("asker prompts = %+v", asker.requests)
	}
	if len(asker.requests[0].Questions[0].Options) != 12 || !asker.requests[0].Questions[1].Multiple {
		t.Errorf("parsed options/multiple = %+v", asker.requests[0].Questions[0])
	}
	text := resultText(t, result)
	for _, part := range wantParts {
		if !strings.Contains(text, part) {
			t.Errorf("result text %q missing %q", text, part)
		}
	}
	var metadata struct {
		Answers [][]string `json:"answers"`
	}
	if err := json.Unmarshal(result.Metadata, &metadata); err != nil {
		t.Fatalf("decode metadata: %v", err)
	}
	if len(metadata.Answers) != 7 {
		t.Fatalf("metadata answers = %+v", metadata.Answers)
	}
	for i := range metadata.Answers {
		if len(metadata.Answers[i]) != len(replyAnswers[i]) || metadata.Answers[i][0] != replyAnswers[i][0] {
			t.Errorf("metadata.Answers[%d] = %v, want %v", i, metadata.Answers[i], replyAnswers[i])
		}
	}
}

// The 32 KiB input payload cap survives removal of the count limits.
func TestQuestionPayloadOver32KiBRejected(t *testing.T) {
	t.Parallel()

	// Many short prompts stay under per-field rune caps yet exceed 32 KiB.
	questions := make([]map[string]any, 40)
	for i := range questions {
		options := make([]map[string]any, 30)
		for j := range options {
			options[j] = map[string]any{"label": strings.Repeat("l", 40), "description": strings.Repeat("d", 80)}
		}
		questions[i] = map[string]any{"header": "Header", "question": "Question text?", "options": options}
	}
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}, Questions: &fakeQuestionAsker{}})
	env, _ := newEnv(t)
	_, failure := runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_big", Name: "question",
		Input: json.RawMessage(questionInput(t, map[string]any{"questions": questions})),
	})
	if failure == nil || failure.Type != "content_too_large" {
		t.Fatalf("failure = %+v, want content_too_large", failure)
	}
}
