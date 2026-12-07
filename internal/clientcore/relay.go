package clientcore

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/ijkzen/artemis/internal/clientkit"
)

// RelaySecretSuffix names one server's relay-ticket slot in the secret
// store: the device token lives under the server ID, its relay ticket under
// the ID plus this suffix.
const RelaySecretSuffix = "-relay"

// RelayTicketFor reads the stored relay ticket for one server.
func RelayTicketFor(store TokenStore, serverID string) (string, bool) {
	ticket, ok := store.Get(serverID + RelaySecretSuffix)
	if !ok || ticket == "" {
		return "", false
	}
	return ticket, true
}

// StoreRelayTicket stores one server's relay ticket after a pairing.
func StoreRelayTicket(store TokenStore, serverID, ticket string) error {
	return store.Put(serverID+RelaySecretSuffix, ticket)
}

// DeleteRelayTicket removes one server's relay ticket slot. A missing slot
// is not an error: the ticket may never have existed.
func DeleteRelayTicket(store TokenStore, serverID string) error {
	return store.Delete(serverID + RelaySecretSuffix)
}

// RelayTicketSourceFor adapts the secret store to a relay-ticket source for
// one server. A missing ticket fails the dial without a connection, the way
// a missing device token fails a request.
func RelayTicketSourceFor(store TokenStore, serverID string) clientkit.TokenSource {
	return clientkit.TokenSourceFunc(func(context.Context) (string, error) {
		ticket, ok := RelayTicketFor(store, serverID)
		if !ok {
			return "", fmt.Errorf("clientcore: no relay ticket for %s; pair the server again", serverID)
		}
		return ticket, nil
	})
}

// RelayConnectionBase converts a relay's ws:// or wss:// URL into the https
// base a connection builds request URLs on: the relay transport ignores the
// host, and a well-formed URL keeps every request path intact.
func RelayConnectionBase(relayURL string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(relayURL))
	if err != nil || parsed.Hostname() == "" ||
		(parsed.Scheme != "ws" && parsed.Scheme != "wss") {
		return "", fmt.Errorf("clientcore: %q is not a ws:// or wss:// relay URL", relayURL)
	}
	return "https://" + parsed.Host, nil
}

// ErrRelayTicketMissing reports an attach to a relay-linked server whose
// secret store holds no relay ticket. The server must be paired again.
var ErrRelayTicketMissing = errors.New("clientcore: the server's secret store holds no relay ticket")
