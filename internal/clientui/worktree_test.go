package clientui_test

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/protocol"
)

// TestWorktreeDraftPiecesToggleBranchAndIncludeNotes proves the composable
// branch capsule, checkbox and notes work when placed in the repo row.
func TestWorktreeDraftPiecesToggleBranchAndIncludeNotes(t *testing.T) {
	checked := false
	tt := ui.NewTester(func(c *ui.Context) {
		o := clientui.WorktreeDraftBarOptions{
			Checked:           checked,
			CurrentBranchName: "main",
			LocalBranches:     []string{"main", "feature"},
			IncludeEntries:    []string{".env", "config/local.json"},
			OnToggle:          func(on bool) { checked = on },
		}
		ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Button(c, "repo")
			if o.Checked {
				clientui.WorktreeBranchCapsule(c, o)
			}
			ui.Spacer(c)
			clientui.WorktreeToggleCheckbox(c, o)
		})
		if o.Checked {
			clientui.WorktreeDraftNotes(c, o)
		}
	}, 640, 300)
	tt.Frame()
	if !tt.HasText("worktree") {
		t.Fatal("worktree checkbox label not rendered")
	}
	if tt.HasText("Will copy ignored files") {
		t.Error("include note should only render when checked")
	}
	mustClickWorktree(t, tt, "worktree")
	tt.Frame()
	if !checked {
		t.Fatal("clicking worktree checkbox did not toggle state")
	}

	checked = true
	tt.Frame()
	if !tt.HasText(".env, config/local.json") {
		t.Error("include pattern preview missing when worktree checked (WS-6)")
	}
	if _, ok := tt.Access("worktree: main"); !ok {
		t.Error("branch capsule button accessible label missing")
	}
}

// TestWorktreeCreationViewFailureButtonsAndDisabledState proves failed card
// actions fire exact callbacks and disable while a request is in flight.
func TestWorktreeCreationViewFailureButtonsAndDisabledState(t *testing.T) {
	var retriedInit, plainRetried, dismissed int
	running := false
	tt := ui.NewTester(func(c *ui.Context) {
		clientui.WorktreeCreationView(c, clientui.WorktreeCreationViewOptions{
			Phase: "failed", PromptText: "draft prompt", Output: "git error detail",
			ExpandedOutput: true, ErrorCode: "unborn_head", Running: running,
			OnRetry: func(init bool) {
				if init {
					retriedInit++
				} else {
					plainRetried++
				}
			},
			OnWithoutWorktree: func() {},
			OnDismiss:         func() { dismissed++ },
		})
	}, 640, 500)
	tt.Frame()
	if !tt.HasText("This repository has no commits yet") {
		t.Error("unborn_head localized message not shown")
	}
	if !tt.HasText("git error detail") {
		t.Error("expanded output not shown")
	}
	mustClickWorktree(t, tt, "Create empty commit and continue")
	if retriedInit != 1 || plainRetried != 0 {
		t.Errorf("initialize button clicks = init:%d plain:%d, want 1/0", retriedInit, plainRetried)
	}
	mustClickWorktree(t, tt, "Dismiss")
	if dismissed != 1 {
		t.Errorf("dismiss clicks = %d, want 1", dismissed)
	}
	running = true
	tt.Frame()
	mustClickWorktree(t, tt, "Create empty commit and continue")
	mustClickWorktree(t, tt, "Dismiss")
	if retriedInit != 1 || dismissed != 1 {
		t.Errorf("disabled buttons fired callbacks while Running: init=%d dismiss=%d", retriedInit, dismissed)
	}
}

func mustClickWorktree(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if err := tt.Click(label); err != nil {
		t.Fatalf("click %q: %v", label, err)
	}
}

// TestBuildTranscriptPlacesWorktreeMarkerBeforeTurnWithoutTurnBubble proves
// the persistent marker is prepended as its own entry kind and creates no turn.
func TestBuildTranscriptPlacesWorktreeMarkerBeforeTurnWithoutTurnBubble(t *testing.T) {
	proj := &clientcore.SessionProjection{
		WorktreeMarkers: []clientcore.WorktreeMarker{{
			Seq: 2, WorktreePath: "/state/worktrees/ab12/abcd", Sha: "1234567890abcdef",
			Ref: protocol.NewOptString("feature"), Output: protocol.NewOptString("Worktree created\n"),
		}},
		Messages: []protocol.Message{{
			ID: "msg_1", Role: "user", Text: "hello", Status: "complete",
		}},
	}
	entries := clientui.BuildTranscript(proj)
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want marker + 1 turn", len(entries))
	}
	if entries[0].Worktree == nil || entries[0].Turn != nil {
		t.Fatalf("entries[0] = %+v, want worktree marker and no turn", entries[0])
	}
	if entries[1].Turn == nil || entries[1].Turn.User == nil || entries[1].Turn.User.Text != "hello" {
		t.Fatalf("entries[1] turn = %+v, want user hello turn", entries[1].Turn)
	}

	plain := clientui.BuildTranscript(&clientcore.SessionProjection{Messages: proj.Messages})
	if len(plain) != 1 || plain[0].Worktree != nil {
		t.Errorf("plain transcript changed: %+v", plain)
	}
}

// TestSettingsCategoriesNeverIncludeWorktrees locks the product decision:
// worktree management never appears as a settings category.
func TestSettingsCategoriesNeverIncludeWorktrees(t *testing.T) {
	for _, cat := range clientui.SettingsCategories() {
		if cat == "worktrees" || cat == "worktree" {
			t.Errorf("worktree category present in settings nav: %v", clientui.SettingsCategories())
		}
	}
}
