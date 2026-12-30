package update_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/update"
)

// runController runs ctrl.Run in a goroutine and returns a channel closed when
// Run exits, so tests can assert cancellation still unblocks the loop.
func runController(ctx context.Context, ctrl *update.ServerController) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ctrl.Run(ctx)
	}()
	return done
}

func awaitCondition(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("condition not met within %v: %s", timeout, msg)
}

func TestServerControllerRunKeepsPollingAcrossIntervalsWhenUpToDate(t *testing.T) {
	t.Parallel()
	// Invariant: after a "no newer release" check, Run keeps performing
	// subsequent periodic checks on CheckInterval instead of blocking forever
	// on an already-drained timer, and ctx cancellation still stops Run.
	pubB64, priv := testKeyPair(t)
	content := []byte("server-bin-v1")
	_, data, sig := makeManifest(t, "1.0.0", priv, map[string][]byte{"artemisd-test": content}, update.TargetLinuxAMD64)

	var checks atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + update.ManifestName:
			checks.Add(1)
			_, _ = w.Write(data)
		case "/" + update.SignatureName:
			_, _ = io.WriteString(w, sig)
		default:
			_, _ = w.Write(content)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	exe := filepath.Join(dir, "artemisd")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctrl, err := update.NewServerController(update.ServerOptions{
		Source:         &update.Source{BaseURL: srv.URL, PublicKey: pubB64},
		CurrentVersion: "1.0.0",
		TargetKey:      update.TargetLinuxAMD64,
		ExePath:        exe,
		Gate:           &fakeGate{},
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		InitialDelay:   5 * time.Millisecond,
		CheckInterval:  40 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := runController(ctx, ctrl)

	awaitCondition(t, 3*time.Second, func() bool { return checks.Load() >= 4 },
		"expected at least 4 periodic checks across multiple intervals (timer stalled)")
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after ctx cancellation while waiting for next interval")
	}
}

func TestServerControllerRunKeepsPollingAfterCheckFailuresAndStopsOnCancel(t *testing.T) {
	t.Parallel()
	// Invariant: a transient manifest fetch failure logs and retries after
	// CheckInterval repeatedly rather than deadlocking on the timer after the
	// first failure, and cancellation interrupts the post-failure wait.
	pubB64, _ := testKeyPair(t)
	var sigHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/"+update.SignatureName {
			sigHits.Add(1)
		}
		http.Error(w, "temporary upstream failure", http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	dir := t.TempDir()
	exe := filepath.Join(dir, "artemisd")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctrl, err := update.NewServerController(update.ServerOptions{
		Source:         &update.Source{BaseURL: srv.URL, PublicKey: pubB64},
		CurrentVersion: "1.0.0",
		TargetKey:      update.TargetLinuxAMD64,
		ExePath:        exe,
		Gate:           &fakeGate{},
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		InitialDelay:   5 * time.Millisecond,
		CheckInterval:  40 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := runController(ctx, ctrl)

	awaitCondition(t, 3*time.Second, func() bool { return sigHits.Load() >= 4 },
		"expected repeated retries after check failures across intervals (timer stalled)")
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after ctx cancellation during error backoff wait")
	}
}

func TestServerControllerRunRecoversAfterIdleDiscardOnNextInterval(t *testing.T) {
	t.Parallel()
	// Invariant: when a staged binary is discarded after post-pause tamper
	// re-verification fails, Run resumes admission, waits one CheckInterval,
	// and stages the intact release on the next cycle so Ready eventually fires.
	pubB64, priv := testKeyPair(t)
	goodBin := []byte("good server binary content")
	_, data, sig := makeManifest(t, "1.1.0", priv, map[string][]byte{"artemisd-test": goodBin}, update.TargetLinuxAMD64)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + update.ManifestName:
			_, _ = w.Write(data)
		case "/" + update.SignatureName:
			_, _ = io.WriteString(w, sig)
		default:
			_, _ = w.Write(goodBin)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	exe := filepath.Join(dir, "artemisd")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	stagedFile := filepath.Join(dir, "artemisd-test")
	gate := &fakeGate{}
	var once sync.Once
	gate.onIdle = func() {
		once.Do(func() {
			_ = os.WriteFile(stagedFile, []byte("tampered staged binary"), 0o755)
		})
	}

	ctrl, err := update.NewServerController(update.ServerOptions{
		Source:            &update.Source{BaseURL: srv.URL, PublicKey: pubB64},
		CurrentVersion:    "1.0.0",
		TargetKey:         update.TargetLinuxAMD64,
		ExePath:           exe,
		Gate:              gate,
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		InitialDelay:      5 * time.Millisecond,
		CheckInterval:     60 * time.Millisecond,
		IdleRetryInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := runController(ctx, ctrl)
	defer func() {
		cancel()
		<-done
	}()

	select {
	case staged := <-ctrl.Ready():
		if staged.Version != "1.1.0" {
			t.Fatalf("staged version = %q, want 1.1.0", staged.Version)
		}
		b, err := os.ReadFile(staged.Path)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != string(goodBin) {
			t.Fatalf("staged content = %q, want intact binary", string(b))
		}
	case <-time.After(4 * time.Second):
		t.Fatal("Ready never fired on the interval after idleDiscard (timer stalled)")
	}
	if gate.unpauses.Load() < 1 {
		t.Fatal("admission was not reopened after discarding tampered staged file")
	}
}
