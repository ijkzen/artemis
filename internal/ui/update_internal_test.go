package ui

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/update"
)

type fakeDesktopHandle struct {
	version string
	notes   string
	stageFn func(context.Context, func(int64, int64)) error
}

func (h *fakeDesktopHandle) Version() string { return h.version }
func (h *fakeDesktopHandle) Notes() string   { return h.notes }
func (h *fakeDesktopHandle) Stage(ctx context.Context, progress func(int64, int64)) error {
	return h.stageFn(ctx, progress)
}

type fakeDesktopBackend struct {
	enabled    bool
	checkErr   error
	handle     desktopUpdateHandle
	checks     int
	relaunches int
}

func (b *fakeDesktopBackend) Enabled() bool { return b.enabled }
func (b *fakeDesktopBackend) Check(context.Context) (desktopUpdateHandle, error) {
	b.checks++
	return b.handle, b.checkErr
}
func (b *fakeDesktopBackend) Relaunch() { b.relaunches++ }

func TestDesktopUpdaterStagesInBackgroundAndPromptsOncePerVersion(t *testing.T) {
	t.Parallel()
	// Invariant: desktop checks discover a newer version, download+stage it in
	// the background with progress, and fire the ready prompt at most once per
	// version; an already staged update is never re-downloaded in this run.
	var mu sync.Mutex
	var prompted []string
	stageCalls := 0
	handle := &fakeDesktopHandle{
		version: "2.1.0",
		notes:   "notes",
		stageFn: func(_ context.Context, progress func(int64, int64)) error {
			stageCalls++
			progress(50, 200)
			progress(200, 200)
			return nil
		},
	}
	backend := &fakeDesktopBackend{enabled: true, handle: handle}
	u := newDesktopUpdater(backend, func() bool { return true },
		func() {}, func(v string) { mu.Lock(); prompted = append(prompted, v); mu.Unlock() })
	defer u.Close()

	if err := u.checkNow(context.Background()); err != nil {
		t.Fatalf("checkNow failed: %v", err)
	}
	snap := u.Snapshot()
	if snap.State != updateStateReady || snap.Version != "2.1.0" || snap.Received != 200 {
		t.Fatalf("snapshot after stage = %+v", snap)
	}
	if err := u.checkNow(context.Background()); err != nil {
		t.Fatalf("second checkNow failed: %v", err)
	}
	mu.Lock()
	gotPrompted := append([]string(nil), prompted...)
	mu.Unlock()
	if len(gotPrompted) != 1 || gotPrompted[0] != "2.1.0" || stageCalls != 1 || backend.checks != 1 {
		t.Fatalf("repeated download/prompt: stageCalls=%d checks=%d prompted=%v", stageCalls, backend.checks, gotPrompted)
	}

	u.Relaunch()
	if backend.relaunches != 1 {
		t.Fatalf("relaunch count = %d, want 1", backend.relaunches)
	}
}

func TestDesktopUpdaterRetriesAfterFailureAndDisablesCleanly(t *testing.T) {
	t.Parallel()
	// Invariant: a failed stage never fires the upgrade prompt and surfaces
	// an error state the user can retry from; disabled builds never check.
	attempts := 0
	handle := &fakeDesktopHandle{version: "3.0.0", stageFn: func(context.Context, func(int64, int64)) error {
		attempts++
		if attempts == 1 {
			return errors.New("network down")
		}
		return nil
	}}
	backend := &fakeDesktopBackend{enabled: true, handle: handle}
	readyCount := 0
	u := newDesktopUpdater(backend, func() bool { return true }, nil, func(string) { readyCount++ })
	defer u.Close()

	if err := u.checkNow(context.Background()); err == nil || u.Snapshot().State != updateStateError {
		t.Fatalf("expected failed stage error state, got %+v err=%v", u.Snapshot(), err)
	}
	if readyCount != 0 {
		t.Fatal("prompt fired after failed download")
	}
	if err := u.checkNow(context.Background()); err != nil {
		t.Fatalf("retry failed: %v", err)
	}
	if u.Snapshot().State != updateStateReady || readyCount != 1 {
		t.Fatalf("retry did not reach ready: %+v readyCount=%d", u.Snapshot(), readyCount)
	}

	disBackend := &fakeDesktopBackend{enabled: false}
	du := newDesktopUpdater(disBackend, nil, nil, nil)
	defer du.Close()
	_ = du.checkNow(context.Background())
	if du.Snapshot().State != updateStateDisabled || disBackend.checks != 0 {
		t.Fatalf("disabled backend was checked: %+v checks=%d", du.Snapshot(), disBackend.checks)
	}
}

func TestMygoDesktopUpdateSourceSynthesizesCompatibleManifest(t *testing.T) {
	t.Parallel()
	// Invariant: the in-memory manifest handed to mygo.Updater carries the
	// exact archive URL, size and raw-SHA-256 Ed25519 signature MyGo verifies
	// with packageUpdateKey, and Open streams those exact bytes (ADR-0005).
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	archive := []byte("fake darwin app tar.gz archive bytes")
	sum := sha256.Sum256(archive)
	arch := "darwin-" + runtime.GOARCH
	art := update.NewArtifact(arch, "artemis-9.0.0-"+arch+".tar.gz", int64(len(archive)), sum[:], priv)
	m := update.Manifest{
		Schema: 1, Version: "9.0.0", Tag: "v9.0.0", Channel: "stable", KeyID: update.KeyID(pub),
		Notes: "release notes body", Artifacts: []update.Artifact{art},
	}
	data, sig, err := update.SignManifest(m, priv)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/artemis-9.0.0-"+arch+".tar.gz" {
			_, _ = w.Write(archive)
			return
		}
		switch r.URL.Path {
		case "/" + update.ManifestName:
			_, _ = w.Write(data)
		case "/" + update.SignatureName:
			_, _ = io.WriteString(w, sig)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	pureSrc := &update.Source{BaseURL: srv.URL, PublicKey: pubB64}
	src := mygoDesktopUpdateSource{src: pureSrc}
	body, err := src.Manifest(context.Background(), false)
	if err != nil {
		t.Fatalf("synthesize manifest: %v", err)
	}
	defer func() { _ = body.Close() }()
	raw, _ := io.ReadAll(body)
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("synthesized manifest not JSON: %v", err)
	}
	if parsed["version"] != "9.0.0" || parsed["size"] != float64(len(archive)) || parsed["signature"] != art.Signature {
		t.Fatalf("synthesized manifest fields mismatch: %s", raw)
	}
	if parsed["deltas"] != nil {
		t.Fatalf("deltas must be omitted so MyGo downloads the full archive: %s", raw)
	}
	// Open downloads the URL named in the synthesized manifest.
	urlStr, _ := parsed["url"].(string)
	rc, err := src.Open(context.Background(), urlStr)
	if err != nil {
		t.Fatalf("Open archive: %v", err)
	}
	defer func() { _ = rc.Close() }()
	got, _ := io.ReadAll(rc)
	if string(got) != string(archive) {
		t.Fatalf("Open streamed wrong bytes: %q", got)
	}
}

func TestDesktopPrefsAutoCheckUpdatesDefaultsTrueAndPersistsFalse(t *testing.T) {
	t.Parallel()
	// Invariant: an older prefs.json without autoCheckUpdates keeps automatic
	// updates on; an explicit false is persisted and respected.
	dir := t.TempDir()
	path := filepath.Join(dir, "prefs.json")
	if p := loadPrefs(path); !p.AutoCheckUpdates {
		t.Fatal("default AutoCheckUpdates is false")
	}
	savePrefs(path, desktopPrefs{Appearance: appearanceLight, AutoCheckUpdates: false})
	p := loadPrefs(path)
	if p.AutoCheckUpdates || p.Appearance != appearanceLight {
		t.Fatalf("persisted AutoCheckUpdates=false not respected: %+v", p)
	}
}

func TestAboutUpdatesUIAndModalFlow(t *testing.T) {
	h := newDesktopHarness(t)
	handle := &fakeDesktopHandle{
		version: "4.2.0",
		stageFn: func(context.Context, func(int64, int64)) error { return nil },
	}
	backend := &fakeDesktopBackend{enabled: true, handle: handle}
	u := newDesktopUpdater(backend, func() bool { return true },
		func() {}, func(v string) {
			h.d.updateModalVersion = v
			h.d.updateModalOpen = true
		})
	defer u.Close()
	h.d.updater = u

	tt := ui.NewTester(func(c *ui.Context) {
		h.d.settingsView(c)
		h.d.updatePromptDialog(c)
	}, 1000, 1000)

	// Open About & Updates via its nav item label.
	if err := tt.Click("About & Updates"); err != nil {
		t.Fatalf("open About & Updates: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Automatic updates") || !tt.HasText("Update status") {
		t.Fatalf("About update rows missing: %v", tt.Texts())
	}

	// Manual check stages in background, opens modal once; Later dismisses
	// without relaunching and a second check does not re-prompt.
	if err := u.checkNow(context.Background()); err != nil {
		t.Fatalf("manual checkNow: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Update ready") {
		t.Fatalf("ready modal not shown after background download: %v", tt.Texts())
	}
	if err := tt.Click("Later"); err != nil {
		t.Fatalf("click Later: %v", err)
	}
	tt.Frame()
	if tt.HasText("Update ready") || backend.relaunches != 0 {
		t.Fatal("Later did not dismiss modal or wrongly triggered relaunch")
	}

	// Reopen via About's Upgrade button and confirm relaunch is invoked.
	if err := tt.Click("Upgrade and Restart"); err != nil {
		t.Fatalf("click About Upgrade and Restart: %v", err)
	}
	tt.Frame()
	if backend.relaunches != 1 {
		t.Fatalf("About Upgrade button did not call relaunch (count=%d)", backend.relaunches)
	}
}
