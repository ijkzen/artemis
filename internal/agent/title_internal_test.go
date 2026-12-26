package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// TestGenerateTitleRetriesAfterEmptyOutput proves an empty title stream
// returns a visible error without renaming the session, and a later
// synchronous attempt succeeds and renames it.
func TestGenerateTitleRetriesAfterEmptyOutput(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	ws, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, ws.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text: "输出一下当前硬件信息", Delivery: protocol.InboxDeliveryQueue,
	}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}

	models := fake.New(
		fake.Step{}, // finish with no text deltas
		fake.Step{Deltas: []string{"硬件信息查询"}},
	)
	runtime := New(store, Options{
		Provider: models,
		Model:    "prov-a/model-a",
		TitleContext: func(context.Context, string, string) (*TurnContext, error) {
			return &TurnContext{System: "title sys", Model: "prov-a/model-a", AgentID: "title"}, nil
		},
	})

	if err := runtime.generateTitle(ctx, session.ID, ws.ID); err == nil {
		t.Fatal("empty title stream returned nil error, want an error so the caller logs and can retry")
	}
	stored, err := store.GetSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if stored.Title != "" {
		t.Fatalf("title after empty stream = %q, want untitled", stored.Title)
	}

	if err := runtime.generateTitle(ctx, session.ID, ws.ID); err != nil {
		t.Fatalf("second generateTitle: %v", err)
	}
	stored, err = store.GetSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("GetSession after retry: %v", err)
	}
	if stored.Title != "硬件信息查询" {
		t.Errorf("retried title = %q, want 硬件信息查询", stored.Title)
	}
}

// TestTitleInputBoundsAndCollapsesFirstUserPrompt proves titleInput uses only
// the first user prompt with whitespace collapsed and rune-bounded input.
func TestTitleInputBoundsAndCollapsesFirstUserPrompt(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	ws, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, ws.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	longText := "  修复\n\t网关   鉴权 " + strings.Repeat("长", maxTitleInputRunes) + "  "
	if _, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text: longText, Delivery: protocol.InboxDeliveryQueue,
	}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt 1: %v", err)
	}
	if _, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{
		Text: "第二条用户消息", Delivery: protocol.InboxDeliveryQueue,
	}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt 2: %v", err)
	}

	input, err := runtimeForTitleInput(store).titleInput(ctx, session.ID)
	if err != nil {
		t.Fatalf("titleInput: %v", err)
	}
	runes := []rune(input)
	if len(runes) != maxTitleInputRunes {
		t.Fatalf("title input runes = %d, want %d", len(runes), maxTitleInputRunes)
	}
	if !strings.HasPrefix(input, "修复 网关 鉴权 长") {
		t.Errorf("title input prefix = %q, want collapsed first prompt prefix", input[:min(len(input), 40)])
	}
}

func runtimeForTitleInput(store *state.Store) *Runtime {
	return New(store, Options{})
}
