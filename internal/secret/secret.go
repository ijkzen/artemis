// Package secret holds a credential value that cannot be printed, logged, or
// serialized by accident.
//
// A Secret redacts itself on every formatting verb, JSON and text encoding,
// structured logging, and error wrapping. The raw value is available only
// through Value, and every call site that uses it is explicit about handling
// secret material. Credentials live in the state database's credentials table
// (ADR-0013) and never enter events, exports, logs, notifications, or child
// environments.
package secret

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
)

// Redacted is the text every formatting and serialization path produces.
const Redacted = "[REDACTED]"

// Secret is a credential value. Its zero value is an empty secret that still
// redacts.
type Secret struct {
	value string
}

// New wraps a raw credential. The value is copied; the caller should not keep
// another copy.
func New(value string) Secret {
	return Secret{value: value}
}

// Value returns the raw credential. Callers must not log, serialize, or put it
// in an environment; it exists for the credential store and a provider
// request's Authorization header.
func (s Secret) Value() string {
	return s.value
}

// IsZero reports whether the secret holds no value.
func (s Secret) IsZero() bool {
	return s.value == ""
}

// String redacts the secret.
func (s Secret) String() string {
	return Redacted
}

// GoString redacts the secret under %#v.
func (s Secret) GoString() string {
	return Redacted
}

// Format redacts the secret for every fmt verb, including %v, %s, %q, %x, and
// %+v. Implementing Formatter covers verbs that a String method would miss.
func (s Secret) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, Redacted)
}

// LogValue redacts the secret in structured logs.
func (s Secret) LogValue() slog.Value {
	return slog.StringValue(Redacted)
}

// MarshalJSON redacts the secret. A Secret is never serialized into an event,
// export, or API response with its value.
func (s Secret) MarshalJSON() ([]byte, error) {
	return json.Marshal(Redacted)
}

// MarshalText redacts the secret for text encoders such as XML and YAML.
func (s Secret) MarshalText() ([]byte, error) {
	return []byte(Redacted), nil
}
