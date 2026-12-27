package clientui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/ijkzen/artemis/internal/clientcore"
)

// SSHTaskRunner is the surface both shells drive; *clientcore.SSHTask
// satisfies it and tests substitute deterministic fakes.
type SSHTaskRunner interface {
	Snapshot() clientcore.SSHSnapshot
	Run(context.Context) (*clientcore.SSHPairedServer, error)
	Cancel()
	RespondHostKey(uint64, bool) bool
	RespondOverwrite(uint64, clientcore.OverwriteDecision) bool
	RespondKeyboard(uint64, []string) bool
	RespondRelay(uint64, clientcore.SSHRelayDecision) bool
}

// SSHFormDraft holds UI-bound string fields for the SSH bootstrap dialog.
// Secrets stay memory-only and are cleared on close/completion.
type SSHFormDraft struct {
	Host          string
	Port          string
	User          string
	AuthMode      string
	Password      string
	PrivateKeyPEM string
	KeyFileName   string
	Passphrase    string
	ServerPort    string
	ExternalHost  string
	ExternalPort  string
	MirrorURL     string
	ProxyJump     string
	ProxyCommand  string
	AdvancedOpen  bool
}

func NewSSHFormDraft(defaultUser string) SSHFormDraft {
	return SSHFormDraft{
		Port: "22", User: defaultUser, AuthMode: clientcore.SSHAuthPassword,
		ServerPort: "4096",
	}
}

func (f *SSHFormDraft) ClearSecrets() {
	f.Password = ""
	f.PrivateKeyPEM = ""
	f.Passphrase = ""
}

func (f *SSHFormDraft) Complete() bool {
	if strings.TrimSpace(f.Host) == "" || strings.TrimSpace(f.User) == "" ||
		strings.TrimSpace(f.Port) == "" || strings.TrimSpace(f.ServerPort) == "" {
		return false
	}
	if f.AuthMode == clientcore.SSHAuthKey {
		return strings.TrimSpace(f.PrivateKeyPEM) != ""
	}
	return f.Password != ""
}

func parseFormPort(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 5 {
		return 0, false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	return n, err == nil
}

// Spec converts the draft to a validated clientcore spec. Errors of kind
// invalid_spec carry Detail naming the offending field key ("port",
// "server_port", etc.) for inline focus and messaging.
func (f *SSHFormDraft) Spec() (clientcore.SSHConnectSpec, error) {
	sshPort, ok := parseFormPort(f.Port)
	if !ok {
		return clientcore.SSHConnectSpec{}, &clientcore.SSHError{Kind: clientcore.SSHErrInvalidSpec, Detail: "port"}
	}
	serverPort, ok := parseFormPort(f.ServerPort)
	if !ok {
		return clientcore.SSHConnectSpec{}, &clientcore.SSHError{Kind: clientcore.SSHErrInvalidSpec, Detail: "server_port"}
	}
	externalPort := 0
	if strings.TrimSpace(f.ExternalPort) != "" {
		externalPort, ok = parseFormPort(f.ExternalPort)
		if !ok {
			return clientcore.SSHConnectSpec{}, &clientcore.SSHError{Kind: clientcore.SSHErrInvalidSpec, Detail: "external_port"}
		}
	}
	spec, err := clientcore.ValidateSSHSpec(clientcore.SSHConnectSpec{
		Host: f.Host, Port: sshPort, User: f.User, AuthMode: f.AuthMode,
		Password: f.Password, PrivateKeyPEM: f.PrivateKeyPEM, KeyPassphrase: f.Passphrase,
		ServerPort: serverPort, ExternalHost: f.ExternalHost, ExternalPort: externalPort,
		MirrorURL: f.MirrorURL, ProxyJump: f.ProxyJump, ProxyCommand: f.ProxyCommand,
	})
	if err != nil {
		var se *clientcore.SSHError
		if errors.As(err, &se) && se.Kind == clientcore.SSHErrInvalidSpec && se.Detail == "password" {
			return clientcore.SSHConnectSpec{}, &clientcore.SSHError{Kind: se.Kind, Detail: "password"}
		}
		return clientcore.SSHConnectSpec{}, err
	}
	return spec, nil
}

// ReadSSHPrivateKeyFile reads a user-picked private key (regular file, 1..64
// KiB) and removes mobile temporary copies when removeCopy is true. The
// caller decides removeCopy from its build target, never user input.
func ReadSSHPrivateKeyFile(path string, removeCopy bool) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("no key file selected")
	}
	if removeCopy {
		defer func() { _ = os.Remove(path) }()
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("key path is not a regular file")
	}
	if info.Size() <= 0 || info.Size() > 64<<10 {
		return "", errors.New("key file size out of range")
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 || len(data) > 64<<10 {
		return "", errors.New("read key file failed")
	}
	return string(data), nil
}

func SSHStageLabel(c *ui.Context, stage string) string {
	switch stage {
	case clientcore.SSHStageConnecting:
		return msg(c, "settings.ssh.stage.connecting", nil)
	case clientcore.SSHStageProbing:
		return msg(c, "settings.ssh.stage.probing", nil)
	case clientcore.SSHStageDownloading:
		return msg(c, "settings.ssh.stage.downloading", nil)
	case clientcore.SSHStageUploading:
		return msg(c, "settings.ssh.stage.uploading", nil)
	case clientcore.SSHStageInstalling:
		return msg(c, "settings.ssh.stage.installing", nil)
	case clientcore.SSHStageStarting:
		return msg(c, "settings.ssh.stage.starting", nil)
	case clientcore.SSHStageProbingDirect:
		return msg(c, "settings.ssh.stage.probingDirect", nil)
	case clientcore.SSHStageConfiguringRelay:
		return msg(c, "settings.ssh.stage.configuringRelay", nil)
	case clientcore.SSHStagePairing:
		return msg(c, "settings.ssh.stage.pairing", nil)
	case clientcore.SSHStageDone:
		return msg(c, "settings.ssh.stage.done", nil)
	default:
		return msg(c, "settings.ssh.stage.working", nil)
	}
}

func SSHErrorText(c *ui.Context, kind clientcore.SSHErrorKind, detail string) string {
	if kind == "" {
		return ""
	}
	switch kind {
	case clientcore.SSHErrInvalidSpec:
		switch detail {
		case "host":
			return msg(c, "settings.ssh.err.fieldHost", nil)
		case "port", "external_port":
			return msg(c, "settings.ssh.err.fieldPort", nil)
		case "server_port":
			return msg(c, "settings.ssh.err.fieldServerPort", nil)
		case "user":
			return msg(c, "settings.ssh.err.fieldUser", nil)
		case "password":
			return msg(c, "settings.ssh.err.fieldPassword", nil)
		case "private_key":
			return msg(c, "settings.ssh.err.fieldPrivateKey", nil)
		case "mirror_url":
			return msg(c, "settings.ssh.err.fieldMirror", nil)
		case "proxy_jump", "proxy_jump_port", "proxy_jump_user":
			return msg(c, "settings.ssh.err.fieldProxyJump", nil)
		}
		return msg(c, "settings.ssh.err.invalidSpec", map[string]any{"detail": detail})
	case clientcore.SSHErrUnsupportedOS:
		return msg(c, "settings.ssh.err.unsupportedOS", map[string]any{"detail": detail})
	case clientcore.SSHErrUnsupportedArch:
		return msg(c, "settings.ssh.err.unsupportedArch", map[string]any{"detail": detail})
	case clientcore.SSHErrSSHUnreachable:
		return msg(c, "settings.ssh.err.sshUnreachable", map[string]any{"detail": detail})
	case clientcore.SSHErrSSHTimeout:
		return msg(c, "settings.ssh.err.sshTimeout", map[string]any{"detail": detail})
	case clientcore.SSHErrSSHAuth:
		return msg(c, "settings.ssh.err.sshAuth", map[string]any{"detail": detail})
	case clientcore.SSHErrHostKeyRejected:
		return msg(c, "settings.ssh.err.hostKeyRejected", nil)
	case clientcore.SSHErrHostKeyChanged:
		return msg(c, "settings.ssh.err.hostKeyChanged", map[string]any{"detail": detail})
	case clientcore.SSHErrKeyPassphraseRequired:
		return msg(c, "settings.ssh.err.passphraseRequired", nil)
	case clientcore.SSHErrKeyPassphraseInvalid:
		return msg(c, "settings.ssh.err.passphraseInvalid", nil)
	case clientcore.SSHErrReleaseKeyMissing:
		return msg(c, "settings.ssh.err.releaseKeyMissing", nil)
	case clientcore.SSHErrReleaseDownload, clientcore.SSHErrReleaseVerify:
		return msg(c, "settings.ssh.err.releaseDownload", map[string]any{"detail": detail})
	case clientcore.SSHErrPermissionDenied:
		return msg(c, "settings.ssh.err.permissionDenied", map[string]any{"detail": detail})
	case clientcore.SSHErrDiskSpace:
		return msg(c, "settings.ssh.err.diskSpace", map[string]any{"detail": detail})
	case clientcore.SSHErrPathInvalid:
		return msg(c, "settings.ssh.err.pathInvalid", map[string]any{"detail": detail})
	case clientcore.SSHErrDeployLocked:
		return msg(c, "settings.ssh.err.deployLocked", nil)
	case clientcore.SSHErrHashMismatch:
		return msg(c, "settings.ssh.err.hashMismatch", nil)
	case clientcore.SSHErrSizeMismatch:
		return msg(c, "settings.ssh.err.sizeMismatch", nil)
	case clientcore.SSHErrStageExec:
		return msg(c, "settings.ssh.err.stageExec", nil)
	case clientcore.SSHErrPortInvalid:
		return msg(c, "settings.ssh.err.fieldPort", nil)
	case clientcore.SSHErrStopTimeout, clientcore.SSHErrStartFailed, clientcore.SSHErrStartTimeout:
		return msg(c, "settings.ssh.err.startFailed", map[string]any{"detail": detail})
	case clientcore.SSHErrUnitConflict:
		return msg(c, "settings.ssh.err.unitConflict", nil)
	case clientcore.SSHErrTLSError:
		return msg(c, "settings.ssh.err.tlsMismatch", map[string]any{"detail": detail})
	case clientcore.SSHErrProtocolIncompatible:
		return msg(c, "settings.ssh.err.protocolIncompatible", nil)
	case clientcore.SSHErrPairFailed:
		return msg(c, "settings.ssh.err.pairFailed", map[string]any{"detail": detail})
	case clientcore.SSHErrRelayEnrollDisabled:
		return msg(c, "settings.ssh.err.relayEnrollDisabled", nil)
	case clientcore.SSHErrRelayEnrollUnauthorized:
		return msg(c, "settings.ssh.err.relayEnrollUnauthorized", nil)
	case clientcore.SSHErrRelayEnrollInvalid:
		return msg(c, "settings.ssh.err.relayEnrollInvalid", map[string]any{"detail": detail})
	case clientcore.SSHErrRelayEnrollConflict:
		return msg(c, "settings.ssh.err.relayEnrollConflict", nil)
	case clientcore.SSHErrRelayInsecureURL:
		return msg(c, "settings.ssh.err.relayInsecureURL", nil)
	case clientcore.SSHErrProxyCommand:
		return msg(c, "settings.ssh.err.proxyCommand", nil)
	case clientcore.SSHErrRelayEnrollFailed:
		return msg(c, "settings.ssh.err.relayEnrollFailed", map[string]any{"detail": detail})
	case clientcore.SSHErrRelayConfigFailed:
		return msg(c, "settings.ssh.err.relayConfigFailed", map[string]any{"detail": detail})
	case clientcore.SSHErrRelayUnavailable, clientcore.SSHErrRelayProbeFailed:
		return msg(c, "settings.ssh.err.relayUnavailable", map[string]any{"detail": detail})
	case clientcore.SSHErrCanceled:
		return msg(c, "settings.ssh.err.canceled", nil)
	default:
		return msg(c, "settings.ssh.err.internal", map[string]any{"detail": detail})
	}
}

func SSHProgressText(c *ui.Context, received, total int64) string {
	mb := func(n int64) string {
		return fmt.Sprintf("%.1f", float64(n)/(1024*1024))
	}
	if total > 0 {
		return msg(c, "settings.ssh.progressBytes", map[string]any{"done": mb(received), "total": mb(total)})
	}
	return msg(c, "settings.ssh.progressBytesOpen", map[string]any{"done": mb(received)})
}
