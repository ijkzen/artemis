package update_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ijkzen/artemis/internal/update"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// mirrorTestClient builds an HTTP client keeping production CheckRedirect
// rules while routing github.com to officialFn and loopback mirrors over a
// proxy-free transport.
func mirrorTestClient(officialFn func(*http.Request) (*http.Response, error)) (*http.Client, func()) {
	c := update.NewHTTPClient()
	loopbackTr := &http.Transport{Proxy: nil}
	c.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == "github.com" {
			return officialFn(r)
		}
		return loopbackTr.RoundTrip(r)
	})
	return c, func() { loopbackTr.CloseIdleConnections() }
}

func synthResponse(req *http.Request, status int, body []byte) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d status", status),
		Header:     http.Header{"Content-Length": []string{fmt.Sprint(len(body))}},
		Body:       io.NopCloser(bytes.NewReader(body)),
		Request:    req,
	}
}

// failingOfficial simulates an unreachable github.com host.
func failingOfficial(hits *atomic.Int32) func(*http.Request) (*http.Response, error) {
	return func(r *http.Request) (*http.Response, error) {
		hits.Add(1)
		return nil, &url.Error{Op: "Get", URL: r.URL.String(), Err: errors.New("simulated direct github.com timeout")}
	}
}

func assertNoPartialFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".update-part-") {
			t.Fatalf("partial download file left behind: %s", e.Name())
		}
	}
}

func TestSourceCheckFallsBackPastHTMLAndForgedMirrorsWhenOfficialDown(t *testing.T) {
	t.Parallel()
	// Invariant: when github.com is unreachable, Check tries mirrors in order
	// and only accepts a manifest whose Ed25519 signature verifies — HTTP 200
	// HTML pages and manifests signed by the wrong key must be skipped.
	pubB64, priv := testKeyPair(t)
	_, data, sig := makeManifest(t, "2.1.0", priv, map[string][]byte{"artemisd-test": []byte("bin")}, update.TargetLinuxAMD64)

	var htmlHits, forgedHits, goodHits atomic.Int32
	srvHTML := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		htmlHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "<html><body>GitHub Mirror Landing Page</body></html>")
	}))
	defer srvHTML.Close()

	_, otherPriv := testKeyPair(t)
	_, forgedData, forgedSig := makeManifest(t, "2.1.0", otherPriv, map[string][]byte{"artemisd-test": []byte("bin")}, update.TargetLinuxAMD64)
	srvForged := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forgedHits.Add(1)
		if strings.HasSuffix(r.URL.Path, update.SignatureName) {
			_, _ = io.WriteString(w, forgedSig)
			return
		}
		_, _ = w.Write(forgedData)
	}))
	defer srvForged.Close()

	srvGood := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		goodHits.Add(1)
		// Real prefix proxies receive /<scheme>://github.com/... as path.
		prefix := "/" + update.DefaultBaseURL + "/"
		if r.URL.Path != prefix+update.ManifestName && r.URL.Path != prefix+update.SignatureName {
			http.NotFound(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, update.SignatureName) {
			_, _ = io.WriteString(w, sig)
			return
		}
		_, _ = w.Write(data)
	}))
	defer srvGood.Close()

	var officialHits atomic.Int32
	client, cleanup := mirrorTestClient(failingOfficial(&officialHits))
	defer cleanup()

	src := &update.Source{
		PublicKey:  pubB64,
		Mirrors:    []string{srvHTML.URL, srvForged.URL, srvGood.URL},
		HTTPClient: client,
	}
	m, err := src.Check(context.Background())
	if err != nil {
		t.Fatalf("Check failed to fall back to working mirror: %v", err)
	}
	if m.Version != "2.1.0" {
		t.Fatalf("manifest version = %q, want 2.1.0", m.Version)
	}
	if officialHits.Load() == 0 || htmlHits.Load() == 0 || forgedHits.Load() == 0 || goodHits.Load() == 0 {
		t.Fatalf("expected official, HTML mirror, forged mirror and good mirror all attempted: official=%d html=%d forged=%d good=%d",
			officialHits.Load(), htmlHits.Load(), forgedHits.Load(), goodHits.Load())
	}
}

func TestSourceCheckUsesOfficialFirstAndSkipsMirrorsOnSuccess(t *testing.T) {
	t.Parallel()
	// Invariant: public mirrors are a fallback only — when official GitHub
	// serves a valid signed manifest, no mirror receives any request.
	pubB64, priv := testKeyPair(t)
	_, data, sig := makeManifest(t, "2.2.0", priv, map[string][]byte{"artemisd-test": []byte("bin")}, update.TargetLinuxAMD64)

	officialFn := func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, update.SignatureName) {
			return synthResponse(r, http.StatusOK, []byte(sig)), nil
		}
		return synthResponse(r, http.StatusOK, data), nil
	}
	var mirrorHits atomic.Int32
	srvMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirrorHits.Add(1)
		http.Error(w, "mirror should not be called", http.StatusInternalServerError)
	}))
	defer srvMirror.Close()

	client, cleanup := mirrorTestClient(officialFn)
	defer cleanup()
	src := &update.Source{PublicKey: pubB64, Mirrors: []string{srvMirror.URL}, HTTPClient: client}
	m, err := src.Check(context.Background())
	if err != nil || m.Version != "2.2.0" {
		t.Fatalf("official Check failed: m=%v err=%v", m, err)
	}
	if mirrorHits.Load() != 0 {
		t.Fatalf("mirror contacted %d times even though official succeeded", mirrorHits.Load())
	}
}

func TestSourceMirrorsExplicitEmptyAndCustomBaseURLDisableFallback(t *testing.T) {
	t.Parallel()
	// Invariant: callers pinning an empty mirror list or a custom directory
	// BaseURL get exact single-source behavior with no public mirror requests.
	t.Run("explicit empty slice disables mirrors", func(t *testing.T) {
		t.Parallel()
		var mirrorHits atomic.Int32
		srvMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mirrorHits.Add(1)
		}))
		defer srvMirror.Close()
		var officialHits atomic.Int32
		client, cleanup := mirrorTestClient(failingOfficial(&officialHits))
		defer cleanup()
		src := &update.Source{Mirrors: []string{}, HTTPClient: client}
		_, err := src.Check(context.Background())
		if err == nil {
			t.Fatal("expected official-only failure")
		}
		if mirrorHits.Load() != 0 || officialHits.Load() != 1 {
			t.Fatalf("unexpected hits: mirror=%d official=%d", mirrorHits.Load(), officialHits.Load())
		}
	})

	t.Run("custom BaseURL never wrapped in public mirrors", func(t *testing.T) {
		t.Parallel()
		var customHits atomic.Int32
		srvCustom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			customHits.Add(1)
			if strings.Contains(r.URL.Path, "github.com") {
				t.Errorf("custom BaseURL got mirror-prefixed path: %s", r.URL.Path)
			}
			http.Error(w, "down", http.StatusBadGateway)
		}))
		defer srvCustom.Close()
		var mirrorHits atomic.Int32
		srvMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mirrorHits.Add(1)
		}))
		defer srvMirror.Close()
		tr := &http.Transport{Proxy: nil}
		defer tr.CloseIdleConnections()
		src := &update.Source{BaseURL: srvCustom.URL, Mirrors: []string{srvMirror.URL}, HTTPClient: &http.Client{Transport: tr}}
		_, err := src.Check(context.Background())
		if err == nil {
			t.Fatal("expected custom BaseURL failure to propagate")
		}
		if mirrorHits.Load() != 0 || customHits.Load() != 1 {
			t.Fatalf("custom BaseURL semantics broken: mirror=%d custom=%d", mirrorHits.Load(), customHits.Load())
		}
	})
}

func TestSourceMirrorsEnvOverride(t *testing.T) {
	// Not parallel: mutates process-global environment via t.Setenv.
	pubB64, priv := testKeyPair(t)
	_, data, sig := makeManifest(t, "2.3.0", priv, map[string][]byte{"artemisd-test": []byte("bin")}, update.TargetLinuxAMD64)
	srvGood := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, update.SignatureName) {
			_, _ = io.WriteString(w, sig)
			return
		}
		_, _ = w.Write(data)
	}))
	defer srvGood.Close()
	var officialHits atomic.Int32
	client, cleanup := mirrorTestClient(failingOfficial(&officialHits))
	defer cleanup()

	// Invalid plain-HTTP non-loopback prefix and query-bearing prefix are skipped;
	// loopback mirror with trailing slash is normalized.
	t.Setenv(update.EnvUpdateMirrors, "http://insecure.example,"+srvGood.URL+"/,?bad=1,"+srvGood.URL+"/")
	src := &update.Source{PublicKey: pubB64, HTTPClient: client}
	m, err := src.Check(context.Background())
	if err != nil || m.Version != "2.3.0" {
		t.Fatalf("env mirror override not used: m=%v err=%v", m, err)
	}

	// Setting env to empty string disables mirrors without contacting defaults.
	t.Setenv(update.EnvUpdateMirrors, "")
	officialHits.Store(0)
	_, err = src.Check(context.Background())
	if err == nil || officialHits.Load() != 1 {
		t.Fatalf("empty ARTEMIS_UPDATE_MIRRORS did not disable mirrors: err=%v officialHits=%d", err, officialHits.Load())
	}
}

type partialBody struct {
	data []byte
	sent bool
}

func (b *partialBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		return copy(p, b.data), nil
	}
	return 0, io.ErrUnexpectedEOF
}

func (b *partialBody) Close() error { return nil }

func TestSourceDownloadFallsBackAcrossOfficialTruncationAndHashMismatch(t *testing.T) {
	t.Parallel()
	// Invariant: Download moves on to the next mirror when official fails
	// mid-body, or a mirror serves wrong bytes (even of exact size), and only
	// publishes the final file after size+SHA-256+Ed25519 pass, leaving zero
	// .update-part-* temp files behind.
	pubB64, priv := testKeyPair(t)
	payload := bytes.Repeat([]byte("release-binary-payload-"), 20000)
	_, data, sig := makeManifest(t, "2.4.0", priv, map[string][]byte{"artemisd-test": payload}, update.TargetLinuxAMD64)

	officialFn := func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/"+update.ManifestName):
			return synthResponse(r, http.StatusOK, data), nil
		case strings.HasSuffix(r.URL.Path, "/"+update.SignatureName):
			return synthResponse(r, http.StatusOK, []byte(sig)), nil
		default:
			// Official asset download drops connection mid-stream.
			resp := synthResponse(r, http.StatusOK, nil)
			resp.ContentLength = int64(len(payload))
			resp.Header.Set("Content-Length", fmt.Sprint(len(payload)))
			resp.Body = &partialBody{data: payload[:len(payload)/2]}
			return resp, nil
		}
	}

	var badMirrorHits, goodMirrorHits atomic.Int32
	srvBad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "releases/latest/download/") {
			t.Errorf("manifest check should not hit mirrors when official serves it: %s", r.URL.Path)
		}
		badMirrorHits.Add(1)
		// Same length as payload, wrong SHA-256.
		_, _ = w.Write(bytes.Repeat([]byte("X"), len(payload)))
	}))
	defer srvBad.Close()

	srvGood := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		goodMirrorHits.Add(1)
		wantPath := "/https://github.com/" + update.DefaultRepo + "/releases/download/v2.4.0/artemisd-test"
		if r.URL.Path != wantPath {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(payload)
	}))
	defer srvGood.Close()

	client, cleanup := mirrorTestClient(officialFn)
	defer cleanup()
	src := &update.Source{
		PublicKey:  pubB64,
		Mirrors:    []string{srvBad.URL, srvGood.URL},
		HTTPClient: client,
	}
	m, err := src.Check(context.Background())
	if err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	dst := t.TempDir()
	path, err := src.Download(context.Background(), m, update.TargetLinuxAMD64, update.KindLinuxServer, dst, nil)
	if err != nil {
		t.Fatalf("Download did not fall back to good mirror: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("downloaded payload mismatch (len=%d err=%v)", len(got), err)
	}
	if badMirrorHits.Load() != 1 || goodMirrorHits.Load() != 1 {
		t.Fatalf("mirror attempts = bad:%d good:%d, want 1 each", badMirrorHits.Load(), goodMirrorHits.Load())
	}
	assertNoPartialFiles(t, dst)
	entries, err := os.ReadDir(dst)
	if err != nil || len(entries) != 1 || entries[0].Name() != "artemisd-test" {
		t.Fatalf("dst contents wrong: %v err=%v", entries, err)
	}
	sum := sha256.Sum256(got)
	if fmt.Sprintf("%x", sum[:]) != m.Artifacts[0].SHA256 {
		t.Fatal("published SHA-256 differs from manifest")
	}
}

func TestSourceOpenFallsBackAcrossMirrorsAndFollowsRedirects(t *testing.T) {
	t.Parallel()
	// Invariant: Open (used by the desktop MyGo installer stream path) falls
	// back from unreachable GitHub through failing mirrors and follows mirror
	// redirects to a working mirror URL, returning the intact stream, while
	// non-GitHub URLs are opened directly without mirror prefixes.
	content := bytes.Repeat([]byte("macos-tarball-bytes"), 5000)
	officialAsset := "https://github.com/" + update.DefaultRepo + "/releases/download/v2.5.0/artemis-darwin-arm64.tar.gz"

	srvFail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "mirror overloaded", http.StatusTooManyRequests)
	}))
	defer srvFail.Close()

	srvGood := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/final" {
			_, _ = w.Write(content)
			return
		}
		http.NotFound(w, r)
	}))
	defer srvGood.Close()

	srvRedirectMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srvGood.URL+"/final", http.StatusFound)
	}))
	defer srvRedirectMirror.Close()

	var officialHits atomic.Int32
	client, cleanup := mirrorTestClient(failingOfficial(&officialHits))
	defer cleanup()
	src := &update.Source{Mirrors: []string{srvFail.URL, srvRedirectMirror.URL}, HTTPClient: client}

	rc, err := src.Open(context.Background(), officialAsset)
	if err != nil {
		t.Fatalf("Open failed to fall back to redirecting mirror: %v", err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || !bytes.Equal(got, content) {
		t.Fatalf("streamed content mismatch (len=%d err=%v)", len(got), err)
	}
	if officialHits.Load() == 0 {
		t.Fatal("official URL was not tried before mirrors")
	}

	// Non-GitHub URL is opened directly, never wrapped in a public mirror.
	directSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "direct-ok")
	}))
	defer directSrv.Close()
	rc2, err := src.Open(context.Background(), directSrv.URL+"/artifact.bin")
	if err != nil {
		t.Fatalf("Open direct non-GitHub URL failed: %v", err)
	}
	b2, _ := io.ReadAll(rc2)
	_ = rc2.Close()
	if string(b2) != "direct-ok" {
		t.Fatalf("direct Open returned %q", string(b2))
	}
}
