package daemon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/credential"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// TestCredentialWritesPublishChangedEventWithoutSecretValue proves the
// credential store/delete endpoints publish credentials.changed so other
// clients' Providers pages drop stale "configured" badges immediately, and
// that the broadcast payload never carries the secret itself.
func TestCredentialWritesPublishChangedEventWithoutSecretValue(t *testing.T) {
	t.Parallel()

	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	credStore, err := credential.New(credential.Options{State: store})
	if err != nil {
		t.Fatalf("credential.New: %v", err)
	}

	type published struct {
		eventType string
		json      string
	}
	var mu sync.Mutex
	var events []published
	publish := func(eventType, _, _ string, data protocol.EventData) {
		raw, err := json.Marshal(data)
		if err != nil {
			return
		}
		mu.Lock()
		events = append(events, published{eventType: eventType, json: string(raw)})
		mu.Unlock()
	}

	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	handler := daemon.NewHandler(store, protocol.Meta{}, logger, agent.New(store, agent.Options{}), nil, false,
		daemon.WithCredentials(credStore), daemon.WithPublisher(publish))
	generated, err := protocol.NewServer(handler)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(generated)
	defer ts.Close()

	base := ts.URL + "/api/v1/credentials/providers/openai"
	if status, _, body := credentialRequest(t, http.MethodPut, base, `{"value":"`+credentialCanary+`"}`); status != http.StatusNoContent {
		t.Fatalf("PUT status = %d (%s)", status, body)
	}
	if status, _, body := credentialRequest(t, http.MethodDelete, base, ""); status != http.StatusNoContent {
		t.Fatalf("DELETE status = %d (%s)", status, body)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 {
		t.Fatalf("published %d events, want 2 (put + delete): %+v", len(events), events)
	}
	for i, ev := range events {
		if ev.eventType != protocol.EventCredentialsChanged {
			t.Errorf("event %d type = %q, want credentials.changed", i, ev.eventType)
		}
		if strings.Contains(ev.json, credentialCanary) {
			t.Errorf("event %d leaked the credential value: %s", i, ev.json)
		}
		if !strings.Contains(ev.json, `"openai"`) || !strings.Contains(ev.json, `"providers"`) {
			t.Errorf("event %d missing scope/id: %s", i, ev.json)
		}
	}
}
