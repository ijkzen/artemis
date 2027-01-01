package mobileui

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/audit"
)

// The mobile audit gate: every phone screen the fixture table drives must
// hold the layout invariants with the touch hit side (44 DIP). Failures
// fail here by machine; a screenshot review never overrides them. Forgiven
// cases live in testdata/audit_waivers.json, a ratchet that may only shrink.

const auditWaiverPath = "testdata/audit_waivers.json"

// auditMobileMinHit is the touch shell's smallest interactive side: the
// touch density's 44-DIP control height (DESIGN.md §3.1).
const auditMobileMinHit = 44

// auditMotionPrefs is the deterministic motion mode the rendered-frame
// fixtures share: reduced motion.
var auditMotionPrefs = ui.Preferences{ReduceMotion: true}

// auditTextScalePrefs drives the 200% text fixtures, mirroring the desktop
// audit's doubled text scale.
var auditTextScalePrefs = ui.Preferences{TextScale: 2, ReduceMotion: true}

// auditSettle pins the fixture to the deterministic motion mode and drains
// the frames the build still owes; a streaming session's shimmer loops
// forever by design when motion is allowed. A view that still asks after
// the drain comes out as an unsettled-frame issue.
func auditSettle(tt *ui.Tester, prefs ui.Preferences) {
	tt.SetPreferences(prefs)
	tt.Frame()
	for i := 0; i < 8 && tt.FramePending(); i++ {
		tt.Advance(250 * time.Millisecond)
		tt.Frame()
	}
}

// openAuditSettings pushes from the workspace list to the settings tab,
// where the category rows and the tab bar live. The deeper categories
// need their own fixture machinery (pairing routes), which their tests
// already carry.
func openAuditSettings(t *testing.T, h *mobileHarness) *ui.Tester {
	t.Helper()
	h.openWorkspacesPage()
	if err := h.tt.Click("Settings"); err != nil {
		t.Fatalf("switch to settings: %v", err)
	}
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool {
		return tt.HasText("Servers")
	}, "the settings list")
	return h.tt
}

// TestAuditMobileScreenInvariantsOnEveryFixture audits each fixture's
// settled frame and fails on every surviving violation; afterwards it
// fails on any waiver that matched nothing, so the ratchet may only shrink.
// The fixtures run one at a time, like the shell's other tests: building a
// Mobile owns shell-wide state its constructor initialises.
func TestAuditMobileScreenInvariantsOnEveryFixture(t *testing.T) {
	waivers := audit.LoadWaivers(t, auditWaiverPath)
	used := map[string]bool{}

	t.Cleanup(func() {
		audit.ReportUnusedWaivers(t, waivers, used, "the mobile audit fixture table")
	})

	type auditFixture struct {
		name string
		w, h int
		open func(t *testing.T) *ui.Tester
	}
	fixtures := []auditFixture{
		{name: "session", w: 390, h: 844, open: func(t *testing.T) *ui.Tester {
			h := newMobileHarness(t)
			auditSettle(h.tt, auditMotionPrefs)
			return h.tt
		}},
		{name: "workspaces", w: 390, h: 844, open: func(t *testing.T) *ui.Tester {
			h := newMobileHarness(t)
			h.openWorkspacesPage()
			auditSettle(h.tt, auditMotionPrefs)
			return h.tt
		}},
		{name: "workspaces unconnected", w: 390, h: 844, open: func(t *testing.T) *ui.Tester {
			h := newMobileHarness(t)
			h.m.core.Detach("wire")
			h.m.finishRemoveServer("wire")
			h.openWorkspacesPage()
			auditSettle(h.tt, auditMotionPrefs)
			return h.tt
		}},
		{name: "settings", w: 390, h: 844, open: func(t *testing.T) *ui.Tester {
			h := newMobileHarness(t)
			tt := openAuditSettings(t, h)
			auditSettle(tt, auditMotionPrefs)
			return tt
		}},
		{name: "settings-search", w: 390, h: 844, open: func(t *testing.T) *ui.Tester {
			h := newMobileHarness(t)
			openAuditSettings(t, h)
			h.m.settingsSearchOpen = true
			h.m.settingsSearchQuery = "model"
			auditSettle(h.tt, auditMotionPrefs)
			return h.tt
		}},
		{name: "add-project-page", w: 390, h: 844, open: func(t *testing.T) *ui.Tester {
			h := newMobileHarness(t)
			h.fake.setRoute("GET", "/api/v1/server/directories", 200, mobileServerHomeListing)
			tt := openSettingsList(t, h)
			if err := tt.Click("Projects"); err != nil {
				t.Fatalf("open Projects: %v", err)
			}
			settleMobileRoute(tt)
			tapTouchControl(t, tt, "Add project")
			tapTouchControl(t, tt, "Choose folder")
			waitMobileText(t, tt, "project-beta")
			auditSettle(tt, auditMotionPrefs)
			return tt
		}},
		{name: "settings-general", w: 390, h: 844, open: func(t *testing.T) *ui.Tester {
			h := newMobileHarness(t)
			tt := openAuditSettings(t, h)
			if err := tt.Click("General"); err != nil {
				t.Fatalf("open General: %v", err)
			}
			auditSettle(tt, auditMotionPrefs)
			return tt
		}},
		{name: "settings-agents", w: 390, h: 2200, open: func(t *testing.T) *ui.Tester {
			return openAuditMobileAgentsPage(t, 2200, false)
		}},
		{name: "settings-agents-expanded", w: 390, h: 2200, open: func(t *testing.T) *ui.Tester {
			return openAuditMobileAgentsPage(t, 2200, true)
		}},
		{name: "mcp-form", w: 390, h: 1080, open: func(t *testing.T) *ui.Tester {
			h := newMobileHarness(t)
			tt := h.tt
			tt.SetSize(390, 1080)
			h.fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/mcp", 200, `{"servers":[]}`)
			attachTestServer(t, h)
			h.fake.setRoute("GET", "/api/v1/devices", 200, `{"items":[]}`)
			openMCPCard(t, h)
			h.m.openMCPForm(wireWorkspace, "")
			auditSettle(tt, auditMotionPrefs)
			return tt
		}},
		{name: "panel-tabs", w: 390, h: 844, open: func(t *testing.T) *ui.Tester {
			h := newMobileHarness(t)
			h.m.openPanelSubagent("child_a", "Alpha child")
			h.m.openPanelSubagent("child_b", "Beta child")
			auditSettle(h.tt, auditMotionPrefs)
			return h.tt
		}},
		{name: "session-list 320", w: 320, h: 844, open: func(t *testing.T) *ui.Tester {
			return openAuditSessionList(t, newMobileHarness(t), 320, 844, auditMotionPrefs)
		}},
		{name: "session-list 390", w: 390, h: 844, open: func(t *testing.T) *ui.Tester {
			return openAuditSessionList(t, newMobileHarness(t), 390, 844, auditMotionPrefs)
		}},
		{name: "session-list 768", w: 768, h: 1024, open: func(t *testing.T) *ui.Tester {
			return openAuditSessionList(t, newMobileHarness(t), 768, 1024, auditMotionPrefs)
		}},
		{name: "session-list 1280", w: 1280, h: 1024, open: func(t *testing.T) *ui.Tester {
			return openAuditSessionList(t, newMobileHarness(t), 1280, 1024, auditMotionPrefs)
		}},
		{name: "session 200% text", w: 390, h: 1080, open: func(t *testing.T) *ui.Tester {
			h := newMobileHarness(t)
			h.tt.SetSize(390, 1080)
			auditSettle(h.tt, auditTextScalePrefs)
			return h.tt
		}},
		{name: "attachment-chips", w: 390, h: 844, open: func(t *testing.T) *ui.Tester {
			h := newMobileHarness(t)
			h.m.composer.acceptAttachments([]AttachedFile{
				{Name: "notes.md", Path: "/tmp/notes.md"},
				{Name: "blob.bin", Path: "/tmp/blob.bin"},
			})
			auditSettle(h.tt, auditMotionPrefs)
			return h.tt
		}},
		{name: "add-project-sheet 768", w: 768, h: 1024, open: func(t *testing.T) *ui.Tester {
			h := newMobileHarness(t)
			h.tt.SetSize(768, 1024)
			h.openWorkspacesPage()
			h.fake.setRoute("GET", "/api/v1/server/directories", 200, mobileServerHomeListing)
			chooseHomeMoreAction(t, h.tt, "Add project")
			auditSettle(h.tt, auditMotionPrefs)
			return h.tt
		}},
		{name: "add-project-sheet 200% text", w: 320, h: 1360, open: func(t *testing.T) *ui.Tester {
			h := newMobileHarness(t)
			h.tt.SetSize(320, 1360)
			h.openWorkspacesPage()
			h.fake.setRoute("GET", "/api/v1/server/directories", 200, mobileServerHomeListing)
			chooseHomeMoreAction(t, h.tt, "Add project")
			auditSettle(h.tt, auditTextScalePrefs)
			return h.tt
		}},
	}
	for _, d := range mobileDialogAuditFixtures() {
		fixtures = append(fixtures, auditFixture(d))
	}

	for _, fx := range fixtures {
		t.Run(fx.name, func(t *testing.T) {
			tt := fx.open(t)
			opts := audit.Options{
				Fixture:    fmt.Sprintf("mobile %s", fx.name),
				WindowW:    fx.w,
				WindowH:    fx.h,
				MinHitSide: auditMobileMinHit,
				Waivers:    waivers,
			}
			issues := audit.Run(t, tt, opts)
			for _, i := range issues {
				if i.Waived {
					used[audit.UsedWaiverKey(opts, i)] = true
				}
			}
		})
	}
}

func openAuditSessionList(t *testing.T, h *mobileHarness, width, height int, prefs ui.Preferences) *ui.Tester {
	t.Helper()
	groups := numberedRootSessions(3, wireWorkspace)
	groups[len(groups)-1].Title = "SupercalifragilisticexpialidociousunbrokenToken"
	groups[len(groups)-1].Status = "busy"
	reloadSummaries(t, h, summariesForGroups(groups))
	h.tt.SetSize(width, height)
	h.tt.Frame()
	openProjectSessionList(t, h)
	auditSettle(h.tt, prefs)
	return h.tt
}
