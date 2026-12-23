package mobileui

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
)

// A settings search hit opens its category, closes the sheet, and arms the
// two-second highlight on the matching row.
func TestMobileSettingsSearchJumpsToRow(t *testing.T) {
	h := newMobileHarness(t)
	tt := openSettingsList(t, h)
	if err := tt.Click("Search settings"); err != nil {
		t.Fatalf("open settings search: %v", err)
	}
	overlaySettle(tt)
	h.m.settingsSearchQuery = "theme"
	tt.Frame()
	if err := tt.Click("Appearance"); err != nil {
		t.Fatalf("pick Appearance result: %v", err)
	}
	tt.Frame()
	if m := h.m; m.topSettingsCategory() != "general" || m.settingsSearchOpen ||
		!m.jumpActive("general.appearance") {
		t.Fatalf("jump state category=%q open=%v active=%v",
			h.m.topSettingsCategory(), h.m.settingsSearchOpen, h.m.jumpActive("general.appearance"))
	}
	if !tt.HasText("Language") {
		t.Errorf("general page did not render after jump: %q", tt.Texts())
	}
}

// Multiple subagent tabs and attachment tabs coexist and per-workspace tab
// sets restore when returning to their workspace.
func TestMobilePanelMultiTabAndWorkspaceMemory(t *testing.T) {
	h := newMobileHarness(t)
	h.m.openPanelSubagent("child_a", "Alpha child")
	h.m.openPanelSubagent("child_b", "Beta child")
	if h.m.panelTab != mobileSubagentTabKind("child_b") {
		t.Fatalf("active tab = %q, want second child", h.m.panelTab)
	}

	path := t.TempDir() + "/notes.md"
	if err := os.WriteFile(path, []byte("# tab body\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ref := attachmentRef{name: "notes.md", mime: "text/markdown", path: path}
	m := h.m
	m.openPanelAttachment(ref)
	attKey := ref.key()
	contains := func(kind string) bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, k := range m.panelTabs {
			if k == kind {
				return true
			}
		}
		return false
	}
	if !contains(mobileSubagentTabKind("child_a")) || !contains(mobileSubagentTabKind("child_b")) || !contains(attKey) {
		t.Fatalf("open tab set lost tabs: %v", m.panelTabs)
	}
	if m.panelTab != attKey {
		t.Errorf("active attachment tab = %q, want %q", m.panelTab, attKey)
	}

	// Switching the open draft's workspace swaps in the other workspace's
	// tab set and back restores these tabs.
	m.openDraft("ws_other")
	m.syncMobilePanelWorkspace()
	if contains(mobileSubagentTabKind("child_a")) {
		t.Fatalf("other workspace inherited this workspace's tabs: %v", m.panelTabs)
	}
	m.openDraft(wireWorkspace)
	m.syncMobilePanelWorkspace()
	if !contains(mobileSubagentTabKind("child_a")) || !contains(attKey) {
		t.Fatalf("returning to workspace did not restore its tab set: %v", m.panelTabs)
	}
}

// With notifications enabled, leaving the foreground keeps connections
// open and marks the core non-foreground; disabling them restores suspend.
func TestMobileNotificationPreferenceControlsBackgroundSuspend(t *testing.T) {
	h := newMobileHarness(t)
	h.m.setNotifications(true)
	h.m.onAppInactive()
	if h.m.core.Foreground() {
		t.Error("core stayed foreground after backgrounding")
	}
	if h.server.Connection().State() == clientkit.StateSuspended {
		t.Error("connections suspended while notifications were enabled")
	}
	h.m.onAppActive()
	if !h.m.core.Foreground() {
		t.Error("core stayed non-foreground after returning active")
	}

	h.m.setNotifications(false)
	h.m.onAppInactive()
	deadline := time.Now().Add(3 * time.Second)
	for h.server.Connection().State() != clientkit.StateSuspended && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := h.server.Connection().State(); got != clientkit.StateSuspended {
		t.Errorf("connection state = %v, want suspended with notifications off", got)
	}
	h.m.onAppActive()
}

// Notification payloads carry only the localized kind, IDs round-trip for
// click routing, and a click opens the target session.
func TestMobileNotificationIDAndClickRoute(t *testing.T) {
	h := newMobileHarness(t)
	var gotID, gotBody string
	var onClick func()
	h.m.cfg.Notify = func(id, title, body string, click func()) {
		gotID, gotBody, onClick = id, body, click
	}
	intent := clientcore.AttentionIntent{
		Server: "wire", Session: clientcore.ParseID(wireSession2), Kind: clientcore.AttentionApproval,
	}
	h.m.notifyAttention(intent)
	if gotBody != "Approval waiting" || strings.Contains(gotBody, "prompt") {
		t.Fatalf("notification body = %q", gotBody)
	}
	back, ok := mobileIntentOfNotificationID(gotID)
	if !ok || back.Server != intent.Server || back.Session != intent.Session || back.Kind != intent.Kind {
		t.Fatalf("notification ID round-trip failed: %+v", back)
	}
	if _, ok := mobileIntentOfNotificationID("other|app"); ok {
		t.Fatal("foreign notification ID accepted")
	}
	onClick()
	if h.m.activeSessionID != wireSession2 {
		t.Errorf("notification click landed on session %q, want %s", h.m.activeSessionID, wireSession2)
	}
}

// Deep links refuse malformed URLs before any network work, open the shared
// confirmation sheet at the root for valid links, and dedupe active repeats.
func TestMobilePairDeepLinkOpensConfirmSheet(t *testing.T) {
	h := newMobileHarness(t)
	h.m.handlePairDeepLink("artemis://other?version=1")
	h.tt.Frame()
	if h.m.pasteOpen {
		t.Fatal("non-pair deep link opened the sheet")
	}

	link, err := clientkit.FormatPairLink(clientkit.PairingPayload{
		Version: clientkit.PairLinkVersion, Endpoint: "https://127.0.0.1:1",
		Code: strings.Repeat("A", 43), Fingerprint: "sha256:" + strings.Repeat("ab", 32),
		ProtocolMajor: 1, ServerName: "Build box",
	})
	if err != nil {
		t.Fatalf("format pair link: %v", err)
	}
	// Pre-seed an active probing sheet for the same link: the handler must
	// dedupe without restarting the probe or resetting its stage.
	h.m.pasteOpen = true
	h.m.pasteLink = link
	h.m.pasteStage = "probing"
	h.m.handlePairDeepLink(link)
	if h.m.pasteStage != "probing" || !h.m.pasteOpen {
		t.Fatalf("duplicate deep link disturbed probing state: %q", h.m.pasteStage)
	}
	h.m.resetPaste()
	h.m.handlePairDeepLink(link)
	if !h.m.pasteOpen || h.m.pasteLink != link {
		t.Fatalf("valid deep link did not open sheet with link: open=%v", h.m.pasteOpen)
	}
	h.tt.Frame()
	h.m.resetPaste()
	h.tt.Frame()
}
