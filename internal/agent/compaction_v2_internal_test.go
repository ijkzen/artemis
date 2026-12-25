package agent

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// calculateCeiling keeps upstream's 10%/16k reserve condition and buffer override.
func TestCalculateCeilingUpstreamConditions(t *testing.T) {
	t.Parallel()

	cases := []struct {
		window int64
		buffer *int64
		want   int64
	}{
		{100_000, nil, 84_000},
		{200_000, nil, 180_000},
		{32_000, nil, 16_000},
		{20_000, nil, 18_000},
		{100_000, ptrInt64(5_000), 95_000},
		{100_000, ptrInt64(0), 100_000},
		{0, nil, math.MaxInt64},
	}
	for _, tc := range cases {
		if got := calculateCeiling(tc.window, tc.buffer); got != tc.want {
			t.Errorf("calculateCeiling(%d, %v) = %d, want %d", tc.window, tc.buffer, got, tc.want)
		}
	}
}

func ptrInt64(v int64) *int64 { return &v }

func TestFittedOutputLimitAddsFifteenPercentMargin(t *testing.T) {
	t.Parallel()

	// room = 100k - 10k measured - ceil(60k * 1.15) = 21k (not 30k).
	if got := fittedOutputLimit(100_000, 50_000, 10_000, 60_000, false); got != 21_000 {
		t.Errorf("fittedOutputLimit with estimate margin = %d, want 21,000", got)
	}
	if got := fittedOutputLimit(100_000, 50_000, 10_000, 80_000, false); got != 1_024 {
		t.Errorf("small room output limit = %d, want floor 1,024", got)
	}
	if got := fittedOutputLimit(0, 50_000, 0, 100, true); got != 32_000 {
		t.Errorf("unknown-window summary limit = %d, want summary cap 32,000", got)
	}
}

func TestEstimatePromptUsesSameModelUsageAnchorAndSkipsSystemTools(t *testing.T) {
	t.Parallel()

	usage := func(providerID, modelID string, input int64) *protocol.UsageData {
		return &protocol.UsageData{
			InputTokens: input, CacheReadTokens: 20, CacheWriteTokens: 5,
			OutputTokens: 30, ReasoningTokens: 7, ProviderID: providerID, ModelID: modelID, Source: "provider",
		}
	}
	messages := []state.Message{
		{ID: "u0", Role: protocol.MessageRoleUser, Status: protocol.MessageStatusComplete, Text: "question zero"},
		{ID: "a1", Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusComplete, Text: "long measured answer", Usage: usage("p", "m", 1_000)},
		{ID: "u1", Role: protocol.MessageRoleUser, Status: protocol.MessageStatusComplete, Text: "newer question"},
		{ID: "a2", Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusComplete, Text: "other model answer", Usage: usage("p", "different", 50_000)},
		{ID: "u2", Role: protocol.MessageRoleUser, Status: protocol.MessageStatusComplete, Text: "tail question"},
	}
	seqs := map[string]int64{"u0": 1, "a1": 2, "u1": 3, "a2": 4, "u2": 5}
	snapshot := &conversationSnapshot{messages: messages, seqs: seqs, notices: map[string]string{}}
	r := &Runtime{}
	target := compactionTarget{
		model: "p/m", system: strings.Repeat("S", 400),
		tools: []provider.ToolDefinition{{Name: "tool", Description: strings.Repeat("d", 400), InputSchema: []byte(`{"type":"object"}`)}},
	}
	items := r.activeHistory(snapshot)
	measured, estimated := r.estimatePrompt(context.Background(), snapshot, items, target)
	if measured != 1_000+20+5+30+7 {
		t.Fatalf("measured = %d, want full input/cache/output/reasoning sum 1,062", measured)
	}
	// a2 belongs to another model so it is estimated locally, along with u1/u2,
	// but system/tools are already covered by the anchor and excluded.
	mustInclude := estimateTextTokens("other model answer") + estimateTextTokens("newer question") + estimateTextTokens("tail question")
	if estimated < mustInclude || estimated >= measured {
		t.Errorf("estimated after anchor = %d, expected local tail around %d without system/tools", estimated, mustInclude)
	}

	// Only same-provider usage from another provider is rejected too.
	messages[1].Usage.ProviderID = "other-provider"
	onlyM1 := &conversationSnapshot{messages: messages[:3], seqs: seqs, notices: map[string]string{}}
	fullMeasured, fullEstimated := r.estimatePrompt(context.Background(), onlyM1, r.activeHistory(onlyM1), target)
	if fullMeasured != 0 || fullEstimated < estimateTextTokens(target.system) {
		t.Errorf("no-anchor estimate = (%d, %d), want system/tools included", fullMeasured, fullEstimated)
	}
}

func TestEstimateMediaImagePDFUpstreamCosts(t *testing.T) {
	t.Parallel()

	message := provider.Message{Parts: []provider.ContentPart{
		{Kind: provider.ContentImage, MIME: "image/png", Data: make([]byte, 500_000)},
		{Kind: provider.ContentPDF, MIME: "application/pdf", Data: make([]byte, 500_000)},
		{Kind: provider.ContentText, Text: "abcd"},
	}}
	if got := estimateMessageTokens(message); got != 1_500+2_000+1 {
		t.Errorf("media estimate = %d, want 3,501", got)
	}
}

func TestSplitConversationExplicitKeepZeroAndPendingSuffix(t *testing.T) {
	t.Parallel()

	messages := []state.Message{
		userMessage("u1", "first question"), assistantMessage("a1", "first answer"),
		userMessage("u2", "second question"), assistantMessage("a2", "second answer"),
	}
	snapshot := &conversationSnapshot{messages: messages, seqs: map[string]int64{}, notices: map[string]string{}}
	r := &Runtime{}
	keepZero := int64(0)
	r.opts.CompactionKeepTokens = 0
	r.opts.CompactionKeepTokensSet = true
	split := r.splitConversation(snapshot, r.activeHistory(snapshot), keepZero)
	if split == nil {
		t.Fatal("splitConversation returned nil on multi-turn history")
	}
	// Explicit keep=0 still follows V2 recentStart: latest user boundary keeps the
	// newest exchange when userBoundary/latestUser are 0? For u2 at index 2 it is >0.
	if !strings.Contains(split.recent, "second question") || strings.Contains(split.recent, "first question") {
		t.Errorf("keep=0 recent = %q, want newest user boundary", split.recent)
	}
	single := &conversationSnapshot{messages: messages[:2], seqs: map[string]int64{}, notices: map[string]string{}}
	singleSplit := r.splitConversation(single, r.activeHistory(single), 0)
	if singleSplit == nil || singleSplit.recent != "" {
		t.Fatalf("single exchange keep=0 split = %+v, want all summarized and empty recent", singleSplit)
	}
}

type deliverScriptProvider struct {
	mu       sync.Mutex
	requests []provider.Request
	steps    []func(call int, req provider.Request) ([]provider.Event, error)
	calls    int
}

func (p *deliverScriptProvider) Stream(_ context.Context, req provider.Request) (provider.Stream, error) {
	p.mu.Lock()
	p.calls++
	call := p.calls
	p.requests = append(p.requests, req)
	fn := p.steps[min(call-1, len(p.steps)-1)]
	p.mu.Unlock()
	events, err := fn(call, req)
	if err != nil {
		return nil, err
	}
	return &deliverSliceStream{events: events}, nil
}

type deliverSliceStream struct {
	events []provider.Event
	index  int
}

func (s *deliverSliceStream) Next(context.Context) (provider.Event, error) {
	if s.index >= len(s.events) {
		return nil, errors.New("stream closed without Finish")
	}
	ev := s.events[s.index]
	s.index++
	return ev, nil
}
func (s *deliverSliceStream) Close() error { return nil }

func deliverFinishEvents(text string, usage *provider.Usage, finish string) []provider.Event {
	events := []provider.Event{&provider.TextDelta{Text: text}}
	if usage != nil {
		events = append(events, usage)
	}
	return append(events, &provider.Finish{Reason: finish})
}

func TestDeliverSummaryPayloadStripsMediaBeforeShrinking(t *testing.T) {
	t.Parallel()

	summary := "## Objective\n- payload handled"
	mediaBase := provider.Request{
		Messages: []provider.Message{{
			Role: provider.RoleUser, Text: strings.Repeat("describe ", 200),
			Parts: []provider.ContentPart{{Kind: provider.ContentImage, MIME: "image/png", Data: []byte{1, 2, 3}}},
		}},
	}
	mediaBase.Messages[0].Parts[0].MIME = "image/png"
	sp := &deliverScriptProvider{steps: []func(int, provider.Request) ([]provider.Event, error){
		func(_ int, _ provider.Request) ([]provider.Event, error) {
			return nil, &provider.Error{Code: provider.CodePayload, Message: "request body too large"}
		},
		func(_ int, _ provider.Request) ([]provider.Event, error) {
			return deliverFinishEvents(summary, nil, "stop"), nil
		},
	}}
	r := &Runtime{opts: Options{Provider: sp, MaxRetries: 4, Model: "p/m"}.withDefaults(), store: nil}
	snapshot := &conversationSnapshot{}
	split := &compactionSplit{}
	got, err := r.deliverSummary(context.Background(), mediaBase, compactionTarget{model: "p/m", workspaceID: "ws"}, buildSummaryPrompt(false, false), 10_000, snapshot, split, &compactionSpend{})
	if err != nil || got != summary {
		t.Fatalf("deliverSummary = %q, %v; want payload recovery", got, err)
	}
	if len(sp.requests) != 2 {
		t.Fatalf("provider calls = %d, want 2", len(sp.requests))
	}
	foundImageOnFirst := false
	for _, part := range sp.requests[0].Messages[0].Parts {
		if len(part.Data) > 0 {
			foundImageOnFirst = true
		}
	}
	if !foundImageOnFirst {
		t.Fatal("first unchanged request did not carry the inline image")
	}
	for _, msg := range sp.requests[1].Messages {
		for _, part := range msg.Parts {
			if len(part.Data) > 0 || part.Kind == provider.ContentImage {
				t.Fatalf("second payload-to-text call still carried media: %+v", msg)
			}
		}
	}
}

func TestDeliverSummaryOverflowShrinkStepsAndExhaustion(t *testing.T) {
	t.Parallel()

	base := provider.Request{Messages: []provider.Message{
		{Role: provider.RoleUser, Text: strings.Repeat("one ", 1_000)},
		{Role: provider.RoleAssistant, Text: strings.Repeat("two ", 1_000)},
		{Role: provider.RoleUser, Text: strings.Repeat("three ", 1_000)},
		{Role: provider.RoleUser, Text: "latest"},
	}}
	// Three overflow rejections aim at 70%, 50%, 35% of the first rejected size;
	// the fourth summary call succeeds inside one compaction (no model retries).
	estimates := make([]int64, 0, 4)
	steps := make([]func(int, provider.Request) ([]provider.Event, error), 0, 4)
	for i := 0; i < 3; i++ {
		steps = append(steps, func(_ int, req provider.Request) ([]provider.Event, error) {
			estimates = append(estimates, estimateMessagesTokens(req.Messages))
			return nil, &provider.Error{Code: provider.CodeContextOverflow, Message: "too long"}
		})
	}
	steps = append(steps, func(_ int, req provider.Request) ([]provider.Event, error) {
		estimates = append(estimates, estimateMessagesTokens(req.Messages))
		return deliverFinishEvents("## Objective\n- ok", nil, "stop"), nil
	})
	sp := &deliverScriptProvider{steps: steps}
	r := &Runtime{opts: Options{Provider: sp, MaxRetries: 1, Model: "p/m", RetryDelay: func(int) time.Duration { return 0 }}.withDefaults()}
	got, err := r.deliverSummary(context.Background(), base, compactionTarget{model: "p/m"}, buildSummaryPrompt(false, false), estimateMessagesTokens(base.Messages), &conversationSnapshot{}, &compactionSplit{}, &compactionSpend{})
	if err != nil || got == "" || sp.calls != 4 {
		t.Fatalf("deliverSummary = %q err=%v calls=%d, want recovery on call 4", got, err, sp.calls)
	}
	if estimates[0] < estimates[1] || estimates[1] < estimates[2] || estimates[0] <= estimates[2] {
		t.Errorf("shrink attempts did not monotonically reduce messages: %v", estimates)
	}

	// A fourth consecutive overflow after 0.7/0.5/0.35 exhausts the shrink budget.
	exhaustSteps := make([]func(int, provider.Request) ([]provider.Event, error), 0, 4)
	for i := 0; i < 4; i++ {
		exhaustSteps = append(exhaustSteps, func(int, provider.Request) ([]provider.Event, error) {
			return nil, &provider.Error{Code: provider.CodeContextOverflow, Message: "still too long"}
		})
	}
	exhaust := &deliverScriptProvider{steps: exhaustSteps}
	r2 := &Runtime{opts: Options{Provider: exhaust, MaxRetries: 10, Model: "p/m", RetryDelay: func(int) time.Duration { return 0 }}.withDefaults()}
	_, err = r2.deliverSummary(context.Background(), base, compactionTarget{model: "p/m"}, buildSummaryPrompt(false, false), estimateMessagesTokens(base.Messages), &conversationSnapshot{}, &compactionSplit{}, &compactionSpend{})
	if err == nil || exhaust.calls != 4 {
		t.Errorf("exhausted shrink = err=%v calls=%d, want failure after 4 rejections", err, exhaust.calls)
	}
}
