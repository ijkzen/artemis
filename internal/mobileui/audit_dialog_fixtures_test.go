package mobileui

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// Mobile dialog states join the mobile audit gate so alerts, custom
// overlays, clientui.Modal confirmations and bottom sheets are held to the
// touch invariants (44 DIP hit side) as well as dialog containment and
// dialog-overflow. Each open verifies its own content is on screen.

type mobileDialogFixture struct {
	name string
	w, h int
	open func(*testing.T) *ui.Tester
}

func mustMobileDialogOpen(t *testing.T, tt *ui.Tester, w, h int, prefs ui.Preferences, wantText string) *ui.Tester {
	t.Helper()
	tt.SetSize(w, h)
	auditSettle(tt, prefs)
	found := false
	for _, s := range tt.Texts() {
		if strings.Contains(s, wantText) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("the mobile dialog fixture's text %q is not on screen: %q", wantText, tt.Texts())
	}
	dialog, ok := tt.AccessByRole(ui.RoleDialog, "")
	if !ok {
		dialog, ok = tt.AccessByRole(ui.RoleAlertDialog, "")
	}
	if !ok || dialog.Bounds.W <= 0 || dialog.Bounds.H <= 0 {
		t.Fatalf("no visible dialog after opening %q: %+v", wantText, tt.AccessAll())
	}
	return tt
}

func mobileDialogAuditFixtures() []mobileDialogFixture {
	mcpSetup := func(t *testing.T, h *mobileHarness) *ui.Tester {
		base := mcpFakePath()
		h.fake.setRoute("GET", base, http.StatusOK, `{"servers":[
			{"name":"filesystem","source":"global","state":"ready","toolCount":1,"tools":[],
			 "command":["npx","-y","fs"]}]}`)
		h.fake.setRoute("GET", base+"/filesystem/resources", http.StatusOK, `{"items":[
			{"uri":"file:///docs","name":"docs","description":"Project docs","mimeType":"text/markdown"}]}`)
		h.fake.setRoute("POST", base+"/filesystem/resources/read", http.StatusOK,
			`{"contents":[{"uri":"file:///docs","mimeType":"text/markdown","text":"# docs body"}]}`)
		attachTestServer(t, h)
		h.fake.setRoute("GET", "/api/v1/devices", http.StatusOK, `{"items":[]}`)
		return openMCPCard(t, h)
	}

	scannerWithBackend := func(t *testing.T, b *fakeScannerBackend) (*mobileHarness, *ui.Tester) {
		h := newMobileHarness(t)
		h.openWorkspacesPage()
		installFakeScanner(t, h.m, b)
		return h, h.tt
	}

	sshFixture := func(name string, width, height int, prefs ui.Preferences, snap *clientcore.SSHSnapshot, want string) mobileDialogFixture {
		return mobileDialogFixture{name: name, w: width, h: height, open: func(t *testing.T) *ui.Tester {
			h := newMobileHarness(t)
			tt := openAuditSettings(t, h)
			h.m.mu.Lock()
			h.m.sshForm.Host = "build.example.com"
			h.m.sshForm.User = "build"
			h.m.sshForm.Port = "22"
			h.m.sshForm.ServerPort = "4096"
			h.m.sshForm.Password = "memory-only"
			if snap != nil {
				h.m.sshTask = &fakeMobileSSHRunner{snap: *snap}
			}
			h.m.sshOpen = true
			h.m.mu.Unlock()
			return mustMobileDialogOpen(t, tt, width, height, prefs, want)
		}}
	}

	return []mobileDialogFixture{
		sshFixture("servers ssh form", 390, 844, auditMotionPrefs, nil, "Connect over SSH"),
		sshFixture("servers ssh form 200% text", 320, 844, auditTextScalePrefs, nil, "Connect over SSH"),
		sshFixture("servers ssh host key", 390, 844, auditMotionPrefs, &clientcore.SSHSnapshot{
			Stage: clientcore.SSHStageConnecting, WaitingFor: clientcore.SSHPromptHostKey, PromptID: 1,
			HostKey: &clientcore.HostKeyPromptInfo{Address: "build.example.com:22", KeyType: "ssh-ed25519", Fingerprint: "SHA256:ssh-fp"},
		}, "Trust this SSH host?"),
		sshFixture("servers ssh overwrite", 390, 844, auditMotionPrefs, &clientcore.SSHSnapshot{
			Stage: clientcore.SSHStageProbing, WaitingFor: clientcore.SSHPromptOverwrite, PromptID: 2,
			Overwrite: &clientcore.OverwritePromptInfo{BinPath: "/home/build/.local/bin/artemisd", InstalledVersion: "0.1.0", Running: true},
		}, "Server already installed"),
		sshFixture("servers ssh relay", 390, 844, auditMotionPrefs, &clientcore.SSHSnapshot{
			Stage: clientcore.SSHStageProbingDirect, WaitingFor: clientcore.SSHPromptRelay, PromptID: 3,
			ErrorKind: clientcore.SSHErrRelayEnrollUnauthorized,
			Relay:     &clientcore.SSHRelayPromptInfo{DirectURL: "https://build.example.com:4096"},
		}, "Direct connection unavailable"),
		{name: "session-remove dialog", w: 390, h: 844, open: func(t *testing.T) *ui.Tester {
			groups := []groupSession{
				{ID: testIdleSessionID, Title: "Idle", Status: "idle", Updated: 800, workspace: wireWorkspace},
			}
			h := newMobileHarness(t)
			reloadSummaries(t, h, summariesForGroups(groups))
			h.tt.SetSize(390, 844)
			openProjectSessionList(t, h)
			h.m.beginDeleteSession(testIdleSessionID)
			return mustMobileDialogOpen(t, h.tt, 390, 844, auditMotionPrefs,
				"Its conversation and history will be deleted")
		}},
		{name: "session-remove dialog 200% text", w: 320, h: 844, open: func(t *testing.T) *ui.Tester {
			groups := []groupSession{
				{ID: testIdleSessionID, Title: "Idle", Status: "idle", Updated: 800, workspace: wireWorkspace},
			}
			h := newMobileHarness(t)
			reloadSummaries(t, h, summariesForGroups(groups))
			h.tt.SetSize(320, 844)
			openProjectSessionList(t, h)
			h.m.beginDeleteSession(testIdleSessionID)
			return mustMobileDialogOpen(t, h.tt, 320, 844, auditTextScalePrefs,
				"Its conversation and history will be deleted")
		}},
		{name: "relay sheet", w: 390, h: 844, open: func(t *testing.T) *ui.Tester {
			h := newMobileHarness(t)
			attachTestServer(t, h)
			h.fake.setRoute("GET", "/api/v1/config", 200,
				`{"revision":"cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","scope":"global","sources":[],"diagnostics":[],"values":{},"updated":1}`)
			server, _, ok := h.m.activeServer()
			if !ok {
				t.Fatal("no active server for relay sheet fixture")
			}
			tt := openAuditSettings(t, h)
			h.m.openRelaySheet(server)
			awaitMobile(t, tt, func(_ *ui.Tester) bool {
				h.m.mu.Lock()
				defer h.m.mu.Unlock()
				return !h.m.relayLoading
			}, "relay sheet load")
			return mustMobileDialogOpen(t, tt, 390, 844, auditMotionPrefs, "Relay settings")
		}},
		{name: "relay sheet configured read-only", w: 390, h: 844, open: func(t *testing.T) *ui.Tester {
			h := newMobileHarness(t)
			attachTestServer(t, h)
			h.fake.setRoute("GET", "/api/v1/config", 200,
				`{"revision":"cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","scope":"global","sources":[],"diagnostics":[],"values":{"relay":{"url":"wss://relay.example.com","relayId":"rly_ABCDEFGHIJKLMNOPQRSTUV","pairLink":"auto","token":"[REDACTED]"}},"updated":1}`)
			server, _, ok := h.m.activeServer()
			if !ok {
				t.Fatal("no active server for configured relay sheet fixture")
			}
			tt := openAuditSettings(t, h)
			h.m.openRelaySheet(server)
			awaitMobile(t, tt, func(_ *ui.Tester) bool {
				h.m.mu.Lock()
				defer h.m.mu.Unlock()
				return !h.m.relayLoading && h.m.relaySaved.Configured
			}, "configured relay sheet load")
			return mustMobileDialogOpen(t, tt, 390, 844, auditMotionPrefs, "wss://relay.example.com")
		}},
		{name: "servers-remove alert", w: 390, h: 844, open: func(t *testing.T) *ui.Tester {
			h := newMobileHarness(t)
			attachTestServer(t, h)
			tt := openAuditSettings(t, h)
			h.m.removeServerID = h.m.activeServerIDString()
			h.m.removeServerOpen = true
			return mustMobileDialogOpen(t, tt, 390, 844, auditMotionPrefs, "Remove server")
		}},
		{name: "mcp-remove alert", w: 390, h: 844, open: func(t *testing.T) *ui.Tester {
			h := newMobileHarness(t)
			tt := mcpSetup(t, h)
			h.m.mcpRemoveName = "filesystem"
			h.m.mcpRemoveOpen = true
			return mustMobileDialogOpen(t, tt, 390, 844, auditMotionPrefs, "Delete MCP server")
		}},
		{name: "mcp-resources alert", w: 390, h: 844, open: func(t *testing.T) *ui.Tester {
			h := newMobileHarness(t)
			tt := mcpSetup(t, h)
			longPressElement(t, tt, "filesystem")
			if err := tt.Click("Resources"); err != nil {
				t.Fatalf("the sheet's Resources item is not clickable: %v", err)
			}
			awaitMobile(t, tt, func(tt *ui.Tester) bool { return tt.HasText("file:///docs") }, "the resources listing")
			if err := tt.Click("Read"); err != nil {
				t.Fatalf("the read action is not clickable: %v", err)
			}
			awaitMobile(t, tt, func(tt *ui.Tester) bool { return tt.HasText("# docs body") }, "the read")
			return mustMobileDialogOpen(t, tt, 390, 844, auditMotionPrefs, "# docs body")
		}},
		{name: "session action sheet", w: 390, h: 844, open: func(t *testing.T) *ui.Tester {
			groups := numberedRootSessions(2, wireWorkspace)
			groups[0].ID = "sess_root_1"
			groups[0].Title = "Idle root"
			h := newMobileHarness(t)
			reloadSummaries(t, h, summariesForGroups(groups))
			h.tt.SetSize(390, 844)
			openProjectSessionList(t, h)
			row, ok := h.tt.Access("Session Idle root")
			if !ok {
				t.Fatalf("session row missing: %q", h.tt.Texts())
			}
			cx, cy := row.Bounds.X+row.Bounds.W/2, row.Bounds.Y+row.Bounds.H/2
			h.tt.FingerDown(cx, cy)
			h.tt.Advance(600 * time.Millisecond)
			h.tt.Frame()
			h.tt.FingerUp(cx, cy)
			overlaySettle(h.tt)
			return mustMobileDialogOpen(t, h.tt, 390, 844, auditMotionPrefs, "Delete session")
		}},
		{name: "scanner preview", w: 390, h: 844, open: func(t *testing.T) *ui.Tester {
			b := newFakeScannerBackend()
			b.setChecks(permGranted)
			h, tt := scannerWithBackend(t, b)
			h.m.openServerScanner()
			awaitMobile(t, tt, func(*ui.Tester) bool { return scanStageOf(h.m) == scanStageReady }, "audit scanner preview ready")
			return mustMobileDialogOpen(t, tt, 390, 844, auditMotionPrefs, "Point the camera")
		}},
		{name: "scanner denied", w: 390, h: 844, open: func(t *testing.T) *ui.Tester {
			b := newFakeScannerBackend()
			b.setChecks(permDenied)
			h, tt := scannerWithBackend(t, b)
			h.m.openServerScanner()
			awaitMobile(t, tt, func(*ui.Tester) bool { return scanStageOf(h.m) == scanStageDenied }, "audit scanner denied")
			return mustMobileDialogOpen(t, tt, 390, 844, auditMotionPrefs, "Camera access is off")
		}},
		{name: "scanner denied 200% text", w: 320, h: 844, open: func(t *testing.T) *ui.Tester {
			b := newFakeScannerBackend()
			b.setChecks(permDenied)
			h, tt := scannerWithBackend(t, b)
			h.m.openServerScanner()
			awaitMobile(t, tt, func(*ui.Tester) bool { return scanStageOf(h.m) == scanStageDenied }, "audit scanner denied 200%")
			return mustMobileDialogOpen(t, tt, 320, 844, auditTextScalePrefs, "Camera access is off")
		}},
		{name: "scanner unsupported", w: 390, h: 844, open: func(t *testing.T) *ui.Tester {
			b := newFakeScannerBackend()
			b.previewErr = errors.ErrUnsupported
			h, tt := scannerWithBackend(t, b)
			h.m.openServerScanner()
			awaitMobile(t, tt, func(*ui.Tester) bool { return scanStageOf(h.m) == scanStageUnsupported }, "audit scanner unsupported")
			return mustMobileDialogOpen(t, tt, 390, 844, auditMotionPrefs, "cannot use the camera")
		}},
		{name: "scanner unsupported 200% text", w: 320, h: 844, open: func(t *testing.T) *ui.Tester {
			b := newFakeScannerBackend()
			b.previewErr = errors.ErrUnsupported
			h, tt := scannerWithBackend(t, b)
			h.m.openServerScanner()
			awaitMobile(t, tt, func(*ui.Tester) bool { return scanStageOf(h.m) == scanStageUnsupported }, "audit scanner unsupported 200%")
			return mustMobileDialogOpen(t, tt, 320, 844, auditTextScalePrefs, "cannot use the camera")
		}},
		{name: "ssh provider sync confirm", w: 390, h: 844, open: func(t *testing.T) *ui.Tester {
			h := newMobileHarness(t)
			h.m.mu.Lock()
			h.m.sshSyncOpen = true
			h.m.sshSyncLoaded = true
			h.m.sshSyncPhase = "confirm"
			h.m.sshSyncSrcCount = 3
			h.m.sshSyncLocalKeys = 0
			h.m.sshSyncSrcName = "Build box"
			h.m.mu.Unlock()
			overlaySettle(h.tt)
			return mustMobileDialogOpen(t, h.tt, 390, 844, auditMotionPrefs, "Sync provider settings?")
		}},
		{name: "ssh provider sync keys", w: 390, h: 844, open: func(t *testing.T) *ui.Tester {
			h := newMobileHarness(t)
			h.m.mu.Lock()
			h.m.sshSyncOpen = true
			h.m.sshSyncLoaded = true
			h.m.sshSyncPhase = "done"
			h.m.sshSyncReport = &clientcore.SSHProviderSyncReport{Created: 2, SkippedExisting: 1, KeysCopied: 0}
			h.m.sshSyncKeys = []sshSyncKeyEntryMobile{{ID: "openai", Name: "OpenAI"}, {ID: "anthropic", Name: "Anthropic"}}
			h.m.mu.Unlock()
			overlaySettle(h.tt)
			return mustMobileDialogOpen(t, h.tt, 390, 844, auditMotionPrefs, "Provider sync finished")
		}},
	}
}
