package wire_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/wire"
	"github.com/ijkzen/artemis/internal/provider/wire/anthropicmessages"
	"github.com/ijkzen/artemis/internal/provider/wire/openaichat"
	"github.com/ijkzen/artemis/internal/provider/wire/openairesponses"
	"github.com/ijkzen/artemis/internal/secret"
)

func readStreamText(t *testing.T, stream provider.Stream) string {
	t.Helper()
	defer func() { _ = stream.Close() }()
	var text strings.Builder
	for {
		event, err := stream.Next(context.Background())
		if err != nil {
			t.Fatalf("stream.Next: %v", err)
		}
		switch typed := event.(type) {
		case *provider.TextDelta:
			text.WriteString(typed.Text)
		case *provider.Finish:
			return text.String()
		}
	}
}

// TestHTTPHooksRewriteRequestsAndResponsesAcrossProtocols proves http.request
// URL/header/body edits reach a real server and http.response status/header/body
// edits reach each adapter's SSE/JSON parser, scoped by providerID.
func TestHTTPHooksRewriteRequestsAndResponsesAcrossProtocols(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		path     string
		protocol provider.Protocol
		content  string
		body     string
		isSSE    bool
	}{
		{
			name: "openai-chat", path: "/chat/completions", protocol: provider.ProtocolOpenAIChat,
			content: "hooked-chat",
			body: "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hooked-chat\"},\"finish_reason\":null}]}\n\n" +
				"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2,\"total_tokens\":7}}\n\n" +
				"data: [DONE]\n\n",
			isSSE: true,
		},
		{
			name: "openai-responses", path: "/responses", protocol: provider.ProtocolOpenAIResponses,
			content: "hooked-responses",
			body:    `{"id":"r1","object":"response","status":"completed","output":[{"type":"message","id":"msg1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"hooked-responses","annotations":[]}]}],"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}`,
		},
		{
			name: "anthropic-messages", path: "/messages", protocol: provider.ProtocolAnthropicMessages,
			content: "hooked-anthropic",
			body:    `{"id":"msg_1","type":"message","role":"assistant","model":"m1","content":[{"type":"text","text":"hooked-anthropic"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":2}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var mu sync.Mutex
			var gotHeader, gotQuery, gotPath string
			var gotBody map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				decoded := map[string]any{}
				_ = json.Unmarshal(raw, &decoded)
				mu.Lock()
				gotHeader = r.Header.Get("X-Req-Hook")
				gotQuery = r.URL.Query().Get("hook_query")
				gotPath = r.URL.Path
				gotBody = decoded
				mu.Unlock()
				// Every unhooked response is a non-2xx failure, so success here
				// proves the http.response hook rewrote both status and body.
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `{"error":{"message":"original outage"}}`)
			}))
			t.Cleanup(server.Close)

			registry := hook.NewRegistry()
			var reqEvents, resEvents []string
			var sawOriginalStatus bool
			registry.OnSessionHTTPRequest(func(ev *hook.SessionHTTPRequest) {
				mu.Lock()
				reqEvents = append(reqEvents, string(ev.Kind)+":"+ev.Model.ProviderID+":"+ev.SessionID+":"+ev.Agent)
				mu.Unlock()
				ev.Request.Header.Set("X-Req-Hook", "yes")
				query := ev.Request.URL.Query()
				query.Set("hook_query", "1")
				ev.Request.URL.RawQuery = query.Encode()
				raw, err := io.ReadAll(ev.Request.Body)
				if err != nil {
					t.Errorf("read hook request body: %v", err)
					return
				}
				var payload map[string]any
				if err := json.Unmarshal(raw, &payload); err != nil {
					t.Errorf("decode hook request body: %v", err)
					return
				}
				payload["hook_marker"] = "req-hook"
				replaced, err := json.Marshal(payload)
				if err != nil {
					t.Errorf("marshal hook request body: %v", err)
					return
				}
				ev.Request.Body = io.NopCloser(strings.NewReader(string(replaced)))
			}, hook.ModelHookOption{ProviderID: "prov-a"})
			registry.OnSessionHTTPResponse(func(ev *hook.SessionHTTPResponse) {
				mu.Lock()
				resEvents = append(resEvents, string(ev.Kind))
				mu.Unlock()
				if ev.Response.StatusCode == http.StatusServiceUnavailable {
					sawOriginalStatus = true
				}
				// The response hook sees the request after http.request edits.
				if ev.Request.Header.Get("X-Req-Hook") != "yes" {
					t.Errorf("response hook request header = %q, want yes", ev.Request.Header.Get("X-Req-Hook"))
				}
				originalRaw, _ := io.ReadAll(ev.Response.Body)
				if !strings.Contains(string(originalRaw), "original outage") {
					t.Errorf("response hook original body = %q", originalRaw)
				}
				header := http.Header{}
				header.Set("Content-Type", "application/json")
				if tc.isSSE {
					header.Set("Content-Type", "text/event-stream")
				}
				header.Set("X-Resp-Hook", "1")
				if tc.protocol == provider.ProtocolAnthropicMessages {
					// Replacing the whole Response value works too.
					ev.Response = &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: header, Body: io.NopCloser(strings.NewReader(tc.body))}
					return
				}
				ev.Response.StatusCode = http.StatusOK
				ev.Response.Header = header
				ev.Response.Body = io.NopCloser(strings.NewReader(tc.body))
			}, hook.ModelHookOption{ProviderID: "prov-a"})
			otherProviderCalled := false
			registry.OnSessionHTTPRequest(func(ev *hook.SessionHTTPRequest) {
				otherProviderCalled = true
				ev.Request.Header.Set("X-Wrong", "1")
			}, hook.ModelHookOption{ProviderID: "prov-b"})

			wireCfg := wire.Config{
				ProviderID: "prov-a", BaseURL: server.URL, Hooks: registry,
				Auth: secret.New("sk-canary123456789"),
			}
			var adapter provider.Provider
			var err error
			switch tc.protocol {
			case provider.ProtocolOpenAIChat:
				adapter, err = openaichat.New(openaichat.Config{Wire: wireCfg})
			case provider.ProtocolOpenAIResponses:
				adapter, err = openairesponses.New(openairesponses.Config{Wire: wireCfg})
			default:
				adapter, err = anthropicmessages.New(anthropicmessages.Config{Wire: wireCfg})
			}
			if err != nil {
				t.Fatalf("adapter New: %v", err)
			}

			ctx := provider.WithHTTPHookScope(context.Background(), provider.HTTPHookScope{
				SessionID: "ses_1", Agent: "build", ProviderID: "prov-a", ModelID: "m1", Kind: string(hook.RequestKindGenerate),
			})
			stream, err := adapter.Stream(ctx, provider.Request{Model: "m1", Messages: []provider.Message{{Role: provider.RoleUser, Text: "hi"}}})
			if err != nil {
				t.Fatalf("Stream: %v", err)
			}
			if got := readStreamText(t, stream); got != tc.content {
				t.Fatalf("parsed text = %q, want %q", got, tc.content)
			}

			mu.Lock()
			defer mu.Unlock()
			if gotPath != tc.path || gotQuery != "1" || gotHeader != "yes" {
				t.Errorf("server saw path=%q query=%q header=%q", gotPath, gotQuery, gotHeader)
			}
			if gotBody["hook_marker"] != "req-hook" {
				t.Errorf("server body hook_marker = %v, want req-hook", gotBody["hook_marker"])
			}
			if otherProviderCalled {
				t.Error("prov-b scoped hook ran for prov-a")
			}
			if !sawOriginalStatus {
				t.Error("response hook did not observe original 503 status")
			}
			wantEvent := string(hook.RequestKindGenerate) + ":prov-a:ses_1:build"
			if len(reqEvents) != 1 || reqEvents[0] != wantEvent || len(resEvents) != 1 || resEvents[0] != string(hook.RequestKindGenerate) {
				t.Errorf("hook events req=%v res=%v", reqEvents, resEvents)
			}
		})
	}
}

// TestHTTPHooksPropagateErrorsAndRedactSecrets proves http.response still sees
// non-2xx responses left alone, errors reach the caller classified and
// redacted, transport failures skip http.response, and discovery GETs or
// unscoped requests never run session HTTP hooks.
func TestHTTPHooksPropagateErrorsAndRedactSecrets(t *testing.T) {
	t.Parallel()

	const token = "sk-canary987654321"
	var hookStatuses []int
	registry := hook.NewRegistry()
	registry.OnSessionHTTPRequest(func(ev *hook.SessionHTTPRequest) {
		if ev.Request.Header.Get("Authorization") != "Bearer "+token {
			t.Errorf("http.request Authorization header missing")
		}
	})
	registry.OnSessionHTTPResponse(func(ev *hook.SessionHTTPResponse) {
		hookStatuses = append(hookStatuses, ev.Response.StatusCode)
	})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = fmt.Fprintf(w, `{"error":{"message":"outage for %s"}}`, token)
	}))
	client, err := wire.New(wire.Config{ProviderID: "p", BaseURL: server.URL, Hooks: registry, Auth: secret.New(token)})
	if err != nil {
		t.Fatalf("wire.New: %v", err)
	}
	ctx := provider.WithHTTPHookScope(context.Background(), provider.HTTPHookScope{
		SessionID: "ses_err", ProviderID: "p", ModelID: "m", Kind: string(hook.RequestKindPrimary),
	})
	_, err = client.PostWithBase(ctx, "", "/chat/completions", map[string]any{}, nil)
	var providerErr *provider.Error
	if !errors.As(err, &providerErr) || providerErr.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("error = %v, want 503 provider.Error", err)
	}
	if strings.Contains(providerErr.Message, token) {
		t.Errorf("provider error leaked secret: %q", providerErr.Message)
	}
	if len(hookStatuses) != 1 || hookStatuses[0] != http.StatusServiceUnavailable {
		t.Errorf("response hook statuses = %v, want [503]", hookStatuses)
	}

	// Discovery GET carries no hook scope: hooks do not run even though a
	// registry is attached and hooks exist.
	_, err = client.Get(ctx, "/models")
	if err == nil {
		t.Fatal("Get succeeded against failing server, want error")
	}
	if len(hookStatuses) != 1 {
		t.Errorf("discovery GET triggered http.response hooks: %v", hookStatuses)
	}

	// A context without HTTPHookScope skips hooks even on PostWithBase.
	_, err = client.PostWithBase(context.Background(), "", "/chat/completions", map[string]any{}, nil)
	if err == nil {
		t.Fatal("unscoped PostWithBase succeeded, want error")
	}
	if len(hookStatuses) != 1 {
		t.Errorf("unscoped PostWithBase triggered http.response hooks: %v", hookStatuses)
	}

	// Transport failure after server close: request hook ran (error is
	// sanitized), response hook does not fire without a response.
	server.Close()
	_, err = client.PostWithBase(ctx, "", "/chat/completions", map[string]any{}, nil)
	if !errors.As(err, &providerErr) || providerErr.Code != provider.CodeUnavailable {
		t.Fatalf("closed server error = %v, want provider_unavailable", err)
	}
	if len(hookStatuses) != 1 {
		t.Errorf("transport failure fired http.response hooks: %v", hookStatuses)
	}
}
