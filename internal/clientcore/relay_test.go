package clientcore_test

import (
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// memorySecrets is the test stand-in for the platform secret store.
type memorySecrets struct {
	values map[string]string
}

func newMemorySecrets() *memorySecrets {
	return &memorySecrets{values: map[string]string{}}
}

func (s *memorySecrets) Get(serverID string) (string, bool) {
	value, ok := s.values[serverID]
	return value, ok
}

func (s *memorySecrets) Put(serverID, token string) error {
	s.values[serverID] = token
	return nil
}

func (s *memorySecrets) Delete(serverID string) error {
	delete(s.values, serverID)
	return nil
}

const testServerID = "sha256:abababababababababababababababababababababababababababababababab"

// TestRelayTicketLivesInItsOwnSecretSlot keeps the device token and the
// relay ticket separate under one server ID.
func TestRelayTicketLivesInItsOwnSecretSlot(t *testing.T) {
	t.Parallel()

	store := newMemorySecrets()
	if err := clientcore.StoreRelayTicket(store, testServerID, "relay-ticket-1"); err != nil {
		t.Fatalf("StoreRelayTicket: %v", err)
	}
	if err := store.Put(testServerID, "device-token-1"); err != nil {
		t.Fatalf("Put: %v", err)
	}

	ticket, ok := clientcore.RelayTicketFor(store, testServerID)
	if !ok || ticket != "relay-ticket-1" {
		t.Fatalf("RelayTicketFor = %q, %v", ticket, ok)
	}
	if token, ok := store.Get(testServerID); !ok || token != "device-token-1" {
		t.Errorf("device token slot = %q, %v; the slots must not collide", token, ok)
	}

	// The derived source reads the relay slot only.
	source := clientcore.RelayTicketSourceFor(store, testServerID)
	value, err := source.Token(t.Context())
	if err != nil || value != "relay-ticket-1" {
		t.Errorf("source token = %q, %v", value, err)
	}

	if err := clientcore.DeleteRelayTicket(store, testServerID); err != nil {
		t.Fatalf("DeleteRelayTicket: %v", err)
	}
	if _, ok := clientcore.RelayTicketFor(store, testServerID); ok {
		t.Error("the relay ticket survived deletion")
	}
	if _, err := source.Token(t.Context()); err == nil {
		t.Error("a missing ticket must fail the source, not return empty")
	} else if !strings.Contains(err.Error(), "no relay ticket") {
		t.Errorf("missing-ticket error = %v, want the pair-again hint", err)
	}
}

// TestRelayConnectionBaseConvertsTheScheme keeps request URLs well-formed
// for both relay schemes and refuses anything else.
func TestRelayConnectionBaseConvertsTheScheme(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"wss://relay.example.com":      "https://relay.example.com",
		"wss://relay.example.com:8443": "https://relay.example.com:8443",
		"ws://127.0.0.1:8080":          "https://127.0.0.1:8080",
	}
	for relayURL, want := range cases {
		base, err := clientcore.RelayConnectionBase(relayURL)
		if err != nil {
			t.Errorf("RelayConnectionBase(%q): %v", relayURL, err)
			continue
		}
		if base != want {
			t.Errorf("RelayConnectionBase(%q) = %q, want %q", relayURL, base, want)
		}
	}
	for _, relayURL := range []string{"https://relay.example.com", "wss://", "not a url"} {
		if _, err := clientcore.RelayConnectionBase(relayURL); err == nil {
			t.Errorf("RelayConnectionBase(%q) accepted a non-relay URL", relayURL)
		}
	}
}
