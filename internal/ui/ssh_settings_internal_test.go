package ui

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// fakeSSHRunner scripts task snapshots and outcomes for shell tests without
// opening sockets or invoking native dialogs. Cancel cancels Run's derived
// context just like *clientcore.SSHTask.Cancel.
type fakeSSHRunner struct {
	mu        sync.Mutex
	snap      clientcore.SSHSnapshot
	run       func(context.Context) (*clientcore.SSHPairedServer, error)
	cancelFn  context.CancelFunc
	cancelled int
	lastHK    *bool
	lastOW    *clientcore.OverwriteDecision
	lastRelay *clientcore.SSHRelayDecision
}

func (f *fakeSSHRunner) Snapshot() clientcore.SSHSnapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snap
}

func (f *fakeSSHRunner) Run(ctx context.Context) (*clientcore.SSHPairedServer, error) {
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

func (f *fakeSSHRunner) Cancel() {
	f.mu.Lock()
	f.cancelled++
	cancel := f.cancelFn
	f.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (f *fakeSSHRunner) RespondHostKey(id uint64, trust bool) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastHK = &trust
	return id == f.snap.PromptID
}

func (f *fakeSSHRunner) RespondOverwrite(id uint64, choice clientcore.OverwriteDecision) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastOW = &choice
	return id == f.snap.PromptID
}

func (f *fakeSSHRunner) RespondKeyboard(id uint64, answers []string) bool {
	return id == f.snap.PromptID
}

func (f *fakeSSHRunner) RespondRelay(id uint64, in clientcore.SSHRelayDecision) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastRelay = &in
	return id == f.snap.PromptID
}

func clickSSHButton(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	b, ok := tt.AccessByRole(ui.RoleButton, label)
	if !ok || b.Bounds.W <= 0 {
		t.Fatalf("button %q not visible: texts=%q", label, tt.Texts())
	}
	tt.ClickAt(b.Bounds.X+b.Bounds.W/2, b.Bounds.Y+b.Bounds.H/2)
	tt.Frame()
}

func TestSSHTaskCancelClearsSecretsAndStopsWorker(t *testing.T) {
	h := newDesktopHarness(t)
	started := make(chan struct{})
	finished := make(chan struct{})
	fake := &fakeSSHRunner{snap: clientcore.SSHSnapshot{Stage: clientcore.SSHStageConnecting}}
	fake.run = func(ctx context.Context) (*clientcore.SSHPairedServer, error) {
		close(started)
		<-ctx.Done()
		close(finished)
		return nil, ctx.Err()
	}
	h.d.sshTaskFactory = func(clientcore.SSHTaskOptions, clientcore.SSHConnectSpec) (clientui.SSHTaskRunner, error) {
		return fake, nil
	}
	h.d.openSSHDialog()
	h.d.mu.Lock()
	h.d.sshForm.Host = "linux.example.com"
	h.d.sshForm.User = "ubuntu"
	h.d.sshForm.Password = "super-secret-ssh-password"
	h.d.mu.Unlock()

	tt := ui.NewTester(func(c *ui.Context) { h.d.sshServerDialog(c) }, 960, 1100)
	tt.Frame()
	clickSSHButton(t, tt, "Connect over SSH")
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not enter fake task Run")
	}
	tt.Frame()
	clickSSHButton(t, tt, "Cancel setup")
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("Cancel setup did not unblock the task context")
	}
	tt.Frame()
	h.d.mu.Lock()
	defer h.d.mu.Unlock()
	if h.d.sshOpen || h.d.sshTask != nil {
		t.Fatal("SSH dialog remained open after cancel")
	}
	if h.d.sshForm.Password != "" || h.d.sshForm.PrivateKeyPEM != "" || h.d.sshForm.Passphrase != "" {
		t.Fatal("SSH secrets were not cleared on cancel")
	}
	if fake.cancelled == 0 {
		t.Fatal("Cancel was not forwarded to the runner")
	}
}

func TestSSHFormPersistsPairResultAndActivatesServer(t *testing.T) {
	h := newDesktopHarness(t)
	pin := "sha256:" + strings.Repeat("ab", 32)
	fake := &fakeSSHRunner{run: func(context.Context) (*clientcore.SSHPairedServer, error) {
		return &clientcore.SSHPairedServer{
			Name: "Build Linux", Endpoint: "https://127.0.0.1:59991", Pin: pin,
			Token: "device-token-ssh", DeviceID: "dev_01900000-0000-7000-8000-00000000abcd",
			Link: clientcore.LinkDirect,
		}, nil
	}}
	h.d.sshTaskFactory = func(clientcore.SSHTaskOptions, clientcore.SSHConnectSpec) (clientui.SSHTaskRunner, error) {
		return fake, nil
	}
	h.d.settingsOpen = true
	h.d.openSSHDialog()
	h.d.mu.Lock()
	h.d.sshForm.Host = "192.0.2.50"
	h.d.sshForm.User = "ubuntu"
	h.d.sshForm.Password = "password123"
	h.d.mu.Unlock()

	tt := ui.NewTester(func(c *ui.Context) { h.d.sshServerDialog(c) }, 960, 1100)
	tt.Frame()
	clickSSHButton(t, tt, "Connect over SSH")

	awaitSettings(t, tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		return h.d.activeServerID == pin && !h.d.sshOpen
	}, "SSH paired server to become active")

	if len(readRegistryMaybe(t, h.d.cfg.RegistryPath)) != 1 {
		t.Fatalf("registry did not persist the SSH paired server: %+v", readRegistryMaybe(t, h.d.cfg.RegistryPath))
	}
	if tok, ok := h.secrets.Get(pin); !ok || tok != "device-token-ssh" {
		t.Fatalf("device token not stored in secret store: %v", ok)
	}
	h.d.mu.Lock()
	defer h.d.mu.Unlock()
	if h.d.settingsOpen {
		t.Fatal("settings stayed open instead of landing on the new server")
	}
	if h.d.sshForm.Password != "" {
		t.Fatal("SSH password remained in the form after success")
	}
}

func TestSSHPromptButtonsForwardDecisionsAndOSGateMessage(t *testing.T) {
	h := newDesktopHarness(t)
	fake := &fakeSSHRunner{snap: clientcore.SSHSnapshot{
		Stage: clientcore.SSHStageProbing, WaitingFor: clientcore.SSHPromptOverwrite, PromptID: 11,
		Overwrite: &clientcore.OverwritePromptInfo{BinPath: "/home/u/.local/bin/artemisd", InstalledVersion: "0.1.0", Running: true},
	}}
	h.d.mu.Lock()
	h.d.sshForm = clientui.NewSSHFormDraft("u")
	h.d.sshTask = fake
	h.d.sshOpen = true
	h.d.mu.Unlock()

	tt := ui.NewTester(func(c *ui.Context) { h.d.sshServerDialog(c) }, 960, 900)
	tt.Frame()
	clickSSHButton(t, tt, "Overwrite and connect")
	fake.mu.Lock()
	gotOW := fake.lastOW
	fake.mu.Unlock()
	if gotOW == nil || *gotOW != clientcore.OverwriteReplace {
		t.Fatalf("overwrite button choice = %v, want Replace", gotOW)
	}

	fake.mu.Lock()
	fake.snap.WaitingFor = clientcore.SSHPromptHostKey
	fake.snap.HostKey = &clientcore.HostKeyPromptInfo{Address: "h:22", Fingerprint: "SHA256:abc"}
	fake.mu.Unlock()
	tt.Frame()
	clickSSHButton(t, tt, "Trust and continue")
	fake.mu.Lock()
	gotHK := fake.lastHK
	fake.mu.Unlock()
	if gotHK == nil || !*gotHK {
		t.Fatal("trust host key button did not approve the prompt")
	}

	// Terminal non-Linux failure has no trust/overwrite action and explains Linux-only.
	fake.mu.Lock()
	fake.snap = clientcore.SSHSnapshot{
		Stage: clientcore.SSHStageFailed, ErrorKind: clientcore.SSHErrUnsupportedOS, ErrorDetail: "Darwin",
	}
	fake.mu.Unlock()
	tt.Frame()
	if !tt.HasText("not Linux") || !tt.HasText("Darwin") {
		t.Fatalf("non-Linux error text not shown clearly: %q", tt.Texts())
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Trust and continue"); ok {
		t.Fatal("failed non-Linux view still offers trust action")
	}
}
