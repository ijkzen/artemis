package relay

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strings"
)

// ID prefixes. The relay ID names one enrolled server on this relay and is
// not a secret; the grant ID names one ticket grant. Relay IDs are minted by
// the server's relay init as 128 random bits in base64url; grant IDs are
// minted by the server.
const (
	PrefixRelay = "rly_"
	PrefixGrant = "grt_"
)

// MaxGrantsPerServer is the documented default cap on the grants one server
// may hold at the relay. The relay's configuration may change it; a server
// that cannot read that configuration registers against this documented
// default and refuses — loudly, never by truncation — to present a longer
// list.
const MaxGrantsPerServer = 256

// ValidRelayID reports whether id is a relay ID: the rly_ prefix followed by
// 22 base64url characters, the encoding of 128 random bits.
func ValidRelayID(id string) bool {
	return validPrefixed(id, PrefixRelay, 22, 22)
}

// ValidGrantID reports whether id is a grant ID: the grt_ prefix followed by
// 8 to 64 base64url characters. The relay only routes on the shape.
func ValidGrantID(id string) bool {
	return validPrefixed(id, PrefixGrant, 8, 64)
}

func validPrefixed(id, prefix string, min, max int) bool {
	if !strings.HasPrefix(id, prefix) {
		return false
	}
	body := id[len(prefix):]
	if len(body) < min || len(body) > max {
		return false
	}
	for i := 0; i < len(body); i++ {
		c := body[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// Purpose is the kind of grant behind a relay ticket.
type Purpose string

// Grant purposes. A pair grant authorizes the pairing claim: five minutes
// and eight streams, memory-only on the server, revoked on claim or expiry.
// A device grant authorizes streams for one paired device: long-lived until
// the device is revoked, persisted in the server database.
const (
	PurposePair   Purpose = "pair"
	PurposeDevice Purpose = "device"
)

// Valid reports a known purpose.
func (p Purpose) Valid() bool {
	return p == PurposePair || p == PurposeDevice
}

// Hash is a SHA-256 of a relay ticket or a server token. The relay stores
// hashes only and never receives a ticket or token value in the clear from
// the config; the value is presented once on the wire and hashed there.
type Hash [32]byte

// MarshalJSON renders the hash as base64url without padding.
func (h Hash) MarshalJSON() ([]byte, error) {
	return []byte(`"` + EncodeHash(h) + `"`), nil
}

// UnmarshalJSON parses a base64url hash.
func (h *Hash) UnmarshalJSON(data []byte) error {
	if len(data) < 2 || data[0] != '"' || data[len(data)-1] != '"' {
		return fmt.Errorf("relay: ticket hash must be a base64url string")
	}
	decoded, err := decodeHashString(string(data[1 : len(data)-1]))
	if err != nil {
		return fmt.Errorf("relay: ticket hash: %w", err)
	}
	*h = decoded
	return nil
}

// TicketHash returns the hash a presented ticket is compared by.
func TicketHash(ticket string) Hash {
	return Hash(sha256.Sum256([]byte(ticket)))
}

// EncodeHash renders a hash for the wire: base64url without padding.
func EncodeHash(h Hash) string {
	return base64.RawURLEncoding.EncodeToString(h[:])
}

// HashOfTicket returns the wire encoding of a presented ticket's hash.
func HashOfTicket(ticket string) string {
	return EncodeHash(TicketHash(ticket))
}

// DecodeHash parses a wire hash.
func DecodeHash(encoded string) (Hash, error) {
	return decodeHashString(encoded)
}

func decodeHashString(encoded string) (Hash, error) {
	var h Hash
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return h, err
	}
	if len(raw) != len(h) {
		return h, base64.CorruptInputError(len(encoded))
	}
	copy(h[:], raw)
	return h, nil
}
