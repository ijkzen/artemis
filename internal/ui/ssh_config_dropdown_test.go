package ui

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/ijkzen/artemis/internal/clientcore"
	"golang.org/x/crypto/ssh"
)

// TestDesktopSSHConfigDropdownFillsFormWithoutAutoConnect proves selecting a
// ~/.ssh/config entry fills host/port/user/key into the form (reading the
// identity file into memory without deleting the original), supports
// ProxyJump passthrough, and does NOT start a connection by itself.
func TestDesktopSSHConfigDropdownFillsFormWithoutAutoConnect(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(sshDir, "id_deploy")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := "Host devbox\n  HostName 203.0.113.40\n  Port 2202\n  User deploy\n  IdentityFile " + keyPath +
		"\nHost cmdhost\n  HostName 203.0.113.41\n  ProxyCommand nc -X connect %h %p\n" +
		"Host plainjump\n  HostName 203.0.113.42\n  ProxyJump bastion\n"
	configPath := filepath.Join(sshDir, "config")
	if err := os.WriteFile(configPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	h := newDesktopHarness(t)
	h.d.mu.Lock()
	h.d.sshConfigPath = configPath
	h.d.sshConfigHome = home
	h.d.mu.Unlock()
	h.d.openSSHDialog()

	tt := ui.NewTester(func(c *ui.Context) {
		h.d.viewMu.Lock()
		defer h.d.viewMu.Unlock()
		h.d.sshServerDialog(c)
	}, 960, 1200)
	tt.Frame()
	awaitSettings(t, tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		return len(h.d.sshConfigEntries) == 3 && !h.d.sshConfigLoading
	}, "ssh config entries loaded")

	clickSSHConfigItem(t, tt, "Choose a ~/.ssh/config host", "devbox")
	awaitSettings(t, tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		return strings.Contains(h.d.sshForm.PrivateKeyPEM, "PRIVATE KEY") && !h.d.sshKeyBusy
	}, "IdentityFile loaded into memory")

	h.d.mu.Lock()
	form := h.d.sshForm
	task := h.d.sshTask
	h.d.mu.Unlock()
	if form.Host != "203.0.113.40" || form.Port != "2202" || form.User != "deploy" ||
		form.AuthMode != clientcore.SSHAuthKey || form.KeyFileName != "id_deploy" {
		t.Fatalf("dropdown did not fill host/port/user/key: %+v", form)
	}
	if task != nil {
		t.Fatal("selecting an SSH Config host auto-connected instead of only filling the form")
	}
	if _, err := os.Stat(keyPath); err != nil {
		t.Fatalf("user's IdentityFile was modified or removed: %v", err)
	}

	// A host without IdentityFile clears the previously loaded key so the
	// wrong private key is never reused against another machine.
	clickSSHConfigItem(t, tt, "devbox", "plainjump")
	tt.Frame()
	h.d.mu.Lock()
	form = h.d.sshForm
	h.d.mu.Unlock()
	if form.Host != "203.0.113.42" || form.PrivateKeyPEM != "" || form.KeyFileName != "" || form.ProxyJump != "bastion" {
		t.Fatalf("non-key selection did not clear previous key or set ProxyJump: %+v", form)
	}
	if !tt.HasText("Connects through jump host(s): bastion") {
		t.Fatalf("ProxyJump info note missing: %q", tt.Texts())
	}

	// ProxyCommand entry warns clearly and disables the submit button.
	clickSSHConfigItem(t, tt, "plainjump", "cmdhost")
	tt.Frame()
	h.d.mu.Lock()
	form = h.d.sshForm
	h.d.mu.Unlock()
	if form.ProxyCommand == "" {
		t.Fatal("ProxyCommand entry was not loaded into draft")
	}
	if !tt.HasText("ProxyCommand") || !tt.HasText("does not execute") {
		t.Fatalf("ProxyCommand explanation warning not rendered: %q", tt.Texts())
	}
	submit, ok := tt.AccessByRole(ui.RoleButton, "Connect over SSH")
	if !ok || !submit.Disabled {
		t.Fatalf("submit should be disabled for ProxyCommand host: ok=%v %+v", ok, submit)
	}
	tt.ClickAt(submit.Bounds.X+submit.Bounds.W/2, submit.Bounds.Y+submit.Bounds.H/2)
	tt.Frame()
	h.d.mu.Lock()
	task = h.d.sshTask
	h.d.mu.Unlock()
	if task != nil {
		t.Fatal("ProxyCommand host started an SSH task despite disabled submit")
	}
}

func clickSSHConfigItem(t *testing.T, tt *ui.Tester, triggerLabel, itemLabel string) {
	t.Helper()
	trigger, ok := tt.AccessByRole(ui.RoleMenuButton, triggerLabel)
	if !ok {
		trigger, ok = tt.Access(triggerLabel)
	}
	if !ok || trigger.Bounds.W <= 0 {
		t.Fatalf("dropdown trigger %q not found: %q", triggerLabel, tt.Texts())
	}
	tt.ClickAt(trigger.Bounds.X+trigger.Bounds.W/2, trigger.Bounds.Y+trigger.Bounds.H/2)
	tt.Frame()

	item, ok := tt.AccessByRole(ui.RoleMenuItem, itemLabel)
	if !ok {
		// Fall back to matching visible text or button node (menu item row).
		for _, info := range tt.AccessAll() {
			if info.Name == itemLabel && info.Bounds.W > 0 {
				item = info
				ok = true
				break
			}
		}
	}
	if !ok || item.Bounds.W <= 0 {
		t.Fatalf("dropdown item %q not found after opening menu: %q", itemLabel, tt.Texts())
	}
	tt.ClickAt(item.Bounds.X+item.Bounds.W/2, item.Bounds.Y+item.Bounds.H/2)
	tt.Frame()
}
