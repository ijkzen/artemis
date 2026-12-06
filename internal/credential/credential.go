package credential

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/ijkzen/artemis/internal/secret"
	"github.com/ijkzen/artemis/internal/state"
)

// Service is the keychain service name every Artemis item is stored under.
const Service = "artemis"

// PassphraseEnv names the environment variable that may carry the age file
// passphrase. The passphrase is never accepted as a command-line argument.
const PassphraseEnv = "ARTEMIS_SECRETS_PASSPHRASE"

// MaxValueBytes bounds one credential value. It fits the Windows Credential
// Manager blob limit and keeps a corrupt write small.
const MaxValueBytes = 2048

// Mode selects the credential store backend.
type Mode string

// Store modes. The zero value is auto: the keychain, else the age file when a
// passphrase source is configured.
const (
	ModeAuto     Mode = ""
	ModeKeychain Mode = "keychain"
	ModeFile     Mode = "file"
)

// Backend names reported by Store.Backend.
const (
	BackendKeychain = "keychain"
	BackendFile     = "file"
)

// Errors the store and its backends return. None of them carries a credential
// or a passphrase.
var (
	// ErrUnavailable reports a credential store that cannot be used: no
	// keychain and no passphrase, a passphrase file that is not 0600, a
	// corrupt encrypted file, or a failed keychain command.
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
	// Path is the age-encrypted file a file-backed store reads and writes.
	// It is ignored by the keychain backend.
	Path string
	// Mode selects the backend. The zero value is ModeAuto.
	Mode Mode
	// Keychain replaces the platform keychain. Tests use it; production leaves
	// it nil.
	Keychain Keychain
	// PassphraseEnv is the passphrase environment variable. Empty uses
	// PassphraseEnv.
	PassphraseEnv string
	// PassphraseFile is a 0600 file holding the passphrase. The environment
	// variable wins when both are configured.
	PassphraseFile string
	// ScryptWorkFactor overrides age's scrypt work factor. Zero uses age's
	// default; tests lower it.
	ScryptWorkFactor int
	// Logger receives lifecycle messages. Nil means slog.Default. The package
	// never logs a value or a passphrase.
	Logger *slog.Logger
}

// Store is a credential store. It is safe for concurrent use.
type Store struct {
	backend Backend
	name    string

	mu    sync.Mutex
	known map[Scope]map[string]bool
}

// Backend is the storage behind a Store.
type Backend interface {
	Get(ctx context.Context, name string) (secret.Secret, error)
	Set(ctx context.Context, name string, value secret.Secret) error
	Delete(ctx context.Context, name string) error
}

// enumerator is implemented by backends that can list their stored keys: the
// encrypted file, and the platform keychains whose tooling can enumerate.
type enumerator interface {
	Names(ctx context.Context) ([]string, error)
}

// New opens a store. ModeAuto uses the keychain when it is available and falls
// back to the age file only when a passphrase source is configured. A store
// that cannot work returns ErrUnavailable; it never degrades to plaintext.
func New(ctx context.Context, opts Options) (*Store, error) {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	keychain := opts.Keychain
	if keychain == nil {
		keychain = platformKeychain()
	}

	var store *Store
	var err error
	switch opts.Mode {
	case ModeKeychain:
		if err := keychain.Available(ctx); err != nil {
			return nil, err
		}
		store = ready(&keychainBackend{keychain: keychain}, BackendKeychain, logger)
	case ModeFile:
		store, err = fileStore(opts, logger)
		if err != nil {
			return nil, err
		}
	case ModeAuto:
		keychainErr := keychain.Available(ctx)
		if keychainErr == nil {
			store = ready(&keychainBackend{keychain: keychain}, BackendKeychain, logger)
			break
		}
		store, err = fileStore(opts, logger)
		if err != nil {
			return nil, fmt.Errorf("%w: keychain: %v; file: %v", ErrUnavailable, keychainErr, err)
		}
	default:
		return nil, fmt.Errorf("%w: unknown store mode %q", ErrUnavailable, opts.Mode)
	}
	primeKnown(ctx, store, logger)
	return store, nil
}

// ready builds a store and records the selected backend. The log line names
// only the backend; it never includes a path, a value, or a passphrase.
func ready(backend Backend, name string, logger *slog.Logger) *Store {
	if logger != nil {
		logger.Debug("credential store ready", "backend", name)
	}
	return &Store{backend: backend, name: name, known: map[Scope]map[string]bool{}}
}

// primeKnown fills the in-memory known index from a backend that can
// enumerate, so a restarted server sees stored credentials before any first
// use. A backend that cannot enumerate leaves the index to fill on use.
func primeKnown(ctx context.Context, store *Store, logger *slog.Logger) {
	lister, ok := store.backend.(enumerator)
	if !ok {
		return
	}
	names, err := lister.Names(ctx)
	if err != nil {
		logger.Debug("credential: store enumeration failed; known credentials fill on use", "error", err)
		return
	}
	for _, name := range names {
		scopeName, id, found := strings.Cut(name, "/")
		if !found {
			continue
		}
		key, err := NewKey(scopeName, id)
		if err != nil {
			continue
		}
		store.mark(key.scope, key.id)
	}
}

func fileStore(opts Options, logger *slog.Logger) (*Store, error) {
	if opts.Path == "" {
		return nil, fmt.Errorf("%w: no credential file path", ErrUnavailable)
	}
	path, err := filepath.Abs(opts.Path)
	if err != nil {
		return nil, fmt.Errorf("%w: resolve credential file path: %v", ErrUnavailable, err)
	}
	passphrase, err := resolvePassphrase(opts.PassphraseEnv, opts.PassphraseFile)
	if err != nil {
		return nil, err
	}
	if _, err := state.EnsureDir(filepath.Dir(path)); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return ready(&fileBackend{
		path:       path,
		passphrase: passphrase,
		workFactor: opts.ScryptWorkFactor,
	}, BackendFile, logger), nil
}

// resolvePassphrase reads the passphrase from the environment or a 0600 file.
// It never logs or returns the passphrase in an error.
func resolvePassphrase(envName, file string) (string, error) {
	if envName == "" {
		envName = PassphraseEnv
	}
	if value := os.Getenv(envName); value != "" {
		return value, nil
	}
	if file == "" {
		return "", fmt.Errorf("%w: no passphrase; set %s or configure a passphrase file",
			ErrUnavailable, envName)
	}
	info, err := os.Stat(file)
	if err != nil {
		return "", fmt.Errorf("%w: passphrase file: %v", ErrUnavailable, err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("%w: passphrase file %s is a directory", ErrUnavailable, file)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%w: passphrase file %s must be mode 0600", ErrUnavailable, file)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("%w: read passphrase file: %v", ErrUnavailable, err)
	}
	value := strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")
	if value == "" {
		return "", fmt.Errorf("%w: passphrase file %s is empty", ErrUnavailable, file)
	}
	return value, nil
}

// Backend returns the backend name, "keychain" or "file".
func (s *Store) Backend() string {
	if s == nil {
		return ""
	}
	return s.name
}

// Get returns a stored credential.
func (s *Store) Get(ctx context.Context, key Key) (secret.Secret, error) {
	if s == nil {
		return secret.Secret{}, ErrUnavailable
	}
	if err := key.validate(); err != nil {
		return secret.Secret{}, err
	}
	value, err := s.backend.Get(ctx, key.Name())
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			s.unmark(key.scope, key.id)
		}
		return secret.Secret{}, err
	}
	if !value.IsZero() {
		s.mark(key.scope, key.id)
	}
	return value, nil
}

// Set stores or replaces a credential. A failed write leaves the previous
// value in place.
func (s *Store) Set(ctx context.Context, key Key, value secret.Secret) error {
	if s == nil {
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
	if err := s.backend.Set(ctx, key.Name(), value); err != nil {
		return err
	}
	s.mark(key.scope, key.id)
	return nil
}

// Delete removes a credential.
func (s *Store) Delete(ctx context.Context, key Key) error {
	if s == nil {
		return ErrUnavailable
	}
	if err := key.validate(); err != nil {
		return err
	}
	if err := s.backend.Delete(ctx, key.Name()); err != nil {
		return err
	}
	s.unmark(key.scope, key.id)
	return nil
}

// Known returns the provider or MCP IDs this process has stored, read, or
// written, plus the keys a backend enumerated when it opened. It is an
// in-memory index for availability checks; a backend whose platform cannot
// enumerate, such as a keychain without enumeration support, fills its index
// on use. The result is sorted.
func (s *Store) Known(scope Scope) []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]string, 0, len(s.known[scope]))
	for id := range s.known[scope] {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func (s *Store) mark(scope Scope, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.known == nil {
		s.known = map[Scope]map[string]bool{}
	}
	if s.known[scope] == nil {
		s.known[scope] = map[string]bool{}
	}
	s.known[scope][id] = true
}

func (s *Store) unmark(scope Scope, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.known[scope], id)
}
