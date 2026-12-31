package server_test

import (
	"context"
	"iter"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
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
	if titleRequest.System != auxExpectedTitlePrompt {
		t.Errorf("title system prompt must equal the title profile prompt (title.txt verbatim), got %q", titleRequest.System)
	}
	if len(titleRequest.Tools) != 0 {
		t.Errorf("title request tools = %d, want none", len(titleRequest.Tools))
	}
	// The title input must be one user message, never the raw conversation
	// ending on an assistant reply (Anthropic prefill continuation).
	if len(titleRequest.Messages) != 1 || titleRequest.Messages[0].Role != provider.RoleUser || titleRequest.Messages[0].Text != "hello" {
		t.Errorf("title request messages = %+v, want one user source-material message", titleRequest.Messages)
	}
}

// TestTitleRequestAvoidsAssistantPrefillAfterToolTurn proves that after a turn
// whose final entry is assistant text following tool calls, the title request
// still sends only one user message (the first prompt), never assistant prefill.
func TestTitleRequestAvoidsAssistantPrefillAfterToolTurn(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	models := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{{ID: "call_1", Name: "bash", Input: `{"command":"sysctl"}`}}},
		fake.Step{Deltas: []string{"M4 Pro, 48 GB RAM"}},
		fake.Step{Deltas: []string{"查看当前硬件信息"}},
	)
	_, client := runtimeServer(t, t.TempDir(), agent.Options{SuppressMemoryExtraction: true, Provider: models})
	workspace := createWorkspace(t, client)
	session := createSession(t, client, workspace.ID, "")

	const firstPrompt = "输出一下当前硬件信息"
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: firstPrompt}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	var storedTitle string
	for time.Now().Before(deadline) {
		stored, err := client.GetSession(ctx, session.ID)
		if err != nil {
			t.Fatalf("GetSession: %v", err)
		}
		if storedTitle = stored.Title; storedTitle != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if storedTitle != "查看当前硬件信息" {
		t.Fatalf("session title = %q, want 查看当前硬件信息", storedTitle)
	}

	requests := models.Requests()
	if len(requests) < 3 {
		t.Fatalf("provider requests = %d, want main steps plus title request", len(requests))
	}
	titleRequest := requests[len(requests)-1]
	msgs := titleRequest.Messages
	if len(msgs) != 1 || msgs[0].Role != provider.RoleUser || msgs[0].Text != firstPrompt {
		t.Errorf("title request messages = %+v, want single user prompt %q", msgs, firstPrompt)
	}
	if titleRequest.MaxOutputTokens <= 256 {
		t.Errorf("title request MaxOutputTokens = %d, want headroom above 256 for reasoning", titleRequest.MaxOutputTokens)
	}
}
