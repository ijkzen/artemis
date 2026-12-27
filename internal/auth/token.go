package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/ijkzen/artemis/internal/apierr"
)

// LocalTokenFile is the file name of the local token inside the state
// directory.
const LocalTokenFile = "local-token"

// TokenBytes is the entropy of the local token.
const TokenBytes = 32

// localTokenFileMode matches state.FileMode (0600) without importing the
// SQLite state package, which would pull a database engine into UI binaries.
const localTokenFileMode os.FileMode = 0o600

// ErrInvalidTokenFile reports a token file that is not 32 bytes of base64url.
var ErrInvalidTokenFile = errors.New("auth: invalid local token file")

// LocalToken is the bearer token the managed desktop child uses. It is read
// from <state>/local-token and never written to logs or the database.
type LocalToken struct {
	path  string
	value string
}

// LoadOrCreateLocalToken reads the token file, creating it with 0600
// permissions on first use. A corrupt token file fails closed.
func LoadOrCreateLocalToken(dir string) (*LocalToken, error) {
	path := filepath.Join(dir, LocalTokenFile)
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := secure(path); err != nil {
			return nil, err
		}
		value := strings.TrimSpace(string(data))
		if err := validate(value); err != nil {
			return nil, fmt.Errorf("%w: %s", ErrInvalidTokenFile, path)
		}
		return &LocalToken{path: path, value: value}, nil
	case !os.IsNotExist(err):
		return nil, fmt.Errorf("auth: read local token: %w", err)
	}

	value, err := newToken()
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, localTokenFileMode)
	if err != nil {
		if os.IsExist(err) {
			// Another initialization raced us; read its value.
			return LoadOrCreateLocalToken(dir)
		}
		return nil, fmt.Errorf("auth: create local token: %w", err)
	}
	if _, err := file.WriteString(value); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("auth: write local token: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("auth: sync local token: %w", err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("auth: close local token: %w", err)
	}
	if err := secure(path); err != nil {
		return nil, err
	}
	return &LocalToken{path: path, value: value}, nil
}

// Value returns the token. Callers must not log it.
func (t *LocalToken) Value() string {
	return t.value
}

// String redacts the token in formatting output.
func (t *LocalToken) String() string {
	return "auth.LocalToken{redacted}"
}

// GoString redacts the token under %#v.
func (t *LocalToken) GoString() string {
	return t.String()
}

// LogValue redacts the token in structured logs.
func (t *LocalToken) LogValue() slog.Value {
	return slog.StringValue("redacted")
}

// Path returns the token file path.
func (t *LocalToken) Path() string {
	return t.path
}

// PairClaimPath is the pairing-code claim route. It is the only
// unauthenticated state-changing route: the single-use code in its body is
// the credential.
const PairClaimPath = "/api/v1/pair/claim"

// DeviceAuth verifies device bearer tokens for the middleware.
type DeviceAuth interface {
	// VerifyToken reports the ID of the active device the presented token
	// authenticates. An empty ID with a nil error means no match. A non-nil
	// error is an unexpected failure the middleware answers with 500.
	VerifyToken(ctx context.Context, presented string) (string, error)
}

// deviceIDKey carries the authenticated device through the request context.
type deviceIDKey struct{}

// WithDeviceID records the authenticated device in ctx.
func WithDeviceID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, deviceIDKey{}, id)
}

// DeviceIDFrom returns the device ID the request authenticated as, or the
// empty string for the local token.
func DeviceIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(deviceIDKey{}).(string)
	return id
}

// Middleware authenticates every request except GET /health and GET /meta and
// the pairing-code claim. A request carries either the local token or a
// device token, always as a bearer Authorization header; tokens are never
// accepted in query strings, and requests carrying an Origin header are
// rejected so a browser cannot reach the loopback API.
func (t *LocalToken) Middleware(next http.Handler, devices DeviceAuth) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "" {
			apierr.Write(w, apierr.New(http.StatusForbidden, apierr.TypeForbidden,
				"forbidden_origin", "requests with an Origin header are not accepted"))
			return
		}
		if publicRequest(r) {
			next.ServeHTTP(w, r)
			return
		}

		header := r.Header.Get("Authorization")
		const scheme = "bearer "
		if len(header) < len(scheme) || !strings.EqualFold(header[:len(scheme)], scheme) {
			apierr.Write(w, apierr.New(http.StatusUnauthorized, apierr.TypeAuthenticationRequired,
				"missing_token", "authentication required"))
			return
		}
		presented := header[len(scheme):]
		if subtle.ConstantTimeCompare([]byte(presented), []byte(t.value)) == 1 {
			next.ServeHTTP(w, r)
			return
		}
		if devices != nil {
			id, err := devices.VerifyToken(r.Context(), presented)
			if err != nil {
				apierr.Write(w, apierr.Internal())
				return
			}
			if id != "" {
				next.ServeHTTP(w, r.WithContext(WithDeviceID(r.Context(), id)))
				return
			}
		}
		apierr.Write(w, apierr.New(http.StatusUnauthorized, apierr.TypeAuthenticationRequired,
			"invalid_token", "authentication failed"))
	})
}

func publicRequest(r *http.Request) bool {
	if r.Method == http.MethodGet {
		switch r.URL.Path {
		case "/health", "/meta":
			return true
		}
	}
	if r.Method == http.MethodPost && r.URL.Path == PairClaimPath {
		return true
	}
	return false
}

func newToken() (string, error) {
	raw := make([]byte, TokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("auth: generate local token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func validate(value string) error {
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidTokenFile, err)
	}
	if len(raw) != TokenBytes {
		return fmt.Errorf("%w: token is %d bytes", ErrInvalidTokenFile, len(raw))
	}
	return nil
}

func secure(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("auth: secure local token: %w", err)
	}
	if info.Mode().Perm()&0o077 == 0 {
		return nil
	}
	if err := os.Chmod(path, localTokenFileMode); err != nil {
		return fmt.Errorf("auth: secure local token: %w", err)
	}
	return nil
}
