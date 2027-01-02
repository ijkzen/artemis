package clientkit

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/ijkzen/artemis/protocol"
)

// PromptPredictionRequestTimeout exceeds the server's 20s prediction model
// timeout so the server's structured non-show decision arrives first.
const PromptPredictionRequestTimeout = 25 * time.Second

// PromptPredictionCandidate is one client-facing prediction candidate.
type PromptPredictionCandidate struct {
	Text       string
	Confidence float64
}

// PromptPredictionResult is the client-facing prediction response.
type PromptPredictionResult struct {
	Decision      string
	Candidates    []PromptPredictionCandidate
	TopConfidence float64
}

// PredictPrompt asks the server for a next-prompt prediction for sessionID at
// the caller's current applied durable revision. Cancel ctx to abandon an
// in-flight query when the draft or session changes; the server cancels its
// upstream model stream with the request context.
func (c *Connection) PredictPrompt(ctx context.Context, sessionID string, revision int64) (*PromptPredictionResult, error) {
	req := &protocol.PromptPredictionRequest{Revision: revision}
	var resp protocol.PromptPredictionResponse
	path := "/api/v1/sessions/" + url.PathEscape(sessionID) + "/prompt-prediction"
	if err := c.sendJSONWithTimeout(ctx, http.MethodPost, path, req, &resp, PromptPredictionRequestTimeout); err != nil {
		return nil, err
	}
	cands := make([]PromptPredictionCandidate, 0, len(resp.Candidates))
	for _, item := range resp.Candidates {
		cands = append(cands, PromptPredictionCandidate{Text: item.Text, Confidence: item.Confidence})
	}
	return &PromptPredictionResult{
		Decision:      string(resp.Decision),
		Candidates:    cands,
		TopConfidence: resp.TopConfidence,
	}, nil
}
