package clientkit_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/ijkzen/artemis/internal/clientkit"
)

// TestConnectionPredictPromptWireContract protects clientkit's prediction
// call shape: POST to the session's prompt-prediction path with numeric
// revision JSON, decoding candidates and decision into client types, and
// surfacing HTTP errors as errors rather than fake suggestions.
func TestConnectionPredictPromptWireContract(t *testing.T) {
	t.Parallel()

	var seenBody map[string]any
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/sessions/ses_ok/prompt-prediction" && r.Method == http.MethodPost {
			_ = json.NewDecoder(r.Body).Decode(&seenBody)
			_, _ = w.Write([]byte(`{"decision":"show","candidates":[{"text":"try again","confidence":0.91}],"topConfidence":0.91,"requestID":"r1"}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"code":"server_error","message":"boom"}}`))
	})
	conn, err := clientkit.NewConnection(clientkit.ConnectionConfig{
		Endpoint:  "http://artemis.invalid",
		Pin:       [32]byte{9},
		Tokens:    clientkit.StaticToken("test-token"),
		Transport: clientkit.NewHandlerTransport(handler),
	})
	if err != nil {
		t.Fatalf("NewConnection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	res, err := conn.PredictPrompt(context.Background(), "ses_ok", 42)
	if err != nil || res.Decision != "show" || len(res.Candidates) != 1 || res.Candidates[0].Text != "try again" || res.TopConfidence != 0.91 {
		t.Fatalf("PredictPrompt result = %+v err=%v", res, err)
	}
	if rev, ok := seenBody["revision"].(float64); !ok || int64(rev) != 42 {
		t.Fatalf("sent revision = %v (%T), want 42", seenBody["revision"], seenBody["revision"])
	}

	if _, err := conn.PredictPrompt(context.Background(), "ses_err", 42); err == nil {
		t.Fatal("HTTP 500 prediction response returned nil error, want error")
	}
}
