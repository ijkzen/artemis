package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

const (
	headerTimeout    = 30 * time.Second
	stallTimeout     = 60 * time.Second
	defaultUserAgent = "artemis-updater"
)

// Source locates and downloads signed release manifests and artifacts.
// The zero value uses DefaultBaseURL, GitHub tag-pinned asset URLs, and the
// embedded public key.
type Source struct {
	// BaseURL is the directory serving artemis-release.json and .sig.
	BaseURL string
	// AssetURL maps (tag, file) to the artifact download URL. When nil, custom
	// BaseURLs serve artifacts from BaseURL/<file> (mirror directory layout)
	// and the default BaseURL uses GitHub's /releases/download/<tag>/<file> URL.
	AssetURL func(tag, file string) string
	// HTTPClient overrides the transport; nil uses NewHTTPClient().
	HTTPClient *http.Client
	// Mirrors overrides DefaultGitHubMirrors for fallback fetches when the
	// default GitHub URLs fail (nil uses DefaultGitHubMirrors or
	// ARTEMIS_UPDATE_MIRRORS; an explicit empty slice disables mirrors).
	// Mirrors are ignored when a custom BaseURL is set.
	Mirrors []string
	// PublicKey is the base64 Ed25519 public key; empty uses EmbeddedPublicKey().
	PublicKey string
	// UserAgent is sent on requests and sanitized to printable ASCII.
	UserAgent string
}

// NewHTTPClient builds an HTTP client with proxy support, bounded header wait,
// and a redirect policy that refuses HTTPS-to-HTTP downgrades. Proxy order is:
// explicit *_PROXY environment variables first, then (on macOS) the system
// proxy from SystemConfiguration, cached for 30s and honoring ExceptionsList.
// NO_PROXY and loopback always bypass.
func NewHTTPClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	resolver := newSystemProxyResolver(platformProxyLookup(), time.Now)
	tr.Proxy = resolver.proxyFor
	tr.TLSHandshakeTimeout = 15 * time.Second
	return &http.Client{Transport: tr, CheckRedirect: checkRedirect}
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("update request stopped after 10 redirects")
	}
	if err := checkScheme(req.URL); err != nil {
		return err
	}
	if req.URL.Scheme == "http" && via[0].URL.Scheme == "https" {
		return errors.New("refusing HTTPS downgrade to plain HTTP redirect")
	}
	return nil
}

func checkScheme(u *url.URL) error {
	if u.Scheme == "https" {
		return nil
	}
	if u.Scheme == "http" && isLoopbackHost(u.Hostname()) {
		return nil
	}
	return fmt.Errorf("refusing non-HTTPS update URL %s", u.Redacted())
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Source) baseURL() string {
	if b := strings.TrimRight(strings.TrimSpace(s.BaseURL), "/"); b != "" {
		return b
	}
	return DefaultBaseURL
}

func (s *Source) publicKey() string {
	if p := strings.TrimSpace(s.PublicKey); p != "" {
		return p
	}
	return EmbeddedPublicKey()
}

func (s *Source) userAgent() string {
	ua := s.UserAgent
	if ua == "" {
		return defaultUserAgent
	}
	for i := 0; i < len(ua); i++ {
		if ua[i] < 0x21 || ua[i] > 0x7e {
			return defaultUserAgent
		}
	}
	return ua
}

var sharedHTTPClient = NewHTTPClient()

func (s *Source) httpClient() *http.Client {
	if s.HTTPClient != nil {
		return s.HTTPClient
	}
	return sharedHTTPClient
}

func (s *Source) assetURL(tag, file string) string {
	if s.AssetURL != nil {
		return s.AssetURL(tag, file)
	}
	if s.baseURL() == DefaultBaseURL {
		return "https://github.com/" + DefaultRepo + "/releases/download/" + url.PathEscape(tag) + "/" + url.PathEscape(file)
	}
	return s.baseURL() + "/" + url.PathEscape(file)
}

// AssetURLFor returns the download URL for an artifact of manifest m.
func (s *Source) AssetURLFor(m *Manifest, a *Artifact) string {
	return s.assetURL(m.Tag, a.File)
}

// Check fetches the signature and manifest from the latest release and
// verifies the signature before parsing any field. With the default GitHub
// source it tries github.com directly first, then public mirrors in order
// until one yields a manifest that passes signature verification. A mirror
// returning an HTML page, HTTP error, or forged manifest is treated like any
// other failure and skipped for the next candidate.
func (s *Source) Check(ctx context.Context) (*Manifest, error) {
	bases := s.checkBaseURLs()
	client := s.httpClient()
	if len(bases) == 1 {
		return s.checkFrom(ctx, client, bases[0])
	}
	errs := make([]string, 0, len(bases))
	for _, base := range bases {
		m, err := s.checkFrom(ctx, client, base)
		if err == nil {
			return m, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		errs = append(errs, sourceTag(base)+": "+err.Error())
	}
	return nil, fmt.Errorf("fetch signed release manifest failed on all %d sources: %s", len(bases), strings.Join(errs, "; "))
}

func (s *Source) checkFrom(ctx context.Context, client *http.Client, base string) (*Manifest, error) {
	sigBytes, err := s.getBounded(ctx, client, base+"/"+SignatureName, MaxSignatureSize)
	if err != nil {
		return nil, fmt.Errorf("fetch release signature: %w", err)
	}
	data, err := s.getBounded(ctx, client, base+"/"+ManifestName, MaxManifestSize)
	if err != nil {
		return nil, fmt.Errorf("fetch release manifest: %w", err)
	}
	m, err := VerifyManifest(data, string(sigBytes), s.publicKey())
	if err != nil {
		return nil, err
	}
	return m, nil
}

func (s *Source) getBounded(ctx context.Context, client *http.Client, rawURL string, limit int64) ([]byte, error) {
	rc, err := s.open(ctx, client, rawURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("response from %s exceeds %d bytes", rawURL, limit)
	}
	return b, nil
}

// Open fetches a manifest-named artifact URL as a stream with stall timeouts
// and scheme/redirect checks. It satisfies the download side of MyGo's
// UpdateSource as well as internal artifact downloads. For official GitHub
// URLs on the default source, unreachable or non-200 responses fall back to
// public mirrors in order (MyGo's installer still verifies the archive size
// and Ed25519 signature over the returned stream).
func (s *Source) Open(ctx context.Context, rawURL string) (io.ReadCloser, error) {
	urls := s.assetCandidates(rawURL)
	client := s.httpClient()
	if len(urls) == 1 {
		return s.open(ctx, client, urls[0])
	}
	errs := make([]string, 0, len(urls))
	for _, u := range urls {
		rc, err := s.open(ctx, client, u)
		if err == nil {
			return rc, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		errs = append(errs, sourceTag(u)+": "+err.Error())
	}
	return nil, fmt.Errorf("open artifact failed on all %d sources: %s", len(urls), strings.Join(errs, "; "))
}

func (s *Source) open(ctx context.Context, client *http.Client, rawURL string) (io.ReadCloser, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("parse update URL: %w", err)
	}
	if err := checkScheme(u); err != nil {
		return nil, err
	}
	// Per-attempt context cancels the body when stalled; header timer is
	// cancelled as soon as headers arrive or the body closes.
	reqCtx, cancel := context.WithCancel(ctx)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("User-Agent", s.userAgent())
	timer := time.AfterFunc(headerTimeout, func() { cancel() })
	resp, err := client.Do(req)
	if !timer.Stop() {
		// The timer already fired; treat as a header timeout even if a late
		// response slipped in.
		if err == nil {
			_ = resp.Body.Close()
		}
		cancel()
		return nil, fmt.Errorf("GET %s: headers timed out after %v", rawURL, headerTimeout)
	}
	if err != nil {
		cancel()
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		cancel()
		return nil, fmt.Errorf("GET %s: status %s", rawURL, resp.Status)
	}
	return newStalledBody(resp.Body, cancel, stallTimeout), nil
}

// Download fetches the artifact for target and kind, verifies size, SHA-256,
// and the raw-digest Ed25519 signature, and atomically renames it into
// dstDir/<artifact.File>. An already complete verified file in dstDir is
// reused without re-downloading. Partial downloads are always removed.
// When official GitHub fails (network error, non-200, stall, or failed
// size/hash/signature check), public mirrors are tried in order; progress is
// reported per attempt and may restart from 0 when moving to a mirror.
func (s *Source) Download(ctx context.Context, m *Manifest, target, kind, dstDir string, progress func(received, total int64)) (string, error) {
	a := m.ArtifactFor(target, kind)
	if a == nil {
		return "", fmt.Errorf("release %s has no artifact for target %s kind %s", m.Version, target, kind)
	}
	if err := os.MkdirAll(dstDir, 0o700); err != nil {
		return "", fmt.Errorf("create update download dir: %w", err)
	}
	final := filepath.Join(dstDir, a.File)
	if err := verifyLocalFile(final, a, s.publicKey()); err == nil {
		return final, nil
	}
	_ = os.Remove(final)

	urls := s.assetCandidates(s.assetURL(m.Tag, a.File))
	if len(urls) == 1 {
		return s.downloadFrom(ctx, urls[0], a, kind, dstDir, progress)
	}
	errs := make([]string, 0, len(urls))
	for _, u := range urls {
		path, err := s.downloadFrom(ctx, u, a, kind, dstDir, progress)
		if err == nil {
			return path, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		errs = append(errs, sourceTag(u)+": "+err.Error())
	}
	return "", fmt.Errorf("download artifact %s failed on all %d sources: %s", a.File, len(urls), strings.Join(errs, "; "))
}

func (s *Source) downloadFrom(ctx context.Context, rawURL string, a *Artifact, kind, dstDir string, progress func(received, total int64)) (string, error) {
	final := filepath.Join(dstDir, a.File)
	tmp, err := os.CreateTemp(dstDir, ".update-part-*")
	if err != nil {
		return "", fmt.Errorf("create temp download file: %w", err)
	}
	tmpPath := tmp.Name()
	keep := false
	defer func() {
		_ = tmp.Close()
		if !keep {
			_ = os.Remove(tmpPath)
		}
	}()

	rc, err := s.open(ctx, s.httpClient(), rawURL)
	if err != nil {
		return "", err
	}
	defer func() { _ = rc.Close() }()

	h := sha256.New()
	buf := make([]byte, 256<<10)
	var received int64
	for {
		nr, rerr := rc.Read(buf)
		if nr > 0 {
			received += int64(nr)
			if received > a.Size {
				return "", fmt.Errorf("artifact %s exceeded expected size %d", a.File, a.Size)
			}
			if _, err := tmp.Write(buf[:nr]); err != nil {
				return "", fmt.Errorf("write update temp file: %w", err)
			}
			_, _ = h.Write(buf[:nr])
			if progress != nil {
				progress(received, a.Size)
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return "", fmt.Errorf("download artifact %s: %w", a.File, rerr)
		}
	}
	if received != a.Size {
		return "", fmt.Errorf("artifact %s size mismatch: got %d, want %d", a.File, received, a.Size)
	}
	if hex.EncodeToString(h.Sum(nil)) != a.SHA256 {
		return "", fmt.Errorf("artifact %s SHA-256 mismatch", a.File)
	}
	pub, err := ParsePublicKey(s.publicKey())
	if err != nil {
		return "", err
	}
	if err := VerifyArtifactSig(pub, h.Sum(nil), a.Signature); err != nil {
		return "", fmt.Errorf("artifact %s: %w", a.File, err)
	}
	if err := tmp.Sync(); err != nil {
		return "", fmt.Errorf("sync update file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("close update file: %w", err)
	}
	mode := os.FileMode(0o600)
	if kind == KindLinuxServer {
		mode = 0o755
	}
	if err := os.Chmod(tmpPath, mode); err != nil {
		return "", fmt.Errorf("chmod update file: %w", err)
	}
	if err := os.Rename(tmpPath, final); err != nil {
		return "", fmt.Errorf("publish downloaded artifact: %w", err)
	}
	keep = true
	return final, nil
}

func verifyLocalFile(path string, a *Artifact, pubB64 string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() != a.Size {
		return errors.New("local update file size or type mismatch")
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != a.SHA256 {
		return errors.New("local update file sha256 mismatch")
	}
	pub, err := ParsePublicKey(pubB64)
	if err != nil {
		return err
	}
	sum, _ := hex.DecodeString(a.SHA256)
	return VerifyArtifactSig(pub, sum, a.Signature)
}

// stalledBody cancels the request if no bytes arrive for timeout duration.
type stalledBody struct {
	body    io.ReadCloser
	cancel  context.CancelFunc
	d       time.Duration
	last    atomic.Int64
	stalled atomic.Bool
	done    atomic.Bool
	timer   *time.Timer
}

func newStalledBody(body io.ReadCloser, cancel context.CancelFunc, d time.Duration) *stalledBody {
	b := &stalledBody{body: body, cancel: cancel, d: d}
	b.last.Store(time.Now().UnixNano())
	b.timer = time.AfterFunc(d, b.check)
	return b
}

func (b *stalledBody) check() {
	if b.done.Load() {
		return
	}
	if time.Since(time.Unix(0, b.last.Load())) >= b.d {
		b.stalled.Store(true)
		b.cancel()
		return
	}
	b.timer.Reset(b.d / 4)
}

func (b *stalledBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	if n > 0 {
		b.last.Store(time.Now().UnixNano())
	}
	if err != nil && b.stalled.Load() {
		return n, errors.New("update download stalled")
	}
	return n, err
}

func (b *stalledBody) Close() error {
	b.done.Store(true)
	b.timer.Stop()
	b.cancel()
	return b.body.Close()
}

// VerifyFile checks an on-disk artifact's size, SHA-256, and raw-digest
// Ed25519 signature against an artifact entry of an already verified manifest.
func VerifyFile(path string, a *Artifact, pubB64 string) error {
	return verifyLocalFile(path, a, pubB64)
}
