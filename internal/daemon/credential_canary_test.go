package daemon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/childenv"
	"github.com/ijkzen/artemis/internal/credential"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/logging"
	"github.com/ijkzen/artemis/protocol"
)

// TestCredentialsNeverEnterStateEventsExportsLogsOrChildEnvironments is the
// SEC-1 canary: a credential written through the write-only API must not appear
// in the database, the event log, an export, a log file, the process
// environment, or a child environment.
func TestCredentialsNeverEnterStateEventsExportsLogsOrChildEnvironments(t *testing.T) {
	const (
		canary     = "sk-canary-never-persisted-0123456789"
		passphrase = "canary test passphrase never in argv"
	)
	t.Setenv(credential.PassphraseEnv, passphrase)

	stateDir := t.TempDir()
	logPath := filepath.Join(stateDir, "logs", "artemisd.log")
	logWriter, err := logging.Open(logPath, logging.DefaultSegmentBytes, logging.DefaultSegments)
	if err != nil {
		t.Fatalf("logging.Open: %v", err)
	}
	logger := slog.New(slog.NewJSONHandler(logWriter, &slog.HandlerOptions{Level: slog.LevelDebug}))

	credentialStore, err := credential.New(context.Background(), credential.Options{
		Path:             filepath.Join(stateDir, "credentials.age"),
		Mode:             credential.ModeFile,
		ScryptWorkFactor: 10,
		Logger:           logger,
	})
	if err != nil {
		t.Fatalf("credential.New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv, err := daemon.Start(ctx, daemon.Options{
		StateDir:    stateDir,
		Logger:      logger,
		Credentials: credentialStore,
	})
	if err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	token := srv.LocalToken()
	request := func(method, path, body string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		out, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read response: %v", err)
		}
		return resp.StatusCode, out
	}

	status, body := request(http.MethodPut,
		"/api/v1/credentials/providers/openai", `{"value":"`+canary+`"}`)
	if status != http.StatusNoContent {
		t.Fatalf("PUT credential status = %d, want 204 (%s)", status, body)
	}
	status, body = request(http.MethodGet, "/api/v1/credentials/providers/openai", "")
	if status != http.StatusOK {
		t.Fatalf("GET credential status = %d, want 200 (%s)", status, body)
	}
	if strings.Contains(string(body), canary) {
		t.Fatalf("GET credential leaked the value: %s", body)
	}

	workspaceDir := t.TempDir()
	status, body = request(http.MethodPost, "/api/v1/workspaces",
		fmt.Sprintf(`{"root":%q}`, workspaceDir))
	if status != http.StatusCreated {
		t.Fatalf("POST workspace status = %d, want 201 (%s)", status, body)
	}
	var workspace protocol.Workspace
	if err := json.Unmarshal(body, &workspace); err != nil {
		t.Fatalf("decode workspace: %v (%s)", err, body)
	}
	status, body = request(http.MethodPost, "/api/v1/sessions",
		fmt.Sprintf(`{"workspaceID":%q,"title":"canary"}`, workspace.ID))
	if status != http.StatusCreated {
		t.Fatalf("POST session status = %d, want 201 (%s)", status, body)
	}
	var session protocol.Session
	if err := json.Unmarshal(body, &session); err != nil {
		t.Fatalf("decode session: %v (%s)", err, body)
	}
	// A prompt makes the durable event log carry an execution, so the export
	// and database scans cover more than the session row. The no-provider
	// runtime fails it immediately; wait for the session to be idle again so
	// the export is allowed.
	status, body = request(http.MethodPost, "/api/v1/sessions/"+string(session.ID)+"/prompt",
		`{"text":"hello from the canary test"}`)
	if status != http.StatusOK {
		t.Fatalf("prompt status = %d, want 200 (%s)", status, body)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		status, body = request(http.MethodGet, "/api/v1/sessions/"+string(session.ID), "")
		if status != http.StatusOK {
			t.Fatalf("GET session status = %d, want 200 (%s)", status, body)
		}
		var current protocol.Session
		if err := json.Unmarshal(body, &current); err != nil {
			t.Fatalf("decode session: %v (%s)", err, body)
		}
		if current.Status == protocol.SessionStatusIdle {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the prompt execution did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}

	status, export := request(http.MethodGet,
		"/api/v1/sessions/"+string(session.ID)+"/export?includeChildren=true", "")
	if status != http.StatusOK {
		t.Fatalf("export status = %d, want 200", status)
	}
	if bytes.Contains(export, []byte(canary)) {
		t.Fatal("session export contains the credential value")
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	ts.Close()
	if err := logWriter.Close(); err != nil {
		t.Fatalf("close log: %v", err)
	}

	// No file under the state directory may carry the credential, the
	// passphrase, or an unencrypted placeholder.
	for _, secret := range []string{canary, passphrase} {
		for _, path := range scanTree(t, stateDir, secret) {
			t.Errorf("state file %s contains %q", path, secret)
		}
	}

	env := childenv.Build(os.Environ(), childenv.Options{})
	joined := strings.Join(env, "\n")
	for _, forbidden := range []string{canary, passphrase} {
		if strings.Contains(joined, forbidden) {
			t.Errorf("child environment contains %q", forbidden)
		}
	}
	for _, entry := range env {
		if strings.HasPrefix(entry, "ARTEMIS_") {
			t.Errorf("child environment carries %q", strings.SplitN(entry, "=", 2)[0])
		}
	}
	if strings.Contains(strings.Join(os.Environ(), "\n"), canary) {
		t.Error("the server exported the credential value into its own environment")
	}

	// The store still holds the value, encrypted at rest.
	if runtime.GOOS != "windows" {
		for path, want := range map[string]os.FileMode{
			stateDir:                               0o700,
			logPath:                                0o600,
			filepath.Join(stateDir, "artemisd.db"): 0o600,
			filepath.Join(stateDir, "credentials.age"): 0o600,
		} {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatalf("stat %s: %v", path, err)
			}
			if perm := info.Mode().Perm(); perm != want {
				t.Errorf("%s mode = %o, want %o", path, perm, want)
			}
		}
	}
	stored, err := credentialStore.Get(context.Background(), mustCredentialKey(t, "providers", "openai"))
	if err != nil {
		t.Fatalf("read stored credential: %v", err)
	}
	if stored.Value() != canary {
		t.Error("the credential store lost the value")
	}
}

// TestServerAdvertisesTheCredentialCapability checks that GET /meta reports
// the credential seam once a store is attached.
func TestServerAdvertisesTheCredentialCapability(t *testing.T) {
	t.Parallel()

	passFile := filepath.Join(t.TempDir(), "passphrase")
	if err := os.WriteFile(passFile, []byte("capability passphrase\n"), 0o600); err != nil {
		t.Fatalf("write passphrase: %v", err)
	}
	credentialStore, err := credential.New(context.Background(), credential.Options{
		Path:             filepath.Join(t.TempDir(), "credentials.age"),
		Mode:             credential.ModeFile,
		PassphraseEnv:    "ARTEMIS_TEST_CAPABILITY_SECRETS_PASSPHRASE",
		PassphraseFile:   passFile,
		ScryptWorkFactor: 10,
	})
	if err != nil {
		t.Fatalf("credential.New: %v", err)
	}
	srv := startTestServer(t, daemon.Options{StateDir: t.TempDir(), Credentials: credentialStore})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	resp, err := http.Get(ts.URL + "/meta")
	if err != nil {
		t.Fatalf("GET /meta: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var meta protocol.Meta
	if err := json.NewDecoder(resp.Body).Decode(&meta); err != nil {
		t.Fatalf("decode meta: %v", err)
	}
	found := false
	for _, capability := range meta.Capabilities {
		if capability == protocol.CapabilityCredentials {
			found = true
		}
	}
	if !found {
		t.Errorf("capabilities = %v, want %s", meta.Capabilities, protocol.CapabilityCredentials)
	}
}

// scanTree returns every regular file under root that contains needle.
func scanTree(t *testing.T, root, needle string) []string {
	t.Helper()
	var hits []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !entry.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(data, []byte(needle)) {
			hits = append(hits, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan %s: %v", root, err)
	}
	return hits
}
