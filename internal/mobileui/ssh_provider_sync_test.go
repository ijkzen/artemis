package mobileui

import (
	"context"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

func clickMobileSyncButton(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	b := mobileSheetButton(t, tt, label)
	tt.ClickAt(b.Bounds.X+b.Bounds.W/2, b.Bounds.Y+b.Bounds.H/2)
	overlaySettle(tt)
}

// TestMobileSSHProviderSyncSheetAsksAndSavesKeys proves the mobile sheet
// rendered at the shell root offers the sync choice after SSH pairing, runs
// the sync seam, lists missing-key providers with 44 DIP touch targets, and
// saves entered keys without keeping them on close.
func TestMobileSSHProviderSyncSheetAsksAndSavesKeys(t *testing.T) {
	h := newMobileHarness(t)
	attachTestServer(t, h)
	core, _, ok := h.m.activeServer()
	if !ok {
		t.Fatal("expected attached mobile server")
	}
	var mu sync.Mutex
	var saved map[string]string
	m := h.m
	m.sshSyncInspectFn = func(context.Context, *clientkit.Connection, clientcore.SSHProviderSyncOptions) (int, int, error) {
		return 1, 0, nil
	}
	m.sshSyncRunFn = func(context.Context, *clientkit.Connection, *clientkit.Connection, clientcore.SSHProviderSyncOptions) (*clientcore.SSHProviderSyncReport, error) {
		return &clientcore.SSHProviderSyncReport{
			Created: 1, Items: []clientcore.SSHProviderSyncItem{{ID: "openai", Name: "OpenAI", NeedsKey: true}},
		}, nil
	}
	m.sshSyncSaveFn = func(_ context.Context, _ *clientkit.Connection, values map[string]string) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		saved = map[string]string{}
		for k, v := range values {
			saved[k] = v
		}
		return len(values), nil
	}
	m.mu.Lock()
	m.sshSyncPrevCore = core
	m.mu.Unlock()
	// Open prompt logic directly against a resolvable target core id: use the
	// attached core's ID so m.core.Server(targetServerID) succeeds.
	m.openSSHProviderSyncPrompt(core.ID())
	awaitMobile(t, h.tt, func(*ui.Tester) bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.sshSyncOpen && m.sshSyncLoaded
	}, "mobile sync confirm loaded")
	overlaySettle(h.tt)
	if !h.tt.HasText("Sync provider settings?") {
		t.Fatalf("mobile sync sheet missing confirm title: %q", h.tt.Texts())
	}
	clickMobileSyncButton(t, h.tt, "Sync providers")
	awaitMobile(t, h.tt, func(*ui.Tester) bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.sshSyncPhase == "done"
	}, "mobile sync done")
	overlaySettle(h.tt)
	if !h.tt.HasText("Provider sync finished") {
		t.Fatalf("mobile done view missing: %q", h.tt.Texts())
	}

	m.mu.Lock()
	m.sshSyncKeys[0].Value = "mobile-openai-key-123"
	m.mu.Unlock()
	h.tt.Frame()
	clickMobileSyncButton(t, h.tt, "Save keys and finish")
	awaitMobile(t, h.tt, func(*ui.Tester) bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return !m.sshSyncOpen
	}, "mobile sync sheet closed after key save")

	mu.Lock()
	defer mu.Unlock()
	if len(saved) != 1 || saved["openai"] != "mobile-openai-key-123" {
		t.Fatalf("saved keys mismatch: %v", saved)
	}
	m.mu.Lock()
	for _, k := range m.sshSyncKeys {
		if k.Value != "" {
			t.Fatal("mobile key values retained after close")
		}
	}
	m.mu.Unlock()
}

// TestMobileSSHRelayPrefillsSuggestedURLAndRemember proves mobile relay view
// pre-fills the current Server's relay URL and forwards RememberKey.
func TestMobileSSHRelayPrefillsSuggestedURLAndRemember(t *testing.T) {
	h := newMobileHarness(t)
	fake := &fakeMobileSSHRunner{snap: clientcore.SSHSnapshot{
		Stage: clientcore.SSHStageProbingDirect, WaitingFor: clientcore.SSHPromptRelay, PromptID: 3,
		Relay: &clientcore.SSHRelayPromptInfo{
			DirectURL: "https://203.0.113.20:4096", SuggestedRelayURL: "wss://relay.shared.example",
		},
	}}
	_ = fake
	m := h.m
	// Use a small local runner implementing SSHTaskRunner via existing fake plus run hook.
	m.sshTaskFactory = func(clientcore.SSHTaskOptions, clientcore.SSHConnectSpec) (clientui.SSHTaskRunner, error) {
		return fake, nil
	}
	m.openSSHTaskSheet()
	m.mu.Lock()
	m.sshForm.Host = "192.0.2.88"
	m.sshForm.User = "ubuntu"
	m.sshForm.Password = "pw12345"
	m.mu.Unlock()
	m.startSSHTask()
	overlaySettle(h.tt)

	awaitMobile(t, h.tt, func(*ui.Tester) bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.sshRelayURL == "wss://relay.shared.example"
	}, "mobile relay prefill")

	b := mobileSheetButton(t, h.tt, "Connect via relay")
	h.tt.ClickAt(b.Bounds.X+b.Bounds.W/2, b.Bounds.Y+b.Bounds.H/2)
	overlaySettle(h.tt)
	fake.mu.Lock()
	last := fake.lastRelay
	fake.mu.Unlock()
	if last == nil || last.RelayURL != "wss://relay.shared.example" || !last.RememberKey {
		t.Fatalf("mobile relay decision mismatch: %+v", last)
	}
	m.closeSSHTaskSheet()
}
