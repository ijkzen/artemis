package daemon

import (
	"context"
	"errors"
	"net/http"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/question"
	"github.com/ijkzen/artemis/protocol"
)

// ListPendingQuestions implements GET /api/v1/sessions/{id}/questions.
func (h *Handler) ListPendingQuestions(ctx context.Context, params protocol.ListPendingQuestionsParams) (*protocol.QuestionList, error) {
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	list := &protocol.QuestionList{Questions: []protocol.Question{}}
	if h.questions == nil {
		return list, nil
	}
	for _, pending := range h.questions.Pending(sessionID) {
		list.Questions = append(list.Questions, toQuestion(pending))
	}
	return list, nil
}

// ReplyQuestion implements
// POST /api/v1/sessions/{id}/questions/{questionID}/reply.
func (h *Handler) ReplyQuestion(ctx context.Context, req *protocol.QuestionReplyRequest, params protocol.ReplyQuestionParams) (*protocol.QuestionReply, error) {
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	if h.questions == nil {
		return nil, questionNotPending()
	}

	reply, err := h.questions.Reply(ctx, sessionID, string(params.QuestionID), req.Answers,
		req.Dismissed.Or(false), req.Message.Or(""), h.actorFor(ctx))
	switch {
	case err == nil:
		return toQuestionReply(reply), nil
	case errors.Is(err, question.ErrNotPending):
		return nil, questionNotPending()
	}

	var already *question.AlreadyRepliedError
	if errors.As(err, &already) {
		return nil, &apierr.Error{
			Status:  http.StatusConflict,
			Type:    apierr.TypeConflict,
			Code:    "already_replied",
			Message: "the question was already answered",
			Details: map[string]any{
				"questionID": already.Reply.QuestionID,
				"answers":    already.Reply.Answers,
				"dismissed":  already.Reply.Dismissed,
				"message":    already.Reply.Message,
				"actor":      already.Reply.Actor,
				"at":         already.Reply.At,
			},
		}
	}
	var invalid *question.InvalidAnswersError
	if errors.As(err, &invalid) {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_answers", invalid.Message)
	}
	return nil, err
}

func questionNotPending() error {
	return apierr.New(http.StatusNotFound, apierr.TypeNotFound,
		"question_not_pending", "the question is not pending")
}

// toQuestion converts one pending request to the wire shape.
func toQuestion(data protocol.QuestionData) protocol.Question {
	out := protocol.Question{
		ID:          protocol.ID(data.ID),
		SessionID:   protocol.ID(data.SessionID),
		WorkspaceID: protocol.ID(data.WorkspaceID),
		CallID:      protocol.ID(data.CallID),
		MessageID:   protocol.ID(data.MessageID),
		Questions:   make([]protocol.QuestionPrompt, len(data.Questions)),
		CreatedAt:   data.CreatedAt,
	}
	for i, prompt := range data.Questions {
		out.Questions[i] = protocol.QuestionPrompt{
			Header:   prompt.Header,
			Question: prompt.Question,
			Options:  make([]protocol.QuestionOption, len(prompt.Options)),
			Multiple: prompt.Multiple,
		}
		for j, option := range prompt.Options {
			out.Questions[i].Options[j] = protocol.QuestionOption{Label: option.Label}
			if option.Description != "" {
				out.Questions[i].Options[j].Description = protocol.NewOptString(option.Description)
			}
		}
	}
	return out
}

// toQuestionReply converts one winning answer to the wire shape.
func toQuestionReply(reply *protocol.QuestionRepliedData) *protocol.QuestionReply {
	out := &protocol.QuestionReply{
		QuestionID: protocol.ID(reply.QuestionID),
		SessionID:  protocol.ID(reply.SessionID),
		Answers:    reply.Answers,
		Dismissed:  reply.Dismissed,
		Actor:      reply.Actor,
		At:         reply.At,
	}
	if reply.Message != "" {
		out.Message = protocol.NewOptString(reply.Message)
	}
	if reply.ClientID != "" {
		out.ClientID = protocol.NewOptString(reply.ClientID)
	}
	return out
}
