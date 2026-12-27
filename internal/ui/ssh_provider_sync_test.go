package ui

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

// TestDesktopSSHRelayPrefillRememberAndKeyStoreCallbacks proves the relay
// prompt pre-fills SuggestedRelayURL, defaults Remember to checked, forwards
// RememberKey on Connect via relay, and wires SSHTask key callbacks into the
// client's TokenStore without touching the registry file.
func TestDesktopSSHRelayPrefillRememberAndKeyStoreCallbacks(t *testing.T) {
	h := newDesktopHarness(t)
	fake := &fakeSSHRunner{snap: clientcore.SSHSnapshot{
		Stage: clientcore.SSHStageProbingDirect, WaitingFor: clientcore.SSHPromptRelay, PromptID: 7,
		Relay: &clientcore.SSHRelayPromptInfo{
			DirectURL: "https://203.0.113.9:4096", SuggestedRelayURL: "wss://relay.current.example",
		},
	}}
	fake.run = func(ctx context.Context) (*clientcore.SSHPairedServer, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	var captured clientcore.SSHTaskOptions
	h.d.sshTaskFactory = func(o clientcore.SSHTaskOptions, _ clientcore.SSHConnectSpec) (clientui.SSHTaskRunner, error) {
		captured = o
		return fake, nil
	}
	h.d.settingsOpen = true
	h.d.openSSHDialog()
	h.d.mu.Lock()
	h.d.sshForm.Host = "linux.example.com"
	h.d.sshForm.User = "ubuntu"
	h.d.sshForm.Password = "password123"
	h.d.mu.Unlock()

	tt := ui.NewTester(func(c *ui.Context) {
		h.d.viewMu.Lock()
		defer h.d.viewMu.Unlock()
		h.d.sshServerDialog(c)
	}, 960, 1100)
	tt.Frame()
	clickSSHButton(t, tt, "Connect over SSH")

	normURL := "wss://relay.current.example"
	if captured.SaveRelayEnrollKey == nil || captured.LookupRelayEnrollKey == nil || captured.ForgetRelayEnrollKey == nil {
		t.Fatal("relay enrollment key store callbacks were not wired")
	}
	captured.SaveRelayEnrollKey(normURL, "remembered-enroll-key-123")
	if v, ok := captured.LookupRelayEnrollKey(normURL); !ok || v != "remembered-enroll-key-123" {
		t.Fatalf("remembered key not read back from TokenStore: ok=%v", ok)
	}
	captured.ForgetRelayEnrollKey(normURL)
	if _, ok := captured.LookupRelayEnrollKey(normURL); ok {
		t.Fatal("ForgetRelayEnrollKey did not delete key from TokenStore")
	}
	if len(readRegistryMaybe(t, h.d.cfg.RegistryPath)) != 0 {
		t.Fatal("relay enrollment key handling must not write server registry")
	}

	awaitSettings(t, tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		return h.d.sshRelayURL == "wss://relay.current.example" && h.d.sshRememberRelayKey
	}, "relay URL prefill from SuggestedRelayURL")

	clickSSHButton(t, tt, "Connect via relay")
	awaitSettings(t, tt, func() bool {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return fake.lastRelay != nil
	}, "relay decision delivered")
	fake.mu.Lock()
	dec := *fake.lastRelay
	fake.mu.Unlock()
	if dec.Action != clientcore.SSHRelayUseRelay || dec.RelayURL != "wss://relay.current.example" || !dec.RememberKey {
		t.Fatalf("unexpected relay decision: %+v", dec)
	}
	h.d.cancelSSHTaskAndClose()
}

// TestDesktopSSHProviderSyncPromptRunsAndSavesMissingKeys proves after SSH
// pairing lands on the new server, the sync dialog asks from the PREVIOUS
// server, runs the sync seam, renders missing-key fields, and saves entered
// keys without persisting them client-side.
func TestDesktopSSHProviderSyncPromptRunsAndSavesMissingKeys(t *testing.T) {
	h := newDesktopHarness(t)
	pinB := "sha256:" + strings.Repeat("cd", 32)
	fake := &fakeSSHRunner{run: func(context.Context) (*clientcore.SSHPairedServer, error) {
		return &clientcore.SSHPairedServer{
			Name: "New Linux Box", Endpoint: "https://127.0.0.1:59993", Pin: pinB,
			Token: "device-token-sync-new", DeviceID: "dev_01900000-0000-7000-8000-00000000abcd",
			Link: clientcore.LinkDirect,
		}, nil
	}}
	h.d.sshTaskFactory = func(clientcore.SSHTaskOptions, clientcore.SSHConnectSpec) (clientui.SSHTaskRunner, error) {
		return fake, nil
	}
	var seamMu sync.Mutex
	runCalls := 0
	var savedKeys map[string]string
	h.d.sshSyncInspectFn = func(context.Context, *clientkit.Connection, clientcore.SSHProviderSyncOptions) (int, int, error) {
		return 2, 1, nil
	}
	h.d.sshSyncRunFn = func(context.Context, *clientkit.Connection, *clientkit.Connection, clientcore.SSHProviderSyncOptions) (*clientcore.SSHProviderSyncReport, error) {
		seamMu.Lock()
		runCalls++
		seamMu.Unlock()
		return &clientcore.SSHProviderSyncReport{
			Created: 1, SkippedExisting: 1, KeysCopied: 1, DefaultModelSet: "openai/gpt-5",
			Items: []clientcore.SSHProviderSyncItem{{ID: "anthropic", Name: "Anthropic", NeedsKey: true}},
		}, nil
	}
	h.d.sshSyncSaveFn = func(_ context.Context, _ *clientkit.Connection, values map[string]string) (int, error) {
		seamMu.Lock()
		defer seamMu.Unlock()
		savedKeys = map[string]string{}
		for k, v := range values {
			savedKeys[k] = v
		}
		return len(values), nil
	}

	h.d.settingsOpen = true
	h.d.openSSHDialog()
	h.d.mu.Lock()
	h.d.sshForm.Host = "192.0.2.77"
	h.d.sshForm.User = "ubuntu"
	h.d.sshForm.Password = "pw12345"
	h.d.mu.Unlock()

	tt := ui.NewTester(func(c *ui.Context) {
		h.d.viewMu.Lock()
		defer h.d.viewMu.Unlock()
		h.d.sshServerDialog(c)
		h.d.sshProviderSyncDialog(c)
	}, 1100, 1100)
	tt.Frame()
	clickSSHButton(t, tt, "Connect over SSH")

	awaitSettings(t, tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		return h.d.activeServerID == pinB && h.d.sshSyncOpen && h.d.sshSyncLoaded && h.d.sshSyncPhase == "confirm"
	}, "sync confirm prompt after SSH success on new server")
	tt.Frame()
	if !tt.HasText("Sync provider settings?") || !tt.HasText("Not now") {
		t.Fatalf("sync confirm dialog missing text: %q", tt.Texts())
	}

	clickSSHButton(t, tt, "Sync providers")
	awaitSettings(t, tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		return h.d.sshSyncPhase == "done"
	}, "sync report done phase")
	tt.Frame()
	if !tt.HasText("Provider sync finished") {
		t.Fatalf("done view missing summary: %q", tt.Texts())
	}
	if _, ok := tt.Access("API key: Anthropic"); !ok {
		t.Fatalf("missing key input accessible label: %q", tt.Texts())
	}

	h.d.viewMu.Lock()
	h.d.mu.Lock()
	h.d.sshSyncKeys[0].Value = "typed-anthropic-key-xyz"
	h.d.mu.Unlock()
	h.d.viewMu.Unlock()
	tt.Frame()
	clickSSHButton(t, tt, "Save keys and finish")

	awaitSettings(t, tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		return !h.d.sshSyncOpen
	}, "sync dialog closes after saving keys")
	seamMu.Lock()
	defer seamMu.Unlock()
	if runCalls != 1 || len(savedKeys) != 1 || savedKeys["anthropic"] != "typed-anthropic-key-xyz" {
		t.Fatalf("runCalls=%d savedKeys=%v", runCalls, savedKeys)
	}
}
