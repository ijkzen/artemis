package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
	"github.com/ijkzen/artemis/sdk/server"
)

// runtimeServer starts a daemon with a scripted provider and returns it with
// an authenticated client over the in-memory transport.
func runtimeServer(t *testing.T, dir string, opts agent.Options) (*daemon.Server, *sdk.Client) {
	t.Helper()
	d, err := daemon.Start(context.Background(), daemon.Options{
		StateDir: dir,
		// The gate must not read the developer's Artemis config: a changed
		// global model/provider would change these fake-provider tests.
		ConfigHome: t.TempDir(),
		Logger:     quietLogger(),
		Agent:      opts,
	})
	if err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	transport := clientkit.NewHandlerTransport(d.Handler())
	client, err := sdk.NewClient(sdk.Config{
		Transport: transport,
		Token:     sdk.StaticToken(d.LocalToken()),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if err := client.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() {
		_ = client.Close()
		_ = transport.Close()
		_ = d.Shutdown(context.Background())
	})
	return d, client
}

// wiredRuntime is runtimeServer with a transport the test can sever, so a
// stream drop behaves like a network failure.
func wiredRuntime(t *testing.T, opts agent.Options) (*sdk.Client, *wireTransport) {
	t.Helper()
	d, err := daemon.Start(context.Background(), daemon.Options{
		StateDir:   t.TempDir(),
		ConfigHome: t.TempDir(),
		Logger:     quietLogger(),
		Agent:      opts,
	})
	if err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	t.Cleanup(func() { _ = d.Shutdown(context.Background()) })
	transport := newWireTransport(d.Handler())
	t.Cleanup(func() { _ = transport.Close() })
	client, err := sdk.NewClient(sdk.Config{Transport: transport, Token: sdk.StaticToken(d.LocalToken())})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	return client, transport
}

// workspaceAndSession registers a fresh workspace and a named session, keeping
// unrelated runtime tests independent of the background title request.
func workspaceAndSession(t *testing.T, client *sdk.Client) (*protocol.Workspace, *protocol.Session) {
	t.Helper()
	workspace := createWorkspace(t, client)
	return workspace, createSession(t, client, workspace.ID, "Test session")
}

// collectUntil reads the stream until an envelope of wantType arrives, and
// fails the test on a stream error or a timeout.
func collectUntil(t *testing.T, out <-chan outcome, wantType string) []protocol.EventEnvelope {
	t.Helper()
	var got []protocol.EventEnvelope
	deadline := time.After(5 * time.Second)
	for {
		select {
		case o, ok := <-out:
			if !ok {
				t.Fatalf("stream ended before %s; delivered %v", wantType, described(got))
			}
			if o.err != nil {
				t.Fatalf("stream failed before %s: %v (delivered %v)", wantType, o.err, described(got))
			}
			got = append(got, o.envelope)
			if o.envelope.Type == wantType {
				return got
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s; delivered %v", wantType, described(got))
		}
	}
}

// ofType returns the delivered events of one type.
func ofType(events []protocol.EventEnvelope, eventType string) []protocol.EventEnvelope {
	var out []protocol.EventEnvelope
	for _, e := range events {
		if e.Type == eventType {
			out = append(out, e)
		}
	}
	return out
}

// completedTexts decodes the assistant text of every message.completed event.
func completedTexts(t *testing.T, events []protocol.EventEnvelope) []string {
	t.Helper()
	var texts []string
	for _, e := range ofType(events, protocol.EventMessageCompleted) {
		data, err := protocol.DecodeEventData(e.Type, protocol.EventVersion1, e.Data)
		if err != nil {
			t.Fatalf("decode message.completed: %v", err)
		}
		texts = append(texts, data.(*protocol.MessageCompletedData).Text)
	}
	return texts
}

// waitFor polls cond until it is true or the test times out.
// testWaitBudget is the wall-clock ceiling for multi-step agent and storage
// waits in sdk/server tests under full parallel make check load. Individual
// polls back off so polling never starves the actors it waits on (heavy
// SessionSync polls on a tight 5ms loop contend for SQLite connections and
// modernc/libc's process-wide allocation lock).
const testWaitBudget = 30 * time.Second

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(testWaitBudget)
	interval := 5 * time.Millisecond
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(interval)
		if interval < 50*time.Millisecond {
			interval *= 2
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func nextStreamDeltasItem(t *testing.T, out <-chan outcome) outcome {
	t.Helper()
	select {
	case o, ok := <-out:
		if !ok {
			t.Fatal("stream ended unexpectedly while reading message.delta chunks")
		}
		if o.err != nil {
			t.Fatalf("stream failed while reading message.delta chunks: %v", o.err)
		}
		return o
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for message.delta chunk")
		return outcome{}
	}
}

// expectDeltaRunBeforeCompleted reads consecutive message.delta events up to
// (and consuming) wantCompletedDesc. Under server delta coalescing (ADR-0035)
// adjacent deltas may merge, so callers assert concatenated text and bounds.
func expectDeltaRunBeforeCompleted(t *testing.T, out <-chan outcome, wantCompletedDesc string) ([]protocol.EventEnvelope, protocol.EventEnvelope) {
	t.Helper()
	var deltas []protocol.EventEnvelope
	for {
		o := nextStreamDeltasItem(t, out)
		desc := describe(o.envelope)
		if desc == wantCompletedDesc {
			return deltas, o.envelope
		}
		if desc != "message.delta" {
			t.Fatalf("unexpected event %s before %s (delta chunks read so far=%d)", desc, wantCompletedDesc, len(deltas))
		}
		deltas = append(deltas, o.envelope)
	}
}

func TestPromptStreamsTextAndClosesOneExecution(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	models := fake.New(fake.Step{
		Deltas: []string{"Hello, ", "world."},
		Usage:  &provider.Usage{InputTokens: 11, OutputTokens: 3},
	})
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: models})
	workspace, session := workspaceAndSession(t, client)

	out, stop := pump(t, func(ctx context.Context) iter.Seq2[protocol.EventEnvelope, error] {
		return client.SessionLog(ctx, session.ID, 0, true)
	})
	expectStream(t, out, "session.created:1")
	expectStream(t, out, "log.synced:1")

	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "hi"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	// The durable boundaries arrive in order, with the token deltas between
	// them. A delta is transient: it carries no durable metadata.
	expectStream(t, out, "message.created:2")
	expectStream(t, out, "inbox.enqueued:3")
	started := expectStream(t, out, "execution.started:4")
	expectStream(t, out, "inbox.delivered:5")
	expectStream(t, out, "step.started:6")
	expectStream(t, out, "message.started:7")
	// Token deltas are coalescible transient chunks (ADR-0035): 2 provider
	// deltas become 1 or 2 message.delta events, all before message.completed.
	deltas, completed := expectDeltaRunBeforeCompleted(t, out, "message.completed:8")
	expectStream(t, out, "step.ended:9")
	expectStream(t, out, "inbox.consumed:10")
	expectStream(t, out, "execution.succeeded:11")

	if len(deltas) < 1 || len(deltas) > 2 {
		t.Fatalf("delta chunk count = %d, want 1..2 coalesced chunks from 2 provider deltas", len(deltas))
	}
	var deltaText strings.Builder
	for _, firstDelta := range deltas {
		if firstDelta.Durable.IsSet() {
			t.Errorf("message.delta is durable: %+v", firstDelta)
		}
		if firstDelta.WorkspaceID.Value != workspace.ID || firstDelta.SessionID.Value != session.ID {
			t.Errorf("delta scope = %+v, want the workspace and session", firstDelta)
		}
		var delta protocol.MessageDeltaData
		if err := json.Unmarshal(firstDelta.Data, &delta); err != nil {
			t.Errorf("decode message.delta: %v", err)
			continue
		}
		deltaText.WriteString(delta.Text)
	}
	if deltaText.String() != "Hello, world." {
		t.Errorf("concatenated delta text = %q, want exact %q", deltaText.String(), "Hello, world.")
	}
	if got := completedTexts(t, []protocol.EventEnvelope{completed}); !reflect.DeepEqual(got, []string{"Hello, world."}) {
		t.Errorf("completed text = %v, want the full response", got)
	}
	if started.Durable.Value.AggregateID != session.ID {
		t.Errorf("execution.started aggregate = %s, want %s", started.Durable.Value.AggregateID, session.ID)
	}

	synced, err := client.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync: %v", err)
	}
	if synced.Session.Status != protocol.SessionStatusIdle {
		t.Errorf("status = %q, want idle", synced.Session.Status)
	}
	if len(synced.Messages) != 2 {
		t.Fatalf("messages = %+v, want the user prompt and the answer", synced.Messages)
	}
	if user, answer := synced.Messages[0], synced.Messages[1]; user.Role != protocol.MessageRoleUser || user.Text != "hi" ||
		answer.Role != protocol.MessageRoleAssistant || answer.Text != "Hello, world." ||
		answer.Status != protocol.MessageStatusComplete {
		t.Errorf("messages = %+v/%+v, want the full exchange", user, answer)
	}
	if usage, ok := synced.Messages[1].Usage.Get(); !ok || usage.InputTokens != 11 || usage.OutputTokens != 3 {
		t.Errorf("usage = %+v, want 11 input and 3 output", synced.Messages[1].Usage)
	}
	if len(synced.Inbox) != 0 {
		t.Errorf("inbox = %+v, want empty after consumption", synced.Inbox)
	}
	execution, ok := synced.Execution.Get()
	if !ok || execution.Status != protocol.ExecutionStatusSucceeded {
		t.Errorf("execution = %+v, want one succeeded execution", execution)
	} else if ended, ok := execution.Ended.Get(); !ok || ended == 0 {
		t.Errorf("execution ended = %d/%v, want a terminal timestamp", ended, ok)
	}
	if synced.Streaming.IsSet() {
		t.Errorf("streaming = %+v, want none after the execution ended", synced.Streaming)
	}
	stop()
}

func TestRunReturnsTheTerminalOutcome(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	models := fake.New(fake.Step{Deltas: []string{"Done."}})
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: models})
	_, session := workspaceAndSession(t, client)

	result, err := client.Run(ctx, session.ID, "do it", sdk.RunOptions{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Outcome != sdk.RunSucceeded {
		t.Errorf("outcome = %q (%+v), want succeeded", result.Outcome, result)
	}
	if result.Message == nil || result.Message.Text != "Done." || result.Message.Role != protocol.MessageRoleAssistant {
		t.Errorf("message = %+v, want the assistant answer", result.Message)
	}

	// A failed execution is an outcome, not a transport error.
	models = fake.New(fake.Step{Err: &provider.Error{Code: provider.CodeAuth, Message: "bad key"}})
	_, failing := runtimeServer(t, t.TempDir(), agent.Options{Provider: models})
	_, broken := workspaceAndSession(t, failing)
	failed, err := failing.Run(ctx, broken.ID, "do it", sdk.RunOptions{})
	if err != nil {
		t.Fatalf("Run on a failing provider: %v", err)
	}
	if failed.Outcome != sdk.RunFailed || failed.Code != provider.CodeAuth || failed.Detail != "bad key" {
		t.Errorf("failed result = %+v, want a typed provider_auth failure", failed)
	}

	// Unknown sessions and missing prompts are typed API errors.
	unknown := protocol.ID(protocol.NewID(protocol.PrefixSession))
	_, err = client.Run(ctx, unknown, "hi", sdk.RunOptions{})
	var api *sdk.APIError
	if !errors.As(err, &api) || api.Status != http.StatusNotFound || api.Code != "session_not_found" {
		t.Errorf("Run on an unknown session = %v, want 404 session_not_found", err)
	}
	if _, err := client.Prompt(ctx, unknown, sdk.PromptRequest{Text: "hi"}); !errors.As(err, &api) ||
		api.Status != http.StatusNotFound || api.Code != "session_not_found" {
		t.Errorf("Prompt on an unknown session = %v, want 404 session_not_found", err)
	}
}

func TestSteerRunsAnotherTurnInTheSameExecution(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	release := make(chan struct{})
	models := fake.New(
		fake.Step{Deltas: []string{"first"}, Hold: func(ctx context.Context) {
			select {
			case <-release:
			case <-ctx.Done():
			}
		}},
		fake.Step{Deltas: []string{"second"}},
	)
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: models})
	_, session := workspaceAndSession(t, client)

	out, stop := pump(t, func(ctx context.Context) iter.Seq2[protocol.EventEnvelope, error] {
		return client.SessionLog(ctx, session.ID, 0, true)
	})
	expectStream(t, out, "session.created:1")
	expectStream(t, out, "log.synced:1")

	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "one"}); err != nil {
		t.Fatalf("Prompt one: %v", err)
	}
	var prefix []protocol.EventEnvelope
	for _, want := range []string{
		"message.created:2", "inbox.enqueued:3", "execution.started:4",
		"inbox.delivered:5", "step.started:6", "message.started:7", "message.delta",
	} {
		prefix = append(prefix, expectStream(t, out, want))
	}

	// Mid-stream, the sync read exposes the live text. A reconnecting client
	// replaces its buffer with it instead of appending the same tokens again.
	synced, err := client.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync mid-stream: %v", err)
	}
	streaming, ok := synced.Streaming.Get()
	if !ok || streaming.Text != "first" {
		t.Errorf("streaming = %+v, want the partial assistant text", streaming)
	}
	if len(synced.Messages) != 2 || synced.Messages[1].Status != protocol.MessageStatusStreaming {
		t.Errorf("messages mid-stream = %+v, want a streaming assistant message", synced.Messages)
	}

	steer, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{
		Text:     "two",
		Delivery: protocol.InboxDeliverySteer,
	})
	if err != nil {
		t.Fatalf("Prompt steer: %v", err)
	}
	close(release)

	events := append(prefix, collectUntil(t, out, protocol.EventExecutionSucceeded)...)
	if got := len(ofType(events, protocol.EventExecutionStarted)); got != 1 {
		t.Errorf("execution.started count = %d, want one execution for the steer", got)
	}
	if got := completedTexts(t, events); !reflect.DeepEqual(got, []string{"first", "second"}) {
		t.Errorf("completed texts = %v, want first then second", got)
	}
	delivered := ofType(events, protocol.EventInboxDelivered)
	if len(delivered) != 2 {
		t.Fatalf("inbox.delivered count = %d, want both prompts", len(delivered))
	}
	var steerDelivered bool
	for _, e := range delivered {
		data, err := protocol.DecodeEventData(e.Type, protocol.EventVersion1, e.Data)
		if err != nil {
			t.Fatalf("decode inbox.delivered: %v", err)
		}
		if data.(*protocol.InboxDeliveredData).ItemID == string(steer.Inbox.ID) {
			steerDelivered = true
		}
	}
	if !steerDelivered {
		t.Error("the steer item was never delivered")
	}

	requests := models.Requests()
	if len(requests) != 2 {
		t.Fatalf("provider requests = %d, want 2", len(requests))
	}
	wantSecond := []providerMessage{
		{Role: "user", Text: "one"},
		{Role: "assistant", Text: "first"},
		{Role: "user", Text: "two"},
	}
	if got := lowerRequests(requests[1]); !reflect.DeepEqual(got, wantSecond) {
		t.Errorf("second request = %+v, want %+v", got, wantSecond)
	}
	stop()
}

type providerMessage struct {
	Role string
	Text string
}

func lowerRequests(request provider.Request) []providerMessage {
	out := make([]providerMessage, len(request.Messages))
	for i, message := range request.Messages {
		out[i] = providerMessage{Role: string(message.Role), Text: message.Text}
	}
	return out
}

func TestQueueWaitsForTheNextExecution(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	first := make(chan struct{})
	second := make(chan struct{})
	models := fake.New(
		fake.Step{Deltas: []string{"one"}, Hold: func(ctx context.Context) {
			select {
			case <-first:
			case <-ctx.Done():
			}
		}},
		fake.Step{Deltas: []string{"two"}, Hold: func(ctx context.Context) {
			select {
			case <-second:
			case <-ctx.Done():
			}
		}},
	)
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: models})
	_, session := workspaceAndSession(t, client)

	out, stop := pump(t, func(ctx context.Context) iter.Seq2[protocol.EventEnvelope, error] {
		return client.SessionLog(ctx, session.ID, 0, true)
	})
	expectStream(t, out, "session.created:1")
	expectStream(t, out, "log.synced:1")

	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "one"}); err != nil {
		t.Fatalf("Prompt one: %v", err)
	}
	for _, want := range []string{
		"message.created:2", "inbox.enqueued:3", "execution.started:4",
		"inbox.delivered:5", "step.started:6", "message.started:7", "message.delta",
	} {
		expectStream(t, out, want)
	}

	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "two"}); err != nil {
		t.Fatalf("Prompt two: %v", err)
	}
	close(first)
	events := collectUntil(t, out, protocol.EventExecutionSucceeded)
	if got := completedTexts(t, events); !reflect.DeepEqual(got, []string{"one"}) {
		t.Errorf("first execution texts = %v, want only one", got)
	}

	// The queued prompt starts a new execution once the first one closes.
	close(second)
	next := collectUntil(t, out, protocol.EventExecutionSucceeded)
	if got := len(ofType(next, protocol.EventExecutionStarted)); got != 1 {
		t.Errorf("second execution started %d times, want once", got)
	}
	if got := completedTexts(t, next); !reflect.DeepEqual(got, []string{"two"}) {
		t.Errorf("second execution texts = %v, want two", got)
	}
	if got := models.Calls(); got != 2 {
		t.Errorf("provider calls = %d, want 2", got)
	}
	stop()
}

func TestInterruptFlushesPartialOutputAndClosesTheExecution(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	models := fake.New(fake.Step{
		Deltas: []string{"partial"},
		Hold: func(ctx context.Context) {
			<-ctx.Done()
		},
	})
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: models})
	_, session := workspaceAndSession(t, client)

	out, stop := pump(t, func(ctx context.Context) iter.Seq2[protocol.EventEnvelope, error] {
		return client.SessionLog(ctx, session.ID, 0, true)
	})
	expectStream(t, out, "session.created:1")
	expectStream(t, out, "log.synced:1")

	prompt, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "go"})
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	expectStream(t, out, "message.created:2")
	expectStream(t, out, "inbox.enqueued:3")
	expectStream(t, out, "execution.started:4")
	expectStream(t, out, "inbox.delivered:5")
	expectStream(t, out, "step.started:6")
	expectStream(t, out, "message.started:7")
	expectStream(t, out, "message.delta")

	if err := client.Interrupt(ctx, session.ID); err != nil {
		t.Fatalf("Interrupt: %v", err)
	}
	events := collectUntil(t, out, protocol.EventExecutionInterrupted)
	if got := completedTexts(t, events); !reflect.DeepEqual(got, []string{"partial"}) {
		t.Errorf("completed texts = %v, want the flushed partial output", got)
	}
	interrupted := ofType(events, protocol.EventExecutionInterrupted)[0]
	data, err := protocol.DecodeEventData(interrupted.Type, protocol.EventVersion1, interrupted.Data)
	if err != nil {
		t.Fatalf("decode execution.interrupted: %v", err)
	}
	if reason := data.(*protocol.ExecutionInterruptedData).Reason; reason != protocol.InterruptReasonUser {
		t.Errorf("interrupt reason = %q, want user", reason)
	}

	synced, err := client.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync: %v", err)
	}
	if synced.Session.Status != protocol.SessionStatusIdle {
		t.Errorf("status = %q, want idle after the interrupt", synced.Session.Status)
	}
	if len(synced.Inbox) != 1 || synced.Inbox[0].ID != prompt.Inbox.ID || synced.Inbox[0].State != protocol.InboxStatePending {
		t.Errorf("inbox = %+v, want the interrupted prompt back as pending", synced.Inbox)
	}
	execution, ok := synced.Execution.Get()
	if !ok || execution.Status != protocol.ExecutionStatusInterrupted || execution.Reason.Value != protocol.InterruptReasonUser {
		t.Errorf("execution = %+v, want one interrupted run", execution)
	}

	// An interrupt does not immediately restart the prompt it stopped. A
	// wrong auto-resume would surface as a second execution here.
	time.Sleep(100 * time.Millisecond)
	if synced, err := client.SessionSync(ctx, session.ID); err != nil || synced.Session.Status != protocol.SessionStatusIdle {
		t.Errorf("session restarted after an interrupt: %+v, %v", synced, err)
	}
	if got := models.Calls(); got != 1 {
		t.Errorf("provider calls after interrupt = %d, want 1", got)
	}
	stop()
}

func TestInactivityInterruptsTheExecution(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stall := fake.Step{
		Deltas: []string{"half"},
		Hold: func(ctx context.Context) {
			<-ctx.Done()
		},
	}
	// Two stalled attempts: initial + 1 configured retry (P1-5 retries
	// inactivity before closing the execution interrupted/inactivity).
	models := fake.New(stall, stall)
	_, client := runtimeServer(t, t.TempDir(), agent.Options{
		Provider:          models,
		InactivityTimeout: 50 * time.Millisecond,
		MaxRetries:        1,
		RetryDelay:        func(int) time.Duration { return time.Millisecond },
	})
	_, session := workspaceAndSession(t, client)

	out, stop := pump(t, func(ctx context.Context) iter.Seq2[protocol.EventEnvelope, error] {
		return client.SessionLog(ctx, session.ID, 0, true)
	})
	expectStream(t, out, "session.created:1")
	expectStream(t, out, "log.synced:1")
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "go"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	events := collectUntil(t, out, protocol.EventExecutionInterrupted)
	if got := completedTexts(t, events); !reflect.DeepEqual(got, []string{"half", "half"}) {
		t.Errorf("completed texts = %v, want both partial outputs across 2 attempts", got)
	}
	interrupted := ofType(events, protocol.EventExecutionInterrupted)[0]
	data, err := protocol.DecodeEventData(interrupted.Type, protocol.EventVersion1, interrupted.Data)
	if err != nil {
		t.Fatalf("decode execution.interrupted: %v", err)
	}
	if reason := data.(*protocol.ExecutionInterruptedData).Reason; reason != protocol.InterruptReasonInactivity {
		t.Errorf("interrupt reason = %q, want inactivity", reason)
	}
	stop()
}

// Sessions have no global or per-workspace execution quota (V2 semantics): ten
// sessions across two workspaces all block in the provider at once, exceeding
// the retired 8-global and 2-per-workspace caps, while each session's second
// prompt still waits for its own execution to finish.
func TestAdmissionHasNoGlobalOrWorkspaceExecutionCap(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	release := make(chan struct{})
	// entered signals each provider stream that has actually reached Hold, not
	// merely an execution marked busy before Provider.Stream is called.
	entered := make(chan struct{}, 20)
	models := fake.New(fake.Step{Deltas: []string{"ok"}, Hold: func(ctx context.Context) {
		entered <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
	}})
	models.Route = func(fake.Request) int { return 0 }
	_, client := runtimeServer(t, t.TempDir(), agent.Options{Provider: models})

	first := createWorkspace(t, client)
	second := createWorkspace(t, client)
	sessions := make([]*protocol.Session, 0, 10)
	for i := 0; i < 6; i++ {
		sessions = append(sessions, createSession(t, client, first.ID, string(rune('a'+i))))
	}
	for i := 0; i < 4; i++ {
		sessions = append(sessions, createSession(t, client, second.ID, string(rune('k'+i))))
	}

	secondInbox := make([]protocol.ID, len(sessions))
	for i, session := range sessions {
		for _, text := range []string{"first", "second"} {
			admitted, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: text})
			if err != nil {
				t.Fatalf("Prompt %s: %v", session.Title, err)
			}
			if text == "second" {
				secondInbox[i] = admitted.Inbox.ID
			}
		}
	}

	timeout := time.NewTimer(testWaitBudget)
	defer timeout.Stop()
	for count := 1; count <= 10; count++ {
		select {
		case <-entered:
		case <-timeout.C:
			t.Fatalf("timed out waiting for 10 provider streams in hold; entered %d, provider calls %d", count-1, models.Calls())
		}
	}
	if got := models.Calls(); got != 10 {
		t.Fatalf("provider streams while all sessions hold = %d, want 10 (one per session, no same-session concurrency)", got)
	}
	// Every session's second prompt must still be pending in its inbox while
	// the first item is delivering: opening it concurrently with the held
	// first turn would mean a second concurrent execution on the same session.
	for i, session := range sessions {
		synced, err := client.SessionSync(ctx, session.ID)
		if err != nil {
			t.Fatalf("SessionSync %s: %v", session.ID, err)
		}
		states := map[protocol.ID]protocol.InboxState{}
		for _, item := range synced.Inbox {
			states[item.ID] = item.State
		}
		if states[secondInbox[i]] != protocol.InboxStatePending {
			t.Errorf("session %s second prompt inbox state = %q (inbox=%v), want pending while first stream holds", session.ID, states[secondInbox[i]], states)
		}
	}
	if pendingExtra := len(entered); pendingExtra != 0 {
		t.Errorf("unexpected extra provider streams entered hold: %d", pendingExtra)
	}

	close(release)
	waitFor(t, "all twenty turns to complete and all sessions to go idle", func() bool {
		if models.Calls() != 20 {
			return false
		}
		for _, session := range sessions {
			pollCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			current, err := client.GetSession(pollCtx, session.ID)
			cancel()
			// A read error keeps waiting rather than reporting false idle.
			if err != nil || current.Status != protocol.SessionStatusIdle {
				return false
			}
		}
		return true
	})
	for _, session := range sessions {
		execution, ok := latestExecution(t, client, session.ID)
		if !ok || execution.Status != protocol.ExecutionStatusSucceeded {
			t.Errorf("latest execution for %s = %+v (ok=%v), want succeeded", session.ID, execution, ok)
		}
	}
}

func latestExecution(t *testing.T, client *sdk.Client, id protocol.ID) (protocol.ExecutionState, bool) {
	t.Helper()
	synced, err := client.SessionSync(context.Background(), id)
	if err != nil {
		return protocol.ExecutionState{}, false
	}
	return synced.Execution.Get()
}

func busy(t *testing.T, client *sdk.Client, id protocol.ID) bool {
	t.Helper()
	// busy only needs session status: use the one-row GetSession read rather
	// than SessionSync (which replays messages and decodes tool events).
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := client.GetSession(ctx, id)
	if err != nil {
		return false
	}
	return session.Status == protocol.SessionStatusBusy
}

func TestRetryReissuesBeforeOutput(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	models := fake.New(
		fake.Step{Err: &provider.Error{Code: provider.CodeRateLimited, Message: "slow down", Retryable: true}},
		fake.Step{Deltas: []string{"after retry"}},
	)
	_, client := runtimeServer(t, t.TempDir(), agent.Options{
		Provider:   models,
		RetryDelay: func(int) time.Duration { return time.Millisecond },
	})
	_, session := workspaceAndSession(t, client)

	result, err := client.Run(ctx, session.ID, "go", sdk.RunOptions{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Outcome != sdk.RunSucceeded || result.Message == nil || result.Message.Text != "after retry" {
		t.Errorf("result = %+v, want the retried answer", result)
	}
	if got := models.Calls(); got != 2 {
		t.Errorf("provider calls = %d, want 2", got)
	}

	// A retry before any output reuses the same message boundary.
	log := durableEvents(readLog(t, ctx, client, session.ID, 0))
	if got := len(ofType(log, protocol.EventMessageStarted)); got != 1 {
		t.Errorf("message.started count = %d, want one message reused across the retry", got)
	}
}

func TestPromptAdmissionIsIdempotentAndCapped(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	release := make(chan struct{})
	models := fake.New(fake.Step{
		Deltas: []string{"held"},
		Hold: func(ctx context.Context) {
			select {
			case <-release:
			case <-ctx.Done():
			}
		},
	})
	_, client := runtimeServer(t, t.TempDir(), agent.Options{
		Provider:   models,
		InboxLimit: 1,
	})
	_, session := workspaceAndSession(t, client)

	id := protocol.ID(protocol.NewID(protocol.PrefixMessage))
	first, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{ID: id, Text: "one"})
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if first.Message.ID != id || first.Message.Text != "one" {
		t.Errorf("prompt = %+v, want the supplied ID and text", first)
	}
	waitFor(t, "the first prompt to run", func() bool { return busy(t, client, session.ID) })

	again, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{ID: id, Text: "one"})
	if err != nil {
		t.Fatalf("idempotent Prompt: %v", err)
	}
	if again.Message.ID != first.Message.ID || again.Inbox.ID != first.Inbox.ID {
		t.Errorf("repeated prompt = %+v, want the stored item", again)
	}

	// The open inbox is at its cap of one, so a different prompt is refused.
	_, err = client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "two"})
	var api *sdk.APIError
	if !errors.As(err, &api) || api.Status != http.StatusTooManyRequests || api.Code != "inbox_full" {
		t.Errorf("over-cap prompt = %v, want 429 inbox_full", err)
	}
	waitFor(t, "the first prompt to reach the provider", func() bool { return models.Calls() == 1 })
	if got := models.Calls(); got != 1 {
		t.Errorf("provider calls = %d, want 1", got)
	}
	close(release)
}

// A user deliberate stop releases the execution claim, so unlike graceful
// shutdown (which preserves the claim and auto-resumes on restart), a user
// stop leaves the session idle with its prompt pending across a restart.
func TestUserInterruptedStateSurvivesARestartWithoutAutoResume(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	models := fake.New(fake.Step{
		Deltas: []string{"kept"},
		Hold:   func(ctx context.Context) { <-ctx.Done() },
	})
	srv, client := runtimeServer(t, dir, agent.Options{Provider: models})
	_, session := workspaceAndSession(t, client)
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "go"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	waitFor(t, "the execution to start", func() bool { return busy(t, client, session.ID) })
	waitFor(t, "the partial output", func() bool {
		synced, err := client.SessionSync(ctx, session.ID)
		if err != nil {
			return false
		}
		streaming, ok := synced.Streaming.Get()
		return ok && streaming.Text == "kept"
	})

	if err := client.Interrupt(ctx, session.ID); err != nil {
		t.Fatalf("Interrupt: %v", err)
	}
	waitFor(t, "the user interrupt to settle", func() bool {
		synced, err := client.SessionSync(ctx, session.ID)
		if err != nil {
			return false
		}
		execution, ok := synced.Execution.Get()
		return ok && execution.Status == protocol.ExecutionStatusInterrupted &&
			execution.Reason.Value == protocol.InterruptReasonUser
	})
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	_ = client.Close()

	freshModels := fake.New()
	_, restarted := runtimeServer(t, dir, agent.Options{Provider: freshModels})
	// Give a recovery sweep ample time to (wrongly) start an execution.
	time.Sleep(150 * time.Millisecond)
	synced, err := restarted.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync after restart: %v", err)
	}
	if synced.Session.Status != protocol.SessionStatusIdle {
		t.Errorf("status after restart = %q, want idle", synced.Session.Status)
	}
	if len(synced.Messages) != 2 || synced.Messages[1].Text != "kept" || synced.Messages[1].Status != protocol.MessageStatusComplete {
		t.Errorf("messages after restart = %+v, want only the prompt and the flushed partial output", synced.Messages)
	}
	if len(synced.Inbox) != 1 || synced.Inbox[0].State != protocol.InboxStatePending {
		t.Errorf("inbox after restart = %+v, want the prompt back as pending", synced.Inbox)
	}
	execution, ok := synced.Execution.Get()
	if !ok || execution.Status != protocol.ExecutionStatusInterrupted || execution.Reason.Value != protocol.InterruptReasonUser {
		t.Errorf("execution after restart = %+v, want interrupted/user", execution)
	}
	if synced.Streaming.IsSet() {
		t.Errorf("streaming after restart = %+v, want none", synced.Streaming)
	}
	if freshModels.Calls() != 0 {
		t.Errorf("provider calls after user-stopped restart = %d, want 0", freshModels.Calls())
	}
}

// A client that loses its log stream mid-response reconnects through a sync
// read that carries the live text, then resumes the durable log at the
// watermark. The tokens it already saw are never sent again: the completed
// message is delivered once and replaces the buffer.
func TestReconnectMidStreamRestoresTheMessageWithoutDuplicatingTokens(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	release := make(chan struct{})
	models := fake.New(fake.Step{
		Deltas: []string{"one ", "two ", "three"},
		Hold: func(ctx context.Context) {
			select {
			case <-release:
			case <-ctx.Done():
			}
		},
	})
	client, transport := wiredRuntime(t, agent.Options{Provider: models})
	_, session := workspaceAndSession(t, client)

	out, stop := pump(t, func(ctx context.Context) iter.Seq2[protocol.EventEnvelope, error] {
		return client.SessionLog(ctx, session.ID, 0, true)
	})
	expectStream(t, out, "session.created:1")
	expectStream(t, out, "log.synced:1")
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "go"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	for _, want := range []string{
		"message.created:2", "inbox.enqueued:3", "execution.started:4",
		"inbox.delivered:5", "step.started:6", "message.started:7",
	} {
		expectStream(t, out, want)
	}
	// Live coalesced deltas arrive while model Hold is still open: 3 provider
	// deltas become 1..3 message.delta chunks whose concatenation is exact.
	var midText strings.Builder
	midDeltaCount := 0
	for midText.String() != "one two three" {
		o := nextStreamDeltasItem(t, out)
		if describe(o.envelope) != "message.delta" {
			t.Fatalf("expected message.delta before drop/Hold end, got %s", describe(o.envelope))
		}
		if o.envelope.Durable.IsSet() {
			t.Errorf("message.delta is durable: %+v", o.envelope)
		}
		var d protocol.MessageDeltaData
		if err := json.Unmarshal(o.envelope.Data, &d); err != nil {
			t.Fatalf("decode mid-stream message.delta: %v", err)
		}
		midText.WriteString(d.Text)
		midDeltaCount++
	}
	if midDeltaCount < 1 || midDeltaCount > 3 {
		t.Errorf("mid-stream delta chunks = %d, want 1..3 coalesced chunks from 3 deltas", midDeltaCount)
	}

	// The network drops while the model is still streaming.
	transport.dropStreams()
	_ = expectStreamEnd(t, out)

	synced, err := client.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync after the drop: %v", err)
	}
	streaming, ok := synced.Streaming.Get()
	if !ok || streaming.Text != "one two three" {
		t.Fatalf("streaming = %+v, want the text accumulated before the drop", streaming)
	}

	// Attach again at the watermark. The replay contains no deltas; the
	// completion arrives once with the full text.
	out2, stop2 := pump(t, func(ctx context.Context) iter.Seq2[protocol.EventEnvelope, error] {
		return client.SessionLog(ctx, session.ID, synced.Watermark, true)
	})
	expectStream(t, out2, "log.synced:7")
	close(release)
	events := collectUntil(t, out2, protocol.EventExecutionSucceeded)
	if got := len(ofType(events, protocol.EventMessageDelta)); got != 0 {
		t.Errorf("replayed %d token deltas after the reconnect, want none", got)
	}
	if got := completedTexts(t, events); !reflect.DeepEqual(got, []string{"one two three"}) {
		t.Errorf("completed texts = %v, want the full response once", got)
	}

	final, err := client.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync after completion: %v", err)
	}
	if len(final.Messages) != 2 || final.Messages[1].Text != "one two three" {
		t.Errorf("messages = %+v, want the full answer without duplicates", final.Messages)
	}
	stop()
	stop2()
}

// The public embed facade runs the same composition root. With no provider
// configured it fails a prompt with a typed execution outcome instead of
// inventing a response.
func TestEmbeddedFacadeFailsPromptsWithoutAProvider(t *testing.T) {
	clearCatalogEnvironment(t)

	ctx := context.Background()
	srv, err := server.Start(ctx, server.Options{StateDir: t.TempDir(), ConfigHome: t.TempDir(), Logger: quietLogger()})
	if err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	client, err := srv.Client()
	if err != nil {
		t.Fatalf("Client: %v", err)
	}
	workspace := createWorkspace(t, client)
	session := createSession(t, client, workspace.ID, "")

	result, err := client.Run(ctx, session.ID, "hi", sdk.RunOptions{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Outcome != sdk.RunFailed || result.Code != provider.CodeUnavailable {
		t.Errorf("result = %+v, want a provider_unavailable failure", result)
	}
	synced, err := client.SessionSync(ctx, session.ID)
	if err != nil {
		t.Fatalf("SessionSync: %v", err)
	}
	execution, ok := synced.Execution.Get()
	if !ok || execution.Status != protocol.ExecutionStatusFailed {
		t.Errorf("execution = %+v, want one failed execution", execution)
	}
}

// seedOpenFacts writes the state a killed process leaves behind: an open
// execution, a delivering inbox item, and a streaming assistant message.
func seedOpenFacts(t *testing.T, dir string) protocol.ID {
	t.Helper()
	ctx := context.Background()
	store, err := state.Open(ctx, dir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	_, item, err := store.AdmitPrompt(ctx, session.ID,
		state.Prompt{Text: "unfinished", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatalf("AdmitPrompt: %v", err)
	}
	encode := func(eventType string, data protocol.EventData) state.EventInput {
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatalf("encode %s: %v", eventType, err)
		}
		return state.EventInput{Type: eventType, Version: protocol.EventVersion1, Data: raw}
	}
	messageID := protocol.NewID(protocol.PrefixMessage)
	if _, err := store.AppendBatch(ctx, session.ID,
		encode(protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "fake"}),
		encode(protocol.EventInboxDelivered, &protocol.InboxDeliveredData{ItemID: item.ID, ExecutionID: "x"}),
		encode(protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: messageID, Step: 1}),
	); err != nil {
		t.Fatalf("AppendBatch: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return protocol.ID(session.ID)
}

// A server that starts over a killed process's state reconciles it and
// announces server.restarted on the first global feed a client attaches.
func TestRecoveredServerAnnouncesRestartAndRestoresState(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	sessionID := seedOpenFacts(t, dir)
	_, client := runtimeServer(t, dir, agent.Options{Provider: fake.New()})

	out, stop := pump(t, func(ctx context.Context) iter.Seq2[protocol.EventEnvelope, error] {
		return client.Events(ctx)
	})
	notice := expectStream(t, out, protocol.EventServerRestarted)
	if notice.SessionID.IsSet() || notice.Durable.IsSet() {
		t.Errorf("notice = %+v, want a global transient event", notice)
	}

	synced, err := client.SessionSync(ctx, sessionID)
	if err != nil {
		t.Fatalf("SessionSync: %v", err)
	}
	if synced.Session.Status != protocol.SessionStatusIdle {
		t.Errorf("status = %q, want idle after recovery", synced.Session.Status)
	}
	if len(synced.Messages) != 2 || synced.Messages[0].Text != "unfinished" ||
		synced.Messages[1].Status != protocol.MessageStatusComplete {
		t.Errorf("messages = %+v, want the prompt and the flushed assistant message", synced.Messages)
	}
	if len(synced.Inbox) != 1 || synced.Inbox[0].State != protocol.InboxStatePending {
		t.Errorf("inbox = %+v, want the prompt back as pending", synced.Inbox)
	}
	execution, ok := synced.Execution.Get()
	if !ok || execution.Status != protocol.ExecutionStatusInterrupted ||
		execution.Reason.Value != protocol.InterruptReasonServerRestarted {
		t.Errorf("execution = %+v, want interrupted/server_restarted", execution)
	}
	stop()
}
