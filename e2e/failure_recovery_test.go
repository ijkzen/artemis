//go:build e2e

package e2e_test

import (
	"testing"
	"time"
)

// TestFailureBannerConfigureActionOpensProviders protects the
// configuration-gap failure branch: with no model configured the failed
// execution offers Configure (not raw details/copy), and pressing it
// lands on the Providers settings page.
func TestFailureBannerConfigureActionOpensProviders(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		workspaceFiles:    map[string]string{"README.md": "# no provider yet\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	f.typeComposer("try without a model")
	f.press("primary-send")

	f.waitTree(20*time.Second, "the configure failure banner", func(s *treeSnapshot) bool {
		return s.byKey("session-failure-configure") != nil
	})
	if s := f.client.tree(f.winID); s.byKey("session-failure-details") != nil || s.byKey("session-failure-copy") != nil {
		t.Error("a configuration-gap banner showed raw details/copy actions instead of Configure")
	}
	f.press("session-failure-configure")
	f.waitTree(10*time.Second, "the Providers settings page", func(s *treeSnapshot) bool {
		return s.byKey("settings-nav-providers") != nil && s.byKey("provider-add") != nil
	})
}

// TestProviderFailureThenFollowUpRecovers protects recovery after a
// failed execution: dismissing the failure banner lets the user send a
// follow-up prompt (releasing a paused queue if one appeared), and the
// next scripted turn completes and renders.
func TestProviderFailureThenFollowUpRecovers(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Status: 400, Err: "bad prompt rejected"},
			{Text: []string{"recovered reply"}},
		},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	f.typeComposer("break once")
	f.press("primary-send")
	f.waitTree(20*time.Second, "the failure banner", func(s *treeSnapshot) bool {
		return s.byKey("session-failure-dismiss") != nil
	})
	f.press("session-failure-dismiss")
	f.waitTree(5*time.Second, "the failure banner to dismiss", func(s *treeSnapshot) bool {
		return s.byKey("session-failure-dismiss") == nil
	})

	f.typeComposer("try again now")
	f.press("primary-send")
	// A failed turn pauses the queue: release it through the banner's
	// Continue action if the follow-up joined a paused queue.
	if f.waitTreeOk(2*time.Second, func(s *treeSnapshot) bool {
		return s.hasText("recovered reply")
	}) {
		return
	}
	if s := f.client.tree(f.winID); s.byKey("queue-resume") != nil {
		f.press("queue-resume")
	}
	f.waitTree(20*time.Second, "the follow-up turn to complete after failure", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("recovered reply")
	})
}

// TestDaemonCrashReconnectResumesModelTurns protects more than the
// switcher's Connected label after a managed daemon crash: a turn runs
// before the kill, the supervisor replaces the daemon, and a follow-up
// turn after reconnect streams a fresh model reply into the same durable
// session.
func TestDaemonCrashReconnectResumesModelTurns(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Text: []string{"before crash reply"}},
			{Text: []string{"after crash reply"}},
		},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	f.typeComposer("run before crash")
	f.press("primary-send")
	f.waitTree(20*time.Second, "the pre-crash turn", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("before crash reply")
	})

	before, err := readDaemonPID(f.stateDir)
	if err != nil {
		t.Fatalf("read daemon pid: %v", err)
	}
	if out, err := killPID(before); err != nil {
		t.Fatalf("kill daemon: %v (%s)", err, out)
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		after, err := readDaemonPID(f.stateDir)
		if err == nil && after != before && after > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon was not replaced within 60s (pid %d)", before)
		}
		time.Sleep(200 * time.Millisecond)
	}
	// Confirm live reconnect in the switcher, then run a new model turn.
	f.press("server-switcher")
	f.waitTree(45*time.Second, "reconnected switcher state", func(s *treeSnapshot) bool {
		r := s.byRole("menuItemRadio", "Local server")
		return r != nil && r.Description == "Connected"
	})
	f.pressEscape()

	f.waitComposer()
	f.typeComposer("run after reconnect")
	f.press("primary-send")
	f.waitTree(45*time.Second, "the post-reconnect reply", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("after crash reply")
	})
}
