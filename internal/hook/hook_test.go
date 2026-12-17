package hook_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ijkzen/artemis/internal/hook"
)

// TestRegistryRunsHooksInRegistrationOrderAndDispose proves the registration
// ordering and disposal contract: later callbacks see earlier mutations, and
// a disposed registration stops running without disturbing its neighbours.
func TestRegistryRunsHooksInRegistrationOrderAndDispose(t *testing.T) {
	t.Parallel()

	registry := hook.NewRegistry()
	var order []string
	first := registry.OnSessionContext(func(event *hook.SessionContext) {
		order = append(order, "first")
		event.Agent = "hooked"
	})
	registry.OnSessionContext(func(event *hook.SessionContext) {
		order = append(order, "second")
		if event.Agent != "hooked" {
			t.Errorf("second callback saw agent %q, want first callback's mutation", event.Agent)
		}
	})

	event := &hook.SessionContext{SessionRequest: hook.SessionRequest{Model: hook.ModelRef{ProviderID: "anthropic"}}}
	got := registry.TriggerSessionContext(event)
	if got != event || event.Agent != "hooked" {
		t.Fatalf("trigger returned %p / agent %q, want the mutated event", got, event.Agent)
	}
	if !reflect.DeepEqual(order, []string{"first", "second"}) {
		t.Fatalf("order = %v, want first then second", order)
	}

	first.Dispose()
	first.Dispose()
	order = nil
	registry.TriggerSessionContext(event)
	if !reflect.DeepEqual(order, []string{"second"}) {
		t.Fatalf("after dispose order = %v, want only second", order)
	}
}

// TestModelHookProviderScoping proves a provider-filtered registration hears
// only its provider, while an unscoped registration hears every provider.
func TestModelHookProviderScoping(t *testing.T) {
	t.Parallel()

	registry := hook.NewRegistry()
	var calls []string
	registry.OnSessionContext(func(*hook.SessionContext) { calls = append(calls, "unscoped") })
	registry.OnSessionContext(func(*hook.SessionContext) { calls = append(calls, "anthropic") },
		hook.ModelHookOption{ProviderID: "anthropic"})
	registry.OnSessionContext(func(*hook.SessionContext) { calls = append(calls, "openai") },
		hook.ModelHookOption{ProviderID: "openai"})

	registry.TriggerSessionContext(&hook.SessionContext{
		SessionRequest: hook.SessionRequest{Model: hook.ModelRef{ProviderID: "anthropic"}},
	})
	if !reflect.DeepEqual(calls, []string{"unscoped", "anthropic"}) {
		t.Fatalf("anthropic calls = %v, want unscoped + anthropic", calls)
	}
	calls = nil
	registry.TriggerSessionContext(&hook.SessionContext{
		SessionRequest: hook.SessionRequest{Model: hook.ModelRef{ProviderID: "openai"}},
	})
	if !reflect.DeepEqual(calls, []string{"unscoped", "openai"}) {
		t.Fatalf("openai calls = %v, want unscoped + openai", calls)
	}

	scoped := hook.NewRegistry()
	scoped.OnSessionRetry(func(*hook.SessionRetry) {}, hook.ModelHookOption{ProviderID: "anthropic"})
	if !scoped.Has(hook.DomainSession, hook.HookRetry, "anthropic") {
		t.Fatal("Has missed the anthropic retry hook")
	}
	if scoped.Has(hook.DomainSession, hook.HookRetry, "openai") {
		t.Fatal("Has matched an unscoped hook for another provider")
	}
}

// TestToolExecuteBeforeFailureStopsChain proves only execute.before can fail,
// that a failure stops later callbacks, and that earlier mutations remain on
// the event for the caller.
func TestToolExecuteBeforeFailureStopsChain(t *testing.T) {
	t.Parallel()

	registry := hook.NewRegistry()
	registry.OnToolExecuteBefore(func(event *hook.ToolExecuteBefore) error {
		event.Input = map[string]any{"path": "fixed"}
		return hook.NewToolError("blocked by policy")
	})
	secondCalled := false
	registry.OnToolExecuteBefore(func(*hook.ToolExecuteBefore) error {
		secondCalled = true
		return nil
	})

	event := &hook.ToolExecuteBefore{Tool: "read", Input: map[string]any{"path": "bad"}}
	err := registry.TriggerToolExecuteBefore(event)
	var toolErr *hook.ToolError
	if !errors.As(err, &toolErr) || toolErr.Message != "blocked by policy" || toolErr.Tag != "Tool.Error" {
		t.Fatalf("error = %v, want a tagged Tool.Error", err)
	}
	if secondCalled {
		t.Fatal("a later execute.before callback ran after the failure")
	}
	if got := event.Input.(map[string]any)["path"]; got != "fixed" {
		t.Fatalf("input mutation = %v, want fixed to survive the rejection", got)
	}

	healthy := hook.NewRegistry()
	healthy.OnToolExecuteBefore(func(event *hook.ToolExecuteBefore) error {
		event.Tool = "write"
		return nil
	})
	event = &hook.ToolExecuteBefore{Tool: "read"}
	if err := healthy.TriggerToolExecuteBefore(event); err != nil || event.Tool != "write" {
		t.Fatalf("healthy chain = err %v, tool %q; want write and no error", err, event.Tool)
	}
}

// TestHookSchemasMarshalOpenCodeFieldNames pins the JSON property names of
// the hook event schemas to OpenCode's TypeScript definitions.
func TestHookSchemasMarshalOpenCodeFieldNames(t *testing.T) {
	t.Parallel()

	t.Run("session.prompt", func(t *testing.T) {
		t.Parallel()
		raw := marshalMap(t, hook.SessionPrompt{
			SessionID: "ses_1",
			MessageID: "msg_1",
			Prompt: hook.PromptInput{
				Text: "hello",
				Files: []hook.PromptInputFileAttachment{{
					URI: "file:///a.txt", Name: "a.txt", Description: "notes",
					Mention: &hook.PromptMention{Start: 0, End: 5, Text: "hello"},
				}},
				Agents: []hook.PromptAgentAttachment{{Name: "build"}},
				Skills: []hook.PromptSkillAttachment{{ID: "review"}},
			},
			Metadata: map[string]any{"source": "test"},
			Delivery: hook.DeliverySteer,
		})
		assertKeys(t, raw, "sessionID", "messageID", "prompt", "metadata", "delivery")
		prompt := raw["prompt"].(map[string]any)
		assertKeys(t, prompt, "text", "files", "agents", "skills")
		file := prompt["files"].([]any)[0].(map[string]any)
		assertKeys(t, file, "uri", "name", "description", "mention")
		assertKeys(t, file["mention"].(map[string]any), "start", "end", "text")
		assertKeys(t, prompt["agents"].([]any)[0].(map[string]any), "name")
		assertKeys(t, prompt["skills"].([]any)[0].(map[string]any), "id")
		if raw["delivery"] != "steer" {
			t.Errorf("delivery = %v, want steer", raw["delivery"])
		}
	})

	t.Run("session.context", func(t *testing.T) {
		t.Parallel()
		maxTokens := 1200.0
		temp := 0.2
		raw := marshalMap(t, hook.SessionContext{
			SessionRequest: hook.SessionRequest{
				SessionID: "ses_1",
				Model:     hook.ModelRef{ID: "claude", ProviderID: "anthropic", Variant: "high"},
				System:    []hook.SystemPart{hook.NewTextSystemPart("system")},
				Messages: []hook.Message{{
					Role:    hook.MessageRoleUser,
					Content: []hook.ContentPart{&hook.TextPart{Type: "text", Text: "hi"}},
				}},
				Options: hook.SessionRequestOptions{
					GenerationOptionsFields: hook.GenerationOptionsFields{MaxTokens: &maxTokens, Temperature: &temp},
					Extra:                   map[string]any{"reasoningEffort": "high"},
				},
			},
			Agent: "build",
			Tools: map[string]*hook.SessionToolDefinition{
				"read": {Description: "Read a file", Input: map[string]any{"type": "object"}},
			},
		})
		assertKeys(t, raw, "sessionID", "model", "system", "messages", "options", "agent", "tools")
		assertKeys(t, raw["model"].(map[string]any), "id", "providerID", "variant")
		assertKeys(t, raw["system"].([]any)[0].(map[string]any), "type", "text")
		options := raw["options"].(map[string]any)
		assertKeys(t, options, "maxTokens", "temperature", "reasoningEffort")
		tools := raw["tools"].(map[string]any)
		assertKeys(t, tools["read"].(map[string]any), "description", "input")
	})

	t.Run("session.compaction", func(t *testing.T) {
		t.Parallel()
		raw := marshalMap(t, hook.SessionCompaction{
			SessionContext: hook.SessionContext{
				SessionRequest: hook.SessionRequest{
					SessionID: "ses_1", Model: hook.ModelRef{ID: "m", ProviderID: "p"},
					System: []hook.SystemPart{}, Messages: []hook.Message{},
				},
				Agent: "build",
				Tools: map[string]*hook.SessionToolDefinition{},
			},
			Result: &hook.SessionCompactionResult{
				Summary: "summary",
				Tokens: &hook.TokenUsageInfo{
					Input: 1, Output: 2, Reasoning: 3,
					Cache: hook.TokenUsageCache{Read: 4, Write: 5},
				},
			},
		})
		assertKeys(t, raw, "sessionID", "model", "system", "messages", "options", "agent", "tools", "result")
		result := raw["result"].(map[string]any)
		assertKeys(t, result, "summary", "tokens")
		assertKeys(t, result["tokens"].(map[string]any), "input", "output", "reasoning", "cache")
		assertKeys(t, result["tokens"].(map[string]any)["cache"].(map[string]any), "read", "write")
	})

	t.Run("session.title", func(t *testing.T) {
		t.Parallel()
		result := "My title"
		raw := marshalMap(t, hook.SessionTitle{
			SessionRequest: hook.SessionRequest{
				SessionID: "ses_1", Model: hook.ModelRef{ID: "m", ProviderID: "p"},
				System: []hook.SystemPart{}, Messages: []hook.Message{},
			},
			Result: &result,
		})
		assertKeys(t, raw, "sessionID", "model", "system", "messages", "options", "result")
	})

	t.Run("session.retry", func(t *testing.T) {
		t.Parallel()
		status := 429
		withoutDelay := marshalMap(t, hook.SessionRetry{
			SessionID: "ses_1", Agent: "build", Model: hook.ModelRef{ID: "m", ProviderID: "p"},
			Error:   hook.SessionError{Type: "rate_limited", Message: "slow down", Status: &status},
			Attempt: 2, Decision: hook.SessionRetryDecision{Retry: false},
		})
		assertKeys(t, withoutDelay, "sessionID", "agent", "model", "error", "attempt", "decision")
		assertKeys(t, withoutDelay["error"].(map[string]any), "type", "message", "status")
		assertKeys(t, withoutDelay["decision"].(map[string]any), "retry")
		if _, ok := withoutDelay["decision"].(map[string]any)["delay"]; ok {
			t.Fatal("a non-retry decision carried delay")
		}
		delay := 250.0
		withDelay := marshalMap(t, hook.SessionRetry{
			Decision: hook.SessionRetryDecision{Retry: true, Delay: &delay},
		})
		if got := withDelay["decision"].(map[string]any)["delay"]; got != 250.0 {
			t.Fatalf("delay = %v, want 250", got)
		}
	})

	t.Run("permission.evaluate", func(t *testing.T) {
		t.Parallel()
		raw := marshalMap(t, hook.PermissionEvaluation{
			SessionID: "ses_1",
			Agent:     "build",
			Action:    "shell",
			Resources: []string{"git status"},
			Metadata:  map[string]any{"program": "git status"},
			Source:    &hook.PermissionSource{Type: "tool", MessageID: "msg_1", ID: "call_1"},
			Effect:    hook.PermissionEffectAsk,
			Message:   "confirm",
		})
		assertKeys(t, raw, "sessionID", "agent", "action", "resources", "metadata", "source", "effect", "message")
		assertKeys(t, raw["source"].(map[string]any), "type", "messageID", "id")
		if raw["effect"] != "ask" {
			t.Errorf("effect = %v, want ask", raw["effect"])
		}
	})

	t.Run("shell.create.before", func(t *testing.T) {
		t.Parallel()
		raw := marshalMap(t, hook.ShellCreateBefore{
			Command: "ls", Cwd: "/tmp", Timeout: 120000, Shell: "/bin/bash",
			Env: map[string]string{"TERM": "xterm-256color"},
		})
		assertKeys(t, raw, "command", "cwd", "timeout", "shell", "env")
		if raw["timeout"] != 120000.0 {
			t.Errorf("timeout = %v, want 120000", raw["timeout"])
		}
	})

	t.Run("tool.execute", func(t *testing.T) {
		t.Parallel()
		before := marshalMap(t, hook.ToolExecuteBefore{
			Tool: "read", SessionID: "ses_1", Agent: "build", MessageID: "msg_1", ID: "call_1",
			Input: map[string]any{"path": "a.go"},
		})
		assertKeys(t, before, "tool", "sessionID", "agent", "messageID", "id", "input")

		after := marshalMap(t, hook.ToolExecuteAfter{
			Tool: "read", SessionID: "ses_1", Agent: "build", MessageID: "msg_1", ID: "call_1",
			Input: map[string]any{"path": "a.go"}, Status: hook.ToolStatusCompleted,
			Result: &hook.ToolResult{
				Output:   map[string]any{"ok": true},
				Content:  hook.NewToolResultText("done"),
				Metadata: map[string]any{"lines": 3.0},
			},
		})
		assertKeys(t, after, "tool", "sessionID", "agent", "messageID", "id", "input", "status", "result")
		assertKeys(t, after["result"].(map[string]any), "output", "content", "metadata")

		failed := marshalMap(t, hook.ToolExecuteAfter{
			Tool: "read", Status: hook.ToolStatusError,
			Error: hook.NewToolError("boom"),
		})
		toolErr := failed["error"].(map[string]any)
		assertKeys(t, toolErr, "_tag", "message")
		if toolErr["_tag"] != "Tool.Error" || toolErr["message"] != "boom" {
			t.Errorf("tool error = %v, want tagged boom", toolErr)
		}
	})

	t.Run("aisdk", func(t *testing.T) {
		t.Parallel()
		raw := marshalMap(t, hook.AISDKSDK{
			Model: hook.ModelInfo{
				ID: "claude", ModelID: "claude", ProviderID: "anthropic", Name: "Claude",
				Capabilities: hook.ModelCapabilities{Tools: true, Input: []string{"text"}, Output: []string{"text"}},
				Variants:     []hook.ModelVariant{},
				Time:         hook.ModelTime{Released: 1},
				Cost:         []hook.ModelCost{},
				Status:       "active",
				Enabled:      true,
				Limit:        hook.ModelLimit{Context: 200000, Output: 32000},
			},
			Package: "@ai-sdk/anthropic",
			Options: map[string]any{"apiKey": "secret"},
			SDK:     map[string]any{"id": "sdk"},
		})
		assertKeys(t, raw, "model", "package", "options", "sdk")
		model := raw["model"].(map[string]any)
		assertKeys(t, model, "id", "modelID", "providerID", "name", "capabilities", "variants", "time", "cost", "status", "enabled", "limit")
		assertKeys(t, model["capabilities"].(map[string]any), "tools", "input", "output")
		assertKeys(t, model["limit"].(map[string]any), "context", "output")
	})
}

// TestMessageContentUnionAndOptionsRoundTrip proves the tagged message
// content union and the open request-options record survive a JSON round
// trip, including every content part variant.
func TestMessageContentUnionAndOptionsRoundTrip(t *testing.T) {
	t.Parallel()

	original := `{
		"role": "assistant",
		"content": [
			{"type":"text","text":"hello","cache":{"type":"ephemeral","ttlSeconds":60}},
			{"type":"media","media":{"source":{"type":"base64","data":"aGk=","mediaType":"image/png"}},"filename":"a.png"},
			{"type":"tool-call","id":"call_1","name":"read","input":{"path":"a.go"}},
			{"type":"tool-result","id":"call_1","name":"read","result":{"type":"content","value":[{"type":"text","text":"done"},{"type":"file","uri":"file:///a","mime":"text/plain","name":"a"}]}},
			{"type":"reasoning","text":"thinking","encrypted":"cipher"},
			{"type":"compaction","provider":"anthropic","encrypted":"state"},
			{"type":"effort","effort":"high","previous":"low"}
		],
		"native":{"k":"v"}
	}`
	var message hook.Message
	if err := json.Unmarshal([]byte(original), &message); err != nil {
		t.Fatalf("unmarshal message: %v", err)
	}
	if len(message.Content) != 7 {
		t.Fatalf("content parts = %d, want 7", len(message.Content))
	}
	if _, ok := message.Content[0].(*hook.TextPart); !ok {
		t.Fatalf("part 0 = %T, want *TextPart", message.Content[0])
	}
	if _, ok := message.Content[5].(*hook.CompactionPart); !ok {
		t.Fatalf("part 5 = %T, want *CompactionPart", message.Content[5])
	}
	toolResult := message.Content[3].(*hook.ToolResultPart)
	items, ok := toolResult.Result.Value.([]hook.ToolContent)
	if !ok || len(items) != 2 {
		t.Fatalf("tool-result value = %#v, want two Tool.Content entries", toolResult.Result.Value)
	}
	if file, ok := items[1].(*hook.ToolFileContent); !ok || file.URI != "file:///a" {
		t.Fatalf("tool-result file = %#v, want file:///a", items[1])
	}
	assertEqualJSONMaps(t, marshalMap(t, message), decodeObject(t, original))

	optionsJSON := `{"maxTokens":100,"temperature":0.2,"topP":0.9,"stop":["END"],"reasoningEffort":"high","nested":{"x":1}}`
	var options hook.SessionRequestOptions
	if err := json.Unmarshal([]byte(optionsJSON), &options); err != nil {
		t.Fatalf("unmarshal options: %v", err)
	}
	if options.MaxTokens == nil || *options.MaxTokens != 100 || options.Temperature == nil || *options.Temperature != 0.2 {
		t.Fatalf("options fields = %+v, want known generation values", options)
	}
	if options.Stop == nil || len(options.Stop) != 1 || options.Stop[0] != "END" {
		t.Fatalf("stop = %v, want [END]", options.Stop)
	}
	if options.Extra["reasoningEffort"] != "high" {
		t.Fatalf("extra reasoningEffort = %v, want high", options.Extra["reasoningEffort"])
	}
	assertEqualJSONMaps(t, marshalMap(t, options), decodeObject(t, optionsJSON))
}

// TestRegistryConcurrentRegistrationAndTrigger keeps the registry race-free
// while hooks register, dispose, and fire from several goroutines.
func TestRegistryConcurrentRegistrationAndTrigger(t *testing.T) {
	t.Parallel()

	registry := hook.NewRegistry()
	var fired atomic.Int64
	registry.OnSessionPrompt(func(*hook.SessionPrompt) { fired.Add(1) })
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			registration := registry.OnSessionPrompt(func(*hook.SessionPrompt) { fired.Add(1) })
			registry.TriggerSessionPrompt(&hook.SessionPrompt{SessionID: "ses_1"})
			registration.Dispose()
			registry.TriggerSessionPrompt(&hook.SessionPrompt{SessionID: "ses_1"})
		}()
	}
	wg.Wait()
	if fired.Load() < 8 {
		t.Fatalf("hooks fired %d times, want at least one per goroutine", fired.Load())
	}
}

func marshalMap(t *testing.T, value any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal %T: %v", value, err)
	}
	return decodeObject(t, string(raw))
}

func decodeObject(t *testing.T, raw string) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("decode object: %v\n%s", err, raw)
	}
	return decoded
}

func assertKeys(t *testing.T, object map[string]any, wants ...string) {
	t.Helper()
	if len(object) != len(wants) {
		t.Fatalf("keys = %v, want %v", mapKeys(object), wants)
	}
	for _, want := range wants {
		if _, ok := object[want]; !ok {
			t.Fatalf("keys = %v, want %q", mapKeys(object), want)
		}
	}
}

func mapKeys(object map[string]any) []string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	return keys
}

func assertEqualJSONMaps(t *testing.T, got, want map[string]any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		gotRaw, _ := json.Marshal(got)
		wantRaw, _ := json.Marshal(want)
		t.Fatalf("JSON round-trip mismatch:\n got: %s\nwant: %s", gotRaw, wantRaw)
	}
}
