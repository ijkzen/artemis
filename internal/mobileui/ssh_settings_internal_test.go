package mobileui

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

type fakeMobileSSHRunner struct {
	mu        sync.Mutex
	snap      clientcore.SSHSnapshot
	run       func(context.Context) (*clientcore.SSHPairedServer, error)
	cancelFn  context.CancelFunc
	cancelled int
	lastOW    *clientcore.OverwriteDecision
	lastRelay *clientcore.SSHRelayDecision
}

func (f *fakeMobileSSHRunner) Snapshot() clientcore.SSHSnapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snap
}

func (f *fakeMobileSSHRunner) Run(ctx context.Context) (*clientcore.SSHPairedServer, error) {
	ctx, cancel := context.WithCancel(ctx)
	f.mu.Lock()
	f.cancelFn = cancel
	f.mu.Unlock()
	defer cancel()
	if f.run != nil {
		return f.run(ctx)
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func (f *fakeMobileSSHRunner) Cancel() {
	f.mu.Lock()
	f.cancelled++
	cancel := f.cancelFn
	f.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (f *fakeMobileSSHRunner) RespondHostKey(uint64, bool) bool      { return true }
func (f *fakeMobileSSHRunner) RespondKeyboard(uint64, []string) bool { return true }
func (f *fakeMobileSSHRunner) RespondRelay(_ uint64, in clientcore.SSHRelayDecision) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastRelay = &in
	return true
}

func (f *fakeMobileSSHRunner) RespondOverwrite(id uint64, c clientcore.OverwriteDecision) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastOW = &c
	return id == f.snap.PromptID
}

func TestMobileServerAddMenuDropsManualAndOpensPasteOrSSH(t *testing.T) {
	h := newMobileHarness(t)
	tt := openAuditSettings(t, h)
	h.tt.SetSize(390, 844)
	h.m.openSettingsCategory("servers")
	tt.Advance(350 * time.Millisecond)
	tt.Frame()

	row, ok := tt.Access("Add a server")
	if !ok {
		t.Fatalf("servers add trigger missing: %q", tt.Texts())
	}
	tt.ClickAt(row.Bounds.X+row.Bounds.W/2, row.Bounds.Y+row.Bounds.H/2)
	overlaySettle(tt)
	if tt.HasText("Enter manually") || tt.HasText("手动填写") {
		t.Fatalf("manual entry still in mobile add menu: %q", tt.Texts())
	}
	if err := tt.Click("Paste a pairing link"); err != nil {
		t.Fatalf("choose paste pairing: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Paste the artemis://pair link") {
		t.Fatalf("mobile paste sheet did not render from menu: %q", tt.Texts())
	}
	// Close paste sheet via system back/Escape (equivalent close path).
	pressOverlayEscape(tt)
	overlaySettle(tt)
	h.m.mu.Lock()
	pasteStillOpen := h.m.pasteOpen
	h.m.mu.Unlock()
	if pasteStillOpen {
		t.Fatal("paste sheet did not close on Escape/back")
	}

	row, _ = tt.Access("Add a server")
	tt.ClickAt(row.Bounds.X+row.Bounds.W/2, row.Bounds.Y+row.Bounds.H/2)
	overlaySettle(tt)
	if err := tt.Click("Add via SSH"); err != nil {
		t.Fatalf("choose SSH add: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Connect over SSH") || !tt.HasText("SSH port") {
		t.Fatalf("mobile SSH sheet missing fields: %q", tt.Texts())
	}
	if tt.HasText("Certificate fingerprint") {
		t.Fatal("mobile SSH sheet exposed manual fingerprint field")
	}
	if tt.HasText("From SSH config") || tt.HasText("Choose a ~/.ssh/config host") {
		t.Fatal("mobile SSH sheet must not offer the local ~/.ssh/config dropdown")
	}
}

func TestMobileSSHCancelsAndClearsSecretsOnDismiss(t *testing.T) {
	h := newMobileHarness(t)
	fake := &fakeMobileSSHRunner{snap: clientcore.SSHSnapshot{Stage: clientcore.SSHStageConnecting}}
	h.m.sshTaskFactory = func(clientcore.SSHTaskOptions, clientcore.SSHConnectSpec) (clientui.SSHTaskRunner, error) {
		return fake, nil
	}
	h.m.openSSHTaskSheet()
	h.m.mu.Lock()
	h.m.sshForm.Host = "linux.example.com"
	h.m.sshForm.User = "ubuntu"
	h.m.sshForm.Password = "mobile-secret-pw"
	h.m.mu.Unlock()

	tt := h.tt
	// Full shell frame mounts settingsOverlays -> sshServerSheet.
	h.m.setTab(2)
	tt.Frame()
	h.m.startSSHTask()
	tt.Frame()
	h.m.closeSSHTaskSheet()
	tt.Frame()

	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	if h.m.sshOpen || h.m.sshTask != nil || h.m.sshForm.Password != "" {
		t.Fatal("mobile close did not clear SSH form/secrets/task")
	}
	if fake.cancelled == 0 {
		t.Fatal("mobile close did not call task.Cancel")
	}
}

func TestMobileSSHSuccessLandsOnNewServerSessions(t *testing.T) {
	h := newMobileHarness(t)
	pin := "sha256:" + strings.Repeat("cd", 32)
	// Attach an in-memory core handle keyed by this ID so activeServer() keeps it.
	if _, err := h.m.core.Attach(pin, clientkit.ConnectionConfig{
		Endpoint: "http://artemis.invalid", Pin: [32]byte{0x02},
		Tokens: clientkit.StaticToken("test-token"), Transport: clientkit.NewHandlerTransport(h.fake),
		ClientVersion: "0.1.0",
	}); err != nil {
		t.Fatal(err)
	}
	fake := &fakeMobileSSHRunner{run: func(context.Context) (*clientcore.SSHPairedServer, error) {
		return &clientcore.SSHPairedServer{
			Name: "SSH Node", Endpoint: "https://192.0.2.80:4096", Pin: pin,
			Token: "paired-device-token", DeviceID: "dev_test", Link: clientcore.LinkDirect,
		}, nil
	}}
	h.m.sshTaskFactory = func(clientcore.SSHTaskOptions, clientcore.SSHConnectSpec) (clientui.SSHTaskRunner, error) {
		return fake, nil
	}
	var stored *clientcore.SSHPairedServer
	h.m.sshStorePaired = func(p *clientcore.SSHPairedServer) (string, error) {
		cp := *p
		stored = &cp
		err := h.m.registry.Put(clientcore.ServerEntry{ID: pin, Name: p.Name, Endpoint: p.Endpoint, Pin: pin, Link: clientcore.LinkDirect})
		return pin, err
	}
	h.m.setTab(2)
	h.m.openSettingsCategory("servers")
	h.m.openSSHTaskSheet()
	h.m.mu.Lock()
	h.m.sshForm.Host = "linux.example.com"
	h.m.sshForm.User = "ubuntu"
	h.m.sshForm.Password = "pw123456"
	h.m.mu.Unlock()
	h.m.startSSHTask()

	awaitMobile(t, h.tt, func(*ui.Tester) bool {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		return !h.m.sshOpen && h.m.sshTask == nil && h.m.sshPendingSelectID == "" && h.m.activeServerID == pin
	}, "mobile SSH worker completion")

	h.m.mu.Lock()
	tab := h.m.tab
	settingsPath := h.m.settingsRouter.Path()
	pw := h.m.sshForm.Password
	h.m.mu.Unlock()
	if tab != 0 {
		t.Fatalf("mobile tab = %d, want Sessions tab 0", tab)
	}
	if settingsPath != settingsRootPath {
		t.Fatalf("settings router left at %q, want root", settingsPath)
	}
	if pw != "" {
		t.Fatal("mobile password retained after success")
	}
	if stored == nil || stored.Token != "paired-device-token" || stored.Pin != pin {
		t.Fatalf("AddServer hook received wrong payload: %+v", stored)
	}
}
