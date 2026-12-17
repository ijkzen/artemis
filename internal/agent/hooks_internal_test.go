package agent

import (
	"reflect"
	"testing"

	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/provider"
)

// TestProviderMessagesRoundTripThroughHook protects the hook conversion
// boundary: lowering provider messages to LLM messages for a hook and back
// preserves text, attachment parts (including their internal kind marker),
// tool calls, reasoning replay metadata, provider metadata, and tool results
// when the hook does not edit them.
func TestProviderMessagesRoundTripThroughHook(t *testing.T) {
	t.Parallel()

	original := []provider.Message{
		{
			Role: provider.RoleUser,
			Text: "hello",
			Parts: []provider.ContentPart{
				{Kind: provider.ContentText, Filename: "notes.txt", MIME: "text/plain", Size: 5, Text: "note!"},
				{Kind: provider.ContentImage, Filename: "pic.png", MIME: "image/png", Size: 3, Data: []byte{1, 2, 3}},
			},
		},
		{
			Role: provider.RoleAssistant,
			Text: "calling",
			ToolCalls: []provider.ToolCall{{
				ID: "call_1", Name: "read", Input: `{"path":"a.go"}`,
				Meta: &provider.ProviderMeta{
					ProviderID: "anthropic", ModelID: "m",
					Protocol: provider.ProtocolAnthropicMessages, Signature: "sig",
				},
			}},
			Reasoning: []provider.ReasoningPart{{
				Text: "why",
				Meta: &provider.ProviderMeta{ProviderID: "anthropic", ModelID: "m", Signature: "rsig"},
			}},
		},
		{
			Role: provider.RoleTool, ToolCallID: "call_1", Text: "result text",
			Parts: []provider.ContentPart{
				{Kind: provider.ContentImage, Filename: "out.png", MIME: "image/png", Size: 2, Data: []byte{4, 5}},
			},
		},
	}

	converted := providerMessagesToHook(original)
	if len(converted) != 3 {
		t.Fatalf("hook messages = %d, want 3", len(converted))
	}
	userParts := converted[0].Content
	if len(userParts) != 3 {
		t.Fatalf("user content parts = %d, want text + marked text + media", len(userParts))
	}
	if text, ok := userParts[0].(*hook.TextPart); !ok || text.Text != "hello" || text.Metadata != nil {
		t.Errorf("user text part = %#v, want an unmarked hello", userParts[0])
	}
	if text, ok := userParts[1].(*hook.TextPart); !ok || text.Text != "note!" ||
		text.Metadata[partKindKey] != string(provider.ContentText) || text.Metadata[partFilenameKey] != "notes.txt" {
		t.Errorf("user attachment text part = %#v, want its internal marker", userParts[1])
	}
	if media, ok := userParts[2].(*hook.MediaPart); !ok || media.Filename != "pic.png" {
		t.Errorf("user media part = %#v, want pic.png", userParts[2])
	} else if source, ok := media.Media.Source.(*hook.Base64MediaSource); !ok || source.Data != "AQID" {
		t.Errorf("media source = %#v, want base64 AQID", media.Media.Source)
	}

	assistantParts := converted[1].Content
	var sawCall, sawReasoning bool
	for _, part := range assistantParts {
		switch typed := part.(type) {
		case *hook.ToolCallPart:
			sawCall = typed.ID == "call_1" && typed.Name == "read" && typed.ProviderMetadata["anthropic"]["signature"] == "sig"
		case *hook.ReasoningPart:
			sawReasoning = typed.Text == "why" && typed.ProviderMetadata["anthropic"]["signature"] == "rsig"
		}
	}
	if !sawCall || !sawReasoning {
		t.Errorf("assistant content = %#v, want the tool call and reasoning with provider metadata", assistantParts)
	}

	toolResult, ok := converted[2].Content[0].(*hook.ToolResultPart)
	if !ok || toolResult.ID != "call_1" || toolResult.Result.Type != "content" {
		t.Fatalf("tool message content = %#v, want a content tool-result for call_1", converted[2].Content)
	}
	items, ok := toolResult.Result.Value.([]hook.ToolContent)
	if !ok || len(items) != 2 {
		t.Fatalf("tool result content = %#v, want text plus the image attachment", toolResult.Result.Value)
	}

	roundTripped := hookMessagesToProvider(converted)
	if !reflect.DeepEqual(roundTripped, original) {
		t.Errorf("round trip mismatch:\n got: %#v\nwant: %#v", roundTripped, original)
	}
}
