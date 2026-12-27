package clientcore_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// A file token store replaces files atomically, tightens loose permissions
// on overwrite, and shares tokens across store instances.
func TestFileTokenStorePersistsAndTightensPermissions(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "nested", "secrets.json")
	s := clientcore.NewFileTokenStore(path)
	if err := s.Put("srv_a", "token-a"); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := s.Put("srv_b", "token-b"); err != nil {
		t.Fatalf("second Put: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("chmod loose: %v", err)
	}
	if err := s.Put("srv_a", "token-a2"); err != nil {
		t.Fatalf("overwrite Put: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Errorf("secrets file mode = %o, want 600", perm)
	}

	other := clientcore.NewFileTokenStore(path)
	if got, ok := other.Get("srv_a"); !ok || got != "token-a2" {
		t.Errorf("Get after overwrite = %q/%v, want token-a2", got, ok)
	}
	if err := other.Delete("srv_a"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok := s.Get("srv_a"); ok {
		t.Error("deleted token is still visible")
	}
	if got, ok := s.Get("srv_b"); !ok || got != "token-b" {
		t.Errorf("unrelated token = %q/%v, want token-b kept", got, ok)
	}
	leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".secrets-*"))
	if err != nil || len(leftovers) != 0 {
		t.Errorf("temporary files left behind: %v (%v)", leftovers, err)
	}
}

// A corrupt secrets file fails closed and is not overwritten with an empty map.
func TestFileTokenStoreRefusesToClobberCorruptFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "secrets.json")
	bad := []byte("{not json")
	if err := os.WriteFile(path, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	s := clientcore.NewFileTokenStore(path)
	if err := s.Put("srv_a", "token"); err == nil {
		t.Fatal("Put over a corrupt file succeeded, want an error")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != string(bad) {
		var decoded map[string]string
		if json.Unmarshal(raw, &decoded) == nil && len(decoded) == 0 {
			t.Error("corrupt file was replaced with an empty map")
		}
	}
}
