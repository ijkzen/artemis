package relay

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/config"
	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// DefaultFileName is the config file the command reads by default.
const DefaultFileName = "artemis-relay.jsonc"

// TLSConfig terminates TLS on the relay listener. Without it the listener
// serves plain HTTP for a TLS-terminating proxy in front.
type TLSConfig struct {
	CertFile string `json:"cert_file"`
	KeyFile  string `json:"key_file"`
}

// ServerEntry enrolls one server: the relay ID it registers with, an
// optional display name, and the SHA-256 of its 32-byte relay token.
type ServerEntry struct {
	RelayID   string
	Name      string
	TokenHash [32]byte
}

// serverEntryRaw is one server entry's JSON shape before the token hash is
// decoded.
type serverEntryRaw struct {
	RelayID   string `json:"relay_id"`
	Name      string `json:"name"`
	TokenHash string `json:"token_hash"`
}

// MetricsConfig is the separate metrics listener. The default is loopback;
// an explicit empty listen disables the endpoint.
type MetricsConfig struct {
	Listen string `json:"listen"`
}

// EnrollmentConfig enables controlled server self-enrollment: the bearer key
// file servers must present, the JSON store of dynamically enrolled servers,
// and the cap on dynamic entries. It is absent when enrollment is disabled.
type EnrollmentConfig struct {
	TokenFile  string `json:"token_file"`
	StoreFile  string `json:"store_file"`
	MaxServers int    `json:"max_servers"`
}

// rawEnrollment is the config file's enrollment object before defaults and
// validation.
type rawEnrollment struct {
	TokenFile  string `json:"token_file"`
	StoreFile  string `json:"store_file"`
	MaxServers int    `json:"max_servers"`
}

// defaultEnrollmentMaxServers is the dynamic enrollment cap when
// max_servers is zero or omitted.
const defaultEnrollmentMaxServers = 256

// LogConfig selects the level and format of the relay's structured log.
type LogConfig struct {
	Level  string `json:"level"`
	Format string `json:"format"`
}

// Limits are the documented abuse and framing limits. Zero fields take the
// documented defaults from DefaultLimits.
type Limits struct {
	MaxStreamsPerServer   int
	MaxStreamsPerGrant    int
	MaxStreams            int
	MaxPendingConnects    int
	ConnectsPerMinute     int
	ConnectBurst          int
	MaxGrantsPerServer    int
	MaxControlBytes       int
	MaxClientMessageBytes int
	HandshakeTimeout      time.Duration
	NoProgressTimeout     time.Duration

	SmuxMaxFrameSize     int
	SmuxMaxStreamBuffer  int
	SmuxMaxReceiveBuffer int
}

// DefaultLimits are the documented defaults.
func DefaultLimits() Limits {
	return Limits{
		MaxStreamsPerServer:   64,
		MaxStreamsPerGrant:    16,
		MaxStreams:            512,
		MaxPendingConnects:    128,
		ConnectsPerMinute:     600,
		ConnectBurst:          60,
		MaxGrantsPerServer:    256,
		MaxControlBytes:       64 << 10,
		MaxClientMessageBytes: 1 << 20,
		HandshakeTimeout:      10 * time.Second,
		NoProgressTimeout:     30 * time.Second,

		SmuxMaxFrameSize:     relayproto.SmuxMaxFrameSize,
		SmuxMaxStreamBuffer:  relayproto.SmuxMaxStreamBuffer,
		SmuxMaxReceiveBuffer: relayproto.SmuxMaxReceiveBuffer,
	}
}

// Config is one relay deployment's configuration, loaded from
// artemis-relay.jsonc.
type Config struct {
	Listen    string
	PublicURL string
	TLS       *TLSConfig

	Servers []ServerEntry
	// TrustedProxies are the CIDRs whose X-Forwarded-For is trusted for the
	// client IP. The default is loopback only.
	TrustedProxies []string

	// Enrollment enables POST /v1/enroll when non-nil. It is nil when the
	// config omits the enrollment object.
	Enrollment *EnrollmentConfig

	Limits  Limits
	Metrics MetricsConfig
	Log     LogConfig
}

// Load reads and validates one config file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("config: read %s: %w", path, err)
	}
	cfg, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("config: %s: %w", path, err)
	}
	return cfg, nil
}

// Parse decodes and validates the JSONC document of a config file. Unknown
// keys are refused: a typo in a small operator-edited file must fail the
// --check gate, not silently change a limit.
func Parse(data []byte) (*Config, error) {
	cleaned, err := config.ParseDocument(data)
	if err != nil {
		return nil, fmt.Errorf("invalid document: %w", err)
	}
	cleanedJSON, err := json.Marshal(cleaned)
	if err != nil {
		return nil, fmt.Errorf("invalid document: %w", err)
	}
	var raw struct {
		Listen         string           `json:"listen"`
		PublicURL      string           `json:"public_url"`
		TLS            *TLSConfig       `json:"tls"`
		Servers        []serverEntryRaw `json:"servers"`
		TrustedProxies []string         `json:"trusted_proxies"`
		Enrollment     *rawEnrollment   `json:"enrollment"`
		Limits         map[string]any   `json:"limits"`
		Metrics        *MetricsConfig   `json:"metrics"`
		Log            *LogConfig       `json:"log"`
	}
	decoder := json.NewDecoder(strings.NewReader(string(cleanedJSON)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&raw); err != nil {
		return nil, fmt.Errorf("invalid document: %w", err)
	}

	cfg := &Config{
		Listen:         raw.Listen,
		PublicURL:      raw.PublicURL,
		TLS:            raw.TLS,
		TrustedProxies: raw.TrustedProxies,
		Metrics:        MetricsConfig{Listen: "127.0.0.1:9090"},
		Log:            LogConfig{Level: "info", Format: "json"},
	}
	if raw.Metrics != nil {
		cfg.Metrics = *raw.Metrics
	}
	if raw.Log != nil {
		cfg.Log = *raw.Log
	}
	limits, err := parseLimits(raw.Limits)
	if err != nil {
		return nil, err
	}
	cfg.Limits = limits

	if raw.Enrollment != nil {
		enrollment := &EnrollmentConfig{
			TokenFile:  raw.Enrollment.TokenFile,
			StoreFile:  raw.Enrollment.StoreFile,
			MaxServers: raw.Enrollment.MaxServers,
		}
		if err := validateEnrollmentConfig(enrollment); err != nil {
			return nil, err
		}
		cfg.Enrollment = enrollment
	}

	if err := validateStructure(cfg, raw.Servers); err != nil {
		return nil, err
	}
	return cfg, nil
}

// validateEnrollmentConfig checks the structural enrollment fields and fills
// the default dynamic server cap. It performs no filesystem access: Load and
// Parse stay pure so structural tests may use container paths.
func validateEnrollmentConfig(enrollment *EnrollmentConfig) error {
	for _, field := range []struct {
		name  string
		value string
	}{
		{"token_file", enrollment.TokenFile},
		{"store_file", enrollment.StoreFile},
	} {
		if field.value == "" || !filepath.IsAbs(field.value) || filepath.Clean(field.value) != field.value {
			return fmt.Errorf("enrollment: %s must be a clean absolute path", field.name)
		}
	}
	if enrollment.MaxServers < 0 {
		return fmt.Errorf("enrollment: max_servers must not be negative")
	}
	if enrollment.MaxServers == 0 {
		enrollment.MaxServers = defaultEnrollmentMaxServers
	}
	return nil
}

// validateStructure checks the raw entries and fills the typed server list.
func validateStructure(cfg *Config, raw []serverEntryRaw) error {
	if cfg.Listen == "" {
		return fmt.Errorf("listen is required")
	}
	if cfg.PublicURL == "" {
		return fmt.Errorf("public_url is required")
	}
	if scheme := strings.SplitN(cfg.PublicURL, "://", 2)[0]; scheme != "ws" && scheme != "wss" {
		return fmt.Errorf("public_url must be a ws:// or wss:// URL")
	}
	if len(raw) == 0 {
		return fmt.Errorf("at least one server entry is required")
	}
	seen := make(map[string]bool, len(raw))
	cfg.Servers = make([]ServerEntry, 0, len(raw))
	for i := range raw {
		entry := raw[i]
		if !relayproto.ValidRelayID(entry.RelayID) {
			return fmt.Errorf("servers[%d]: relay_id must be rly_ plus 22 base64url characters", i)
		}
		if seen[entry.RelayID] {
			return fmt.Errorf("servers[%d]: relay_id %s… is enrolled twice", i, entry.RelayID[:12])
		}
		seen[entry.RelayID] = true
		hash, err := parseTokenHash(entry.TokenHash)
		if err != nil {
			return fmt.Errorf("servers[%d]: token_hash: %w", i, err)
		}
		cfg.Servers = append(cfg.Servers, ServerEntry{
			RelayID:   entry.RelayID,
			Name:      entry.Name,
			TokenHash: hash,
		})
	}
	if cfg.TLS != nil && (cfg.TLS.CertFile == "" || cfg.TLS.KeyFile == "") {
		return fmt.Errorf("tls: cert_file and key_file are both required")
	}
	switch cfg.Log.Level {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("log: level must be debug, info, warn, or error")
	}
	switch cfg.Log.Format {
	case "json", "text":
	default:
		return fmt.Errorf("log: format must be json or text")
	}
	return nil
}

// parseTokenHash decodes a `sha256:` + 64 lowercase hex token hash.
func parseTokenHash(raw string) ([32]byte, error) {
	var hash [32]byte
	encoded, ok := strings.CutPrefix(raw, "sha256:")
	if !ok || len(encoded) != 64 {
		return hash, fmt.Errorf("must be sha256: plus 64 lowercase hex characters")
	}
	for i := 0; i < len(encoded); i++ {
		c := encoded[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return hash, fmt.Errorf("must be sha256: plus 64 lowercase hex characters")
		}
	}
	decoded, err := hex.DecodeString(encoded)
	if err != nil {
		return hash, fmt.Errorf("must be sha256: plus 64 lowercase hex characters")
	}
	copy(hash[:], decoded)
	return hash, nil
}

// knownLimits are the accepted limits keys. A typo must fail the --check
// gate, not silently change a limit.
var knownLimits = map[string]bool{
	"max_streams_per_server": true, "max_streams_per_grant": true,
	"max_streams": true, "max_pending_connects": true,
	"connects_per_minute": true, "connect_burst": true,
	"max_grants_per_server": true, "max_control_bytes": true,
	"max_client_message_bytes": true, "handshake_timeout_ms": true,
	"no_progress_timeout_ms": true, "max_frame_size": true,
	"max_stream_buffer": true, "max_receive_buffer": true,
}

func parseLimits(raw map[string]any) (Limits, error) {
	limits := DefaultLimits()
	if raw == nil {
		return limits, nil
	}
	// A typo must fail the --check gate, not silently change a limit.
	for key := range raw {
		if !knownLimits[key] {
			return limits, fmt.Errorf("limits: unknown key %s", key)
		}
	}
	keys := make([]string, 0, len(raw))
	for key := range raw {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		number, ok := asLimitInt(raw[key])
		if !ok || number < 0 {
			return limits, fmt.Errorf("limits: %s must be a non-negative integer", key)
		}
		var err error
		switch key {
		case "max_streams_per_server":
			limits.MaxStreamsPerServer, err = limitOr(int(number), DefaultLimits().MaxStreamsPerServer)
		case "max_streams_per_grant":
			limits.MaxStreamsPerGrant, err = limitOr(int(number), DefaultLimits().MaxStreamsPerGrant)
		case "max_streams":
			limits.MaxStreams, err = limitOr(int(number), DefaultLimits().MaxStreams)
		case "max_pending_connects":
			limits.MaxPendingConnects, err = limitOr(int(number), DefaultLimits().MaxPendingConnects)
		case "connects_per_minute":
			limits.ConnectsPerMinute, err = limitOr(int(number), DefaultLimits().ConnectsPerMinute)
		case "connect_burst":
			limits.ConnectBurst, err = limitOr(int(number), DefaultLimits().ConnectBurst)
		case "max_grants_per_server":
			limits.MaxGrantsPerServer, err = limitOr(int(number), DefaultLimits().MaxGrantsPerServer)
		case "max_control_bytes":
			limits.MaxControlBytes, err = limitOr(int(number), DefaultLimits().MaxControlBytes)
		case "max_client_message_bytes":
			limits.MaxClientMessageBytes, err = limitOr(int(number), DefaultLimits().MaxClientMessageBytes)
		case "handshake_timeout_ms":
			limits.HandshakeTimeout, err = durationOr(number, DefaultLimits().HandshakeTimeout)
		case "no_progress_timeout_ms":
			limits.NoProgressTimeout, err = durationOr(number, DefaultLimits().NoProgressTimeout)
		case "max_frame_size":
			limits.SmuxMaxFrameSize, err = limitOr(int(number), DefaultLimits().SmuxMaxFrameSize)
		case "max_stream_buffer":
			limits.SmuxMaxStreamBuffer, err = limitOr(int(number), DefaultLimits().SmuxMaxStreamBuffer)
		case "max_receive_buffer":
			limits.SmuxMaxReceiveBuffer, err = limitOr(int(number), DefaultLimits().SmuxMaxReceiveBuffer)
		}
		if err != nil {
			return limits, fmt.Errorf("limits: %s: %w", key, err)
		}
	}
	if err := validateLimits(limits); err != nil {
		return limits, err
	}
	return limits, nil
}

// validateLimits refuses limits that could disable the relay's safety.
func validateLimits(limits Limits) error {
	if limits.MaxStreamsPerServer <= 0 || limits.MaxStreamsPerGrant <= 0 || limits.MaxStreams <= 0 ||
		limits.MaxPendingConnects <= 0 || limits.ConnectsPerMinute <= 0 || limits.ConnectBurst <= 0 ||
		limits.MaxGrantsPerServer <= 0 || limits.MaxControlBytes <= 0 || limits.MaxClientMessageBytes <= 0 ||
		limits.HandshakeTimeout <= 0 || limits.NoProgressTimeout <= 0 ||
		limits.SmuxMaxFrameSize <= 0 || limits.SmuxMaxStreamBuffer <= 0 || limits.SmuxMaxReceiveBuffer <= 0 {
		return fmt.Errorf("every limit must be positive")
	}
	if limits.MaxStreamsPerServer < limits.MaxStreamsPerGrant {
		return fmt.Errorf("max_streams_per_server may not be lower than max_streams_per_grant")
	}
	if limits.MaxStreams < limits.MaxStreamsPerServer {
		return fmt.Errorf("max_streams may not be lower than max_streams_per_server")
	}
	return nil
}

// asLimitInt accepts a JSON number from the parsed document tree.
func asLimitInt(value any) (int64, bool) {
	switch number := value.(type) {
	case json.Number:
		parsed, err := strconv.ParseInt(number.String(), 10, 64)
		return parsed, err == nil
	case float64:
		return int64(number), number == float64(int64(number))
	case int:
		return int64(number), true
	case int64:
		return number, true
	}
	return 0, false
}

// limitOr returns the configured value, or the documented default for zero.
func limitOr(value, fallback int) (int, error) {
	if value == 0 {
		return fallback, nil
	}
	return value, nil
}

func durationOr(value int64, fallback time.Duration) (time.Duration, error) {
	if value == 0 {
		return fallback, nil
	}
	return time.Duration(value) * time.Millisecond, nil
}
