package ui

import (
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// Invalidating a workspace's slash catalog refetches both commands and skills
// even after their once-per-workspace fetch already succeeded.
func TestSlashCatalogInvalidationRefetchesCommandsAndSkills(t *testing.T) {
	// Desktop harness tests share a package global in NewDesktop: stay serial.

	h := newDesktopHarness(t)
	setCatalog := func(cmd, skill string) {
		h.fake.setCommands(wireWorkspace, cmd)
		h.fake.setSkills(wireWorkspace, skill)
	}
	d := h.d
	cachedIDs := func() (string, string) {
		d.mu.Lock()
		defer d.mu.Unlock()
		cmdID, skillID := "", ""
		if list := d.commands[wireWorkspace]; len(list) > 0 {
			cmdID = list[0].ID
		}
		if list := d.skills[wireWorkspace]; len(list) > 0 {
			skillID = list[0].ID
		}
		return cmdID, skillID
	}
	waitCatalog := func(wantCmd, wantSkill, what string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			cmdID, skillID := cachedIDs()
			if cmdID == wantCmd && skillID == wantSkill {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s: got cmd=%q skill=%q", what, cmdID, skillID)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}

	setCatalog(
		`{"items":[{"id":"first-cmd","description":"first"}]}`,
		`{"items":[{"id":"first-skill","name":"first-skill"}]}`,
	)
	forgetFetchedCommands(d)
	forgetFetchedSkills(d)
	d.refreshCommands(clientcore.ParseID(wireWorkspace))
	d.refreshSkills(clientcore.ParseID(wireWorkspace))
	waitCatalog("first-cmd", "first-skill", "initial catalog fetch")

	setCatalog(
		`{"items":[{"id":"second-cmd","description":"second"}]}`,
		`{"items":[{"id":"second-skill","name":"second-skill"}]}`,
	)
	d.refreshCommands(clientcore.ParseID(wireWorkspace))
	d.refreshSkills(clientcore.ParseID(wireWorkspace))
	if cmdID, skillID := cachedIDs(); cmdID != "first-cmd" || skillID != "first-skill" {
		t.Fatalf("plain refresh replaced the once-per-workspace cache: cmd=%q skill=%q", cmdID, skillID)
	}

	d.invalidateSlashCatalog(wireWorkspace)
	waitCatalog("second-cmd", "second-skill", "refetch after invalidation")
}

// A session whose projection already synced and is then deleted on the server
// opens its workspace's draft instead of stranding the shell on a dead ID.
func TestExternallyDeletedOpenSessionOpensWorkspaceDraft(t *testing.T) {
	// Desktop harness tests share a package global in NewDesktop: stay serial.

	h := newDesktopHarnessWith(t, wireManyMessagesSync(2))
	h.tt.Frame()

	h.fake.publish(wireEnvelope("session.deleted", wireSession, `{}`))
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.tt.Frame()
		if h.d.draftWorkspace == wireWorkspace && h.d.activeSessionID == "" {
			if !h.tt.HasText("Message the agent…") {
				t.Fatal("draft composer is not visible after external delete")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("external delete left activeSessionID=%q draftWorkspace=%q", h.d.activeSessionID, h.d.draftWorkspace)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
