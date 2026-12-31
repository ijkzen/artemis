package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/config"
)

// Invariant: neither config files nor PATCH /config can disable or configure
// persistent memory; the nonexistent key is warning-dropped as unknown.
func TestMemoryCannotBeDisabledByConfigOrPatch(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	home := filepath.Join(base, "home")
	configHome := filepath.Join(base, "cfg")
	ws := filepath.Join(base, "ws")
	for _, d := range []string{home, configHome, ws} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(configHome, "artemis.json"), []byte(`{"memoryEnabled": false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "artemis.json"), []byte(`{"memoryEnabled": false}`), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := config.New(config.Options{Home: home, ConfigHome: configHome})
	mgr.Close()
	defer mgr.Close()

	res := mgr.Resolve(ws)
	warnCount := 0
	for _, d := range res.Diagnostics {
		if d.Code == config.CodeUnknownKey && d.Path == "memoryEnabled" {
			if d.Severity != config.SeverityWarning {
				t.Fatalf("memoryEnabled unknown diagnostic severity = %s, want warning", d.Severity)
			}
			warnCount++
		}
	}
	if warnCount < 2 {
		t.Fatalf("expected memoryEnabled warning-dropped in both global and project sources, got %d (%+v)", warnCount, res.Diagnostics)
	}
	if _, exists := res.Values()["memoryEnabled"]; exists {
		t.Fatalf("memoryEnabled leaked into resolved config values: %v", res.Values()["memoryEnabled"])
	}

	_, err := mgr.PatchGlobal(map[string]any{"memoryEnabled": false})
	var forbidden *config.ForbiddenKeyError
	if err == nil || !errors.As(err, &forbidden) || forbidden.Key != "memoryEnabled" {
		t.Fatalf("PatchGlobal(memoryEnabled) error = %v, want ForbiddenKeyError", err)
	}
}
