package clientkit_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/protocol"
)

// The model picker's read: GET /api/v1/models decodes the merged catalog.
func TestConnectionModelsReadsTheCatalog(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/models", http.StatusOK,
		`{"models":[{"id":"openai/gpt-test","providerID":"p_0192f3a0-7b1c-7d2e-8f3a-123456789abc","modelID":"gpt-test","name":"GPT Test","protocol":"openai_chat","available":true,"capabilities":{"tools":true,"input":["text"],"output":["text"]},"limits":{"context":4096,"input":4096,"output":1024},"variants":[]}]}`)
	conn := newCmdConn(t, fake)

	list, err := conn.Models(context.Background(), "", false)
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if len(list.Models) != 1 || list.Models[0].Name != "GPT Test" {
		t.Fatalf("Models = %+v, want one model named GPT Test", list.Models)
	}
	if fake.hits("/models") == 0 {
		t.Errorf("GET /api/v1/models never reached the server")
	}
}

// The picker asks for unavailable entries so it can say why they cannot be
// chosen: the flag travels as the query parameter the endpoint documents.
func TestConnectionModelsRequestsUnavailableEntries(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/models", http.StatusOK, `{"models":[]}`)
	conn := newCmdConn(t, fake)

	if _, err := conn.Models(context.Background(), "", true); err != nil {
		t.Fatalf("Models: %v", err)
	}
	fake.mu.Lock()
	queries := append([]string(nil), fake.queries["/models"]...)
	fake.mu.Unlock()
	if len(queries) != 1 || !strings.Contains(queries[0], "includeUnavailable=true") {
		t.Fatalf("queries = %q, want includeUnavailable=true", queries)
	}
}

// The model picker's write: PATCH /api/v1/sessions/{id} applies the durable
// model selection and decodes the updated session.
func TestConnectionUpdateSessionAppliesTheModel(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/"+watchSession, http.StatusOK,
		`{"id":"`+watchSession+`","workspaceID":"ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc","directory":"/tmp","title":"Picked","status":"idle","created":5,"updated":9}`)
	conn := newCmdConn(t, fake)

	session, err := conn.UpdateSession(context.Background(), protocol.ID(watchSession),
		&protocol.UpdateSessionRequest{Model: protocol.NewOptString("openai/gpt-test")})
	if err != nil {
		t.Fatalf("UpdateSession: %v", err)
	}
	if session.Title != "Picked" {
		t.Fatalf("session title = %q, want Picked", session.Title)
	}
	if fake.hits("/"+watchSession) == 0 {
		t.Errorf("PATCH /api/v1/sessions/{id} never reached the server")
	}
}

// A failing catalog read surfaces as an error, not as an empty list.
func TestConnectionModelsFailsClosed(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/models", http.StatusInternalServerError, errorBody(500, "api", "try_later", "no"))
	conn := newCmdConn(t, fake)

	if _, err := conn.Models(context.Background(), "", false); err == nil {
		t.Fatalf("Models with a failing server: want an error")
	}
}
