package daemon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/registry"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

func writeChatSSE(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	encoded, _ := json.Marshal(text)
	_, _ = fmt.Fprintf(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":%s},\"finish_reason\":null}]}\n\n", encoded)
	_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":20,\"completion_tokens\":5,\"total_tokens\":25}}\n\n")
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
}

func validCompactionSummary() string {
	return strings.Join([]string{
		"## Objective\n- Test objective\n",
		"## Requirements\n- None\n",
		"## Decisions\n- None\n",
		"## Work State\n### Completed\n- None\n### Active\n- None\n### Blocked\n- None\n",
		"## Next Move\n1. Continue\n",
		"## Relevant Files\n- (none)\n",
		"## Important Context\n- None\n",
	}, "\n")
}

// TestGenerateSessionAPIIsTransient proves the additive HTTP API
// run session.generate, model.request, and HTTP hooks against a real
// provider server, return hook-rewritten text and normalized usage/cost, write
// nothing durable, and map validation, missing session, and provider errors.
func TestGenerateSessionAPIIsTransient(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	var mode atomic.Value // int: 0 normal, 1 rate limited
	mode.Store(0)

	var mu sync.Mutex
	var serverHeader, serverModelHeader, serverWrongHeader string
	var lastUserText string
	providerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		serverHeader = r.Header.Get("X-HTTP-Req")
		serverModelHeader = r.Header.Get("X-Model-Req")
		serverWrongHeader = r.Header.Get("X-Wrong-Provider")
		if len(body.Messages) > 0 {
			lastUserText = body.Messages[len(body.Messages)-1].Content
		}
		mu.Unlock()
		if mode.Load().(int) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"message":"too many requests"}}`)
			return
		}
		writeChatSSE(w, lastUserText)
	}))
	t.Cleanup(providerServer.Close)

	var otherServerHits atomic.Int32
	otherServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherServerHits.Add(1)
		writeChatSSE(w, "wrong provider")
	}))
	t.Cleanup(otherServer.Close)

	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "Already Named")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	hooks := hook.NewRegistry()
	otherHits := 0
	hooks.OnSessionGenerate(func(ev *hook.SessionGenerate) {
		// Request modification inside session.generate reaches the wire.
		if len(ev.Messages) > 0 {
			ev.Messages[len(ev.Messages)-1] = hook.Message{
				Role:    hook.MessageRoleUser,
				Content: []hook.ContentPart{&hook.TextPart{Type: "text", Text: "edited-by-generate-hook"}},
			}
		}
	}, hook.ModelHookOption{ProviderID: "prov-a"})
	hooks.OnSessionModelRequest(func(ev *hook.SessionModelRequest) {
		if ev.Kind != hook.RequestKindGenerate {
			t.Errorf("model.request kind = %q, want generate", ev.Kind)
		}
		ev.Headers["X-Model-Req"] = "yes"
	}, hook.ModelHookOption{ProviderID: "prov-a"})
	hooks.OnSessionHTTPRequest(func(ev *hook.SessionHTTPRequest) {
		if ev.Kind != hook.RequestKindGenerate {
			t.Errorf("http.request kind = %q, want generate", ev.Kind)
		}
		ev.Request.Header.Set("X-HTTP-Req", "yes")
		// http.request also edits the JSON body; the body it writes is what
		// the server actually parses.
		raw, _ := io.ReadAll(ev.Request.Body)
		text := strings.Replace(string(raw), "edited-by-generate-hook", "edited-by-http-hook", 1)
		ev.Request.Body = io.NopCloser(strings.NewReader(text))
	}, hook.ModelHookOption{ProviderID: "prov-a"})
	hooks.OnSessionHTTPResponse(func(ev *hook.SessionHTTPResponse) {
		if ev.Kind != hook.RequestKindGenerate {
			t.Errorf("http.response kind = %q, want generate", ev.Kind)
		}
	})
	hooks.OnSessionHTTPRequest(func(ev *hook.SessionHTTPRequest) {
		otherHits++
		ev.Request.Header.Set("X-Wrong-Provider", "1")
	}, hook.ModelHookOption{ProviderID: "prov-b"})

	providers := registry.New(registry.Options{
		Hooks: hooks,
		Resolve: func(context.Context, string) (*config.Resolved, error) {
			settings := config.DefaultSettings()
			settings.Providers = map[string]config.Provider{
				"prov-a": {ID: "prov-a", Protocol: "openai-chat", BaseURL: providerServer.URL, Auth: config.Auth{Type: config.AuthNone}},
				"prov-b": {ID: "prov-b", Protocol: "openai-chat", BaseURL: otherServer.URL, Auth: config.Auth{Type: config.AuthNone}},
			}
			return &config.Resolved{Settings: settings}, nil
		},
	})
	runtime := agent.New(store, agent.Options{
		Provider: providers,
		Hooks:    hooks,
		Model:    "prov-a/model-a",
		SystemPrompt: func(context.Context, agent.TurnRequest) (*agent.TurnContext, error) {
			return &agent.TurnContext{System: "sys", Model: "prov-a/model-a", AgentID: "build"}, nil
		},
		NormalizeUsage: func(_ context.Context, _, _ string, raw *provider.Usage) *protocol.UsageData {
			return &protocol.UsageData{InputTokens: raw.InputTokens, OutputTokens: raw.OutputTokens, Source: "provider", CostUSD: strPtrDaemon("0.0005")}
		},
	})
	runtime.Start(ctx)
	t.Cleanup(func() { _ = runtime.Shutdown(context.Background()) })

	protocolHandler, err := protocol.NewServer(daemon.NewHandler(store, testMeta(), nil, runtime, nil, false, daemon.WithHooks(hooks)))
	if err != nil {
		t.Fatalf("protocol.NewServer: %v", err)
	}
	httpServer := httptest.NewServer(protocolHandler)
	t.Cleanup(httpServer.Close)

	apiClient, err := protocol.NewClient(httpServer.URL, protocol.WithClient(httpServer.Client()))
	if err != nil {
		t.Fatalf("protocol.NewClient: %v", err)
	}

	generated, err := apiClient.GenerateSession(ctx, &protocol.GenerateRequest{Prompt: "original prompt"}, protocol.GenerateSessionParams{ID: protocol.ID(session.ID)})
	if err != nil {
		t.Fatalf("GenerateSession HTTP: %v", err)
	}
	if generated.Text != "edited-by-http-hook" {
		t.Errorf("generated text = %q, want edited-by-http-hook", generated.Text)
	}
	if usage, ok := generated.Usage.Get(); !ok || usage.InputTokens != 20 || usage.CostUSD.Or("") != "0.0005" {
		t.Errorf("generated usage = %+v (set=%v)", usage, ok)
	}
	mu.Lock()
	if serverHeader != "yes" || serverModelHeader != "yes" || serverWrongHeader != "" {
		t.Errorf("server headers http=%q model=%q wrong=%q", serverHeader, serverModelHeader, serverWrongHeader)
	}
	mu.Unlock()
	if otherHits != 0 || otherServerHits.Load() != 0 {
		t.Errorf("prov-b hook/server touched: hooks=%d server=%d", otherHits, otherServerHits.Load())
	}
	if messages, _ := store.ListMessages(ctx, session.ID); len(messages) != 0 {
		t.Errorf("Generate API wrote %d durable messages, want 0", len(messages))
	}
	if inbox, _ := store.ListInbox(ctx, session.ID); len(inbox) != 0 {
		t.Errorf("Generate API wrote %d inbox items, want 0", len(inbox))
	}
	storedSession, err := store.GetSession(ctx, session.ID)
	if err != nil || storedSession.Title != "Already Named" {
		t.Errorf("session changed: %+v err=%v", storedSession, err)
	}

	// Provider rate limit maps to 429 with the provider code.
	mode.Store(1)
	_, limitedStatus, limitedBody := postRaw(t, httpServer.URL+"/api/v1/sessions/"+session.ID+"/generate", `{"prompt":"rate limited please"}`)
	if limitedStatus != http.StatusTooManyRequests || !strings.Contains(limitedBody, provider.CodeRateLimited) {
		t.Errorf("rate-limited status/body = %d %s", limitedStatus, limitedBody)
	}
	_, err = apiClient.GenerateSession(ctx, &protocol.GenerateRequest{Prompt: "rate limited"}, protocol.GenerateSessionParams{ID: protocol.ID(session.ID)})
	if err == nil {
		t.Error("GenerateSession over rate limit returned nil error")
	}
	mode.Store(0)

	// Raw HTTP validation and missing session checks.
	_, missingStatus, _ := postRaw(t, httpServer.URL+"/api/v1/sessions/"+session.ID+"/generate", `{}`)
	if missingStatus != http.StatusBadRequest {
		t.Errorf("missing prompt status = %d, want 400", missingStatus)
	}
	unknownID := string(protocol.NewID(protocol.PrefixSession))
	_, notFoundStatus, _ := postRaw(t, httpServer.URL+"/api/v1/sessions/"+unknownID+"/generate", `{"prompt":"x"}`)
	if notFoundStatus != http.StatusNotFound {
		t.Errorf("missing session status = %d, want 404", notFoundStatus)
	}
}

func postRaw(t *testing.T, url, body string) (http.Header, int, string) {
	t.Helper()
	resp, err := http.Post(url, "application/json", bytes.NewBufferString(body))
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read POST body: %v", err)
	}
	return resp.Header, resp.StatusCode, string(raw)
}

func strPtrDaemon(value string) *string { return &value }

// TestSessionHTTPHooksCoverKindsBaseURLAndRetries proves HTTP hooks fire with
// the matching kind for primary (including retry attempts), title, compaction,
// and generate, and observe and preserve model.request baseURL/header edits so
// the hook's request is the one sent over HTTP.
func TestSessionHTTPHooksCoverKindsBaseURLAndRetries(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	var configuredHits atomic.Int32
	configuredServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		configuredHits.Add(1)
		writeChatSSE(w, "should not hit configured URL")
	}))
	t.Cleanup(configuredServer.Close)

	var overridePrimary atomic.Int32
	var mu sync.Mutex
	seenOverrideKinds := map[string]int{}
	overrideServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		kind := r.Header.Get("X-Req-Kind")
		if r.Header.Get("X-From-Model-Req") != "yes" || r.Header.Get("X-HTTP-Req-Hook") != "yes" {
			mu.Lock()
			seenOverrideKinds["missing-headers"]++
			mu.Unlock()
		}
		mu.Lock()
		seenOverrideKinds[kind]++
		mu.Unlock()
		if kind == "primary" && overridePrimary.Add(1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":{"message":"transient primary failure"}}`)
			return
		}
		switch kind {
		case "title":
			writeChatSSE(w, "Hooked Title")
		case "compaction":
			writeChatSSE(w, validCompactionSummary())
		case "generate":
			writeChatSSE(w, "override generated text")
		default:
			writeChatSSE(w, "primary answer")
		}
	}))
	t.Cleanup(overrideServer.Close)

	hooks := hook.NewRegistry()
	reqSeen := map[string]int{}
	resSeen := map[string]int{}

	hooks.OnSessionModelRequest(func(ev *hook.SessionModelRequest) {
		url := overrideServer.URL
		ev.BaseURL = &url
		ev.Headers["X-From-Model-Req"] = "yes"
	})
	hooks.OnSessionHTTPRequest(func(ev *hook.SessionHTTPRequest) {
		if !strings.HasPrefix(ev.Request.URL.String(), overrideServer.URL) {
			t.Errorf("http.request URL %q, want model.request baseURL %q", ev.Request.URL.String(), overrideServer.URL)
		}
		ev.Request.Header.Set("X-HTTP-Req-Hook", "yes")
		ev.Request.Header.Set("X-Req-Kind", string(ev.Kind))
		mu.Lock()
		reqSeen[string(ev.Kind)]++
		mu.Unlock()
	})
	hooks.OnSessionHTTPResponse(func(ev *hook.SessionHTTPResponse) {
		mu.Lock()
		resSeen[string(ev.Kind)]++
		mu.Unlock()
	})

	providers := registry.New(registry.Options{
		Hooks: hooks,
		Resolve: func(context.Context, string) (*config.Resolved, error) {
			settings := config.DefaultSettings()
			settings.Providers = map[string]config.Provider{
				"prov-a": {ID: "prov-a", Protocol: "openai-chat", BaseURL: configuredServer.URL, Auth: config.Auth{Type: config.AuthNone}},
			}
			return &config.Resolved{Settings: settings}, nil
		},
	})
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	runtime := agent.New(store, agent.Options{
		Provider:             providers,
		Hooks:                hooks,
		Model:                "prov-a/model-a",
		MaxRetries:           2,
		RetryDelay:           func(int) time.Duration { return time.Millisecond },
		CompactionKeepTokens: 1,
		SystemPrompt: func(context.Context, agent.TurnRequest) (*agent.TurnContext, error) {
			return &agent.TurnContext{System: "sys", Model: "prov-a/model-a", AgentID: "build"}, nil
		},
		TitleContext: func(context.Context, string, string) (*agent.TurnContext, error) {
			return &agent.TurnContext{System: "title sys", Model: "prov-a/model-a", AgentID: "title"}, nil
		},
	})
	runtime.Start(ctx)
	t.Cleanup(func() { _ = runtime.Shutdown(context.Background()) })

	runTurn := func(text string) {
		t.Helper()
		previous := ""
		if latest, err := store.LatestExecution(ctx, session.ID); err == nil {
			previous = latest.ID
		}
		if _, _, err := store.AdmitPrompt(ctx, session.ID, state.Prompt{Text: text, Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
			t.Fatalf("AdmitPrompt: %v", err)
		}
		runtime.Wake(ctx, session.ID, session.WorkspaceID)
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			latest, err := store.LatestExecution(ctx, session.ID)
			if err == nil && latest.ID != previous {
				switch latest.Status {
				case protocol.ExecutionStatusSucceeded:
					return
				case protocol.ExecutionStatusFailed, protocol.ExecutionStatusInterrupted:
					t.Fatalf("execution ended %v: %+v", latest.Status, latest)
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("execution for %q did not finish in time", text)
	}
	waitFor := func(cond func() bool, label string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("condition not met in time: %s", label)
	}

	runTurn(strings.Repeat("first long user question ", 40))
	// Title generation runs asynchronously after the first successful root turn.
	waitFor(func() bool {
		stored, err := store.GetSession(ctx, session.ID)
		return err == nil && stored.Title == "Hooked Title"
	}, "title generated by override server")

	// A second exchange guarantees an older span to compact.
	runTurn(strings.Repeat("second long user question ", 40))
	if _, err := runtime.CompactSession(ctx, session.ID); err != nil {
		t.Fatalf("CompactSession: %v", err)
	}

	result, err := runtime.GenerateSession(ctx, session.ID, "generate please")
	if err != nil || result.Text != "override generated text" {
		t.Fatalf("GenerateSession = %+v, %v", result, err)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, kind := range []string{"primary", "title", "compaction", "generate"} {
		if reqSeen[kind] == 0 || resSeen[kind] == 0 {
			t.Errorf("HTTP hook kind %q counts: req=%d res=%d, want >=1 each (req=%v res=%v)", kind, reqSeen[kind], resSeen[kind], reqSeen, resSeen)
		}
	}
	// Primary's first request failed with 500 and was retried, so both attempts
	// went through http.request and http.response (2 failed/succeeded pairs).
	if reqSeen["primary"] < 2 || resSeen["primary"] < 2 {
		t.Errorf("primary retry attempts not both hooked: req=%d res=%d", reqSeen["primary"], resSeen["primary"])
	}
	if configuredHits.Load() != 0 {
		t.Errorf("configured baseURL was used %d times despite model.request override", configuredHits.Load())
	}
}
