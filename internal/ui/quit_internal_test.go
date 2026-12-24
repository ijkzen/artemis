package ui

import (
	"fmt"
	"testing"

	"github.com/egoist/mygo"
)

// Quit requests from outside the custom menu buttons — Dock Quit,
// RoleAppMenu's Quit / Cmd+Q (terminate:), AppleScript quit, SIGTERM —
// enter mygo.App's quit sequence: OnBeforeQuit first, then every window's
// OnClose. These tests protect that chain so a non-button quit is not
// mistaken for a window close that hides to tray.
//
// Not t.Parallel(): NewDesktop writes the package-level notifyLogPath,
// like every other desktopHarness test in this package.

func quitIdleSummaries() string {
	return fmt.Sprintf(
		`{"items":[{"id":"%s","workspaceID":"%s","directory":"/repo","title":"Idle work",`+
			`"status":"idle","depth":0,"created":5,"updated":9}]}`, wireSession, wireWorkspace)
}

func quitBusySummaries() string {
	return fmt.Sprintf(
		`{"items":[{"id":"%s","workspaceID":"%s","directory":"/repo","title":"Busy work",`+
			`"status":"busy","depth":0,"created":5,"updated":9}]}`, wireSession, wireWorkspace)
}

func TestQuitInternalWindowCloseHidesUnlessQuitting(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), "", quitIdleSummaries())

	plainClose := &mygo.CloseEvent{}
	h.d.handleWindowClose(plainClose)
	if !plainClose.DefaultPrevented() {
		t.Fatal("a plain window close must hide to tray instead of closing")
	}

	// Once quitting is set, the same close event must pass through: MyGo's
	// prepareQuit aborts the whole quit when any window prevents OnClose.
	h.d.mu.Lock()
	h.d.quitting = true
	h.d.mu.Unlock()
	quitClose := &mygo.CloseEvent{}
	h.d.handleWindowClose(quitClose)
	if quitClose.DefaultPrevented() {
		t.Fatal("an app quit's window close must not be prevented")
	}
}

func TestQuitInternalAppQuitChainClosesCoreAndAllowsWindowClose(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), "", quitIdleSummaries())
	h.setConfirm(true) // confirmQuit never fires on an idle desktop

	// What prepareQuit runs for a non-button quit: OnBeforeQuit, then OnClose.
	before := &mygo.QuitEvent{}
	h.d.handleBeforeQuit(before)
	if before.DefaultPrevented() {
		t.Fatal("an accepted app quit must not prevent OnBeforeQuit")
	}
	closeEv := &mygo.CloseEvent{}
	h.d.handleWindowClose(closeEv)
	if closeEv.DefaultPrevented() {
		t.Fatal("after OnBeforeQuit accepts a quit, the window's OnClose must let it close")
	}
	if servers := h.d.Core().Servers(); len(servers) != 0 {
		// core.Close detaches the attached servers.
		t.Fatalf("an accepted app quit must close the core, still attached: %v", servers)
	}
}

func TestQuitInternalDeclinedQuitCancelsBeforeWindowsCloseAndRetries(t *testing.T) {
	confirms := 0
	h := newDesktopHarnessFull(t, wireBusySessionSync(), "", quitBusySummaries())
	h.d.cfg.ConfirmQuit = func() bool {
		confirms++
		return confirms == 2 // first request declines, second accepts
	}

	before := &mygo.QuitEvent{}
	h.d.handleBeforeQuit(before)
	if !before.DefaultPrevented() {
		t.Fatal("a declined quit with active executions must prevent OnBeforeQuit")
	}
	if confirms != 1 {
		t.Fatalf("the active-execution warning ran %d times, want 1", confirms)
	}
	h.d.mu.Lock()
	quitting := h.d.quitting
	h.d.mu.Unlock()
	if quitting {
		t.Fatal("a declined quit left d.quitting set")
	}
	closeEv := &mygo.CloseEvent{}
	h.d.handleWindowClose(closeEv)
	if !closeEv.DefaultPrevented() {
		t.Fatal("after a declined quit, a later window close must still hide to tray")
	}
	if servers := h.d.Core().Servers(); len(servers) != 1 {
		t.Fatalf("a declined quit detached servers: %v", servers)
	}

	// The user retries (e.g. Dock Quit again) and accepts: quit proceeds.
	retry := &mygo.QuitEvent{}
	h.d.handleBeforeQuit(retry)
	if retry.DefaultPrevented() {
		t.Fatal("the confirmed retry must not be prevented")
	}
	if confirms != 2 {
		t.Fatalf("the retry did not ask again: %d confirmations", confirms)
	}
}

func TestQuitInternalQuitCanceledClearsQuittingFlag(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), "", quitIdleSummaries())

	h.d.handleBeforeQuit(&mygo.QuitEvent{})
	h.d.handleQuitCanceled()

	h.d.mu.Lock()
	quitting := h.d.quitting
	h.d.mu.Unlock()
	if quitting {
		t.Fatal("OnQuitCanceled must clear d.quitting")
	}
	closeEv := &mygo.CloseEvent{}
	h.d.handleWindowClose(closeEv)
	if !closeEv.DefaultPrevented() {
		t.Fatal("after a canceled quit, closing the window must hide to tray again")
	}
}

func TestQuitInternalSessionEndingNeverPromptsOrCancels(t *testing.T) {
	confirms := 0
	h := newDesktopHarnessFull(t, wireBusySessionSync(), "", quitBusySummaries())
	h.d.cfg.ConfirmQuit = func() bool { confirms++; return false }

	e := &mygo.QuitEvent{SessionEnding: true}
	h.d.handleBeforeQuit(e)
	if e.DefaultPrevented() {
		t.Fatal("an OS session-ending quit must never be prevented")
	}
	if confirms != 0 {
		t.Fatalf("an OS session-ending quit must not show a confirmation dialog (got %d)", confirms)
	}
}
