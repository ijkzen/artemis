package relay

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// enrollmentConfigJSON renders a valid base relay config with an optional
// enrollment object for Parse tests.
func enrollmentConfigJSON(enrollment string) string {
	return `{
  "listen": "127.0.0.1:8443",
  "public_url": "wss://relay.example.com",
  "servers": [{"relay_id": "rly_ABCDEFGHIJKLMNOPQRSTUV", "name": "home-mac", "token_hash": "sha256:00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"}]` + enrollment + `
}`
}

// TestParseEnrollmentConfig checks the structural enrollment contract:
// paths are clean absolute, max_servers defaults to 256, negative is
// refused, unknown keys fail, and parsing stays filesystem-free.
func TestParseEnrollmentConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "enrollment.key")
	storeFile := filepath.Join(dir, "enrolled.json")

	cfg, err := Parse([]byte(enrollmentConfigJSON(fmt.Sprintf(
		`,"enrollment":{"token_file":%q,"store_file":%q}`, tokenFile, storeFile))))
	if err != nil {
		t.Fatalf("Parse minimal enrollment: %v", err)
	}
	if cfg.Enrollment == nil {
		t.Fatal("Parse dropped the enrollment object")
	}
	if cfg.Enrollment.TokenFile != tokenFile || cfg.Enrollment.StoreFile != storeFile {
		t.Fatalf("enrollment files = %+v", cfg.Enrollment)
	}
	if cfg.Enrollment.MaxServers != defaultEnrollmentMaxServers {
		t.Fatalf("default max_servers = %d, want %d", cfg.Enrollment.MaxServers, defaultEnrollmentMaxServers)
	}

	cfg, err = Parse([]byte(enrollmentConfigJSON(fmt.Sprintf(
		`,"enrollment":{"token_file":%q,"store_file":%q,"max_servers":7}`, tokenFile, storeFile))))
	if err != nil {
		t.Fatalf("Parse explicit max_servers: %v", err)
	}
	if cfg.Enrollment.MaxServers != 7 {
		t.Fatalf("explicit max_servers = %d, want 7", cfg.Enrollment.MaxServers)
	}

	cfg, err = Parse([]byte(enrollmentConfigJSON("")))
	if err != nil {
		t.Fatalf("Parse without enrollment: %v", err)
	}
	if cfg.Enrollment != nil {
		t.Fatalf("omitted enrollment parsed as %+v", cfg.Enrollment)
	}

	// Parse is structural only: nonexistent clean absolute paths still parse.
	absentDir := filepath.Join(dir, "container-only")
	cfg, err = Parse([]byte(enrollmentConfigJSON(fmt.Sprintf(
		`,"enrollment":{"token_file":%q,"store_file":%q}`,
		filepath.Join(absentDir, "key"), filepath.Join(absentDir, "store.json")))))
	if err != nil || cfg.Enrollment == nil {
		t.Fatalf("Parse with container-only paths: cfg=%+v err=%v", cfg, err)
	}

	nonCleanToken := dir + string(os.PathSeparator) + "." + string(os.PathSeparator) + "enrollment.key"
	cases := map[string]string{
		"unknown key inside enrollment": fmt.Sprintf(
			`,"enrollment":{"token_file":%q,"store_file":%q,"token":"x"}`, tokenFile, storeFile),
		"relative token file": fmt.Sprintf(
			`,"enrollment":{"token_file":"enrollment.key","store_file":%q}`, storeFile),
		"relative store file": fmt.Sprintf(
			`,"enrollment":{"token_file":%q,"store_file":"enrolled.json"}`, tokenFile),
		"empty token file": fmt.Sprintf(
			`,"enrollment":{"token_file":"","store_file":%q}`, storeFile),
		"non-clean token file": fmt.Sprintf(
			`,"enrollment":{"token_file":%q,"store_file":%q}`, nonCleanToken, storeFile),
		"negative max_servers": fmt.Sprintf(
			`,"enrollment":{"token_file":%q,"store_file":%q,"max_servers":-1}`, tokenFile, storeFile),
		"fractional max_servers": fmt.Sprintf(
			`,"enrollment":{"token_file":%q,"store_file":%q,"max_servers":1.5}`, tokenFile, storeFile),
		"string max_servers": fmt.Sprintf(
			`,"enrollment":{"token_file":%q,"store_file":%q,"max_servers":"7"}`, tokenFile, storeFile),
	}
	for name, body := range cases {
		if _, err := Parse([]byte(enrollmentConfigJSON(body))); err == nil {
			t.Errorf("%s: Parse accepted an invalid enrollment config", name)
		}
	}
}

func enrollmentConfigFile(t *testing.T, keyPath, storePath string, maxServers int) string {
	t.Helper()
	enrollment := map[string]any{
		"token_file": keyPath,
		"store_file": storePath,
	}
	if maxServers != 0 {
		enrollment["max_servers"] = maxServers
	}
	doc := map[string]any{
		"listen":     "127.0.0.1:8443",
		"public_url": "wss://relay.example.com",
		"servers": []map[string]any{{
			"relay_id":   testRelayID,
			"name":       "home-mac",
			"token_hash": tokenHashString(testToken),
		}},
		"enrollment": enrollment,
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return writeConfig(t, string(raw))
}

func writeEnrollmentKey(t *testing.T, dir, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, "enrollment.key")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func expectEnrollmentCheckAndNewReject(t *testing.T, configPath string) {
	t.Helper()
	if err := Check(configPath); err == nil {
		t.Error("Check accepted invalid enrollment files")
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load rejected the structurally valid config: %v", err)
	}
	if _, err := New(Options{Config: cfg}); err == nil {
		t.Error("New accepted invalid enrollment files")
	}
}

// TestEnrollmentRuntimeFileValidation guards Check and New against bad
// enrollment key and store files, including fail-closed store parsing.
func TestEnrollmentRuntimeFileValidation(t *testing.T) {
	t.Parallel()
	const goodKey = "enrollment-key-0123456789abcdef0123456789abcdef"

	t.Run("valid absent store", func(t *testing.T) {
		dir := t.TempDir()
		keyPath := writeEnrollmentKey(t, dir, goodKey+"\n", 0o600)
		storePath := filepath.Join(dir, "enrolled.json")
		configPath := enrollmentConfigFile(t, keyPath, storePath, 0)
		if err := Check(configPath); err != nil {
			t.Fatalf("Check valid: %v", err)
		}
		cfg, err := Load(configPath)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if _, err := New(Options{Config: cfg}); err != nil {
			t.Fatalf("New valid: %v", err)
		}
	})

	t.Run("valid store", func(t *testing.T) {
		dir := t.TempDir()
		keyPath := writeEnrollmentKey(t, dir, goodKey, 0o600)
		storePath := filepath.Join(dir, "enrolled.json")
		store := enrollmentStoreFile{
			Version: EnrollmentStoreVersion,
			Servers: []serverEntryRaw{{
				RelayID:   dynamicRelayID(1),
				Name:      "dyn",
				TokenHash: tokenHashString("dyn-token"),
			}},
		}
		raw, err := json.Marshal(store)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(storePath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		configPath := enrollmentConfigFile(t, keyPath, storePath, 0)
		if err := Check(configPath); err != nil {
			t.Fatalf("Check valid store: %v", err)
		}
		cfg, err := Load(configPath)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		service, err := New(Options{Config: cfg})
		if err != nil {
			t.Fatalf("New valid store: %v", err)
		}
		service.mu.Lock()
		loaded := service.enrolled[dynamicRelayID(1)]
		dynamic := len(service.dynamicEnrolled)
		service.mu.Unlock()
		if loaded == nil || dynamic != 1 {
			t.Fatalf("loaded dynamic entry = %+v (dynamic count %d)", loaded, dynamic)
		}
	})

	t.Run("key file mode 0644 fails", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Unix permission bits are not enforced on Windows")
		}
		dir := t.TempDir()
		keyPath := writeEnrollmentKey(t, dir, goodKey, 0o644)
		configPath := enrollmentConfigFile(t, keyPath, filepath.Join(dir, "enrolled.json"), 0)
		expectEnrollmentCheckAndNewReject(t, configPath)
	})

	t.Run("key file too short fails", func(t *testing.T) {
		dir := t.TempDir()
		keyPath := writeEnrollmentKey(t, dir, "short-key-0123456789abcdef", 0o600)
		configPath := enrollmentConfigFile(t, keyPath, filepath.Join(dir, "enrolled.json"), 0)
		expectEnrollmentCheckAndNewReject(t, configPath)
	})

	t.Run("key file missing fails", func(t *testing.T) {
		dir := t.TempDir()
		keyPath := filepath.Join(dir, "missing.key")
		configPath := enrollmentConfigFile(t, keyPath, filepath.Join(dir, "enrolled.json"), 0)
		expectEnrollmentCheckAndNewReject(t, configPath)
	})

	t.Run("absent store parent missing fails", func(t *testing.T) {
		dir := t.TempDir()
		keyPath := writeEnrollmentKey(t, dir, goodKey, 0o600)
		storePath := filepath.Join(dir, "absent-parent", "enrolled.json")
		configPath := enrollmentConfigFile(t, keyPath, storePath, 0)
		expectEnrollmentCheckAndNewReject(t, configPath)
	})

	t.Run("absent store parent not directory fails", func(t *testing.T) {
		dir := t.TempDir()
		keyPath := writeEnrollmentKey(t, dir, goodKey, 0o600)
		parentFile := filepath.Join(dir, "parent-file")
		if err := os.WriteFile(parentFile, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		configPath := enrollmentConfigFile(t, keyPath, filepath.Join(parentFile, "enrolled.json"), 0)
		expectEnrollmentCheckAndNewReject(t, configPath)
	})

	hashOK := tokenHashString("ok-token")
	hashUpper := "sha256:" + strings.ToUpper(strings.TrimPrefix(hashOK, "sha256:"))
	storeCases := map[string]struct {
		body       string
		maxServers int
	}{
		"wrong version": {
			body: `{"version":2,"servers":[]}`,
		},
		"missing version": {
			body: `{"servers":[]}`,
		},
		"unknown top-level key": {
			body: `{"version":1,"servers":[],"extra":1}`,
		},
		"unknown server key": {
			body: `{"version":1,"servers":[{"relay_id":"` + dynamicRelayID(1) + `","name":"","token_hash":"` + hashOK + `","extra":1}]}`,
		},
		"trailing data": {
			body: `{"version":1,"servers":[]}{}`,
		},
		"invalid relay id": {
			body: `{"version":1,"servers":[{"relay_id":"bad","name":"","token_hash":"` + hashOK + `"}]}`,
		},
		"invalid token hash": {
			body: `{"version":1,"servers":[{"relay_id":"` + dynamicRelayID(1) + `","name":"","token_hash":"sha256:1234"}]}`,
		},
		"uppercase token hash": {
			body: `{"version":1,"servers":[{"relay_id":"` + dynamicRelayID(1) + `","name":"","token_hash":"` + hashUpper + `"}]}`,
		},
		"duplicate relay ids": {
			body: `{"version":1,"servers":[{"relay_id":"` + dynamicRelayID(1) + `","name":"","token_hash":"` + hashOK + `"},` +
				`{"relay_id":"` + dynamicRelayID(1) + `","name":"","token_hash":"` + hashOK + `"}]}`,
		},
		"over max servers": {
			body: `{"version":1,"servers":[{"relay_id":"` + dynamicRelayID(1) + `","name":"","token_hash":"` + hashOK + `"},` +
				`{"relay_id":"` + dynamicRelayID(2) + `","name":"","token_hash":"` + hashOK + `"}]}`,
			maxServers: 1,
		},
		"name has control character": {
			body: `{"version":1,"servers":[{"relay_id":"` + dynamicRelayID(1) + `","name":"bad\nname","token_hash":"` + hashOK + `"}]}`,
		},
		"name too long": {
			body: `{"version":1,"servers":[{"relay_id":"` + dynamicRelayID(1) + `","name":"` + strings.Repeat("n", 65) + `","token_hash":"` + hashOK + `"}]}`,
		},
		"name untrimmed": {
			body: `{"version":1,"servers":[{"relay_id":"` + dynamicRelayID(1) + `","name":" padded ","token_hash":"` + hashOK + `"}]}`,
		},
	}
	for name, tc := range storeCases {
		t.Run("store "+name, func(t *testing.T) {
			dir := t.TempDir()
			keyPath := writeEnrollmentKey(t, dir, goodKey, 0o600)
			storePath := filepath.Join(dir, "enrolled.json")
			if err := os.WriteFile(storePath, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			configPath := enrollmentConfigFile(t, keyPath, storePath, tc.maxServers)
			expectEnrollmentCheckAndNewReject(t, configPath)
		})
	}
}
