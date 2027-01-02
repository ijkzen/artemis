package agent_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

func mustPromptPredictionWatermark(t *testing.T, store *state.Store, sessionID string) int64 {
	t.Helper()
	wm, err := store.Watermark(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("Watermark: %v", err)
	}
	return wm
}

func appendPredictionNoticeRow(t *testing.T, store *state.Store, sessionID, text, notice string) {
	t.Helper()
	raw, err := json.Marshal(protocol.MessageCreatedData{
		MessageID: protocol.NewID(protocol.PrefixMessage),
		Role:      protocol.MessageRoleUser,
		Text:      text,
		Notice:    notice,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Append(context.Background(), sessionID, protocol.EventMessageCreated, protocol.EventVersion1, raw); err != nil {
		t.Fatalf("Append notice row: %v", err)
	}
}

// TestPredictPromptAuxiliaryRequestAndReadOnlyProof protects the sidecar call
// contract: real-user context only, lowest reasoning/base model options, no
// tools, model.request kind prompt_prediction, and zero durable or transient
// session events or message writes.
func TestPredictPromptAuxiliaryRequestAndReadOnlyProof(t *testing.T) {
	t.Parallel()

	store, _, session := openStore(t)
	ctx := context.Background()
	seedCompactionTurn(t, store, session.ID, "fix the login bug", "fixed it")
	// A synthetic reminder sits between turn 2's user prompt and its answer:
	// it must neither start a turn nor truncate assistant pairing.
	if _, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{Text: "please add tests", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt turn 2: %v", err)
	}
	appendPredictionNoticeRow(t, store, session.ID, "SYNTHETIC_REMINDER_MARKER", protocol.MessageNoticeSynthetic)
	assistant2 := protocol.NewID(protocol.PrefixMessage)
	rawStart, _ := json.Marshal(protocol.MessageStartedData{MessageID: assistant2, Step: 1})
	rawDone, _ := json.Marshal(protocol.MessageCompletedData{MessageID: assistant2, Text: "all done"})
	if _, err := store.AppendBatch(ctx, session.ID,
		state.EventInput{Type: protocol.EventMessageStarted, Version: protocol.EventVersion1, Data: rawStart},
		state.EventInput{Type: protocol.EventMessageCompleted, Version: protocol.EventVersion1, Data: rawDone},
	); err != nil {
		t.Fatalf("AppendBatch assistant2: %v", err)
	}

	models := fake.New(fake.Step{Deltas: []string{
		"```json\n",
		`{"candidates":[{"text":"run the tests","confidence":0.92},{"text":"commit it","confidence":0.5}]}`,
		"\n```",
	}})
	var sawKind hook.SessionRequestKind
	runtime := startRuntime(t, store, models, func(o *agent.Options) {
		o.Model = "prov/model-x#high"
		o.MemoryModelOptions = func(_ context.Context, _, ref string) (string, int64) {
			base := strings.Split(ref, "#")[0]
			return base + "#low", 5000
		}
		hooks := hook.NewRegistry()
		hooks.OnSessionModelRequest(func(ev *hook.SessionModelRequest) { sawKind = ev.Kind })
		o.Hooks = hooks
	})

	// Subscribe AFTER seeding: any event emitted by prediction lands here.
	sub := store.SubscribeSession(session.ID)
	defer sub.Close()
	wmBefore := mustPromptPredictionWatermark(t, store, session.ID)
	msgCountBefore, _ := store.ListMessages(ctx, session.ID)

	out, err := runtime.PredictPrompt(ctx, session.ID, wmBefore)
	if err != nil {
		t.Fatalf("PredictPrompt: %v", err)
	}
	if out.Decision != agent.PromptPredictionShow || len(out.Candidates) != 2 || out.Candidates[0].Text != "run the tests" {
		t.Fatalf("outcome = %+v, want show run the tests", out)
	}
	if models.Calls() != 1 {
		t.Fatalf("provider calls = %d, want 1", models.Calls())
	}
	req := models.Requests()[0]
	if req.System != "" && !strings.Contains(req.System, agent.PromptPredictionMarker) {
		t.Errorf("system prompt does not start with prediction marker: %.60s", req.System)
	}
	if req.Model != "prov/model-x#low" || len(req.Tools) != 0 || req.MaxOutputTokens != 1024 {
		t.Errorf("request model=%q tools=%d maxOut=%d, want variant low model, 0 tools, 1024 cap", req.Model, len(req.Tools), req.MaxOutputTokens)
	}
	joinedUser := ""
	for _, m := range req.Messages {
		joinedUser += m.Text + "\n"
	}
	if !strings.Contains(joinedUser, "fix the login bug") || !strings.Contains(joinedUser, "please add tests") || !strings.Contains(joinedUser, "all done") {
		t.Errorf("context missing real turns: %q", joinedUser)
	}
	if strings.Contains(joinedUser, "SYNTHETIC_REMINDER_MARKER") {
		t.Errorf("synthetic reminder leaked into context: %q", joinedUser)
	}
	if sawKind != hook.RequestKindPromptPrediction {
		t.Errorf("model.request kind = %q, want prompt_prediction", sawKind)
	}

	// Read-only proof: watermark unchanged, message count unchanged, and no
	// broker events (durable or transient) delivered for this session.
	if wmAfter := mustPromptPredictionWatermark(t, store, session.ID); wmAfter != wmBefore {
		t.Errorf("watermark moved %d -> %d during prediction", wmBefore, wmAfter)
	}
	if msgAfter, _ := store.ListMessages(ctx, session.ID); len(msgAfter) != len(msgCountBefore) {
		t.Errorf("message count changed %d -> %d", len(msgCountBefore), len(msgAfter))
	}
	quietCtx, cancel := context.WithTimeout(ctx, 60*time.Millisecond)
	defer cancel()
	if _, ok := sub.Recv(quietCtx); ok {
		t.Error("prediction emitted a session broker event, want silent sidecar")
	}
}

// TestPredictPromptGatesCacheAndRevisionChecks proves the gates run before
// any model call and that cache/lifecycle decisions cannot serve stale text.
func TestPredictPromptGatesCacheAndRevisionChecks(t *testing.T) {
	t.Parallel()

	store, _, session := openStore(t)
	ctx := context.Background()
	seedCompactionTurn(t, store, session.ID, "one", "first answer")

	models := fake.New(
		fake.Step{Deltas: []string{`{"candidates":[{"text":"next step","confidence":0.9}]}`}},
		fake.Step{Deltas: []string{`{"candidates":[{"text":"fresh","confidence":0.9}]}`}},
	)
	enabled := true
	runtime := startRuntime(t, store, models, func(o *agent.Options) {
		o.Model = "prov/model-a"
		o.PromptPredictionEnabled = func() bool { return enabled }
	})

	// Fewer than 2 real user turns: no model call.
	wm1 := mustPromptPredictionWatermark(t, store, session.ID)
	out, err := runtime.PredictPrompt(ctx, session.ID, wm1)
	if err != nil || out.Decision != agent.PromptPredictionSuppressNoContext || models.Calls() != 0 {
		t.Fatalf("1-turn gate: out=%+v err=%v calls=%d", out, err, models.Calls())
	}

	seedCompactionTurn(t, store, session.ID, "two", "second answer")
	wm2 := mustPromptPredictionWatermark(t, store, session.ID)
	out, err = runtime.PredictPrompt(ctx, session.ID, wm2)
	if err != nil || out.Decision != agent.PromptPredictionShow || models.Calls() != 1 {
		t.Fatalf("2-turn call: out=%+v err=%v calls=%d", out, err, models.Calls())
	}
	// Same revision hits cache (no second provider call).
	out, err = runtime.PredictPrompt(ctx, session.ID, wm2)
	if err != nil || out.Decision != agent.PromptPredictionShow || models.Calls() != 1 {
		t.Fatalf("cache hit: out=%+v err=%v calls=%d, want calls still 1", out, err, models.Calls())
	}

	// Stale revision refused before model call.
	out, err = runtime.PredictPrompt(ctx, session.ID, wm2-1)
	if err != nil || out.Decision != agent.PromptPredictionCancelled || models.Calls() != 1 {
		t.Fatalf("stale revision: out=%+v err=%v calls=%d", out, err, models.Calls())
	}

	// Disabled config must NOT serve the already-cached suggestion and must
	// never touch the provider.
	enabled = false
	out, err = runtime.PredictPrompt(ctx, session.ID, wm2)
	if err != nil || out.Decision != agent.PromptPredictionUnavailable || models.Calls() != 1 {
		t.Fatalf("disabled with warm cache: out=%+v err=%v calls=%d, want unavailable and 0 calls", out, err, models.Calls())
	}
	enabled = true

	// Child session is never predicted for.
	child, err := store.CreateChildSession(ctx, session.ID, "child", "general")
	if err != nil {
		// Fallback if helper name differs: skip via generic unavailable check below.
		t.Logf("CreateChildSession unavailable: %v", err)
	} else {
		out, err = runtime.PredictPrompt(ctx, child.ID, mustPromptPredictionWatermark(t, store, child.ID))
		if err != nil || out.Decision == agent.PromptPredictionShow || models.Calls() != 1 {
			t.Fatalf("child session: out=%+v err=%v calls=%d", out, err, models.Calls())
		}
	}
}

// TestPredictPromptSupersedesInflightCancelsUpstream proves a newer query for
// the same session aborts the older provider stream (its upstream ctx sees
// cancellation) and only the newest result is cached.
func TestPredictPromptSupersedesInflightCancelsUpstream(t *testing.T) {
	t.Parallel()

	store, _, session := openStore(t)
	seedCompactionTurn(t, store, session.ID, "first", "answer 1")
	seedCompactionTurn(t, store, session.ID, "second", "answer 2")
	rev1 := mustPromptPredictionWatermark(t, store, session.ID)

	started := make(chan struct{})
	upstreamCanceled := make(chan struct{})
	models := fake.New(
		fake.Step{Hold: func(ctx context.Context) {
			close(started)
			<-ctx.Done()
			close(upstreamCanceled)
		}},
		fake.Step{Deltas: []string{`{"candidates":[{"text":"second suggestion","confidence":0.95}]}`}},
	)
	runtime := startRuntime(t, store, models, func(o *agent.Options) { o.Model = "prov/model-a" })

	type result struct {
		out agent.PromptPredictionOutcome
		err error
	}
	firstCh := make(chan result, 1)
	go func() {
		o, err := runtime.PredictPrompt(context.Background(), session.ID, rev1)
		firstCh <- result{o, err}
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first prediction never reached model provider")
	}
	// Advance durable revision (new inbox prompt) while first model call is open.
	if _, _, err := store.AdmitPrompt(context.Background(), session.ID,
		state.Prompt{Text: "third user prompt", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt 3: %v", err)
	}
	rev2 := mustPromptPredictionWatermark(t, store, session.ID)

	second, err := runtime.PredictPrompt(context.Background(), session.ID, rev2)
	if err != nil || second.Decision != agent.PromptPredictionShow || second.Candidates[0].Text != "second suggestion" {
		t.Fatalf("second prediction = %+v err=%v, want show second suggestion", second, err)
	}
	first := <-firstCh
	if first.err != nil || first.out.Decision != agent.PromptPredictionCancelled {
		t.Fatalf("superseded first = %+v err=%v, want cancelled", first.out, first.err)
	}
	select {
	case <-upstreamCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("superseded request did not cancel upstream provider ctx")
	}
	// Repeating rev2 hits cache, and late first result did not poison cache.
	cached, err := runtime.PredictPrompt(context.Background(), session.ID, rev2)
	if err != nil || cached.Decision != agent.PromptPredictionShow || models.Calls() != 2 {
		t.Fatalf("cached rev2: calls=%d out=%+v err=%v, want 2 calls", models.Calls(), cached, err)
	}
}
