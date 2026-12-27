package ui

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// Every dialog state below opens a real dialog on a settled frame and then
// faces the same rendered-frame audit rules as the page fixtures. Before
// these rows existed, the audit table opened almost no dialogs: pages and
// one popover were audited, so an inner column sized to the panel's outer
// width (painting text fields 12 DIP past the Relay dialog's card) passed
// make check as long as its submit request still reached the server.
//
// Each open function returns only after confirming the dialog's own text is
// on screen and a visible dialog role is in the accessibility tree, so a
// broken setup can never audit a plain page and pass vacuously.

func mustDialogFixtureOpen(t *testing.T, tt *ui.Tester, w, h int, prefs ui.Preferences, wantText string) *ui.Tester {
	t.Helper()
	tt.SetSize(w, h)
	auditSettle(tt, prefs)
	if !textsContain(tt.Texts(), wantText) {
		t.Fatalf("the dialog fixture's text %q is not on screen: %q", wantText, tt.Texts())
	}
	dialog, ok := tt.AccessByRole(ui.RoleDialog, "")
	if !ok {
		dialog, ok = tt.AccessByRole(ui.RoleAlertDialog, "")
	}
	if !ok || dialog.Bounds.W <= 0 || dialog.Bounds.H <= 0 {
		t.Fatalf("no visible dialog in the accessibility tree after opening %q: %+v", wantText, tt.AccessAll())
	}
	return tt
}

func dialogAuditFixtures() []auditFixture {
	prefs := auditMotionPrefs
	serversPage := func(t *testing.T) (*desktopHarness, *ui.Tester) {
		h, tt := serversLayoutHarness(t)
		return h, tt
	}

	type entry struct {
		name     string
		w, h     int
		prefs    ui.Preferences
		prepare  func(*testing.T, *desktopHarness, *ui.Tester) string
		wantText string
	}

	openSettingsPage := func(open func(*testing.T, *desktopHarness) *ui.Tester) func(*testing.T) (*desktopHarness, *ui.Tester) {
		return func(t *testing.T) (*desktopHarness, *ui.Tester) {
			h := newDesktopHarness(t)
			return h, open(t, h)
		}
	}

	setStatic := func(want string, set func(h *desktopHarness)) entry {
		return entry{wantText: want, prepare: func(t *testing.T, h *desktopHarness, _ *ui.Tester) string {
			t.Helper()
			set(h)
			return want
		}}
	}

	raw := []entry{
		setStatic("Connect over SSH", func(h *desktopHarness) {
			h.d.sshForm = clientui.NewSSHFormDraft("build")
			h.d.sshForm.Password = "memory-only"
			h.d.sshOpen = true
		}),
		setStatic("Pair from a link", func(h *desktopHarness) {
			h.d.pastePairOpen = true
		}),
		setStatic("Rename server", func(h *desktopHarness) {
			h.d.renameOpen = true
			h.d.renameValue = "Build box"
		}),
		setStatic("Remove server", func(h *desktopHarness) {
			h.d.removeServerID = serversTestFingerA
			h.d.removeServerOpen = true
		}),
		setStatic("Revoke device", func(h *desktopHarness) {
			h.d.removeDeviceID = serversTestDevice
			h.d.removeDeviceName = "Phone"
			h.d.removeDeviceOpen = true
		}),
		setStatic("Delete MCP server \"filesystem\"?", func(h *desktopHarness) {
			h.d.mcpDeleteName = "filesystem"
			h.d.mcpDeleteOpen = true
		}),
		setStatic("Delete command", func(h *desktopHarness) {
			h.d.commandDeleteID = "review"
			h.d.commandDeleteOpen = true
		}),
		setStatic("Delete agent \"reviewer\"?", func(h *desktopHarness) {
			h.d.agentDeleteID = "reviewer"
			h.d.agentDeleteOpen = true
		}),
		setStatic("Delete skill \"release-notes\"?", func(h *desktopHarness) {
			h.d.skillDeleteID = "release-notes"
			h.d.skillDeleteOpen = true
		}),
	}
	names := []string{
		"dialog servers ssh form",
		"dialog servers paste link",
		"dialog servers rename",
		"dialog servers remove",
		"dialog devices remove",
		"dialog mcp delete",
		"dialog commands delete",
		"dialog agents delete",
		"dialog skills delete",
	}
	pages := []func(*testing.T) (*desktopHarness, *ui.Tester){
		serversPage, serversPage, serversPage, serversPage, serversPage,
		openSettingsPage(openMCPSettings),
		openSettingsPage(openCommandsSettings),
		openSettingsPage(openAgentsSettings),
		openSettingsPage(openSkillsSettings),
	}

	var fixtures []auditFixture
	add := func(fx entry, page func(*testing.T) (*desktopHarness, *ui.Tester)) {
		fixtures = append(fixtures, auditFixture{
			name: fx.name, w: fx.w, h: fx.h,
			open: func(t *testing.T) *ui.Tester {
				h, tt := page(t)
				want := fx.wantText
				if fx.prepare != nil {
					want = fx.prepare(t, h, tt)
				}
				return mustDialogFixtureOpen(t, tt, fx.w, fx.h, fx.prefs, want)
			},
		})
	}

	for i := range raw {
		raw[i].name = names[i]
		raw[i].w, raw[i].h, raw[i].prefs = 1280, 820, prefs
		add(raw[i], pages[i])
	}
	add(entry{
		name: "dialog servers ssh config select", w: 1280, h: 900, prefs: prefs, wantText: "From SSH config",
		prepare: func(t *testing.T, h *desktopHarness, _ *ui.Tester) string {
			t.Helper()
			h.d.mu.Lock()
			defer h.d.mu.Unlock()
			h.d.sshForm = clientui.NewSSHFormDraft("build")
			h.d.sshForm.Password = "memory-only"
			h.d.sshForm.ProxyJump = "edge"
			h.d.sshConfigPath = filepath.Join(t.TempDir(), "absent_ssh_config")
			h.d.sshConfigEntries = []clientcore.SSHConfigEntry{
				{Alias: "build-bastion", HostName: "bastion.internal", Port: 22, User: "deploy", ProxyJump: "edge"},
				{Alias: "staging-api", HostName: "staging.internal", Port: 2222, User: "admin"},
			}
			h.d.sshConfigSelected = "build-bastion"
			h.d.sshConfigLoadedFor = h.d.sshConfigPath
			h.d.sshOpen = true
			return "From SSH config"
		},
	}, serversPage)
	add(entry{
		name: "dialog servers ssh provider sync", w: 1280, h: 860, prefs: prefs, wantText: "Sync provider settings?",
		prepare: func(t *testing.T, h *desktopHarness, _ *ui.Tester) string {
			t.Helper()
			h.d.mu.Lock()
			defer h.d.mu.Unlock()
			h.d.sshOpen = false
			h.d.sshSyncOpen = true
			h.d.sshSyncLoaded = true
			h.d.sshSyncPhase = "confirm"
			h.d.sshSyncSrcCount = 3
			h.d.sshSyncLocalKeys = 2
			h.d.sshSyncSrcName = "Build box"
			return "Sync provider settings?"
		},
	}, serversPage)
	add(entry{
		name: "dialog servers ssh provider sync keys", w: 1280, h: 900, prefs: prefs, wantText: "Provider sync finished",
		prepare: func(t *testing.T, h *desktopHarness, _ *ui.Tester) string {
			t.Helper()
			h.d.mu.Lock()
			defer h.d.mu.Unlock()
			h.d.sshOpen = false
			h.d.sshSyncOpen = true
			h.d.sshSyncLoaded = true
			h.d.sshSyncPhase = "done"
			h.d.sshSyncReport = &clientcore.SSHProviderSyncReport{Created: 2, SkippedExisting: 1, KeysCopied: 0}
			h.d.sshSyncKeys = []sshSyncKeyEntry{{ID: "openai", Name: "OpenAI"}, {ID: "anthropic", Name: "Anthropic"}}
			return "Provider sync finished"
		},
	}, serversPage)

	setSSHSnapshot := func(snap clientcore.SSHSnapshot) func(h *desktopHarness) {
		return func(h *desktopHarness) {
			h.d.mu.Lock()
			h.d.sshForm = clientui.NewSSHFormDraft("build")
			h.d.sshTask = &fakeSSHRunner{snap: snap}
			h.d.sshOpen = true
			h.d.mu.Unlock()
		}
	}
	for _, fx := range []entry{
		{
			name: "dialog servers ssh host key", w: 1280, h: 820, prefs: prefs, wantText: "Trust this SSH host?",
			prepare: func(t *testing.T, h *desktopHarness, _ *ui.Tester) string {
				setSSHSnapshot(clientcore.SSHSnapshot{
					Stage: clientcore.SSHStageConnecting, WaitingFor: clientcore.SSHPromptHostKey, PromptID: 1,
					HostKey: &clientcore.HostKeyPromptInfo{Address: "example.com:22", KeyType: "ssh-ed25519", Fingerprint: "SHA256:example-host-fingerprint"},
				})(h)
				return "Trust this SSH host?"
			},
		},
		{
			name: "dialog servers ssh overwrite", w: 1280, h: 820, prefs: prefs,
			prepare: func(t *testing.T, h *desktopHarness, _ *ui.Tester) string {
				setSSHSnapshot(clientcore.SSHSnapshot{
					Stage: clientcore.SSHStageProbing, WaitingFor: clientcore.SSHPromptOverwrite, PromptID: 2,
					Overwrite: &clientcore.OverwritePromptInfo{BinPath: "/home/build/.local/bin/artemisd", InstalledVersion: "0.1.0", Running: true},
				})(h)
				return "Server already installed"
			},
		},
		{
			name: "dialog servers ssh relay", w: 1280, h: 820, prefs: prefs,
			prepare: func(t *testing.T, h *desktopHarness, _ *ui.Tester) string {
				setSSHSnapshot(clientcore.SSHSnapshot{
					Stage: clientcore.SSHStageProbingDirect, WaitingFor: clientcore.SSHPromptRelay, PromptID: 3,
					ErrorKind: clientcore.SSHErrRelayEnrollUnauthorized,
					Relay:     &clientcore.SSHRelayPromptInfo{DirectURL: "https://build.example.com:4096", ExistingRelayURL: "wss://relay.example.com"},
				})(h)
				return "Direct connection unavailable"
			},
		},
		{
			name: "dialog servers ssh downloading", w: 1280, h: 820, prefs: prefs,
			wantText: "Received 4.0 of 8.0 MB",
			prepare: func(t *testing.T, h *desktopHarness, _ *ui.Tester) string {
				setSSHSnapshot(clientcore.SSHSnapshot{
					Stage: clientcore.SSHStageDownloading, ReceivedBytes: 4 << 20, TotalBytes: 8 << 20,
				})(h)
				return "Received 4.0 of 8.0 MB"
			},
		},
		{
			name: "dialog servers ssh narrow", w: 768, h: 780, prefs: prefs, wantText: "Connect over SSH",
		},
		{
			name: "dialog servers ssh 200% text", w: 1280, h: 900, prefs: auditTextScalePrefs, wantText: "Connect over SSH",
		},
	} {
		if fx.prepare == nil {
			fx.prepare = func(t *testing.T, h *desktopHarness, _ *ui.Tester) string {
				h.d.mu.Lock()
				h.d.sshForm = clientui.NewSSHFormDraft("build")
				h.d.sshForm.Password = "memory-only"
				h.d.sshOpen = true
				h.d.mu.Unlock()
				return fx.wantText
			}
		}
		add(fx, serversPage)
	}

	// Invite dialog with a canonical minted pair link, QR, and code: direct,
	// long relay link, and 200% text scale. Opened through the real mint route.
	openInviteAudit := func(t *testing.T, h *desktopHarness, tt *ui.Tester, relay bool) string {
		t.Helper()
		link, code := inviteFixturePairLink(t, relay)
		kind := "direct"
		if relay {
			kind = "relay"
		}
		h.fake.setRoute("POST", "/api/v1/pair", 200, pairGrantJSONBody(t, link, code, kind))
		if relay {
			server, _, ok := h.d.activeServer()
			if !ok {
				t.Fatal("invite fixture has no active server")
			}
			h.d.mintPairing(server, "relay")
			tt.Frame()
		} else {
			openInviteDialogMenu(t, tt, "Direct")
		}
		awaitInviteReady(t, tt)
		if _, ok := tt.AccessByRole(ui.RoleTextField, "Pairing code"); !ok {
			t.Fatal("invite audit fixture missing read-only pairing code field")
		}
		return "Pairing code"
	}
	add(entry{
		name: "dialog servers invite populated", w: 1280, h: 820, prefs: prefs,
		prepare: func(t *testing.T, h *desktopHarness, tt *ui.Tester) string {
			return openInviteAudit(t, h, tt, false)
		},
	}, serversPage)
	add(entry{
		name: "dialog servers invite relay link", w: 1280, h: 820, prefs: prefs,
		prepare: func(t *testing.T, h *desktopHarness, tt *ui.Tester) string {
			return openInviteAudit(t, h, tt, true)
		},
	}, serversPage)
	add(entry{
		name: "dialog servers invite 200% text", w: 1280, h: 900, prefs: auditTextScalePrefs,
		prepare: func(t *testing.T, h *desktopHarness, tt *ui.Tester) string {
			return openInviteAudit(t, h, tt, false)
		},
	}, serversPage)

	// The relay dialog: unconfigured edit state, configured read-only state,
	// error text, narrow window, and 200% text.
	openRelay := func(configBody string) func(*testing.T, *desktopHarness, *ui.Tester) string {
		return func(t *testing.T, h *desktopHarness, tt *ui.Tester) string {
			h.fake.setRoute("GET", "/api/v1/config", 200, configBody)
			openRelaySettings(t, tt)
			awaitSettings(t, tt, func() bool {
				h.d.mu.Lock()
				defer h.d.mu.Unlock()
				return !h.d.relayLoading && tt.HasText("Relay settings")
			}, "the loaded relay dialog")
			return "Relay settings"
		}
	}
	unconfiguredRelayConfig := `{"revision":"cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","scope":"global","sources":[],"diagnostics":[],"values":{},"updated":1}`
	add(entry{name: "dialog servers relay", w: 1280, h: 820, prefs: prefs, wantText: "Relay settings", prepare: openRelay(unconfiguredRelayConfig)}, serversPage)
	add(entry{name: "dialog servers relay configured read-only", w: 1280, h: 820, prefs: prefs, wantText: "wss://relay.one.test", prepare: openRelay(relayConfigValuesBody)}, serversPage)
	add(entry{
		name: "dialog servers relay with error", w: 1280, h: 820, prefs: prefs,
		prepare: func(t *testing.T, h *desktopHarness, tt *ui.Tester) string {
			openRelay(unconfiguredRelayConfig)(t, h, tt)
			h.d.mu.Lock()
			h.d.relayEditing = true
			h.d.relayForm.url = "wss://relay.example.com"
			h.d.relayErr = "relay refused the handshake: server identity or token signature did not match"
			h.d.mu.Unlock()
			return "relay refused the handshake"
		},
	}, serversPage)
	add(entry{name: "dialog servers relay narrow", w: 560, h: 720, prefs: prefs, wantText: "Relay settings", prepare: openRelay(unconfiguredRelayConfig)}, serversPage)
	add(entry{name: "dialog servers relay 200% text", w: 1280, h: 900, prefs: auditTextScalePrefs, wantText: "Relay settings", prepare: openRelay(unconfiguredRelayConfig)}, serversPage)

	// MCP resources dialog with a listed resource and its read body on screen.
	fixtures = append(fixtures, auditFixture{
		name: "dialog mcp resources", w: 1280, h: 820,
		open: func(t *testing.T) *ui.Tester {
			h := newDesktopHarness(t)
			base := mcpPath()
			h.fake.setRoute("GET", base+"/filesystem/resources", 200, `{"items":[
				{"uri":"file:///docs","name":"docs","description":"Project docs","mimeType":"text/markdown"}]}`)
			h.fake.setRoute("POST", base+"/filesystem/resources/read", 200,
				`{"contents":[{"uri":"file:///docs","mimeType":"text/markdown","text":"# docs body"}]}`)
			tt := openMCPSettings(t, h)
			if err := tt.Click("Resources"); err != nil {
				t.Fatalf("open Resources dialog: %v", err)
			}
			awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "file:///docs") }, "resources listing")
			if err := tt.Click("Read"); err != nil {
				t.Fatalf("read resource: %v", err)
			}
			awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "# docs body") }, "resource body")
			return mustDialogFixtureOpen(t, tt, 1280, 820, prefs, "Resources · filesystem")
		},
	})

	// Skills detail dialog on the release-notes skill.
	add(entry{
		name: "dialog skills detail", w: 1280, h: 820, prefs: prefs,
		prepare: func(t *testing.T, h *desktopHarness, _ *ui.Tester) string {
			h.d.skillDetailID = "release-notes"
			h.d.skillDetailOpen = true
			return "Write the release notes"
		},
	}, openSettingsPage(openSkillsSettings))

	// Provider and model dialogs on the Providers page.
	providersPage := func(t *testing.T) (*desktopHarness, *ui.Tester) {
		h, tt := providerLayoutHarness(t)
		return h, tt
	}
	add(entry{
		name: "dialog model add", w: 1280, h: 900, prefs: prefs,
		prepare: func(_ *testing.T, h *desktopHarness, _ *ui.Tester) string {
			h.d.modelDialog = modelDialogState{creating: true, providerID: "gateway"}
			h.d.modelOpen = true
			return "Add model"
		},
	}, providersPage)
	add(entry{
		name: "dialog model add 200% text", w: 1280, h: 960, prefs: auditTextScalePrefs,
		prepare: func(_ *testing.T, h *desktopHarness, _ *ui.Tester) string {
			h.d.modelDialog = modelDialogState{creating: true, providerID: "gateway"}
			h.d.modelOpen = true
			return "Add model"
		},
	}, providersPage)
	add(entry{
		name: "dialog provider discard", w: 1280, h: 820, prefs: prefs,
		prepare: func(_ *testing.T, h *desktopHarness, _ *ui.Tester) string {
			h.d.providerDraftDiscardOpen = true
			return "Discard unsaved changes?"
		},
	}, providersPage)
	add(entry{
		name: "dialog provider confirm", w: 1280, h: 820, prefs: prefs,
		prepare: func(_ *testing.T, h *desktopHarness, _ *ui.Tester) string {
			h.d.providerConfirm = &providerConfirm{id: "gateway"}
			h.d.providerConfirmOpen = true
			return `Delete provider "Gateway"?`
		},
	}, providersPage)
	add(entry{
		name: "dialog model confirm", w: 1280, h: 820, prefs: prefs,
		prepare: func(_ *testing.T, h *desktopHarness, _ *ui.Tester) string {
			h.d.modelConfirm = &modelConfirm{providerID: "gateway", modelID: "claude-sonnet-4-5"}
			h.d.modelConfirmOpen = true
			return `Remove model "claude-sonnet-4-5"?`
		},
	}, providersPage)

	// Settings search dialog, default and 200% text.
	for _, variant := range []struct {
		name  string
		prefs ui.Preferences
	}{{"dialog settings search", prefs}, {"dialog settings search 200% text", auditTextScalePrefs}} {
		v := variant
		add(entry{
			name: v.name, w: 1280, h: 820, prefs: v.prefs,
			prepare: func(_ *testing.T, h *desktopHarness, _ *ui.Tester) string {
				h.d.settingsSearchOpen = true
				return "Search settings"
			},
		}, openSettingsPage(func(t *testing.T, h *desktopHarness) *ui.Tester { return settingsTester(t, h) }))
	}

	// Main-window dialogs: project delete, session delete, workspace picker.
	mainWindowPage := func(t *testing.T) (*desktopHarness, *ui.Tester) {
		h := newDesktopHarness(t)
		return h, h.tt
	}
	add(entry{
		name: "dialog project delete", w: 1280, h: 820, prefs: prefs,
		prepare: func(_ *testing.T, h *desktopHarness, _ *ui.Tester) string {
			h.d.wsDelete = clientcore.Workspace{Name: "artemis"}
			h.d.wsDeleteOpen = true
			return "Delete “artemis”?"
		},
	}, mainWindowPage)
	add(entry{
		name: "dialog session delete", w: 1280, h: 820, prefs: prefs,
		prepare: func(_ *testing.T, h *desktopHarness, _ *ui.Tester) string {
			h.d.sessionDelete = groupSession{ID: "s1", Title: "Refactor authentication", Status: "idle"}
			h.d.sessionDeleteOpen = true
			return "Delete “Refactor authentication”?"
		},
	}, mainWindowPage)
	add(entry{
		name: "dialog workspace picker", w: 1280, h: 820, prefs: prefs,
		prepare: func(_ *testing.T, h *desktopHarness, _ *ui.Tester) string {
			h.d.workspaceDialog = true
			return "Choose a project folder"
		},
	}, mainWindowPage)

	// Automations delete and unsaved-discard dialogs (clientui.Modal callers).
	automationList := func(t *testing.T) (*desktopHarness, *ui.Tester) {
		now := time.Now().UnixMilli()
		item := automationJSON(wireAutomation, "Daily digest", "active", true, now+3600_000)
		h, tt := automationHarness(t, item)
		awaitSettings(t, tt, func() bool { return tt.HasText("Daily digest") }, "the automation card")
		tt.Frame()
		return h, tt
	}
	add(entry{
		name: "dialog automation discard", w: 1280, h: 820, prefs: prefs, wantText: "Discard scheduled task draft?",
		prepare: func(t *testing.T, _ *desktopHarness, tt *ui.Tester) string {
			if err := tt.Click("Daily digest"); err != nil {
				t.Fatalf("open automation edit: %v", err)
			}
			tt.Frame()
			clickField(t, tt, "Task title")
			tt.Type(" updated")
			tt.Frame()
			clickAutomationPageBack(t, tt)
			awaitSettings(t, tt, func() bool { return tt.HasText("Discard scheduled task draft?") }, "discard dialog")
			return "Discard scheduled task draft?"
		},
	}, automationList)
	add(entry{
		name: "dialog automation delete", w: 1280, h: 820, prefs: prefs, wantText: "This cannot be undone.",
		prepare: func(t *testing.T, _ *desktopHarness, tt *ui.Tester) string {
			if err := tt.Click("More actions"); err != nil {
				t.Fatalf("open automation menu: %v", err)
			}
			tt.Frame()
			if err := tt.ChooseMenuItem("Delete"); err != nil {
				t.Fatalf("choose automation Delete: %v", err)
			}
			awaitSettings(t, tt, func() bool { return tt.HasText(`Delete “Daily digest”?`) }, "delete dialog")
			return "This cannot be undone."
		},
	}, automationList)

	return fixtures
}
