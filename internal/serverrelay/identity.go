package serverrelay

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// IdentityFileName is the state-directory file that holds the relay identity
// relay init mints. The relay ID must stay stable so the enrollment entry in
// artemis-relay.jsonc and the server's relay stanza agree forever.
const IdentityFileName = "relay.json"

// IdentityVersion is the on-disk document version.
const IdentityVersion = 1

// Identity is one server's relay identity: the stable relay ID and the
// 32-byte relay token it authenticates with, plus the display name the
// operator gave relay init.
type Identity struct {
	RelayID string `json:"relay_id"`
	Token   string `json:"token"`
	Name    string `json:"name,omitempty"`
}

// identityFile is the versioned on-disk document.
type identityFile struct {
	Version int      `json:"version"`
	Stanza  Identity `json:"stanza"`
}

// TokenBytes is the relay token's entropy: 32 random bytes, base64url
// without padding, the same shape as a pairing code.
const TokenBytes = 32

// LoadOrCreateIdentity returns the state directory's relay identity, minting
// one when the file does not exist. The given name replaces the stored one
// when non-empty. The file is written 0600 atomically; the token exists in
// the clear only there and in the stanzas relay init prints.
func LoadOrCreateIdentity(dir, name string) (*Identity, bool, error) {
	path := filepath.Join(dir, IdentityFileName)
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
	case errors.Is(err, os.ErrNotExist):
		identity, err := mint(name)
		if err != nil {
			return nil, false, err
		}
		if err := writeIdentity(path, identity); err != nil {
			return nil, false, err
		}
		return identity, true, nil
	default:
		return nil, false, fmt.Errorf("serverrelay: read %s: %w", path, err)
	}
	var file identityFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, false, fmt.Errorf("serverrelay: parse %s: %w", path, err)
	}
	if file.Version != IdentityVersion {
		return nil, false, fmt.Errorf("serverrelay: %s has version %d, this build writes %d",
			path, file.Version, IdentityVersion)
	}
	if err := file.Stanza.validate(); err != nil {
		return nil, false, fmt.Errorf("serverrelay: %s: %w", path, err)
	}
	updated := file.Stanza
	if name != "" && name != updated.Name {
		updated.Name = name
		if err := writeIdentity(path, &updated); err != nil {
			return nil, false, err
		}
	}
	return &updated, false, nil
}

// mint builds a fresh identity: a 128-bit relay ID and a 32-byte token.
func mint(name string) (*Identity, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("serverrelay: generate relay id: %w", err)
	}
	relayID := relayproto.PrefixRelay + base64.RawURLEncoding.EncodeToString(raw)
	token, err := NewTicket()
	if err != nil {
		return nil, err
	}
	return &Identity{RelayID: relayID, Token: token, Name: name}, nil
}

// writeIdentity replaces the identity file atomically, 0600.
func writeIdentity(path string, identity *Identity) error {
	data, err := json.MarshalIndent(identityFile{Version: IdentityVersion, Stanza: *identity}, "", "  ")
	if err != nil {
		return fmt.Errorf("serverrelay: encode identity: %w", err)
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".relay-*.tmp")
	if err != nil {
		return fmt.Errorf("serverrelay: stage identity: %w", err)
	}
	staged := tmp.Name()
	defer func() { _ = os.Remove(staged) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("serverrelay: write identity: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("serverrelay: restrict identity: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("serverrelay: sync identity: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("serverrelay: close identity: %w", err)
	}
	if err := os.Rename(staged, path); err != nil {
		return fmt.Errorf("serverrelay: replace identity: %w", err)
	}
	return nil
}

// validate refuses an identity the leg could not use.
func (i Identity) validate() error {
	if !relayproto.ValidRelayID(i.RelayID) {
		return errors.New("relay_id is not an rly_ ID")
	}
	raw, err := base64.RawURLEncoding.DecodeString(i.Token)
	if err != nil || len(raw) != TokenBytes {
		return errors.New("token is not 32 base64url bytes")
	}
	if strings.ContainsAny(i.Name, "\n\r") {
		return errors.New("name must not carry line breaks")
	}
	return nil
}

// NewTicket returns 32 random bytes in base64url without padding: the shape
// of a relay token, a pair ticket, and a device ticket.
func NewTicket() (string, error) {
	raw := make([]byte, TokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("serverrelay: generate ticket: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// TokenHashHex is the sha256: hex form of a token or ticket string, the value
// the relay config and the server's device rows store.
func TokenHashHex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return "sha256:" + hex.EncodeToString(sum[:])
}
