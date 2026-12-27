// Package update implements Artemis's signed release verification and
// artifact download. The trust root is artemis-release.json signed with an
// offline Ed25519 key; artifacts carry both a streaming SHA-256 and a
// raw-digest Ed25519 signature compatible with MyGo's updater.
package update

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

const (
	// SchemaVersion is the artemis-release.json format version.
	SchemaVersion = 1

	// ManifestName and SignatureName are the fixed asset names published on
	// every release; clients fetch them from releases/latest/download so a
	// check never consumes GitHub's unauthenticated REST API quota.
	ManifestName  = "artemis-release.json"
	SignatureName = "artemis-release.json.sig"

	// KindMacOSApp, KindLinuxServer, KindAndroidAPK identify the artifact roles.
	KindMacOSApp    = "macos-app"
	KindLinuxServer = "linux-server"
	KindAndroidAPK  = "android-apk"

	// DefaultBaseURL is the public release manifest directory on GitHub.
	DefaultBaseURL = "https://github.com/ijkzen/artemis/releases/latest/download"
	// DefaultRepo is the owner/name repository hosting GitHub Releases.
	DefaultRepo = "ijkzen/artemis"

	// MaxManifestSize bounds artemis-release.json before signature parsing.
	MaxManifestSize = 1 << 20
	// MaxSignatureSize bounds the detached signature file.
	MaxSignatureSize = 64 << 10
	// MaxArtifactSize bounds any downloadable artifact (1 GiB).
	MaxArtifactSize = 1 << 30

	// TargetMacOSARM64, TargetMacOSX64, TargetLinuxAMD64, TargetLinuxARM64,
	// TargetAndroidARM64, TargetAndroidARM, TargetAndroidX86_64 are the
	// canonical artifact target keys.
	TargetMacOSARM64    = "darwin-arm64"
	TargetMacOSX64      = "darwin-amd64"
	TargetLinuxAMD64    = "linux-amd64"
	TargetLinuxARM64    = "linux-arm64"
	TargetAndroidARM64  = "android-arm64-v8a"
	TargetAndroidARM    = "android-armeabi-v7a"
	TargetAndroidX86_64 = "android-x86_64"
)

// domainPrefix separates manifest signatures from archive digest signatures
// so a signature produced for one can never verify the other.
var domainPrefix = []byte("artemis-release-v1\x00")

// publicKeyB64 is the base64 Ed25519 public key embedded at release link time
// with -ldflags "-X github.com/ijkzen/artemis/internal/update.publicKeyB64=...".
var publicKeyB64 string

// EmbeddedPublicKey returns the release public key linked into this binary,
// or "" when none was linked (development builds).
func EmbeddedPublicKey() string { return strings.TrimSpace(publicKeyB64) }

// Artifact binds one downloadable file to a target, kind, size, SHA-256 and
// detached signature over the raw SHA-256 digest.
type Artifact struct {
	Target    string `json:"target"`
	Kind      string `json:"kind"`
	File      string `json:"file"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	Signature string `json:"signature"`
}

// Manifest is the canonical release manifest.
type Manifest struct {
	Schema    int        `json:"schema"`
	Version   string     `json:"version"`
	Tag       string     `json:"tag"`
	Channel   string     `json:"channel"`
	Date      string     `json:"date"`
	KeyID     string     `json:"key_id"`
	Notes     string     `json:"notes,omitempty"`
	Artifacts []Artifact `json:"artifacts"`
}

// ArtifactFor returns the artifact for target and kind, or nil. Kind must
// match as well so a manifest can never substitute an APK for a server binary.
func (m *Manifest) ArtifactFor(target, kind string) *Artifact {
	for i := range m.Artifacts {
		if m.Artifacts[i].Target == target && m.Artifacts[i].Kind == kind {
			return &m.Artifacts[i]
		}
	}
	return nil
}

// TargetKind returns the expected artifact kind for a target key, or "".
func TargetKind(target string) string {
	switch target {
	case TargetMacOSARM64, TargetMacOSX64:
		return KindMacOSApp
	case TargetLinuxAMD64, TargetLinuxARM64:
		return KindLinuxServer
	case TargetAndroidARM64, TargetAndroidARM, TargetAndroidX86_64:
		return KindAndroidAPK
	default:
		return ""
	}
}

// AndroidTargetForGOARCH maps an Android process's runtime.GOARCH to its
// per-ABI APK manifest target, or "" when the architecture is unsupported.
func AndroidTargetForGOARCH(goarch string) string {
	switch goarch {
	case "arm64":
		return TargetAndroidARM64
	case "arm":
		return TargetAndroidARM
	case "amd64":
		return TargetAndroidX86_64
	default:
		return ""
	}
}

// ParsePublicKey decodes a base64 32-byte Ed25519 public key.
func ParsePublicKey(s string) (ed25519.PublicKey, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("invalid update public key")
	}
	return ed25519.PublicKey(b), nil
}

// ParsePrivateKey decodes a base64 64-byte Ed25519 private key.
func ParsePrivateKey(s string) (ed25519.PrivateKey, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil || len(b) != ed25519.PrivateKeySize {
		return nil, errors.New("invalid update private key")
	}
	return ed25519.PrivateKey(b), nil
}

// GenerateKeyPair returns a fresh Ed25519 key pair in base64 form.
func GenerateKeyPair() (pubB64, privB64 string, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("generate update key: %w", err)
	}
	return base64.StdEncoding.EncodeToString(pub), base64.StdEncoding.EncodeToString(priv), nil
}

// KeyID returns the 16-hex-character fingerprint prefix of pub.
func KeyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:8])
}

// MarshalCanonical serializes m deterministically: artifacts sorted by target
// and struct fields in declaration order, with no HTML escaping differences.
func MarshalCanonical(m Manifest) ([]byte, error) {
	m.Artifacts = append([]Artifact(nil), m.Artifacts...)
	sort.Slice(m.Artifacts, func(i, j int) bool { return m.Artifacts[i].Target < m.Artifacts[j].Target })
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return nil, fmt.Errorf("encode release manifest: %w", err)
	}
	// json.Encoder appends a newline; canonical bytes are newline-free.
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// SignManifest canonicalizes m and signs the domain-separated canonical bytes,
// returning the canonical JSON and base64 detached signature.
func SignManifest(m Manifest, priv ed25519.PrivateKey) (data []byte, sigB64 string, err error) {
	data, err = MarshalCanonical(m)
	if err != nil {
		return nil, "", err
	}
	msg := make([]byte, 0, len(domainPrefix)+len(data))
	msg = append(msg, domainPrefix...)
	msg = append(msg, data...)
	sig := ed25519.Sign(priv, msg)
	return data, base64.StdEncoding.EncodeToString(sig), nil
}

// VerifyManifest checks sigB64 over data before parsing anything, then
// validates schema, target/kind bindings, filenames, sizes, and encodings.
func VerifyManifest(data []byte, sigB64, pubB64 string) (*Manifest, error) {
	if len(data) == 0 || len(data) > MaxManifestSize {
		return nil, fmt.Errorf("release manifest size %d out of bounds", len(data))
	}
	pub, err := ParsePublicKey(pubB64)
	if err != nil {
		return nil, err
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sigB64))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return nil, errors.New("invalid release manifest signature encoding")
	}
	msg := make([]byte, 0, len(domainPrefix)+len(data))
	msg = append(msg, domainPrefix...)
	msg = append(msg, data...)
	if !ed25519.Verify(pub, msg, sig) {
		return nil, errors.New("release manifest signature verification failed")
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("decode release manifest: %w", err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Validate checks the already signature-verified manifest structure. Callers
// select and kind-check only their own artifact via ArtifactFor(target, kind).
func (m *Manifest) Validate() error {
	if m.Schema != SchemaVersion {
		return fmt.Errorf("unsupported release manifest schema %d", m.Schema)
	}
	if IsDevVersion(m.Version) || m.Version != NormalizeVersion(m.Version) {
		return fmt.Errorf("release manifest version %q is not a release semver", m.Version)
	}
	if m.Tag != "v"+m.Version {
		return fmt.Errorf("release tag %q does not match version %q", m.Tag, m.Version)
	}
	if !safePathToken(m.Tag) {
		return fmt.Errorf("unsafe release tag %q", m.Tag)
	}
	if strings.TrimSpace(m.Channel) == "" {
		return errors.New("release manifest channel is empty")
	}
	if len(m.Artifacts) == 0 {
		return errors.New("release manifest has no artifacts")
	}
	seen := make(map[string]bool, len(m.Artifacts))
	for _, a := range m.Artifacts {
		if a.Target == "" {
			return errors.New("artifact target is empty")
		}
		if seen[a.Target] {
			return fmt.Errorf("duplicate artifact target %q", a.Target)
		}
		seen[a.Target] = true
		// Deliberately do NOT enforce a global target/kind allowlist here:
		// one release manifest serves every platform, so a client must not
		// reject the whole manifest because of another platform's entry or a
		// target added after this binary was built. Callers select only their
		// own target with ArtifactFor(target, expectedKind), and Source.Download
		// enforces both target and kind again on download. BuildManifest
		// separately restricts published target keys via TargetKind.
		if !safeFileName(a.File) {
			return fmt.Errorf("unsafe artifact file name %q", a.File)
		}
		if a.Size <= 0 || a.Size > MaxArtifactSize {
			return fmt.Errorf("artifact %q size %d out of bounds", a.File, a.Size)
		}
		sum, err := hex.DecodeString(a.SHA256)
		if err != nil || len(sum) != sha256.Size || a.SHA256 != strings.ToLower(a.SHA256) {
			return fmt.Errorf("artifact %q has malformed sha256", a.File)
		}
		sig, err := base64.StdEncoding.DecodeString(a.Signature)
		if err != nil || len(sig) != ed25519.SignatureSize {
			return fmt.Errorf("artifact %q has malformed signature", a.File)
		}
	}
	return nil
}

// NewArtifact builds an Artifact signed with priv over the raw SHA-256 digest
// (identical to MyGo's archive signature format).
func NewArtifact(target, file string, size int64, shaSum []byte, priv ed25519.PrivateKey) Artifact {
	return Artifact{
		Target:    target,
		Kind:      TargetKind(target),
		File:      file,
		Size:      size,
		SHA256:    hex.EncodeToString(shaSum),
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, shaSum)),
	}
}

// VerifyArtifactSig verifies a raw SHA-256 digest signature in base64.
func VerifyArtifactSig(pub ed25519.PublicKey, shaSum []byte, sigB64 string) error {
	if len(pub) != ed25519.PublicKeySize || len(shaSum) != sha256.Size {
		return errors.New("invalid artifact public key or digest size")
	}
	sig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("invalid artifact signature encoding")
	}
	if !ed25519.Verify(pub, shaSum, sig) {
		return errors.New("artifact signature verification failed")
	}
	return nil
}

func safePathToken(s string) bool {
	if s == "" || strings.Contains(s, "..") {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

func safeFileName(s string) bool {
	return safePathToken(s) && s != "." && s != ".." && !strings.HasPrefix(s, "-") && !strings.Contains(s, "\\")
}
