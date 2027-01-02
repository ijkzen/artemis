package daemon

import (
	"context"
	"errors"

	"github.com/ijkzen/artemis/internal/agent"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// PredictSessionPrompt implements POST /api/v1/sessions/{id}/prompt-prediction.
// It is strictly read-only with respect to durable session state and SSE: an
// internal failure or a disabled setting answers 200 with decision
// "unavailable", never a 5xx the composer would surface to the user.
func (h *Handler) PredictSessionPrompt(ctx context.Context, req *protocol.PromptPredictionRequest, params protocol.PredictSessionPromptParams) (*protocol.PromptPredictionResponse, error) {
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	if h.runtime == nil || !h.runtime.Accepting() {
		return promptPredictionWireOutcome(agent.PromptPredictionUnavailable, nil, 0, req.RequestID), nil
	}
	// Never start model work while a composer-adjacent ask is open: the user
	// already has options or an approval card to answer.
	if h.gate != nil && len(h.gate.Pending(sessionID)) > 0 {
		return promptPredictionWireOutcome(agent.PromptPredictionUnavailable, nil, 0, req.RequestID), nil
	}
	if h.questions != nil && len(h.questions.Pending(sessionID)) > 0 {
		return promptPredictionWireOutcome(agent.PromptPredictionUnavailable, nil, 0, req.RequestID), nil
	}
	out, err := h.runtime.PredictPrompt(ctx, sessionID, req.Revision)
	if err != nil {
		if errors.Is(err, state.ErrNotFound) {
			return nil, notFound(err, "session_not_found", "session not found")
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Never log candidate or conversation text (SEC-4).
		h.logger.Warn("daemon: prompt prediction failed", "session", sessionID, "error", err)
		return promptPredictionWireOutcome(agent.PromptPredictionUnavailable, nil, 0, req.RequestID), nil
	}
	return promptPredictionWireOutcome(out.Decision, out.Candidates, out.TopConfidence, req.RequestID), nil
}

func promptPredictionWireOutcome(decision agent.PromptPredictionDecision, cands []agent.PromptPredictionCandidate, top float64, requestID protocol.OptString) *protocol.PromptPredictionResponse {
	items := make([]protocol.PromptPredictionCandidate, 0, len(cands))
	for _, c := range cands {
		items = append(items, protocol.PromptPredictionCandidate{Text: c.Text, Confidence: c.Confidence})
	}
	resp := &protocol.PromptPredictionResponse{
		Decision:      protocol.PromptPredictionResponseDecision(decision),
		Candidates:    items,
		TopConfidence: top,
	}
	if requestID.Set {
		resp.RequestID = protocol.NewOptString(requestID.Value)
	}
	return resp
}
