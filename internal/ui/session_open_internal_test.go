package ui

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
)

// newSessionOpenTestDesktop attaches a Desktop to fake under the server key
// "wire" and leaves it on a cleared selection so each test can drive its own
// restore or focus path. transport, when non-nil, overrides wireConnection's
// handler transport (to script sync failures the fixed wireServer cannot).
func newSessionOpenTestDesktop(t *testing.T, fake *wireServer, transport http.RoundTripper, initialSyncTimeout time.Duration) (*Desktop, *clientcore.ServerCore) {
	t.Helper()
	d, err := NewDesktop(DesktopConfig{
		RegistryPath:  t.TempDir() + "/registry.json",
		SaveStatePath: t.TempDir() + "/savestate.json",
		Secrets:       newMemorySecrets(),
	})
	if err != nil {
		t.Fatalf("NewDesktop: %v", err)
	}
	d.cfg.TerminalFactory = gridFactory
	t.Cleanup(func() {
		markQuitting(d)
		_ = d.Core().Close()
		d.viewMu.Lock()
		if d.sessionOpenTimer != nil {
			d.sessionOpenTimer.Stop()
			d.sessionOpenTimer = nil
		}
		d.viewMu.Unlock()
		d.navSaveWG.Wait()
	})
	if err := d.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	cfg := wireConnection(fake)
	if transport != nil {
		cfg.Transport = transport
	}
	if initialSyncTimeout > 0 {
		cfg.InitialSessionSyncTimeout = initialSyncTimeout
	}
	server, err := d.Core().Attach("wire", cfg)
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	if err := server.Connection().Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	awaitLive(t, server)
	d.selectServer("wire")
	d.draftWorkspace = ""
	return d, server
}

// TestDesktopRestoreMissingSessionFallsBackToWorkspaceDraft protects cold
// restore against a saved session that no longer syncs (404 session_not_found):
// once the terminal initial-sync failure is reported, the shell must clear the
// dead activeSessionID, persist it, and land on the session's workspace draft
// instead of holding "Opening session…" forever.
func TestDesktopRestoreMissingSessionFallsBackToWorkspaceDraft(t *testing.T) {
	// Not t.Parallel: NewDesktop writes process-global notifyLogPath.

	const goneID = "ses_01restoremissing00000000001"
	fake := newWireServer()
	// The summary row still points at a live workspace (so the fallback has
	// an exact workspace to open), while /sync for the session answers 404
	// from the wireServer default — the same envelope the daemon returns.
	fake.setSummaries(`{"items":[{"id":"` + goneID + `","workspaceID":"` + wireWorkspace +
		`","directory":"/repo","title":"Gone","status":"idle","depth":0,"created":5,"updated":9}]}`)
	d, _ := newSessionOpenTestDesktop(t, fake, nil, 0)

	// Seed the durable navigation and run the real restore path.
	if err := d.saveState.Set(clientcore.SaveState{
		Server:  "wire",
		Session: clientcore.ParseID(goneID),
	}); err != nil {
		t.Fatalf("saveState.Set: %v", err)
	}
	d.restoreNavigation()
	d.mu.Lock()
	restored := d.activeSessionID
	d.mu.Unlock()
	if restored != goneID {
		t.Fatalf("restoreNavigation activeSessionID = %q, want %q", restored, goneID)
	}

	tt := ui.NewTester(d.view, 1280, 820)
	deadline := time.Now().Add(15 * time.Second)
	for {
		d.mu.Lock()
		sessionID, draft := d.activeSessionID, d.draftWorkspace
		d.mu.Unlock()
		if sessionID == "" && draft == wireWorkspace {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("missing restored session never fell back: activeSessionID=%q draft=%q", sessionID, draft)
		}
		tt.Frame()
		time.Sleep(10 * time.Millisecond)
	}
	// The failed selection is persisted out of navigation, and the saved
	// draft's workspace survives into save-state (drafts clear Session).
	if got := d.saveState.State().Session; got != "" {
		t.Errorf("persisted Session after fallback = %q, want empty", got)
	}
	if d.saveState.State().Server != "wire" {
		t.Errorf("persisted Server after fallback = %q, want wire", d.saveState.State().Server)
	}
	tt.Frame()
	if tt.HasText(msgNow("shell.opening", nil)) {
		t.Error("the opening placeholder is still on screen after fallback to the workspace draft")
	}
}

// TestDesktopSessionOpenTimeoutOffersRetryAndRecovers protects a first open
// whose sync fails retryably (or is very slow): after the open timeout the
// shell stops saying "Opening session…" forever and shows a Retry control; the
// background sync or the manual retry can still complete into the session.
func TestDesktopSessionOpenTimeoutOffersRetryAndRecovers(t *testing.T) {
	// Not t.Parallel: NewDesktop writes process-global notifyLogPath.

	fake := newWireServer()
	fake.setSync(wireSession, wireSessionSync())
	fake.setSummaries(`{"items":[{"id":"` + wireSession + `","workspaceID":"` + wireWorkspace +
		`","directory":"/repo","title":"Wire test","status":"idle","depth":0,"created":5,"updated":9}]}`)

	var failSync atomic.Bool
	failSync.Store(true)
	transport := clientkit.NewHandlerTransport(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/sessions/"+wireSession+"/sync" && failSync.Load() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"type":"api","code":"internal","message":"boom","status":500}}`))
			return
		}
		fake.ServeHTTP(w, r)
	}))

	d, server := newSessionOpenTestDesktop(t, fake, transport, 80*time.Millisecond)
	d.selectSession(wireSession)

	tt := ui.NewTester(d.view, 1280, 820)
	tt.Frame()
	if !tt.HasText("Opening session…") || tt.HasText("Couldn't open session") {
		t.Fatalf("fresh open did not start on the opening placeholder (texts: %v)", tt.Texts())
	}

	// Force the timeout clock past the deadline and render the retry state.
	d.viewMu.Lock()
	d.sessionOpenFor = wireSession
	d.sessionOpenSince = time.Now().Add(-2 * sessionOpenTimeout)
	d.viewMu.Unlock()
	tt.Frame()
	if !tt.HasText("Couldn't open session") {
		t.Fatalf("timed-out open did not show the retry view (texts: %v)", tt.Texts())
	}
	if err := tt.Click("Retry"); err != nil {
		t.Fatalf("click Retry: %v", err)
	}
	d.viewMu.Lock()
	since := d.sessionOpenSince
	d.viewMu.Unlock()
	if time.Since(since) > 5*time.Second {
		t.Fatalf("Retry did not restart the open timeout clock (since = %v)", since)
	}

	// The server recovers; the background (or focus-cut) retry syncs the
	// session and the transcript replaces the placeholder on its own.
	failSync.Store(false)
	deadline := time.Now().Add(15 * time.Second)
	for {
		tt.Frame()
		if _, ok := server.Session(clientcore.ParseID(wireSession)); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the session never synced after the server recovered")
		}
		time.Sleep(10 * time.Millisecond)
	}
	deadline = time.Now().Add(10 * time.Second)
	for !tt.HasText("fix the failing test") {
		if time.Now().After(deadline) {
			t.Fatalf("the synced session content never rendered (texts: %v)", tt.Texts())
		}
		tt.Frame()
		time.Sleep(10 * time.Millisecond)
	}
}

// TestDesktopManualSelectMissingSessionStaysOnErrorWithRetry locks the
// non-restore half of the failure policy: when the user explicitly selects a
// row whose sync 404s, the shell must NOT hijack navigation into a draft
// (which would dismiss menus/rename state under the user); it stays on the
// error view naming the failure and offering Retry.
func TestDesktopManualSelectMissingSessionStaysOnErrorWithRetry(t *testing.T) {
	// Not t.Parallel: NewDesktop writes process-global notifyLogPath.

	const goneID = "ses_01manualmissing00000000001"
	fake := newWireServer()
	fake.setSync(wireSession, wireSessionSync())
	d, _ := newSessionOpenTestDesktop(t, fake, nil, 0)
	d.selectSession(goneID)

	tt := ui.NewTester(d.view, 1280, 820)
	deadline := time.Now().Add(15 * time.Second)
	for !tt.HasText("Couldn't open session") {
		if time.Now().After(deadline) {
			t.Fatalf("manual select of a 404 session never showed the error view (texts: %v)", tt.Texts())
		}
		tt.Frame()
		time.Sleep(10 * time.Millisecond)
	}
	d.mu.Lock()
	sessionID, draft := d.activeSessionID, d.draftWorkspace
	d.mu.Unlock()
	if sessionID != goneID || draft != "" {
		t.Fatalf("manual failure redirected: activeSessionID=%q draft=%q, want %q and no draft", sessionID, draft, goneID)
	}
}
