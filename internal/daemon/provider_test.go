package daemon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/provider/registry"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

const providerCanary = "sk-provider-endpoint-canary-0123456789"

func TestListProvidersRedactsCredentialsAndReportsAvailability(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	configHome := filepath.Join(base, "config")
	if err := os.MkdirAll(configHome, 0o755); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}
	writeConfig(t, filepath.Join(configHome, "artemis.json"), `{
		"providers": {
			"remote": {"name": "Remote", "protocol": "openai-chat", "baseURL": "https://api.example.test/v1",
				"auth": {"type": "value", "value": "`+providerCanary+`"}, "headers": {"Authorization": "`+providerCanary+`"},
				"body": {"api_key": "`+providerCanary+`"}},
			"local": {"protocol": "openai-chat", "baseURL": "http://127.0.0.1:11434/v1", "auth": {"type": "none"}},
			"broken": {"protocol": "gemini", "baseURL": "http://127.0.0.1:1/v1", "auth": {"type": "none"}},
			"missing": {"protocol": "anthropic-messages", "baseURL": "https://api.anthropic.test/v1"}
		}
	}`)
	manager := config.New(config.Options{Home: base, ConfigHome: configHome})
	t.Cleanup(manager.Close)

	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	providers := registry.New(registry.Options{
		Resolve: func(context.Context, string) (*config.Resolved, error) {
			return manager.Global(), nil
		},
		Getenv: func(string) string { return "" },
	})
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	handler := daemon.NewHandler(store, protocol.Meta{}, logger, agent.New(store, agent.Options{}), nil, false,
		daemon.WithConfig(manager), daemon.WithProviders(providers))
	generated, err := protocol.NewServer(handler)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(generated)
	t.Cleanup(ts.Close)

	status, body := configRequest(t, http.MethodGet, ts.URL+"/api/v1/providers", "")
	if status != http.StatusOK {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	if strings.Contains(string(body), providerCanary) {
		t.Fatalf("response leaks the credential: %s", body)
	}
	var list struct {
		Providers []struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			Protocol  string `json:"protocol"`
			Available bool   `json:"available"`
			Reason    string `json:"reason"`
			Auth      struct {
				Type       string   `json:"type"`
				Configured bool     `json:"configured"`
				Source     string   `json:"source"`
				Env        []string `json:"env"`
			} `json:"auth"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode providers: %v", err)
	}
	if len(list.Providers) != 4 {
		t.Fatalf("providers = %d, want 4", len(list.Providers))
	}
	byID := map[string]struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Protocol  string `json:"protocol"`
		Available bool   `json:"available"`
		Reason    string `json:"reason"`
		Auth      struct {
			Type       string   `json:"type"`
			Configured bool     `json:"configured"`
			Source     string   `json:"source"`
			Env        []string `json:"env"`
		} `json:"auth"`
	}{}
	for _, provider := range list.Providers {
		byID[provider.ID] = provider
	}
	if got := byID["remote"]; !got.Available || !got.Auth.Configured || got.Auth.Source != "value" || got.Name != "Remote" {
		t.Errorf("remote = %+v", got)
	}
	if got := byID["local"]; !got.Available || got.Auth.Configured || got.Auth.Type != "none" {
		t.Errorf("local = %+v, want explicit no-auth available", got)
	}
	if got := byID["broken"]; got.Available || got.Reason != registry.ReasonUnsupportedProtocol {
		t.Errorf("broken = %+v", got)
	}
	if got := byID["missing"]; got.Available || got.Reason != registry.ReasonAuthMissing {
		t.Errorf("missing = %+v", got)
	}
}

func writeConfig(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}
