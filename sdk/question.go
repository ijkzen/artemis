package sdk

import (
	"context"

	"github.com/ijkzen/artemis/protocol"
)

// PendingQuestions returns the session's pending questions in creation order.
// Pending questions are memory-only: a restart drops them and the blocked tool
// calls fail as server_restarted.
func (c *Client) PendingQuestions(ctx context.Context, sessionID protocol.ID) ([]protocol.Question, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	list, err := api.ListPendingQuestions(ctx, protocol.ListPendingQuestionsParams{ID: sessionID})
	if err != nil {
		return nil, publicError(err)
	}
	return list.Questions, nil
}

// QuestionAnswer is one reply to a pending question.
type QuestionAnswer struct {
	// Answers is index-aligned with the questions. An empty array marks an
	// unanswered question; a shorter array is padded by the server.
	Answers [][]string
	// Dismissed is the explicit Skip: without a Message it interrupts the
	// Step and execution like a user decline; with a Message the tool call
	// fails as question_dismissed and the model continues.
	Dismissed bool
	// Message is an optional note carried by a dismissed reply.
	Message string
}

// ReplyQuestion answers a pending question. The first valid reply wins; a
// later reply returns a 409 *APIError with code "already_replied" whose
// Details carry the winning answers. Invalid answers return a 400 *APIError
// with code "invalid_answers" and leave the question pending.
func (c *Client) ReplyQuestion(ctx context.Context, sessionID, questionID protocol.ID, answer QuestionAnswer) (*protocol.QuestionReply, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	answers := answer.Answers
	if answers == nil {
		answers = [][]string{}
	}
	body := &protocol.QuestionReplyRequest{Answers: answers}
	if answer.Dismissed {
		body.Dismissed = protocol.NewOptBool(true)
	}
	if answer.Message != "" {
		body.Message = protocol.NewOptString(answer.Message)
	}
	reply, err := api.ReplyQuestion(ctx, body, protocol.ReplyQuestionParams{
		ID:         sessionID,
		QuestionID: questionID,
	})
	return reply, publicError(err)
}
