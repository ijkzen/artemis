package clientcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// ErrRegistryEntryInvalid reports an entry the registry refuses to store.
var ErrRegistryEntryInvalid = errors.New("clientcore: registry entry is invalid")

// RegistryVersion is the on-disk document version this build writes and
// reads. Anything else fails closed: a newer client's registry is never
// silently dropped.
const RegistryVersion = 1

// ServerEntry is one paired server in the registry. The ID is the server's
// stable identity — the canonical SHA-256 certificate fingerprint the
// pairing payload carried — so the entry keeps its key when the endpoint
// changes. Changing the identity means removing the server and pairing
// again.
type ServerEntry struct {
	ID string `json:"id"`
	// Name is the user-visible label.
	Name string `json:"name"`
	// Endpoint is the HTTPS base URL the link kind connects to.
	Endpoint string `json:"endpoint"`
	// Pin is the canonical fingerprint of the server's TLS certificate.
	Pin string `json:"pin"`
	// DeviceID and DeviceName are the paired device identity.
	DeviceID   protocol.ID `json:"deviceID"`
	DeviceName string      `json:"deviceName"`
	// Link is the typed connection path, fixed at pairing: managed, direct,
	// or relay.
	Link protocol.ServerLinkKind `json:"link"`
	// RelayID names the server at the relay when the link kind is relay.
	RelayID string `json:"relayID,omitempty"`
	// LastWorkspace and LastSession record where the user was, so the app
	// reopens on them. They are navigation, never conversation.
	LastWorkspace protocol.ID `json:"lastWorkspace,omitempty"`
	LastSession   protocol.ID `json:"lastSession,omitempty"`
}

// registryFile is the versioned on-disk document.
type registryFile struct {
	Version int           `json:"version"`
	Servers []ServerEntry `json:"servers"`
}

// Registry is the durable list of servers a client can attach to. It stores
// server identity, links, and device identities — never tokens, never
// conversation state. Tokens live in the injected secret store.
type Registry struct {
	path string

	mu   sync.Mutex
	file registryFile
}

// OpenRegistry loads the registry at path, or starts an empty one when no
// file exists. A file this build does not understand is an error, not an
// empty registry.
func OpenRegistry(path string) (*Registry, error) {
	registry := &Registry{path: path, file: registryFile{Version: RegistryVersion}}
	// The parent directory belongs to this file: a first run on a platform
	// where nothing else created the config layout (a fresh phone install)
	// must still be able to store a server.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("clientcore: create the registry directory: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return registry, nil
		}
		return nil, fmt.Errorf("clientcore: read registry: %w", err)
	}
	var file registryFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("clientcore: parse registry %s: %w", path, err)
	}
	if file.Version != RegistryVersion {
		return nil, fmt.Errorf("clientcore: registry %s has version %d, this build reads %d",
			path, file.Version, RegistryVersion)
	}
	registry.file = file
	if registry.file.Servers == nil {
		registry.file.Servers = []ServerEntry{}
	}
	return registry, nil
}

// Servers copies the entries in insertion order.
func (r *Registry) Servers() []ServerEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]ServerEntry(nil), r.file.Servers...)
}

// Get copies one entry by its stable server ID.
func (r *Registry) Get(id string) (ServerEntry, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, server := range r.file.Servers {
		if server.ID == id {
			return server, true
		}
	}
	return ServerEntry{}, false
}

// Put inserts or replaces one entry by its stable server ID and writes the
// file atomically. It never leaves a half-written file: the previous
// registry survives a failed write.
func (r *Registry) Put(entry ServerEntry) error {
	if err := validateEntry(entry); err != nil {
		return err
	}

	r.mu.Lock()
	replaced := false
	for i, server := range r.file.Servers {
		if server.ID == entry.ID {
			r.file.Servers[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		r.file.Servers = append(r.file.Servers, entry)
	}
	err := r.writeLocked()
	r.mu.Unlock()
	return err
}

// Remove drops one entry by its stable server ID and writes the file
// atomically.
func (r *Registry) Remove(id string) error {
	r.mu.Lock()
	kept := r.file.Servers[:0]
	for _, server := range r.file.Servers {
		if server.ID != id {
			kept = append(kept, server)
		}
	}
	r.file.Servers = kept
	err := r.writeLocked()
	r.mu.Unlock()
	return err
}

// validateEntry refuses entries that could not have come from a pairing: no
// identity, a non-canonical pin, an unknown link kind, or a link whose
// endpoint and relay ID disagree with its kind. A direct link points at the
// server's own https listener; a relay link points at the relay's public
// ws:// or wss:// URL and names the server at it.
func validateEntry(entry ServerEntry) error {
	if entry.ID == "" || !protocol.ValidFingerprint(entry.ID) {
		return fmt.Errorf("%w: the server ID must be a canonical certificate fingerprint", ErrRegistryEntryInvalid)
	}
	if entry.Pin != "" && !protocol.ValidFingerprint(entry.Pin) {
		return fmt.Errorf("%w: the pin must be a canonical certificate fingerprint", ErrRegistryEntryInvalid)
	}
	switch entry.Link {
	case protocol.ServerLinkKindManaged, "":
		if entry.RelayID != "" {
			return fmt.Errorf("%w: a managed entry names no relay", ErrRegistryEntryInvalid)
		}
	case protocol.ServerLinkKindDirect:
		if entry.RelayID != "" {
			return fmt.Errorf("%w: a direct entry names no relay", ErrRegistryEntryInvalid)
		}
		if entry.Endpoint != "" {
			parsed, err := url.Parse(entry.Endpoint)
			if err != nil || parsed.Hostname() == "" || parsed.Scheme != "https" {
				return fmt.Errorf("%w: a direct entry's endpoint must be an https base URL", ErrRegistryEntryInvalid)
			}
		}
	case protocol.ServerLinkKindRelay:
		if !relayproto.ValidRelayID(entry.RelayID) {
			return fmt.Errorf("%w: a relay entry names its server at the relay", ErrRegistryEntryInvalid)
		}
		parsed, err := url.Parse(entry.Endpoint)
		if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "ws" && parsed.Scheme != "wss") {
			return fmt.Errorf("%w: a relay entry's endpoint must be a ws:// or wss:// relay URL", ErrRegistryEntryInvalid)
		}
	default:
		return fmt.Errorf("%w: the link kind must be managed, direct, or relay", ErrRegistryEntryInvalid)
	}
	if entry.Endpoint == "" && entry.Link != protocol.ServerLinkKindRelay {
		return fmt.Errorf("%w: the endpoint is required", ErrRegistryEntryInvalid)
	}
	return nil
}

// writeLocked serializes the registry and replaces the file atomically:
// write a sibling temp file, fsync it, and rename it over the target. A
// failure anywhere before the rename leaves the previous file untouched.
func (r *Registry) writeLocked() error {
	document := registryFile{Version: RegistryVersion, Servers: r.file.Servers}
	data, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return fmt.Errorf("clientcore: encode registry: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(r.path)
	tmp, err := os.CreateTemp(dir, ".registry-*.tmp")
	if err != nil {
		return fmt.Errorf("clientcore: stage registry: %w", err)
	}
	staged := tmp.Name()
	defer func() { _ = os.Remove(staged) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("clientcore: write registry: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("clientcore: restrict registry: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("clientcore: sync registry: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("clientcore: close registry: %w", err)
	}
	if err := os.Rename(staged, r.path); err != nil {
		return fmt.Errorf("clientcore: replace registry: %w", err)
	}
	return nil
}

// TokenStore is the injected secret store for device tokens. Tokens live
// only here; the registry never carries them, and a missing secret means the
// server must be paired again.
type TokenStore interface {
	Get(serverID string) (string, bool)
	Put(serverID, token string) error
	Delete(serverID string) error
}

// TokenSourceFor adapts a TokenStore to the connection's token source for one
// server. A missing or empty secret fails the request rather than issuing a
// header-less call.
func TokenSourceFor(store TokenStore, serverID string) clientkit.TokenSource {
	return clientkit.TokenSourceFunc(func(context.Context) (string, error) {
		token, ok := store.Get(serverID)
		if !ok || token == "" {
			return "", fmt.Errorf("clientcore: no device token for %s; pair the server again", serverID)
		}
		return token, nil
	})
}
