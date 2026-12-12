package credential

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"

	"github.com/ijkzen/artemis/internal/secret"
	"github.com/ijkzen/artemis/internal/state"
)

// BackendSQLite is the store's backend: the state database's credentials
// table. Values are plaintext by decision (ADR-0013).
const BackendSQLite = "sqlite"

// MaxValueBytes bounds one credential value so a corrupt write stays small.
const MaxValueBytes = 2048

// Errors the store returns. None of them carries a credential.
var (
	// ErrUnavailable reports a credential store that cannot be used: the
	// store was built without a state database, or the receiver is nil.
	ErrUnavailable = errors.New("credential: secret store unavailable")
	// ErrNotFound reports a credential that is not stored.
	ErrNotFound = errors.New("credential: credential not found")
	// ErrInvalidKey reports a scope or ID outside the accepted shape.
	ErrInvalidKey = errors.New("credential: invalid credential key")
	// ErrInvalidValue reports an empty or oversized credential value.
	ErrInvalidValue = errors.New("credential: invalid credential value")
)

// Scope is the credential namespace: a provider credential or an MCP server
// credential. Project configuration can never write either.
type Scope string

// Credential scopes.
const (
	ScopeProviders Scope = "providers"
	ScopeMCP       Scope = "mcp"
)

var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Key identifies one credential in the store. Construct it with NewKey; the
// zero value is invalid.
type Key struct {
	scope Scope
	id    string
}

// NewKey validates and builds a key. scope is "providers" or "mcp"; id is a
// provider or MCP server identifier.
func NewKey(scope, id string) (Key, error) {
	if scope != string(ScopeProviders) && scope != string(ScopeMCP) {
		return Key{}, fmt.Errorf("%w: unknown scope %q", ErrInvalidKey, scope)
	}
	if !idPattern.MatchString(id) {
		return Key{}, fmt.Errorf("%w: malformed ID", ErrInvalidKey)
	}
	return Key{scope: Scope(scope), id: id}, nil
}

// Scope returns the key's namespace.
func (k Key) Scope() Scope { return k.scope }

// ID returns the provider or MCP server identifier.
func (k Key) ID() string { return k.id }

// Name returns the key's store name, such as "providers/openai".
func (k Key) Name() string {
	if k.IsZero() {
		return ""
	}
	return string(k.scope) + "/" + k.id
}

// IsZero reports whether the key was never constructed.
func (k Key) IsZero() bool { return k.scope == "" || k.id == "" }

func (k Key) validate() error {
	if k.IsZero() || !idPattern.MatchString(k.id) {
		return ErrInvalidKey
	}
	if k.scope != ScopeProviders && k.scope != ScopeMCP {
		return ErrInvalidKey
	}
	return nil
}

// Options configures a store.
type Options struct {
	// State is the state database that holds the credentials table. It is
	// required: the store has no other backend.
	State *state.Store
	// Logger receives lifecycle messages. Nil means slog.Default. The package
	// never logs a value.
	Logger *slog.Logger
}

// Store is the credential store over the state database's credentials table.
// It is safe for concurrent use.
type Store struct {
	state *state.Store
	name  string
}

// New opens the store. The store has no fallback: a missing state database
// leaves the credential endpoints reporting the store as unavailable.
func New(opts Options) (*Store, error) {
	if opts.State == nil {
		return nil, fmt.Errorf("%w: no state database", ErrUnavailable)
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.Debug("credential store ready", "backend", BackendSQLite)
	return &Store{state: opts.State, name: BackendSQLite}, nil
}

// Backend returns the backend name, "sqlite".
func (s *Store) Backend() string {
	if s == nil {
		return ""
	}
	return s.name
}

// Get returns a stored credential.
func (s *Store) Get(ctx context.Context, key Key) (secret.Secret, error) {
	if s == nil || s.state == nil {
		return secret.Secret{}, ErrUnavailable
	}
	if err := key.validate(); err != nil {
		return secret.Secret{}, err
	}
	value, found, err := s.state.GetCredential(ctx, string(key.scope), key.id)
	if err != nil {
		return secret.Secret{}, err
	}
	if !found {
		return secret.Secret{}, ErrNotFound
	}
	return secret.New(value), nil
}

// Set stores or replaces a credential. A failed write leaves the previous
// value in place.
func (s *Store) Set(ctx context.Context, key Key, value secret.Secret) error {
	if s == nil || s.state == nil {
		return ErrUnavailable
	}
	if err := key.validate(); err != nil {
		return err
	}
	if value.IsZero() {
		return fmt.Errorf("%w: empty value", ErrInvalidValue)
	}
	if len(value.Value()) > MaxValueBytes {
		return fmt.Errorf("%w: value exceeds %d bytes", ErrInvalidValue, MaxValueBytes)
	}
	return s.state.PutCredential(ctx, string(key.scope), key.id, value.Value())
}

// Delete removes a credential.
func (s *Store) Delete(ctx context.Context, key Key) error {
	if s == nil || s.state == nil {
		return ErrUnavailable
	}
	if err := key.validate(); err != nil {
		return err
	}
	deleted, err := s.state.DeleteCredential(ctx, string(key.scope), key.id)
	if err != nil {
		return err
	}
	if !deleted {
		return ErrNotFound
	}
	return nil
}

// Known returns the provider or MCP IDs the state database holds for one
// scope, sorted. An error is reported rather than swallowed: the orphan purge
// must not treat a failed listing as "nothing stored".
func (s *Store) Known(ctx context.Context, scope Scope) ([]string, error) {
	if s == nil || s.state == nil {
		return nil, ErrUnavailable
	}
	if scope != ScopeProviders && scope != ScopeMCP {
		return nil, fmt.Errorf("%w: unknown scope %q", ErrInvalidKey, scope)
	}
	return s.state.ListCredentialIDs(ctx, string(scope))
}
