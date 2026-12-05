package server_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

// validSummary builds a summary with every fixed heading.
func validSummary(body string) string {
	headings := []string{
		"Objective", "Requirements", "Decisions", "Work State", "Next Move",
		"Relevant Files", "Important Context", "Active Skills", "Background Work",
	}
	var summary strings.Builder
	for _, heading := range headings {
		summary.WriteString("## " + heading + "\n")
		if heading == "Objective" {
			summary.WriteString(body + "\n\n")
		} else {
			summary.WriteString("None.\n\n")
		}
	}
	return summary.String()
}

// newestUserMessage returns the newest user message of the session.
func newestUserMessage(t *testing.T, client *sdk.Client, sessionID protocol.ID) protocol.Message {
	t.Helper()
	synced, err := client.SessionSync(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("SessionSync: %v", err)
	}
	for i := len(synced.Messages) - 1; i >= 0; i-- {
		if synced.Messages[i].Role == protocol.MessageRoleUser {
			return synced.Messages[i]
		}
	}
	t.Fatal("the session has no user message")
	return protocol.Message{}
}

func TestCompactionIsManualDurableAndVisibleInSync(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	summary := validSummary("Manual compaction from the SDK.")
	models := fake.New(
		fake.Step{Deltas: []string{"first answer"}},
		fake.Step{Deltas: []string{"second answer"}},
		fake.Step{Deltas: []string{summary}},
	)
	srv, client := runtimeServer(t, dir, agent.Options{
		Provider:             models,
		CompactionKeepTokens: 5,
	})

	advertised := false
	for _, capability := range client.Meta().Capabilities {
		if capability == protocol.CapabilityCompaction {
			advertised = true
		}
	}
	if !advertised {
		t.Errorf("capabilities = %v, want %s", client.Meta().Capabilities, protocol.CapabilityCompaction)
	}

	_, session := workspaceAndSession(t, client)
	if _, err := client.Run(ctx, session.ID, "first question", sdk.RunOptions{}); err != nil {
		t.Fatalf("Run first: %v", err)
	}
	if _, err := client.Run(ctx, session.ID, "second question", sdk.RunOptions{}); err != nil {
		t.Fatalf("Run second: %v", err)
	}
	wantBoundary := newestUserMessage(t, client, session.ID)

	compacted, err := client.Compact(ctx, session.ID)
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if compacted.Trigger != protocol.CompactionTriggerManual || compacted.Agent != agent.CompactionAgentID {
		t.Errorf("compaction = %+v, want manual by the compaction agent", compacted)
	}
	if string(compacted.FirstKeptMessageID) != string(wantBoundary.ID) {
		t.Errorf("first kept = %s, want the newest user message %s", compacted.FirstKeptMessageID, wantBoundary.ID)
	}
	if compacted.Summary != strings.TrimSpace(summary) {
		t.Errorf("summary = %q, want the generated summary", compacted.Summary)
	}

	synced, err := client.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync: %v", err)
	}
	if len(synced.Compactions) != 1 || synced.Compactions[0].ID != compacted.ID {
		t.Errorf("sync compactions = %+v, want the stored record", synced.Compactions)
	}
	if len(synced.Messages) != 4 {
		t.Errorf("sync messages = %d, want the full transcript kept", len(synced.Messages))
	}

	// A restart keeps the record, the transcript, and the summary the next
	// request starts from.
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	_ = client.Close()

	restarted := fake.New(fake.Step{Deltas: []string{"third answer"}})
	_, restartedClient := runtimeServer(t, dir, agent.Options{
		Provider:             restarted,
		CompactionKeepTokens: 5,
	})
	synced, err = restartedClient.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync after restart: %v", err)
	}
	if len(synced.Compactions) != 1 || synced.Compactions[0].ID != compacted.ID ||
		synced.Compactions[0].FirstKeptMessageID != compacted.FirstKeptMessageID ||
		synced.Compactions[0].Summary != compacted.Summary {
		t.Errorf("compactions after restart = %+v, want the durable record", synced.Compactions)
	}
	if len(synced.Messages) != 4 {
		t.Errorf("messages after restart = %d, want the full transcript", len(synced.Messages))
	}

	if _, err := restartedClient.Run(ctx, session.ID, "third question", sdk.RunOptions{}); err != nil {
		t.Fatalf("Run after restart: %v", err)
	}
	requests := restarted.Requests()
	if len(requests) != 1 {
		t.Fatalf("provider requests after restart = %d, want 1", len(requests))
	}
	first := requests[0].Messages[0]
	if first.Role != "user" || !strings.Contains(first.Text, compacted.Summary) {
		t.Errorf("first request message = %+v, want the durable summary", first)
	}
	for _, message := range requests[0].Messages {
		if strings.Contains(message.Text, "first question") || strings.Contains(message.Text, "first answer") {
			t.Errorf("request after restart carries replaced text: %q", message.Text)
		}
	}
}

func TestCompactionRefusesBusyEmptyAndUnparseableSessions(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	release := make(chan struct{})
	models := fake.New(
		fake.Step{Deltas: []string{"held"}, Hold: func(ctx context.Context) {
			select {
			case <-release:
			case <-ctx.Done():
			}
		}},
		fake.Step{Deltas: []string{"second answer"}},
		fake.Step{Deltas: []string{"## Objective\nOnly one section."}},
		fake.Step{Deltas: []string{"Still missing the headings."}},
	)
	_, client := runtimeServer(t, t.TempDir(), agent.Options{
		Provider:             models,
		CompactionKeepTokens: 5,
	})
	_, session := workspaceAndSession(t, client)

	// A session with no conversation has nothing to replace.
	var api *sdk.APIError
	if _, err := client.Compact(ctx, session.ID); !errors.As(err, &api) ||
		api.Status != http.StatusConflict || api.Code != "nothing_to_compact" {
		t.Fatalf("Compact on an empty session = %v, want 409 nothing_to_compact", err)
	}

	// A running execution blocks a manual compaction.
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "first question"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	waitFor(t, "the execution to start", func() bool { return busy(t, client, session.ID) })
	if _, err := client.Compact(ctx, session.ID); !errors.As(err, &api) ||
		api.Status != http.StatusConflict || api.Code != "busy" {
		t.Fatalf("Compact while busy = %v, want 409 busy", err)
	}
	close(release)
	waitFor(t, "the first execution to finish", func() bool { return !busy(t, client, session.ID) })
	if _, err := client.Run(ctx, session.ID, "second question", sdk.RunOptions{}); err != nil {
		t.Fatalf("Run second: %v", err)
	}

	// Both summary attempts miss headings, so compaction fails closed and
	// writes no record.
	if _, err := client.Compact(ctx, session.ID); !errors.As(err, &api) ||
		api.Status != http.StatusBadGateway || api.Code != "compaction_failed" {
		t.Fatalf("Compact with an unparseable summary = %v, want 502 compaction_failed", err)
	}
	synced, err := client.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync: %v", err)
	}
	if len(synced.Compactions) != 0 {
		t.Errorf("compactions after a failed summary = %+v, want none", synced.Compactions)
	}
	if got := models.Calls(); got != 4 {
		t.Errorf("provider calls = %d, want the held turn, the second run, and the summary retry", got)
	}
}
