package agent

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

func TestAppendReasoningMergesStreamedArtifacts(t *testing.T) {
	t.Parallel()

	meta := &provider.ProviderMeta{ProviderID: "p", ModelID: "m", Protocol: provider.ProtocolOpenAIChat}
	var parts []provider.ReasoningPart
	appendReasoning(&parts, &provider.ReasoningDelta{Text: "one ", Meta: meta})
	appendReasoning(&parts, &provider.ReasoningDelta{Text: "two", Meta: meta})
	if len(parts) != 1 || parts[0].Text != "one two" || parts[0].Meta == nil || parts[0].Meta.ProviderID != "p" {
		t.Fatalf("chat parts = %#v, want one merged artifact", parts)
	}

	parts = nil
	origin := &provider.ProviderMeta{ProviderID: "p", ModelID: "m", Protocol: provider.ProtocolAnthropicMessages}
	appendReasoning(&parts, &provider.ReasoningDelta{Text: "why"})
	appendReasoning(&parts, &provider.ReasoningDelta{Meta: &provider.ProviderMeta{
		ProviderID: "p", ModelID: "m", Protocol: provider.ProtocolAnthropicMessages, Signature: "sig",
	}})
	if len(parts) != 1 || parts[0].Text != "why" || parts[0].Meta == nil ||
		parts[0].Meta.Signature != "sig" || parts[0].Meta.ProviderID != origin.ProviderID {
		t.Fatalf("anthropic parts = %#v, want text and signature in one artifact", parts)
	}

	appendReasoning(&parts, &provider.ReasoningDelta{Text: "second"})
	appendReasoning(&parts, &provider.ReasoningDelta{Meta: &provider.ProviderMeta{
		ProviderID: "p", ModelID: "m", Protocol: provider.ProtocolAnthropicMessages, Signature: "sig2",
	}})
	if len(parts) != 2 || parts[1].Text != "second" || parts[1].Meta.Signature != "sig2" {
		t.Fatalf("two-block parts = %#v, want a new artifact after the signature", parts)
	}
}

func TestBuildProviderMessagesReplaysDurableReasoningAndToolMeta(t *testing.T) {
	t.Parallel()

	runtime := &Runtime{}
	request := runtime.buildProviderMessages(context.Background(),
		[]state.Message{{
			ID:     "msg_1",
			Role:   protocol.MessageRoleAssistant,
			Text:   "answer",
			Status: protocol.MessageStatusComplete,
			Reasoning: []protocol.MessageReasoningData{{
				Text: "why",
				Meta: &protocol.ProviderMetaData{
					ProviderID: "p", ModelID: "m", Protocol: "anthropic-messages", Signature: "sig",
				},
			}},
		}},
		[]state.ToolExchange{{
			MessageID: "msg_1", ToolCallID: "call_x", ProviderCallID: "call_prov",
			Tool: "read", Input: json.RawMessage(`{"path":"a"}`),
			Meta: &protocol.ProviderMetaData{ProviderID: "p", ModelID: "m", ItemID: "fc_1"},
		}})
	if len(request) != 2 {
		t.Fatalf("request = %#v, want the assistant message and its tool result", request)
	}
	message := request[0]
	if len(message.Reasoning) != 1 || message.Reasoning[0].Text != "why" ||
		message.Reasoning[0].Meta == nil || message.Reasoning[0].Meta.Signature != "sig" {
		t.Errorf("reasoning = %#v, want the durable artifact", message.Reasoning)
	}
	if len(message.ToolCalls) != 1 || message.ToolCalls[0].Meta == nil ||
		message.ToolCalls[0].Meta.ItemID != "fc_1" {
		t.Errorf("tool calls = %#v, want the durable metadata", message.ToolCalls)
	}
}
