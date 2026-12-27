package auth_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ijkzen/artemis/internal/auth"
)

func TestLoadOrCreateLocalToken(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	token, err := auth.LoadOrCreateLocalToken(dir)
	if err != nil {
		t.Fatalf("LoadOrCreateLocalToken: %v", err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(token.Value())
	if err != nil {
		t.Fatalf("token is not base64url: %v", err)
	}
	if len(raw) != auth.TokenBytes {
		t.Errorf("token entropy = %d bytes, want %d", len(raw), auth.TokenBytes)
	}
	if got, want := token.Path(), filepath.Join(dir, auth.LocalTokenFile); got != want {
		t.Errorf("Path = %q, want %q", got, want)
	}

	info, err := os.Stat(token.Path())
	if err != nil {
		t.Fatalf("stat token: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("token mode = %o, want 600", info.Mode().Perm())
	}

	again, err := auth.LoadOrCreateLocalToken(dir)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if again.Value() != token.Value() {
		t.Error("token changed across loads")
	}
}

func TestLoadOrCreateLocalTokenTightensLoosePermissions(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits")
	}
	// Invariant: reloading an existing token whose mode drifted to group/other
	// readable tightens it back to 0600 without changing the token value (the
	// local SecureFile-equivalent behaviour after dropping state import).
	dir := t.TempDir()
	token, err := auth.LoadOrCreateLocalToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(token.Path(), 0o644); err != nil {
		t.Fatal(err)
	}
	reloaded, err := auth.LoadOrCreateLocalToken(dir)
	if err != nil {
		t.Fatalf("reload loose token: %v", err)
	}
	if reloaded.Value() != token.Value() {
		t.Error("token value changed during permission tightening")
	}
	info, err := os.Stat(token.Path())
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("mode after reload = %o, want 600", got)
	}
}

func TestCorruptLocalTokenFailsClosed(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, auth.LocalTokenFile), []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.LoadOrCreateLocalToken(dir); err == nil {
		t.Fatal("LoadOrCreateLocalToken accepted a corrupt token")
	}
}

func TestMiddleware(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	token, err := auth.LoadOrCreateLocalToken(dir)
	if err != nil {
		t.Fatalf("LoadOrCreateLocalToken: %v", err)
	}
	verifier := &fakeDevices{tokens: map[string]string{
		"devicetokenvalue": "dev_device",
	}}
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id := auth.DeviceIDFrom(r.Context()); id != "" {
			w.Header().Set("X-Device", id)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	handler := token.Middleware(next, verifier)

	tests := []struct {
		name       string
		method     string
		path       string
		header     string
		origin     string
		queryToken string
		wantStatus int
		wantCode   string
		wantDevice string
	}{
		{name: "health is public", method: http.MethodGet, path: "/health", wantStatus: http.StatusNoContent},
		{name: "meta is public", method: http.MethodGet, path: "/meta", wantStatus: http.StatusNoContent},
		{name: "POST health is private", method: http.MethodPost, path: "/health", wantStatus: http.StatusUnauthorized, wantCode: "missing_token"},
		{name: "missing token", method: http.MethodGet, path: "/sessions", wantStatus: http.StatusUnauthorized, wantCode: "missing_token"},
		{name: "wrong token", method: http.MethodGet, path: "/sessions", header: "Bearer wrong", wantStatus: http.StatusUnauthorized, wantCode: "invalid_token"},
		{name: "correct token", method: http.MethodGet, path: "/sessions", header: "Bearer " + token.Value(), wantStatus: http.StatusNoContent},
		{name: "case-insensitive scheme", method: http.MethodGet, path: "/sessions", header: "bearer " + token.Value(), wantStatus: http.StatusNoContent},
		{name: "query token is ignored", method: http.MethodGet, path: "/sessions?token=" + token.Value(), wantStatus: http.StatusUnauthorized, wantCode: "missing_token"},
		{name: "origin rejected", method: http.MethodGet, path: "/sessions", header: "Bearer " + token.Value(), origin: "https://evil.example", wantStatus: http.StatusForbidden, wantCode: "forbidden_origin"},
		{name: "empty bearer", method: http.MethodGet, path: "/sessions", header: "Bearer ", wantStatus: http.StatusUnauthorized, wantCode: "invalid_token"},
		{name: "device token authenticates", method: http.MethodGet, path: "/sessions", header: "Bearer devicetokenvalue", wantStatus: http.StatusNoContent, wantDevice: "dev_device"},
		{name: "device token with the local-token shape is unknown", method: http.MethodGet, path: "/sessions", header: "Bearer unknowndevice", wantStatus: http.StatusUnauthorized, wantCode: "invalid_token"},
		{name: "claim is public", method: http.MethodPost, path: "/api/v1/pair/claim", wantStatus: http.StatusNoContent},
		{name: "claim rejects Origin", method: http.MethodPost, path: "/api/v1/pair/claim", origin: "https://evil.example", wantStatus: http.StatusForbidden, wantCode: "forbidden_origin"},
		{name: "claim without a token carries no device", method: http.MethodPost, path: "/api/v1/pair/claim", header: "Bearer devicetokenvalue", wantStatus: http.StatusNoContent, wantDevice: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
			if got := rec.Header().Get("X-Device"); got != tc.wantDevice {
				t.Errorf("device = %q, want %q", got, tc.wantDevice)
			}
			if tc.wantCode == "" {
				return
			}
			if got := rec.Header().Get("Content-Type"); got != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", got)
			}
			var envelope struct {
				Error struct {
					Type    string `json:"type"`
					Code    string `json:"code"`
					Message string `json:"message"`
					Status  int    `json:"status"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
				t.Fatalf("decode error envelope: %v (%s)", err, rec.Body.String())
			}
			if envelope.Error.Code != tc.wantCode {
				t.Errorf("code = %q, want %q", envelope.Error.Code, tc.wantCode)
			}
			if envelope.Error.Status != tc.wantStatus {
				t.Errorf("body status = %d, want %d", envelope.Error.Status, tc.wantStatus)
			}
			if envelope.Error.Type == "" || envelope.Error.Message == "" {
				t.Errorf("incomplete error envelope: %+v", envelope.Error)
			}
		})
	}
}

// fakeDevices is a DeviceAuth stub with a fixed token table.
type fakeDevices struct {
	tokens map[string]string
	err    error
}

func (f *fakeDevices) VerifyToken(_ context.Context, presented string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	return f.tokens[presented], nil
}

func TestMiddlewareDeviceVerifierFailure(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	token, err := auth.LoadOrCreateLocalToken(dir)
	if err != nil {
		t.Fatalf("LoadOrCreateLocalToken: %v", err)
	}
	verifier := &fakeDevices{err: errors.New("store down")}
	handler := token.Middleware(http.NotFoundHandler(), verifier)

	req := httptest.NewRequest(http.MethodGet, "/sessions", nil)
	req.Header.Set("Authorization", "Bearer sometoken")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
}

func TestDeviceContext(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	if id := auth.DeviceIDFrom(ctx); id != "" {
		t.Errorf("empty context device = %q, want empty", id)
	}
	if got := auth.DeviceIDFrom(auth.WithDeviceID(ctx, "dev_x")); got != "dev_x" {
		t.Errorf("device = %q, want dev_x", got)
	}
}
