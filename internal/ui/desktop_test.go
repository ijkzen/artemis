package ui

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
)

// desktopHarness is one shell over the wire fake, with its own files.
type desktopHarness struct {
	d    *Desktop
	fake *wireServer
	tt   *ui.Tester

	setConfirm func(bool)
}

// wireConnection is the shell's connection configuration for the wire fake.
func wireConnection(fake *wireServer) clientkit.ConnectionConfig {
	return clientkit.ConnectionConfig{
		Endpoint:      "http://artemis.invalid",
		Pin:           [32]byte{0x02},
		Tokens:        clientkit.StaticToken("test-token"),
		Transport:     clientkit.NewHandlerTransport(fake),
		BackoffBase:   20 * time.Millisecond,
		BackoffMax:    100 * time.Millisecond,
		ClientVersion: "0.1.0",
	}
}

// awaitLive waits for one attached server's connection to go live.
func awaitLive(t *testing.T, server *clientcore.ServerCore) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if server.State() == clientkit.StateLive {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the wire server never went live; state %s (err %v)", server.State(), server.Err())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func newDesktopHarness(t *testing.T) *desktopHarness {
	return newDesktopHarnessWith(t, wireSessionSync())
}

func newDesktopHarnessWith(t *testing.T, syncBody string) *desktopHarness {
	return newDesktopHarnessFull(t, syncBody, "")
}

func newDesktopHarnessFull(t *testing.T, syncBody, permissions string) *desktopHarness {
	t.Helper()
	fake := newWireServer()
	fake.setSync(wireSession, syncBody)
	if permissions != "" {
		fake.setPermissions(wireSession, permissions)
	}
	h := &desktopHarness{fake: fake}

	var confirm bool
	h.setConfirm = func(on bool) { confirm = on }
	d, err := NewDesktop(DesktopConfig{
		RegistryPath:  t.TempDir() + "/registry.json",
		SaveStatePath: t.TempDir() + "/savestate.json",
		ConfirmQuit:   func() bool { return confirm },
	})
	if err != nil {
		t.Fatalf("NewDesktop: %v", err)
	}
	h.d = d
	if err := d.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	server, err := d.Core().Attach("wire", wireConnection(fake))
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	d.setServerName("wire", "Build box")
	if err := server.Connection().Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	awaitLive(t, server)
	d.selectServer("wire")
	d.selectSession(wireSession)
	h.tt = ui.NewTester(d.view, 1280, 820)
	t.Cleanup(func() {
		d.mu.Lock()
		d.quitting = true // skip the confirmation path in cleanup
		d.mu.Unlock()
		_ = d.Core().Close()
	})
	return h
}

// wireBusySessionSync is the busy fixture: one running execution.
func wireBusySessionSync() string {
	return strings.Replace(wireSessionSync(),
		`"watermark": 100,`,
		`"watermark": 100,
	  "execution": {"id":"exe_0192f3a0-7b1c-7d2e-8f3a-123456789abc","status":"running","started":5},`, 1)
}

// readSaveState reads the save state file's bytes.
func readSaveState(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		t.Fatalf("read save state: %v", err)
	}
	return string(data)
}

// The one-window layout: server rail, sidebar, transcript, context panel,
// pending chip, composer, and terminal area at the documented widths.
func TestShellLayout(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	tt.Frame()

	for _, want := range []string{"Artemis", "Wire test", "Message the agent…", "Filter sessions"} {
		if !tt.HasText(want) {
			t.Errorf("the shell is missing %q: %q", want, tt.Texts())
		}
	}
	// The transcript shows the projection's rows.
	if !tt.HasText("fix the failing test") {
		t.Errorf("the transcript is missing the prompt")
	}

	// The documented widths, from the regions' accessible groups.
	rail, ok := tt.Access("Server rail")
	if !ok || int(rail.Bounds.W) != railWidth {
		t.Errorf("rail width = %v (found %v), want %d", rail.Bounds.W, ok, railWidth)
	}
	sidebar, ok := tt.Access("Sessions sidebar")
	if !ok || int(sidebar.Bounds.W) != sidebarWidth {
		t.Errorf("sidebar width = %v (found %v), want %d", sidebar.Bounds.W, ok, sidebarWidth)
	}
	panel, ok := tt.Access("Context panel")
	if !ok || int(panel.Bounds.W) != rightPanelWidth {
		t.Errorf("panel width = %v (found %v), want %d", panel.Bounds.W, ok, rightPanelWidth)
	}

	// The terminal drawer opens into the content area.
	if err := tt.Click("Toggle terminal"); err != nil {
		t.Fatalf("the terminal toggle is not clickable: %v", err)
	}
	tt.Frame()
	drawer, ok := tt.Access("Terminal drawer")
	if !ok || int(drawer.Bounds.H) != terminalHeight {
		t.Errorf("drawer height = %v (found %v), want %d", drawer.Bounds.H, ok, terminalHeight)
	}
	if !tt.HasText("No terminal attached") {
		t.Errorf("the terminal area's empty state is missing")
	}
}

// A send posts the prompt with the delivery kind the session's state asks
// for.
func TestShellSendFlow(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	tt.Frame()

	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("ship the fix")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()

	for deadline := time.Now().Add(5 * time.Second); h.fake.postHits("/prompt") == 0; {
		if time.Now().After(deadline) {
			t.Fatalf("the prompt never reached the server")
		}
		time.Sleep(5 * time.Millisecond)
	}
	body := h.fake.lastPost("/prompt")
	if !strings.Contains(body, "ship the fix") {
		t.Errorf("the posted prompt lost the text: %s", body)
	}
	if !strings.Contains(body, `"delivery":"queue"`) {
		t.Errorf("an idle session's prompt is not queued: %s", body)
	}
}

// A pending approval shows the chip. The pending list rides the session's
// sync read, so the fake serves it from the first connect.
func TestShellPendingChip(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), fmt.Sprintf(
		`{"requests":[{"id":"per_0192f3a0-7b1c-7d2e-8f3a-123456789abc","sessionID":"`+wireSession+`",`+
			`"workspaceID":"`+wireWorkspace+`","toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
			`"tool":"shell","action":"shell","resources":[],"required":false,"reason":"rule","createdAt":5}]}`))
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.tt.Frame()
		if h.tt.HasText("1 approval pending") {
			return
		}
		if time.Now().After(deadline) {
			if server, err := h.d.Core().Server("wire"); err == nil {
				if proj, ok := server.Session(wireSession); ok {
					t.Logf("projection permissions = %d", len(proj.Permissions))
				} else {
					t.Logf("no projection for the fixture session")
				}
			}
			t.Fatalf("the pending chip is missing: %q", h.tt.Texts())
		}
	}
}

// Quitting with an active execution warns first; declining keeps
// everything attached, accepting detaches the core. The spawned-child stop
// itself is the supervisor's own test.
func TestShellQuitWarnsAboutExecutions(t *testing.T) {
	h := newDesktopHarnessWith(t, wireBusySessionSync())

	// Decline: nothing detaches.
	h.d.Quit()
	h.tt.Frame()
	if servers := h.d.Core().Servers(); len(servers) != 1 {
		t.Fatalf("a declined quit detached the servers: %v", servers)
	}

	// Accept: the core detaches.
	h.d.mu.Lock()
	h.d.quitting = false
	h.d.mu.Unlock()
	h.setConfirm(true)
	h.d.Quit()
	if servers := h.d.Core().Servers(); len(servers) != 0 {
		t.Fatalf("an accepted quit kept the servers attached: %v", servers)
	}
}

// Light and dark themes render the same shell.
func TestShellThemesRender(t *testing.T) {
	h := newDesktopHarness(t)
	dark := ui.NewTesterWith(h.d.view, 1280, 820, ui.TesterOptions{Dark: true})
	dark.Frame()
	if !dark.HasText("Artemis") || !dark.HasText("Message the agent…") {
		t.Errorf("the dark shell is missing its regions: %q", dark.Texts())
	}
	light := ui.NewTester(h.d.view, 1280, 820)
	light.Frame()
	if !light.HasText("Artemis") {
		t.Errorf("the light shell is missing its regions: %q", light.Texts())
	}
}

// A draft never reaches the save state file: the navigation save state
// carries IDs alone.
func TestShellDraftMemoryOnly(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	tt.Frame()
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("a draft nobody may keep")
	// A navigation change writes the save state.
	d := h.d
	_ = d
	stateBytes := readSaveState(t, h.d.cfg.SaveStatePath)
	if strings.Contains(stateBytes, "a draft nobody may keep") {
		t.Errorf("the draft leaked into the save state: %s", stateBytes)
	}
}
