package ui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/audit"
)

// The audit gate: every screen state the fixture table drives must hold the
// layout invariants — interactive controls visible, inside the window, at
// least 24 DIP on each side, named, unambiguous by name, not overlapping,
// and owned by an open dialog when one shows. A violation fails here by
// machine; a screenshot review never overrides it. Forgiven cases live in
// testdata/audit_waivers.json, a ratchet that may only shrink.

const auditWaiverPath = "testdata/audit_waivers.json"

// auditMotionPrefs is the deterministic motion mode the snapshot fixtures
// share: reduced motion, default text scale.
var auditMotionPrefs = ui.Preferences{ReduceMotion: true}

// auditTextScalePrefs is the 200% text fixture's mode: the scale doubled,
// motion still reduced.
var auditTextScalePrefs = ui.Preferences{TextScale: 2, ReduceMotion: true}

// auditDesktopMinHit is the desktop shell's smallest interactive side, the
// shared control metrics: 24 DIP under every icon button (28) and menu row
// (30) the design system ships.
const auditDesktopMinHit = 24

// auditFixture drives one screen state to a settled frame.
type auditFixture struct {
	name string
	w, h int
	open func(t *testing.T) *ui.Tester
}

// auditSettle pins the fixture to the deterministic motion mode the
// snapshot fixtures share and drains the frames the build still owes: the
// rail's entrance animation and an opener's async answer both ask for one
// more frame while the clock stands still, and a streaming session's
// shimmer loops forever by design when motion is allowed. A view that
// still asks after the drain comes out as an unsettled-frame issue.
func auditSettle(tt *ui.Tester, prefs ui.Preferences) {
	tt.SetPreferences(prefs)
	tt.Frame()
	for i := 0; i < 8 && tt.FramePending(); i++ {
		tt.Advance(250 * time.Millisecond)
		tt.Frame()
	}
}

// TestAuditScreenInvariantsOnEveryFixture audits each fixture's settled
// frame and fails on every surviving violation; afterwards it fails on any
// waiver that matched nothing, so the ratchet may only shrink. The
// fixtures run one at a time, like the shell's other tests: constructing a
// Desktop writes the notify log's package global.
func TestAuditScreenInvariantsOnEveryFixture(t *testing.T) {
	waivers := audit.LoadWaivers(t, auditWaiverPath)
	used := map[string]bool{}

	t.Cleanup(func() {
		audit.ReportUnusedWaivers(t, waivers, used, "the audit fixture table")
	})

	fixtures := []auditFixture{
		{name: "shell", w: 1280, h: 820, open: func(t *testing.T) *ui.Tester {
			h := newDesktopHarness(t)
			auditSettle(h.tt, auditMotionPrefs)
			return h.tt
		}},
		{name: "shell busy", w: 1280, h: 820, open: func(t *testing.T) *ui.Tester {
			h := newDesktopHarnessFull(t, wireBusySessionSync(), "", "")
			auditSettle(h.tt, auditMotionPrefs)
			return h.tt
		}},
		{name: "shell narrow", w: 800, h: 600, open: func(t *testing.T) *ui.Tester {
			h := newDesktopHarnessAt(t, wireSessionSync(), 800, 600)
			auditSettle(h.tt, auditMotionPrefs)
			return h.tt
		}},
		{name: "shell 200% text", w: 1280, h: 820, open: func(t *testing.T) *ui.Tester {
			h := newDesktopHarness(t)
			h.tt.SetPreferences(auditTextScalePrefs)
			auditSettle(h.tt, auditMotionPrefs)
			return h.tt
		}},
		{name: "model picker open", w: 1280, h: 820, open: func(t *testing.T) *ui.Tester {
			h := newDesktopHarness(t)
			openModelPicker(t, h)
			auditSettle(h.tt, auditMotionPrefs)
			return h.tt
		}},
		{name: "settings providers", w: 840, h: 1000, open: func(t *testing.T) *ui.Tester {
			_, tt := providerLayoutHarness(t)
			auditSettle(tt, auditMotionPrefs)
			return tt
		}},
		{name: "settings agents", w: 840, h: 2200, open: func(t *testing.T) *ui.Tester {
			tt := openAgentsSettingsSize(t, newDesktopHarness(t), 840, 2200)
			auditSettle(tt, auditMotionPrefs)
			return tt
		}},
		{name: "settings commands", w: 840, h: 1000, open: func(t *testing.T) *ui.Tester {
			tt := openCommandsSettings(t, newDesktopHarness(t))
			auditSettle(tt, auditMotionPrefs)
			return tt
		}},
		{name: "settings skills", w: 840, h: 1000, open: func(t *testing.T) *ui.Tester {
			tt := openSkillsSettings(t, newDesktopHarness(t))
			auditSettle(tt, auditMotionPrefs)
			return tt
		}},
		{name: "settings mcp", w: 840, h: 1000, open: func(t *testing.T) *ui.Tester {
			tt := openMCPSettings(t, newDesktopHarness(t))
			auditSettle(tt, auditMotionPrefs)
			return tt
		}},
		{name: "settings projects", w: 840, h: 1000, open: func(t *testing.T) *ui.Tester {
			tt := openProjects(t, newDesktopHarness(t))
			auditSettle(tt, auditMotionPrefs)
			return tt
		}},
		{name: "settings projects add", w: 840, h: 1000, open: func(t *testing.T) *ui.Tester {
			tt := openProjects(t, newDesktopHarness(t))
			clickButton(t, tt, "Add project")
			clickButton(t, tt, "Choose folder")
			awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "repo-two") }, "the add page's folder list")
			auditSettle(tt, auditMotionPrefs)
			return tt
		}},
	}
	fixtures = append(fixtures, dialogAuditFixtures()...)

	for _, fx := range fixtures {
		t.Run(fx.name, func(t *testing.T) {
			tt := fx.open(t)
			opts := audit.Options{
				Fixture:    fx.name,
				WindowW:    fx.w,
				WindowH:    fx.h,
				MinHitSide: auditDesktopMinHit,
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
