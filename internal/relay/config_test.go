package relay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "artemis-relay.jsonc")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const fullConfig = `{
  // A trailing comma and comments are accepted.
  "listen": "0.0.0.0:8443",
  "public_url": "wss://relay.example.com",
  "tls": { "cert_file": "/etc/artemis-relay/tls.crt", "key_file": "/etc/artemis-relay/tls.key" },
  "servers": [
    { "relay_id": "rly_ABCDEFGHIJKLMNOPQRSTUV", "name": "home-mac", "token_hash": "sha256:00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff" }
  ],
  "limits": { "max_streams_per_server": 32 },
  "metrics": { "listen": "127.0.0.1:9091" },
  "log": { "level": "debug", "format": "text" },
}`

func TestLoadFullConfig(t *testing.T) {
	cfg, err := Load(writeConfig(t, fullConfig))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Listen != "0.0.0.0:8443" || cfg.PublicURL != "wss://relay.example.com" {
		t.Fatalf("listener: %+v", cfg)
	}
	if cfg.TLS == nil || cfg.TLS.CertFile != "/etc/artemis-relay/tls.crt" || cfg.TLS.KeyFile != "/etc/artemis-relay/tls.key" {
		t.Fatalf("tls: %+v", cfg.TLS)
	}
	if len(cfg.Servers) != 1 || cfg.Servers[0].RelayID != "rly_ABCDEFGHIJKLMNOPQRSTUV" ||
		cfg.Servers[0].Name != "home-mac" {
		t.Fatalf("servers: %+v", cfg.Servers)
	}
	want := [32]byte{0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff,
		0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}
	if cfg.Servers[0].TokenHash != want {
		t.Fatalf("token hash: %x", cfg.Servers[0].TokenHash)
	}
	// The explicit limit overrides the default; the rest keep the documented
	// values.
	if cfg.Limits.MaxStreamsPerServer != 32 {
		t.Fatalf("per-server limit: %d", cfg.Limits.MaxStreamsPerServer)
	}
	if cfg.Limits.MaxStreamsPerGrant != 16 || cfg.Limits.MaxStreams != 512 ||
		cfg.Limits.MaxPendingConnects != 128 || cfg.Limits.ConnectsPerMinute != 60 ||
		cfg.Limits.ConnectBurst != 10 || cfg.Limits.MaxGrantsPerServer != 256 ||
		cfg.Limits.MaxControlBytes != 64<<10 || cfg.Limits.MaxClientMessageBytes != 1<<20 ||
		cfg.Limits.HandshakeTimeout != 10*time.Second || cfg.Limits.NoProgressTimeout != 30*time.Second {
		t.Fatalf("limits: %+v", cfg.Limits)
	}
	if cfg.Limits.SmuxMaxFrameSize != 16384 || cfg.Limits.SmuxMaxStreamBuffer != 262144 ||
		cfg.Limits.SmuxMaxReceiveBuffer != 16777216 {
		t.Fatalf("smux limits: %+v", cfg.Limits)
	}
	if cfg.Metrics.Listen != "127.0.0.1:9091" {
		t.Fatalf("metrics: %+v", cfg.Metrics)
	}
	if cfg.Log.Level != "debug" || cfg.Log.Format != "text" {
		t.Fatalf("log: %+v", cfg.Log)
	}
	if cfg.Enrollment != "" {
		t.Fatalf("enrollment should be disabled: %q", cfg.Enrollment)
	}
}

func TestLoadMinimalConfigDefaults(t *testing.T) {
	cfg, err := Load(writeConfig(t, `{"listen":"127.0.0.1:8443","public_url":"wss://relay.example.com","servers":[{"relay_id":"rly_ABCDEFGHIJKLMNOPQRSTUV","token_hash":"sha256:00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"}]}`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Limits != DefaultLimits() {
		t.Fatalf("limits are not the defaults: %+v", cfg.Limits)
	}
	if cfg.Metrics.Listen != "127.0.0.1:9090" {
		t.Fatalf("metrics default: %+v", cfg.Metrics)
	}
	if cfg.Log.Level != "info" || cfg.Log.Format != "json" {
		t.Fatalf("log defaults: %+v", cfg.Log)
	}
	if cfg.TLS != nil {
		t.Fatalf("a config without tls stays plain HTTP: %+v", cfg.TLS)
	}
}

func TestLoadEnrollment(t *testing.T) {
	cfg, err := Load(writeConfig(t, `{"listen":"127.0.0.1:8443","public_url":"wss://relay.example.com","servers":[],"enrollment":{"token":"enroll-me"}}`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Enrollment != "enroll-me" {
		t.Fatalf("enrollment: %+v", cfg)
	}
	if _, err := Load(writeConfig(t, `{"listen":"127.0.0.1:8443","public_url":"wss://relay.example.com"}`)); err == nil {
		t.Fatal("a config with no servers and no enrollment must be rejected")
	}
}

func TestLoadRejects(t *testing.T) {
	cases := map[string]string{
		"unknown key":     `{"listen":"127.0.0.1:8443","public_url":"wss://r.example","servers":[],"typo":1}`,
		"bad scheme":      `{"listen":"127.0.0.1:8443","public_url":"https://r.example","servers":[]}`,
		"no public url":   `{"listen":"127.0.0.1:8443","servers":[]}`,
		"no listen":       `{"public_url":"wss://r.example","servers":[]}`,
		"bad relay id":    `{"listen":"127.0.0.1:8443","public_url":"wss://r.example","servers":[{"relay_id":"srv_x","token_hash":"sha256:00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"}]}`,
		"bad token hash":  `{"listen":"127.0.0.1:8443","public_url":"wss://r.example","servers":[{"relay_id":"rly_ABCDEFGHIJKLMNOPQRSTUV","token_hash":"00112233"}]}`,
		"bad hex hash":    `{"listen":"127.0.0.1:8443","public_url":"wss://r.example","servers":[{"relay_id":"rly_ABCDEFGHIJKLMNOPQRSTUV","token_hash":"sha256:zz"}]}`,
		"duplicate ids":   `{"listen":"127.0.0.1:8443","public_url":"wss://r.example","servers":[{"relay_id":"rly_ABCDEFGHIJKLMNOPQRSTUV","token_hash":"sha256:00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"},{"relay_id":"rly_ABCDEFGHIJKLMNOPQRSTUV","token_hash":"sha256:00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"}]}`,
		"negative limit":  `{"listen":"127.0.0.1:8443","public_url":"wss://r.example","servers":[],"limits":{"max_streams":-1}}`,
		"unknown level":   `{"listen":"127.0.0.1:8443","public_url":"wss://r.example","servers":[],"log":{"level":"loud"}}`,
		"no tls key file": `{"listen":"127.0.0.1:8443","public_url":"wss://r.example","servers":[],"tls":{"cert_file":"a"}}`,
	}
	for name, body := range cases {
		if _, err := Load(writeConfig(t, body)); err == nil {
			t.Errorf("%s: Load accepted an invalid config", name)
		} else if !strings.Contains(err.Error(), "config") {
			t.Errorf("%s: error does not name the file: %v", name, err)
		}
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "absent.jsonc")); err == nil {
		t.Fatal("Load of a missing file must fail")
	}
}
