package clientcore

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/update"
)

func (t *SSHTask) downloadSource() *update.Source {
	var src update.Source
	if t.opts.UpdateSource != nil {
		src = *t.opts.UpdateSource
	}
	if src.BaseURL == "" {
		if base := strings.TrimSpace(os.Getenv("ARTEMIS_UPDATE_BASE_URL")); base != "" {
			src.BaseURL = base
		}
	}
	if t.currentMirror != "" {
		src.BaseURL = t.currentMirror
	}
	return &src
}

func (t *SSHTask) checkTargetManifest(ctx context.Context, arch string) (*update.Manifest, string, error) {
	src := t.downloadSource()
	pub := src.PublicKey
	if pub == "" {
		pub = update.EmbeddedPublicKey()
	}
	if strings.TrimSpace(pub) == "" {
		// Fail closed before any network request when this client has no release
		// public key linked.
		return nil, "", &SSHError{Kind: SSHErrReleaseKeyMissing}
	}
	var targetKey string
	switch arch {
	case "amd64":
		targetKey = update.TargetLinuxAMD64
	case "arm64":
		targetKey = update.TargetLinuxARM64
	default:
		return nil, "", &SSHError{Kind: SSHErrUnsupportedArch, Detail: arch}
	}
	ctxCheck, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	m, err := src.Check(ctxCheck)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		return nil, "", &SSHError{Kind: SSHErrReleaseDownload, Detail: "manifest"}
	}
	a := m.ArtifactFor(targetKey, update.KindLinuxServer)
	if a == nil {
		return nil, "", &SSHError{Kind: SSHErrReleaseDownload, Detail: "linux_target_missing"}
	}
	return m, targetKey, nil
}

func (t *SSHTask) downloadLinuxBinary(ctx context.Context, m *update.Manifest, targetKey string) (string, error) {
	src := t.downloadSource()
	cacheDir := t.opts.CacheDir
	if cacheDir == "" {
		cacheDir = defaultSSHCacheDir()
	}
	t.setProgress(0, m.ArtifactFor(targetKey, update.KindLinuxServer).Size)
	var lastNotify time.Time
	path, err := src.Download(ctx, m, targetKey, update.KindLinuxServer, cacheDir, func(received, total int64) {
		now := time.Now()
		if received == total || now.Sub(lastNotify) >= 150*time.Millisecond {
			lastNotify = now
			t.setProgress(received, total)
		}
	})
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			return "", ctx.Err()
		}
		// Source.Download checks size, SHA-256 and Ed25519 signature before
		// publishing the file, and removes partial downloads on failure.
		return "", &SSHError{Kind: SSHErrReleaseVerify, Detail: "artifact", err: err}
	}
	return path, nil
}
