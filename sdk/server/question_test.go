package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

// questionToolStep scripts a model that asks two questions.
func questionToolStep() fake.Step {
	input, _ := json.Marshal(map[string]any{
		"questions": []any{
			map[string]any{
				"header":   "Database",
				"question": "Which database?",
				"options": []any{
					map[string]any{"label": "Postgres", "description": "managed"},
					map[string]any{"label": "SQLite", "description": "embedded"},
				},
			},
			map[string]any{
				"header":   "When",
				"question": "Migrate now?",
				"multiple": true,
				"options":  []any{map[string]any{"label": "Now"}, map[string]any{"label": "Later"}},
			},
		},
	})
	return fake.Step{
		Deltas: []string{"I need a decision."},
		ToolCalls: []provider.ToolCall{{
			ID:    "provider_question_1",
			Name:  "question",
			Input: string(input),
		}},
	}
}

func TestQuestionAskReplyAndToolResult(t *testing.T) {
	t.Parallel()

	model := fake.New(
		questionToolStep(),
		fake.Step{Deltas: []string{"Using Postgres and migrating later."}},
	)
	d, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: model})
	racer := secondClient(t, d)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	workspace, err := client.CreateWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	session, err := client.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: workspace.ID, Title: "Question session"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	events := followSession(ctx, t, client, session.ID)
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "pick a database"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	asked := decodeEvent(t, waitEvent(t, events, protocol.EventQuestionAsked)).(*protocol.QuestionAskedData)
	question := asked.Question
	if question.SessionID != string(session.ID) || question.CallID == "" || question.MessageID == "" {
		t.Errorf("question = %+v", question)
	}
	if len(question.Questions) != 2 || question.Questions[0].Header != "Database" ||
		len(question.Questions[0].Options) != 2 || !question.Questions[1].Multiple {
		t.Errorf("questions = %+v", question.Questions)
	}

	pending, err := client.PendingQuestions(ctx, session.ID)
	if err != nil {
		t.Fatalf("PendingQuestions: %v", err)
	}
	if len(pending) != 1 || string(pending[0].ID) != question.ID {
		t.Fatalf("pending questions = %+v", pending)
	}
	sync, err := client.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync: %v", err)
	}
	if len(sync.Questions) != 1 || string(sync.Questions[0].ID) != question.ID {
		t.Errorf("sync questions = %+v", sync.Questions)
	}

	reply, err := client.ReplyQuestion(ctx, session.ID, protocol.ID(question.ID), sdk.QuestionAnswer{
		Answers: [][]string{{"Postgres"}, {"Later"}},
	})
	if err != nil {
		t.Fatalf("ReplyQuestion: %v", err)
	}
	if reply.Answers[0][0] != "Postgres" || reply.Dismissed {
		t.Errorf("reply = %+v", reply)
	}

	replied := decodeEvent(t, waitEvent(t, events, protocol.EventQuestionReplied)).(*protocol.QuestionRepliedData)
	if replied.QuestionID != question.ID || replied.Answers[1][0] != "Later" {
		t.Errorf("replied event = %+v", replied)
	}

	success := decodeEvent(t, waitEvent(t, events, protocol.EventToolSuccess)).(*protocol.ToolSuccessData)
	if success.ToolCallID != question.CallID {
		t.Errorf("success = %+v, question call = %+v", success, question)
	}
	if content := contentText(success.Content); !strings.Contains(content, `"Which database?"="Postgres"`) ||
		!strings.Contains(content, `"Migrate now?"="Later"`) {
		t.Errorf("tool result = %q", content)
	}
	waitEvent(t, events, protocol.EventExecutionSucceeded)

	// A late reply applies the winner instead of inventing another answer.
	_, err = racer.ReplyQuestion(ctx, session.ID, protocol.ID(question.ID), sdk.QuestionAnswer{
		Answers: [][]string{{"SQLite"}, {}},
	})
	var api *sdk.APIError
	if !errors.As(err, &api) || api.Code != "already_replied" {
		t.Fatalf("late reply = %v, want already_replied", err)
	}
	winner, ok := api.Details["answers"].([]any)
	if !ok || len(winner) != 2 {
		t.Errorf("already_replied details = %+v", api.Details)
	}

	if pending, err := client.PendingQuestions(ctx, session.ID); err != nil || len(pending) != 0 {
		t.Errorf("pending after reply = %+v, %v", pending, err)
	}

	// The transient question events never enter the durable log.
	var durableTypes []string
	for envelope, err := range client.SessionLog(ctx, session.ID, 0, false) {
		if err != nil {
			t.Fatalf("SessionLog: %v", err)
		}
		durableTypes = append(durableTypes, envelope.Type)
	}
	for _, eventType := range durableTypes {
		if strings.HasPrefix(eventType, "question.") {
			t.Errorf("durable log contains transient %s", eventType)
		}
	}

	// The model's next request carries the answer as the tool result.
	requests := model.Requests()
	if len(requests) != 2 {
		t.Fatalf("provider requests = %d, want 2", len(requests))
	}
	var result string
	for _, message := range requests[1].Messages {
		if message.Role == provider.RoleTool && message.ToolCallID == "provider_question_1" {
			result = message.Text
		}
	}
	if !strings.Contains(result, "Postgres") {
		t.Errorf("provider tool result = %q", result)
	}
}

func TestQuestionDismissedFailsTheCallAndContinues(t *testing.T) {
	t.Parallel()

	model := fake.New(
		questionToolStep(),
		fake.Step{Deltas: []string{"Continuing without the answer."}},
	)
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: model})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	workspace, err := client.CreateWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	session, err := client.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: workspace.ID, Title: "Question session"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	events := followSession(ctx, t, client, session.ID)
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "ask me"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	asked := decodeEvent(t, waitEvent(t, events, protocol.EventQuestionAsked)).(*protocol.QuestionAskedData)

	if _, err := client.ReplyQuestion(ctx, session.ID, protocol.ID(asked.Question.ID), sdk.QuestionAnswer{
		Dismissed: true,
		Message:   "decide later",
	}); err != nil {
		t.Fatalf("ReplyQuestion(dismissed): %v", err)
	}

	replied := decodeEvent(t, waitEvent(t, events, protocol.EventQuestionReplied)).(*protocol.QuestionRepliedData)
	if !replied.Dismissed || replied.Message != "decide later" {
		t.Errorf("replied event = %+v", replied)
	}
	failed := decodeEvent(t, waitEvent(t, events, protocol.EventToolFailed)).(*protocol.ToolFailedData)
	if failed.Error.Type != "question_dismissed" {
		t.Errorf("tool failure = %+v", failed)
	}
	if content := contentText(failed.Content); !strings.Contains(content, "The user dismissed the question.") ||
		!strings.Contains(content, "decide later") {
		t.Errorf("failure content = %q", content)
	}
	completed := decodeEvent(t, waitEvent(t, events, protocol.EventMessageCompleted)).(*protocol.MessageCompletedData)
	if completed.Text != "Continuing without the answer." {
		t.Errorf("final text = %q", completed.Text)
	}
	waitEvent(t, events, protocol.EventExecutionSucceeded)
}

func TestShutdownFailsAPendingQuestionWithoutAnsweringIt(t *testing.T) {
	t.Parallel()

	model := fake.New(questionToolStep())
	stateDir := t.TempDir()
	d, client := runtimeServer(t, stateDir, agent.Options{Provider: model})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	workspace, err := client.CreateWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	session, err := client.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: workspace.ID, Title: "Question session"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	events := followSession(ctx, t, client, session.ID)
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "ask me"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	asked := decodeEvent(t, waitEvent(t, events, protocol.EventQuestionAsked)).(*protocol.QuestionAskedData)

	// Shutdown resolves the pending question as cancelled and waits for the
	// blocked call's terminal fact to be flushed.
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := d.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	store, err := state.Open(context.Background(), stateDir)
	if err != nil {
		t.Fatalf("reopen state: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	exchanges, err := store.ToolExchanges(ctx, string(session.ID))
	if err != nil {
		t.Fatalf("ToolExchanges: %v", err)
	}
	if len(exchanges) != 1 {
		t.Fatalf("exchanges = %+v", exchanges)
	}
	exchange := exchanges[0]
	if exchange.ToolCallID != asked.Question.CallID || exchange.Tool != "question" {
		t.Fatalf("exchange = %+v, question = %+v", exchange, asked.Question)
	}
	if exchange.Status != "error" || exchange.Error == nil || exchange.Error.Type != "shutdown" {
		t.Errorf("exchange = %+v, want a shutdown failure", exchange)
	}
	for _, part := range exchange.Content {
		if strings.Contains(part.Text, `"Which database?"=`) {
			t.Errorf("an answer was invented at shutdown: %q", part.Text)
		}
	}
}

func TestInterruptCancelsAPendingQuestionWithoutAnsweringIt(t *testing.T) {
	t.Parallel()

	model := fake.New(questionToolStep(), fake.Step{Deltas: []string{"never reached"}})
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: model})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	workspace, err := client.CreateWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	session, err := client.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: workspace.ID, Title: "Question session"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	events := followSession(ctx, t, client, session.ID)
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "ask me"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	asked := decodeEvent(t, waitEvent(t, events, protocol.EventQuestionAsked)).(*protocol.QuestionAskedData)

	if err := client.Interrupt(ctx, session.ID); err != nil {
		t.Fatalf("Interrupt: %v", err)
	}
	cancelled := decodeEvent(t, waitEvent(t, events, protocol.EventQuestionCancelled)).(*protocol.QuestionCancelledData)
	if cancelled.QuestionID != asked.Question.ID || cancelled.Reason != "interrupted" {
		t.Errorf("cancelled event = %+v", cancelled)
	}
	failed := decodeEvent(t, waitEvent(t, events, protocol.EventToolFailed)).(*protocol.ToolFailedData)
	if failed.Error.Type != "interrupted" {
		t.Errorf("tool failure = %+v, want interrupted", failed)
	}
	waitEvent(t, events, protocol.EventExecutionInterrupted)

	if pending, err := client.PendingQuestions(ctx, session.ID); err != nil || len(pending) != 0 {
		t.Errorf("pending after interrupt = %+v, %v", pending, err)
	}
	_, err = client.ReplyQuestion(ctx, session.ID, protocol.ID(asked.Question.ID), sdk.QuestionAnswer{
		Answers: [][]string{{"Postgres"}},
	})
	var api *sdk.APIError
	if !errors.As(err, &api) || api.Code != "question_not_pending" {
		t.Fatalf("reply after interrupt = %v, want question_not_pending", err)
	}
}
