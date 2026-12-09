package server_test

import (
	"context"
	"iter"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

func TestFirstPromptGeneratesAnUntitledSessionTitle(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	models := fake.New(
		fake.Step{Deltas: []string{"Hello!"}},
		fake.Step{Deltas: []string{"Greeting"}},
	)
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: models})
	workspace := createWorkspace(t, client)
	session := createSession(t, client, workspace.ID, "")

	out, stop := pump(t, func(ctx context.Context) iter.Seq2[protocol.EventEnvelope, error] {
		return client.SessionLog(ctx, session.ID, 0, true)
	})
	defer stop()
	expectStream(t, out, "session.created:1")
	expectStream(t, out, "log.synced:1")

	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "hello"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	events := collectUntil(t, out, protocol.EventSessionRenamed)
	renamed := events[len(events)-1]
	data, err := protocol.DecodeEventData(renamed.Type, protocol.EventVersion1, renamed.Data)
	if err != nil {
		t.Fatalf("decode session.renamed: %v", err)
	}
	if got := data.(*protocol.SessionRenamedData).Title; got != "Greeting" {
		t.Errorf("generated title = %q, want Greeting", got)
	}

	stored, err := client.GetSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if stored.Title != "Greeting" {
		t.Errorf("session title = %q, want Greeting", stored.Title)
	}
	requests := models.Requests()
	if got := len(requests); got != 2 {
		t.Fatalf("provider requests = %d, want the answer and title requests", got)
	}
	titleRequest := requests[1]
	if !strings.Contains(titleRequest.System, "Write a short session title.") {
		t.Errorf("title system prompt = %q, want the title agent prompt", titleRequest.System)
	}
	if len(titleRequest.Tools) != 0 {
		t.Errorf("title request tools = %d, want none", len(titleRequest.Tools))
	}
	if len(titleRequest.Messages) != 2 || titleRequest.Messages[0].Text != "hello" || titleRequest.Messages[1].Text != "Hello!" {
		t.Errorf("title request messages = %+v, want the first exchange", titleRequest.Messages)
	}
}
