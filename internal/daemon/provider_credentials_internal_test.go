package daemon

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/credential"
	"github.com/ijkzen/artemis/internal/secret"
	"github.com/ijkzen/artemis/internal/state"
)

// TestPurgeOrphanProviderCredentials proves a stored credential survives only
// while a provider declaration names it: providers exist only when the user
// configured them, so a leftover credential is deleted at startup.
func TestPurgeOrphanProviderCredentials(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	configHome := filepath.Join(base, "config")
	if err := os.MkdirAll(configHome, 0o755); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}
	if err := os.WriteFile(filepath.Join(configHome, "artemis.jsonc"), []byte(`{
  "providers": {"keep": {"name": "Keep", "protocol": "openai-chat",
    "baseURL": "https://example.test/v1", "auth": {"type": "store"}}}
}`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	configs := config.New(config.Options{Home: base, ConfigHome: configHome})
	t.Cleanup(configs.Close)

	workspaces, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = workspaces.Close() })

	// A project config declares one provider: its credential must survive
	// even though the global document does not name it.
	root := filepath.Join(base, "project")
	if err := os.MkdirAll(filepath.Join(root, ".artemis"), 0o755); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".artemis", "artemis.json"), []byte(`{
  "providers": {"scoped": {"protocol": "openai-chat",
    "baseURL": "http://127.0.0.1:11434/v1", "auth": {"type": "none"}}}
}`), 0o600); err != nil {
		t.Fatalf("write project config: %v", err)
	}
	if _, err := workspaces.RegisterWorkspace(context.Background(), root); err != nil {
		t.Fatalf("register workspace: %v", err)
	}

	passphraseFile := filepath.Join(base, "passphrase")
	if err := os.WriteFile(passphraseFile, []byte("purge passphrase\n"), 0o600); err != nil {
		t.Fatalf("write passphrase: %v", err)
	}
	credentials, err := credential.New(context.Background(), credential.Options{
		Path:             filepath.Join(base, "credentials.age"),
		Mode:             credential.ModeFile,
		PassphraseEnv:    "ARTEMIS_TEST_PURGE_PASSPHRASE",
		PassphraseFile:   passphraseFile,
		ScryptWorkFactor: 10,
	})
	if err != nil {
		t.Fatalf("credential.New: %v", err)
	}
	keys := map[string]credential.Key{}
	for _, id := range []string{"keep", "scoped", "orphan"} {
		key, err := credential.NewKey(string(credential.ScopeProviders), id)
		if err != nil {
			t.Fatalf("credential.NewKey(%s): %v", id, err)
		}
		if err := credentials.Set(context.Background(), key, secret.New("sk-"+id)); err != nil {
			t.Fatalf("store %s: %v", id, err)
		}
		keys[id] = key
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	purgeOrphanProviderCredentials(context.Background(), workspaces, configs, credentials, logger)

	for _, id := range []string{"keep", "scoped"} {
		if _, err := credentials.Get(context.Background(), keys[id]); err != nil {
			t.Errorf("the credential of the declared provider %q was deleted: %v", id, err)
		}
	}
	if _, err := credentials.Get(context.Background(), keys["orphan"]); !errors.Is(err, credential.ErrNotFound) {
		t.Errorf("the orphan credential survived the purge: %v", err)
	}
}
