package clientcore

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
)

// SSHConnectSpec is one user-submitted SSH bootstrap request. Secrets live
// only in memory for the life of the task and are never persisted, logged, or
// formatted by String.
type SSHConnectSpec struct {
	Host string
	Port int // SSH port, default 22
	User string

	// AuthMode is "password" (default) or "key".
	AuthMode      string
	Password      string
	PrivateKeyPEM string
	KeyPassphrase string

	// ServerPort is the remote Artemis listener port, default 4096.
	ServerPort int
	// ExternalHost/ExternalPort describe how the client reaches the server's
	// HTTPS port when NAT maps it differently from the SSH host or port.
	ExternalHost string
	ExternalPort int
	// ProxyJump/ProxyCommand come from a selected SSH Config entry. ProxyJump is
	// resolved into JumpHops by the shell from the same config; ProxyCommand is
	// never executed by the pure-Go transport and fails closed with a reason.
	ProxyJump    string
	ProxyCommand string
	JumpHops     []SSHJumpHop
	// MirrorURL optionally points Source at a signed release mirror directory
	// instead of the default GitHub Releases feed. Signature verification still
	// uses the embedded release key.
	MirrorURL string
}

func (s SSHConnectSpec) String() string {
	return fmt.Sprintf("clientcore.SSHConnectSpec{Host:%q, Port:%d, User:%q, AuthMode:%q, ServerPort:%d, secrets:redacted}",
		s.Host, s.Port, s.User, s.AuthMode, s.ServerPort)
}

func (s SSHConnectSpec) GoString() string { return s.String() }

const (
	SSHAuthPassword = "password"
	SSHAuthKey      = "key"
)

// SSHStage names the coarse step a running task is in. UI maps each to msg().
const (
	SSHStageConnecting       = "connecting"
	SSHStageProbing          = "probing"
	SSHStageDownloading      = "downloading"
	SSHStageUploading        = "uploading"
	SSHStageInstalling       = "installing"
	SSHStageStarting         = "starting"
	SSHStageProbingDirect    = "probing_direct"
	SSHStageConfiguringRelay = "configuring_relay"
	SSHStagePairing          = "pairing"
	SSHStageDone             = "done"
	SSHStageFailed           = "failed"
	SSHStageCanceled         = "canceled"
)

// Prompt kinds exposed in SSHSnapshot.WaitingFor.
const (
	SSHPromptHostKey   = "host_key"
	SSHPromptOverwrite = "overwrite"
	SSHPromptKeyboard  = "keyboard"
	SSHPromptRelay     = "relay"
)

// SSHErrorKind classifies failures without exposing raw remote text as an
// instruction or a secret carrier. UI maps these to catalog messages.
type SSHErrorKind string

const (
	SSHErrInvalidSpec             SSHErrorKind = "invalid_spec"
	SSHErrUnsupportedOS           SSHErrorKind = "unsupported_os"
	SSHErrUnsupportedArch         SSHErrorKind = "unsupported_arch"
	SSHErrSSHUnreachable          SSHErrorKind = "ssh_unreachable"
	SSHErrSSHTimeout              SSHErrorKind = "ssh_timeout"
	SSHErrSSHAuth                 SSHErrorKind = "ssh_auth_failed"
	SSHErrHostKeyRejected         SSHErrorKind = "host_key_rejected"
	SSHErrHostKeyChanged          SSHErrorKind = "host_key_changed"
	SSHErrKeyPassphraseRequired   SSHErrorKind = "key_passphrase_required"
	SSHErrKeyPassphraseInvalid    SSHErrorKind = "key_passphrase_invalid"
	SSHErrReleaseKeyMissing       SSHErrorKind = "release_key_missing"
	SSHErrReleaseDownload         SSHErrorKind = "release_download_failed"
	SSHErrReleaseVerify           SSHErrorKind = "release_verify_failed"
	SSHErrPermissionDenied        SSHErrorKind = "permission_denied"
	SSHErrDiskSpace               SSHErrorKind = "disk_space"
	SSHErrPathInvalid             SSHErrorKind = "path_invalid"
	SSHErrDeployLocked            SSHErrorKind = "deploy_locked"
	SSHErrHashMismatch            SSHErrorKind = "hash_mismatch"
	SSHErrSizeMismatch            SSHErrorKind = "size_mismatch"
	SSHErrStageExec               SSHErrorKind = "stage_exec_failed"
	SSHErrPortInvalid             SSHErrorKind = "port_invalid"
	SSHErrStopTimeout             SSHErrorKind = "stop_timeout"
	SSHErrStartFailed             SSHErrorKind = "start_failed"
	SSHErrUnitConflict            SSHErrorKind = "unit_conflict"
	SSHErrStartTimeout            SSHErrorKind = "start_timeout"
	SSHErrTLSError                SSHErrorKind = "tls_mismatch"
	SSHErrProtocolIncompatible    SSHErrorKind = "protocol_incompatible"
	SSHErrPairFailed              SSHErrorKind = "pair_failed"
	SSHErrRelayEnrollDisabled     SSHErrorKind = "relay_enroll_disabled"
	SSHErrRelayEnrollUnauthorized SSHErrorKind = "relay_enroll_unauthorized"
	SSHErrRelayEnrollInvalid      SSHErrorKind = "relay_enroll_invalid"
	SSHErrRelayEnrollConflict     SSHErrorKind = "relay_enroll_conflict"
	SSHErrRelayInsecureURL        SSHErrorKind = "relay_insecure_url"
	SSHErrProxyCommand            SSHErrorKind = "proxy_command_unsupported"
	SSHErrRelayEnrollFailed       SSHErrorKind = "relay_enroll_failed"
	SSHErrRelayConfigFailed       SSHErrorKind = "relay_config_failed"
	SSHErrRelayUnavailable        SSHErrorKind = "relay_unavailable"
	SSHErrRelayProbeFailed        SSHErrorKind = "relay_probe_failed"
	SSHErrCanceled                SSHErrorKind = "canceled"
	SSHErrInternal                SSHErrorKind = "internal"
)

// SSHError carries a catalog-mappable kind and a sanitized, redacted detail.
type SSHError struct {
	Kind   SSHErrorKind
	Detail string
	err    error
}

func (e *SSHError) Error() string {
	if e.Detail != "" {
		return fmt.Sprintf("ssh bootstrap %s: %s", e.Kind, e.Detail)
	}
	return fmt.Sprintf("ssh bootstrap %s", e.Kind)
}

func (e *SSHError) Unwrap() error { return e.err }

// HostKeyPrompt is the first-use SSH host identity shown before any password
// or signature is sent.
type HostKeyPromptInfo struct {
	Address     string
	KeyType     string
	Fingerprint string // OpenSSH SHA256:... form
}

// OverwritePromptInfo describes an existing installation found on the host.
type OverwritePromptInfo struct {
	BinPath          string
	InstalledVersion string
	TargetVersion    string
	Running          bool
}

// SSHKeyboardQuestion is one keyboard-interactive prompt.
type SSHKeyboardQuestion struct {
	Prompt string
	Echo   bool
}

// SSHKeyboardPromptInfo is one keyboard-interactive round (2FA, PAM, etc.).
type SSHKeyboardPromptInfo struct {
	Name        string
	Instruction string
	Questions   []SSHKeyboardQuestion
}

// SSHRelayPromptInfo is shown after a direct network probe failed.
type SSHRelayPromptInfo struct {
	DirectURL        string
	ExistingRelayURL string
	// SuggestedRelayURL pre-fills the relay URL field from the current active
	// Server's configured relay (or the target's own stanza as fallback).
	SuggestedRelayURL string
}

// OverwriteDecision answers an overwrite prompt.
type OverwriteDecision int

const (
	OverwriteCancel  OverwriteDecision = iota
	OverwriteKeep                      // keep binary on disk, connect
	OverwriteReplace                   // overwrite binary, restart, connect
)

// SSHRelayAction is the user's choice on a failed direct probe.
const (
	SSHRelayUseRelay    = "relay"
	SSHRelayRetryDirect = "retry_direct"
)

// SSHRelayDecision answers a relay prompt.
type SSHRelayDecision struct {
	Action    string
	RelayURL  string
	EnrollKey string
	Name      string
	// RememberKey asks the client to remember the enrollment key in its
	// OS-backed secret store for future SSH relay bootstraps of this URL.
	RememberKey bool
}

// SSHPairedServer is the one-shot result handed to the shell's existing
// AddServer path. It never appears in SSHSnapshot.
type SSHPairedServer struct {
	Name        string
	Endpoint    string
	Pin         string
	Token       string
	DeviceID    string
	Link        ServerLinkKind
	RelayID     string
	RelayTicket string
}

// SSHSnapshot is safe to read from the UI thread every frame.
type SSHSnapshot struct {
	Stage          string
	WaitingFor     string
	PromptID       uint64
	HostKey        *HostKeyPromptInfo
	Overwrite      *OverwritePromptInfo
	Keyboard       *SSHKeyboardPromptInfo
	Relay          *SSHRelayPromptInfo
	ReceivedBytes  int64
	TotalBytes     int64
	ErrorKind      SSHErrorKind
	ErrorDetail    string
	TargetVersion  string
	DirectEndpoint string
}

// SSHRunHooks overrides interactive callbacks for callers that run the task
// without a polling UI. Nil uses the task's built-in response channels.
type SSHRunHooks struct {
	HostKey             func(ctx context.Context, p HostKeyPromptInfo) (bool, error)
	Overwrite           func(ctx context.Context, p OverwritePromptInfo) (OverwriteDecision, error)
	KeyboardInteractive func(ctx context.Context, p SSHKeyboardPromptInfo) ([]string, error)
	Relay               func(ctx context.Context, p SSHRelayPromptInfo) (SSHRelayDecision, error)
}

// SSHKnownHostsPathForRegistry places host keys beside the client registry.
func SSHKnownHostsPathForRegistry(registry *Registry) string {
	if registry == nil {
		return ""
	}
	registry.mu.Lock()
	path := registry.path
	registry.mu.Unlock()
	return filepath.Join(filepath.Dir(path), "ssh_known_hosts.json")
}

// ValidateSSHSpec normalizes convenience SSH strings (user@host:port, [v6])
// and rejects malformed local input before any network dial. The returned
// spec is safe to pass to NewSSHTask.
func ValidateSSHSpec(in SSHConnectSpec) (SSHConnectSpec, error) {
	spec := in
	spec.ProxyJump = strings.TrimSpace(spec.ProxyJump)
	if strings.EqualFold(spec.ProxyJump, "none") {
		spec.ProxyJump = ""
	}
	spec.ProxyCommand = strings.TrimSpace(spec.ProxyCommand)
	if strings.EqualFold(spec.ProxyCommand, "none") {
		spec.ProxyCommand = ""
	}
	spec.Host = strings.TrimSpace(spec.Host)
	spec.User = strings.TrimSpace(spec.User)
	spec.AuthMode = strings.TrimSpace(spec.AuthMode)
	if spec.AuthMode == "" {
		spec.AuthMode = SSHAuthPassword
	}
	if strings.Contains(spec.Host, "@") {
		at := strings.LastIndex(spec.Host, "@")
		prefix := strings.TrimSpace(spec.Host[:at])
		if prefix != "" {
			spec.User = prefix
		}
		spec.Host = strings.TrimSpace(spec.Host[at+1:])
	}
	if strings.HasPrefix(spec.Host, "[") && strings.Contains(spec.Host, "]:") {
		closeIdx := strings.LastIndex(spec.Host, "]")
		hostPart := strings.TrimPrefix(spec.Host[:closeIdx], "[")
		portPart := spec.Host[closeIdx+2:]
		p, err := strconv.Atoi(portPart)
		if err != nil {
			return SSHConnectSpec{}, &SSHError{Kind: SSHErrInvalidSpec, Detail: "port"}
		}
		if spec.Port == 0 || spec.Port == 22 {
			spec.Port = p
		}
		spec.Host = hostPart
	} else if strings.Count(spec.Host, ":") == 1 {
		h, p, ok := strings.Cut(spec.Host, ":")
		if ok {
			port, err := strconv.Atoi(p)
			if err != nil {
				return SSHConnectSpec{}, &SSHError{Kind: SSHErrInvalidSpec, Detail: "port"}
			}
			if spec.Port == 0 || spec.Port == 22 {
				spec.Port = port
			}
			spec.Host = h
		}
	}
	spec.Host = strings.TrimPrefix(strings.TrimSuffix(spec.Host, "]"), "[")
	spec.ExternalHost = strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(spec.ExternalHost), "]"), "[")
	if spec.Port == 0 {
		spec.Port = 22
	}
	if spec.ServerPort == 0 {
		spec.ServerPort = 4096
	}
	if err := validSSHHost(spec.Host, false); err != nil {
		return SSHConnectSpec{}, &SSHError{Kind: SSHErrInvalidSpec, Detail: "host", err: err}
	}
	if spec.ExternalHost != "" {
		if err := validSSHHost(spec.ExternalHost, true); err != nil {
			return SSHConnectSpec{}, &SSHError{Kind: SSHErrInvalidSpec, Detail: "external_host", err: err}
		}
	}
	if err := validSSHUser(spec.User); err != nil {
		return SSHConnectSpec{}, &SSHError{Kind: SSHErrInvalidSpec, Detail: "user", err: err}
	}
	if spec.Port < 1 || spec.Port > 65535 || spec.ServerPort < 1 || spec.ServerPort > 65535 ||
		spec.ExternalPort < 0 || spec.ExternalPort > 65535 {
		return SSHConnectSpec{}, &SSHError{Kind: SSHErrInvalidSpec, Detail: "port"}
	}
	if spec.MirrorURL != "" {
		u, err := url.Parse(strings.TrimSpace(spec.MirrorURL))
		schemeOK := err == nil && (u.Scheme == "https" || (u.Scheme == "http" && isLoopbackHostname(u.Hostname())))
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !schemeOK {
			return SSHConnectSpec{}, &SSHError{Kind: SSHErrInvalidSpec, Detail: "mirror_url"}
		}
		spec.MirrorURL = strings.TrimRight(u.String(), "/")
	}
	if spec.ProxyCommand != "" {
		return SSHConnectSpec{}, &SSHError{Kind: SSHErrProxyCommand}
	}
	for _, hop := range spec.JumpHops {
		if err := validSSHHost(hop.Host, true); err != nil {
			return SSHConnectSpec{}, &SSHError{Kind: SSHErrInvalidSpec, Detail: "proxy_jump"}
		}
		if hop.Port < 1 || hop.Port > 65535 {
			return SSHConnectSpec{}, &SSHError{Kind: SSHErrInvalidSpec, Detail: "proxy_jump_port"}
		}
		if hop.User != "" {
			if err := validSSHUser(hop.User); err != nil {
				return SSHConnectSpec{}, &SSHError{Kind: SSHErrInvalidSpec, Detail: "proxy_jump_user"}
			}
		}
	}
	switch spec.AuthMode {
	case SSHAuthPassword:
		if spec.Password == "" {
			return SSHConnectSpec{}, &SSHError{Kind: SSHErrInvalidSpec, Detail: "password"}
		}
	case SSHAuthKey:
		if strings.TrimSpace(spec.PrivateKeyPEM) == "" {
			return SSHConnectSpec{}, &SSHError{Kind: SSHErrInvalidSpec, Detail: "private_key"}
		}
	default:
		return SSHConnectSpec{}, &SSHError{Kind: SSHErrInvalidSpec, Detail: "auth_mode"}
	}
	return spec, nil
}

func validSSHHost(host string, rejectWildcard bool) error {
	if host == "" || len(host) > 253 {
		return errors.New("host length out of range")
	}
	for _, r := range host {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return errors.New("host contains whitespace or control characters")
		}
	}
	if strings.ContainsAny(host, `/\@?#[]`) {
		return errors.New("host contains reserved URL or shell characters")
	}
	if rejectWildcard && (host == "0.0.0.0" || host == "::") {
		return errors.New("wildcard address is not a client destination")
	}
	return nil
}

func validSSHUser(user string) error {
	if user == "" || len(user) > 64 {
		return errors.New("username length out of range")
	}
	for _, r := range user {
		if unicode.IsControl(r) || unicode.IsSpace(r) || r == ':' {
			return errors.New("invalid username character")
		}
	}
	return nil
}

func isLoopbackHostname(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// SSHDirectCandidate formats the HTTPS base URL a client probes for direct
// connectivity.
func SSHDirectCandidate(spec SSHConnectSpec, actualPort int) (string, error) {
	host := spec.ExternalHost
	if host == "" {
		host = spec.Host
	}
	port := actualPort
	if spec.ExternalPort > 0 {
		port = spec.ExternalPort
	}
	if err := validSSHHost(host, true); err != nil || port < 1 || port > 65535 {
		return "", &SSHError{Kind: SSHErrInvalidSpec, Detail: "direct_endpoint"}
	}
	return "https://" + net.JoinHostPort(host, strconv.Itoa(port)), nil
}

// FormatSSHRelayInvite encodes relay URL + enrollment key as one pasteable URI.
func FormatSSHRelayInvite(relayURL, enrollKey string) (string, error) {
	norm, _, err := ValidateSSHRelayEnrollURL(relayURL)
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(enrollKey)
	if len(key) < 16 {
		return "", &SSHError{Kind: SSHErrRelayEnrollInvalid, Detail: "enrollment_key"}
	}
	q := url.Values{"url": {norm}, "token": {key}}
	return "artemis://relay-enroll?" + q.Encode(), nil
}

// ParseSSHRelayInput accepts either a plain relay URL or a relay-enroll invite
// and returns the split fields without dialing anything.
func ParseSSHRelayInput(input, enrollKey string) (relayURL, key string, err error) {
	raw := strings.TrimSpace(input)
	if strings.HasPrefix(strings.ToLower(raw), "artemis://") {
		u, parseErr := url.Parse(raw)
		if parseErr != nil || u.Scheme != "artemis" || u.Host != "relay-enroll" ||
			(u.Path != "" && u.Path != "/") || u.User != nil || u.Fragment != "" || u.Opaque != "" {
			return "", "", &SSHError{Kind: SSHErrRelayEnrollInvalid, Detail: "invite"}
		}
		q := u.Query()
		if len(q) != 2 || len(q["url"]) != 1 || len(q["token"]) != 1 {
			return "", "", &SSHError{Kind: SSHErrRelayEnrollInvalid, Detail: "invite_fields"}
		}
		raw = strings.TrimSpace(q.Get("url"))
		enrollKey = q.Get("token")
	}
	norm, _, err := ValidateSSHRelayEnrollURL(raw)
	if err != nil {
		return "", "", err
	}
	key = strings.TrimSpace(enrollKey)
	if len(key) < 16 || strings.ContainsAny(key, "\r\n\x00") {
		return "", "", &SSHError{Kind: SSHErrRelayEnrollInvalid, Detail: "enrollment_key"}
	}
	return norm, key, nil
}

func defaultSSHCacheDir() string {
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "artemis", "ssh-bootstrap")
}

func (s *SSHTask) addSecrets(secrets ...string) {
	for _, v := range secrets {
		if len(v) >= 6 {
			s.secretVals = append(s.secretVals, v)
		}
	}
}

func redactSSHText(raw string, secrets []string) string {
	// Strip CSI/OSC escape sequences before control-rune filtering.
	var b strings.Builder
	b.Grow(len(raw))
	state := 0 // 0 normal, 1 after ESC, 2 CSI body, 3 OSC body, 4 OSC ESC seen
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch state {
		case 0:
			if c == 0x1b {
				state = 1
				continue
			}
			if c < 0x20 || c == 0x7f {
				if c == '\n' || c == '\t' {
					b.WriteByte(' ')
				}
				continue
			}
			b.WriteByte(c)
		case 1:
			switch c {
			case '[':
				state = 2
			case ']':
				state = 3
			default:
				state = 0
			}
		case 2:
			if c >= 0x40 && c <= 0x7e {
				state = 0
			}
		case 3:
			switch c {
			case 0x07:
				state = 0
			case 0x1b:
				state = 4
			}
		case 4:
			if c == '\\' {
				state = 0
			} else {
				state = 3
			}
		}
	}
	s := strings.ToValidUTF8(b.String(), "\uFFFD")
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsControl(r):
			return -1
		case r == '\u200e' || r == '\u200f' || r == '\u202a' || r == '\u202e' || r == '\u2066' || r == '\u2069':
			return -1
		default:
			return r
		}
	}, s)
	for _, secret := range secrets {
		if len(secret) >= 6 {
			s = strings.ReplaceAll(s, secret, "[redacted]")
		}
	}
	runes := []rune(strings.TrimSpace(s))
	if len(runes) > 512 {
		s = string(runes[:512]) + "…"
	} else {
		s = string(runes)
	}
	return s
}
