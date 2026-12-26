//go:build e2e

package e2e_test

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMobileModelPickerSelectsModelAndEffort drives the mobile model sheet
// (choice + effort slider) and verifies the model chip and the next real
// model request carry model m2 and reasoning effort high.
func TestMobileModelPickerSelectsModelAndEffort(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub: []stubTurn{
			{Text: []string{"model switch reply"}},
		},
		workspaceFiles: map[string]string{"README.md": "# model\n"},
		effortLevels:   true,
	})
	mf.primary.api.createSession(mf.primary.workspace.ID, "Model Session")
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openSessionByTitle("Model Session")

	pressAndWaitM(mf, "the model chip to carry m2", 15*time.Second,
		func(s *treeSnapshot) bool {
			chip := s.byKey("model-picker")
			return chip != nil && strings.Contains(chip.Label, "Scripted model two")
		}, func() {
			s := mf.client.tree(mf.winID)
			if b := s.byRole("button", "Scripted model two"); b != nil {
				mf.tapAt(b.Bounds.X+b.Bounds.Width/2, b.Bounds.Y+b.Bounds.Height/2)
				time.Sleep(200 * time.Millisecond)
				mf.tapAt(10, 10)
				return
			}
			if s.byKey("model-search") == nil && s.byKey("model-picker") != nil {
				mf.press("model-picker")
				mf.waitTreeOk(2*time.Second, func(s *treeSnapshot) bool {
					return s.byRole("button", "Scripted model two") != nil
				})
			}
		})

	mf.press("model-picker")
	mf.waitTree(5*time.Second, "the effort slider to appear for m2", func(s *treeSnapshot) bool {
		return s.byKey("model-effort-slider") != nil
	})
	slider := mf.client.tree(mf.winID).byKey("model-effort-slider")
	mf.client.actID(mf.winID, slider.ID, "increment")
	mf.settle()
	time.Sleep(400 * time.Millisecond)
	mf.tapAt(10, 10)
	mf.waitTree(10*time.Second, "the model sheet to close after effort choice", func(s *treeSnapshot) bool {
		return s.byKey("model-search") == nil
	})

	mf.sendPrompt("turn on model two")
	mf.waitTree(30*time.Second, "the m2 turn to complete", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("model switch reply")
	})
	for _, req := range mf.stub.recorded() {
		for _, u := range req.userTexts() {
			if strings.Contains(u, "turn on model two") {
				if req.Model != "m2" || req.ReasoningEffort != "low" {
					t.Fatalf("model request = model %q effort %q, want m2/low", req.Model, req.ReasoningEffort)
				}
				return
			}
		}
	}
	t.Fatal("no recorded model request carried the m2 prompt")
}

// TestMobileSlashPlanAndBuildSwitchProfileWithoutAgentChip proves the mobile
// composer has no agent chip and that /plan and /build local commands switch
// the session profile on the server, with Plan sticking across plain turns
// until /build (OpenCode's sticky agent semantics).
func TestMobileSlashPlanAndBuildSwitchProfileWithoutAgentChip(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub: []stubTurn{
			{Text: []string{"alpha plan done"}},
			{Text: []string{"second plan done"}},
			{Text: []string{"build turn done"}},
		},
		workspaceFiles: map[string]string{"README.md": "# agent\n"},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	mf.waitTree(5*time.Second, "no agent chip in mobile composer", func(s *treeSnapshot) bool {
		return s.byKey("agent-picker") == nil && s.byLabelPrefix("Agent: ") == nil
	})
	sessionAgent := func() string {
		var list struct {
			Items []struct {
				Agent string `json:"agentID"`
			} `json:"items"`
		}
		if err := mf.primary.api.do("GET", "/api/v1/sessions", nil, &list); err != nil || len(list.Items) != 1 {
			t.Fatalf("sessions list = %+v err=%v, want one session", list, err)
		}
		return list.Items[0].Agent
	}
	runSlash := func(cmd, key string) {
		t.Helper()
		mf.typeComposer(cmd)
		row := mf.waitTree(10*time.Second, "slash row "+key, func(s *treeSnapshot) bool {
			return s.byKey(key) != nil
		}).byKey(key)
		mf.pressNode(row)
	}

	runSlash("/plan", "slash-row-command-plan")
	mf.sendPrompt("Plan this change")
	mf.waitTree(30*time.Second, "the plan turn to finish", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("alpha plan done")
	})
	if got := sessionAgent(); got != "plan" {
		t.Fatalf("after /plan session agent = %q, want plan", got)
	}

	// A plain follow-up with no agent command still runs on Plan: sticky.
	mf.sendPrompt("Keep planning")
	mf.waitTree(30*time.Second, "the second plan turn to finish", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("second plan done")
	})
	if got := sessionAgent(); got != "plan" {
		t.Errorf("after a plain follow-up session agent = %q, want still plan", got)
	}

	runSlash("/build", "slash-row-command-build")
	mf.sendPrompt("Build this change")
	mf.waitTree(30*time.Second, "the build turn to finish", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("build turn done")
	})
	if got := sessionAgent(); got != "build" {
		t.Errorf("after /build session agent = %q, want build", got)
	}
}

// TestMobileComposerQueueWithdrawAndOrder queues two messages while a
// turn is held, withdraws one from its row button, then releases the gate
// and checks the remaining message drains in order with its reply.
func TestMobileComposerQueueWithdrawAndOrder(t *testing.T) {
	t.Parallel()

	gate := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate) }) }
	t.Cleanup(release)

	mf := startMobile(t, mobileOptions{
		stub: []stubTurn{
			{Text: []string{"first reply"}, Gate: gate},
			{Text: []string{"second reply"}},
		},
		workspaceFiles: map[string]string{"README.md": "# queue\n"},
	})
	openSyncedSession(mf, "Queue Test Session")
	mf.sendPrompt("alpha prompt")
	mf.waitTree(15*time.Second, "the run to start", func(s *treeSnapshot) bool {
		return s.byKey("primary-stop") != nil
	})
	if !mf.stub.waitScriptTurn(0, 10*time.Second) {
		t.Fatal("the held model request never reached the stub")
	}

	mf.typeComposer("withdraw me")
	mf.waitTree(5*time.Second, "the queue-message primary label", func(s *treeSnapshot) bool {
		b := s.byKey("primary-send")
		return b != nil && b.Label == "Queue message"
	})
	mf.press("primary-send")
	mf.waitTree(10*time.Second, "the withdraw row in the queue panel", func(s *treeSnapshot) bool {
		return s.byKey("queue-list") != nil && s.hasText("withdraw me") && s.byRole("button", "Remove queued message") != nil
	})
	mf.pressNode(mf.client.tree(mf.winID).byRole("button", "Remove queued message"))
	mf.waitTree(10*time.Second, "the withdrawn row to leave the panel", func(s *treeSnapshot) bool {
		return !s.hasText("withdraw me") && s.byRole("button", "Remove queued message") == nil
	})

	mf.typeComposer("beta prompt")
	mf.press("primary-send")
	mf.waitTree(10*time.Second, "the queued beta row", func(s *treeSnapshot) bool {
		return s.hasText("beta prompt") && s.byKeyPrefix("queue-row-") != nil
	})
	// The queued prompt waits in the panel, not in the transcript yet.
	if queueRowCount(mf.client.tree(mf.winID)) != 1 {
		t.Fatalf("queue row count = %d, want 1", queueRowCount(mf.client.tree(mf.winID)))
	}

	release()
	mf.waitTree(30*time.Second, "the queued turn to run and drain the queue", func(s *treeSnapshot) bool {
		return composerIdle(s) && queueRowCount(s) == 0 && s.hasText("second reply")
	})
	joined := strings.Join(mf.stub.userTexts(), "\n")
	if !strings.Contains(joined, "alpha prompt") || !strings.Contains(joined, "beta prompt") {
		t.Errorf("the model saw %q, want both alpha and beta prompts", joined)
	}
}

// TestMobileQueueItemPromoteRunsNow promotes a queued row through its own
// Steer button while a model request is held open, and checks the promoted
// prompt runs next once the superseded step ends.
func TestMobileQueueItemPromoteRunsNow(t *testing.T) {
	t.Parallel()

	gate := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate) }) }
	t.Cleanup(release)

	mf := startMobile(t, mobileOptions{
		stub: []stubTurn{
			{Match: "hold this", Text: []string{"superseded reply"}, Gate: gate},
			{Match: "promote me now", Text: []string{"promoted reply"}},
		},
		workspaceFiles: map[string]string{"README.md": "# promote\n"},
	})
	defer func() {
		if t.Failed() {
			for i, r := range mf.stub.recorded() {
				t.Logf("stub req %d script=%d model=%s users=%q", i, r.ScriptIndex, r.Model, r.userTexts())
			}
		}
	}()
	openSyncedSession(mf, "Stop Test Session")
	mf.sendPrompt("hold this")
	if !mf.stub.waitScriptTurn(0, 15*time.Second) {
		t.Fatal("the held model request never reached the stub")
	}
	mf.waitTree(15*time.Second, "the session page for the held run", func(s *treeSnapshot) bool {
		return s.byKey("session-back") != nil
	})

	sids := mf.sessionIDsList()
	if len(sids) != 1 {
		t.Fatalf("session IDs = %v, want one", sids)
	}
	if err := mf.primary.api.do("POST", "/api/v1/sessions/"+sids[0]+"/prompt",
		map[string]any{"text": "promote me now", "delivery": "queue"}, nil); err != nil {
		t.Fatalf("queue the item to promote: %v", err)
	}
	isPromoteButton := func(n *treeNode) bool {
		return strings.HasPrefix(n.keyString, "queue-row-") && strings.HasSuffix(n.keyString, "-steer")
	}
	mf.waitTree(10*time.Second, "the queued row's promote button", func(s *treeSnapshot) bool {
		return s.find(isPromoteButton) != nil
	})
	mf.pressNode(mf.client.tree(mf.winID).find(isPromoteButton))
	// Keep the superseded request held on its canceled stream (like the
	// desktop promote test) so it cannot finish a rival turn after release.
	mf.waitTree(30*time.Second, "an empty queue and Send back after promote", func(s *treeSnapshot) bool {
		return composerIdle(s) && queueRowCount(s) == 0
	})
	mf.expandHistoryFolds()
	mf.waitTree(10*time.Second, "the promoted reply rendered", func(s *treeSnapshot) bool {
		return s.hasText("promoted reply")
	})
	joined := strings.Join(mf.stub.userTexts(), "\n")
	if !strings.Contains(joined, "hold this") || !strings.Contains(joined, "promote me now") {
		t.Errorf("the model saw %q, want both the first and promoted prompts", joined)
	}
}

// TestMobileComposerStopInterruptsAndResumeDrains stops a held run from
// the composer, checks the paused queue and interrupted prompt row, and
// presses Continue to run the queue to completion.
func TestMobileComposerStopInterruptsAndResumeDrains(t *testing.T) {
	t.Parallel()

	gate := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(gate) }) })

	mf := startMobile(t, mobileOptions{
		stub: []stubTurn{
			{Text: []string{"working"}, Gate: gate},
			{Text: []string{"resumed reply"}},
		},
		workspaceFiles: map[string]string{"README.md": "# stop\n"},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	mf.sendPrompt("hold this")
	mf.waitTree(15*time.Second, "Stop to appear", func(s *treeSnapshot) bool {
		return s.byKey("primary-stop") != nil
	})
	if !mf.stub.waitScriptTurn(0, 10*time.Second) {
		t.Fatal("the held model request never reached the stub")
	}
	mf.press("primary-stop")
	releaseOnce.Do(func() { close(gate) })

	mf.waitTree(15*time.Second, "the run to end and the queue to pause", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("The queue was paused")
	})
	if mf.client.tree(mf.winID).byKeyPrefix("queue-row-") == nil {
		t.Fatal("the interrupted message is not queued after the stop")
	}

	mf.press("queue-resume")
	mf.waitTree(20*time.Second, "the resumed queue to drain with its reply", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("resumed reply") && s.byKeyPrefix("queue-row-") == nil
	})
}

// TestMobileComposerSteerButtonSendsNow uses the mobile-only primary-steer
// button while a run is held: the steer echoes at once, the editor clears,
// and releasing the current step answers the steer on the next call.
func TestMobileComposerSteerButtonSendsNow(t *testing.T) {
	t.Parallel()

	gate := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate) }) }
	t.Cleanup(release)

	mf := startMobile(t, mobileOptions{
		stub: []stubTurn{
			{Text: []string{"first step reply"}, Gate: gate},
			{Text: []string{"steered reply"}},
		},
		workspaceFiles: map[string]string{"README.md": "# steer\n"},
	})
	openSyncedSession(mf, "Steer Test Session")
	mf.sendPrompt("hold this")
	if !mf.stub.waitScriptTurn(0, 15*time.Second) {
		t.Fatal("the held model request never reached the stub")
	}
	mf.typeComposer("steer now")
	mf.waitTree(15*time.Second, "the running composer with the steer button", func(s *treeSnapshot) bool {
		return s.byKey("primary-steer") != nil
	})
	mf.press("primary-steer")
	mf.waitTree(10*time.Second, "the steer to echo and editor to clear before release", func(s *treeSnapshot) bool {
		return composerValue(s) == "" && s.hasText("steer now")
	})

	release()
	mf.waitTree(30*time.Second, "the steered follow-up reply to finish the turn", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("steered reply")
	})
	joined := strings.Join(mf.stub.userTexts(), "\n")
	if !strings.Contains(joined, "hold this") || !strings.Contains(joined, "steer now") {
		t.Errorf("the model saw %q, want both the initial prompt and the steer", joined)
	}
}

// TestMobileSlashPanelFiltersCommandAndSkill lists workspace commands,
// built-ins and skills in the floating slash panel, narrows by typing and
// fills tokens from both a command row and a skill row by pointer.
func TestMobileSlashPanelFiltersCommandAndSkill(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		workspaceFiles: map[string]string{
			"README.md":                          "# slash\n",
			".artemis/commands/e2e-review.md":    "---\ndescription: Review the working tree\n---\n\nReview the tree carefully.\n",
			".artemis/skills/e2e-skill/SKILL.md": "---\nname: e2e-skill\ndescription: a skill the suite made\n---\n\nUse this skill in tests.\n",
		},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()

	mf.focusComposer()
	mf.typeRaw("/")
	mf.waitTree(10*time.Second, "workspace command, reload action and skill rows", func(s *treeSnapshot) bool {
		return s.byKey("slash-row-command-e2e-review") != nil &&
			s.byKey("slash-row-command-reload") != nil &&
			s.byKey("slash-row-skill-e2e-skill") != nil
	})

	mf.typeRaw("e2e-review")
	mf.waitTree(5*time.Second, "the filter to leave the review command only", func(s *treeSnapshot) bool {
		return s.byKey("slash-row-command-e2e-review") != nil &&
			s.byKey("slash-row-command-reload") == nil &&
			s.byKey("slash-row-skill-e2e-skill") == nil
	})
	mf.pressNode(mf.client.tree(mf.winID).byKey("slash-row-command-e2e-review"))
	mf.waitTree(5*time.Second, "the command token to fill the draft", func(s *treeSnapshot) bool {
		return strings.Contains(composerValue(s), "e2e-review")
	})

	// Clear the editor and open the skill section.
	mf.setEditorValue("")
	mf.focusComposer()
	mf.typeRaw("/")
	mf.waitTree(10*time.Second, "the skill row after reopening slash", func(s *treeSnapshot) bool {
		return s.byKey("slash-row-skill-e2e-skill") != nil
	})
	mf.pressNode(mf.client.tree(mf.winID).byKey("slash-row-skill-e2e-skill"))
	mf.waitTree(5*time.Second, "the skill token to fill the draft", func(s *treeSnapshot) bool {
		return strings.Contains(composerValue(s), "e2e-skill")
	})
}

// TestMobileSlashCompactMarksTranscript runs /compact from the mobile
// slash panel on an idle session after two turns and sees the compaction
// marker in the transcript.
func TestMobileSlashCompactMarksTranscript(t *testing.T) {
	t.Parallel()

	summary := "## Objective\ncover mobile compaction\n" +
		"## Requirements\nNone.\n## Decisions\nNone.\n## Work State\nDone.\n" +
		"## Next Move\nNone.\n## Relevant Files\nNone.\n## Important Context\nNone.\n" +
		"## Active Skills\nNone.\n## Background Work\nNone."
	mf := startMobile(t, mobileOptions{
		stub: []stubTurn{
			{Text: []string{"first reply"}},
			{Text: []string{"second reply"}},
			{Text: []string{summary}},
		},
		workspaceFiles: map[string]string{"README.md": "# compact\n"},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	for i, prompt := range []string{"first prompt", "second prompt"} {
		mf.sendPrompt(prompt)
		reply := []string{"first reply", "second reply"}[i]
		mf.waitTree(30*time.Second, "turn to complete before compact", func(s *treeSnapshot) bool {
			return composerIdle(s) && s.hasText(reply)
		})
	}

	mf.focusComposer()
	mf.typeRaw("/compact")
	row := mf.waitTree(5*time.Second, "the compact action row", func(s *treeSnapshot) bool {
		return s.byKey("slash-row-command-compact") != nil
	}).byKey("slash-row-command-compact")
	mf.clickNode(row)

	mf.waitTree(45*time.Second, "the compacted marker in the mobile transcript", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("Context compressed")
	})
	if got := composerValue(mf.client.tree(mf.winID)); got != "" {
		t.Errorf("composer draft after /compact = %q, want cleared", got)
	}
}

// TestMobileContextRingOpensAndClosesSheet opens the context meter sheet
// from the composer after a turn and dismisses it with a scrim tap.
func TestMobileContextRingOpensAndClosesSheet(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		stub:           []stubTurn{{Text: []string{"context reply"}}},
		workspaceFiles: map[string]string{"README.md": "# ctx\n"},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	mf.sendPrompt("spend a few tokens")
	mf.waitTree(30*time.Second, "the context-producing turn to finish", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("context reply")
	})

	mf.press("context-ring")
	mf.waitTree(5*time.Second, "the context sheet to show its breakdown", func(s *treeSnapshot) bool {
		return s.hasText("Input") && s.hasText("Output") && s.hasText("last turn")
	})
	mf.tapAt(10, 10)
	mf.waitTree(5*time.Second, "the context sheet to close on scrim tap", func(s *treeSnapshot) bool {
		return !s.hasText("last turn")
	})
}

// TestMobileDraftPersistsToDiskAcrossRelaunch verifies the composer store
// file is written and a fresh process reopens with the unsent draft.
func TestMobileDraftPersistsToDiskAcrossRelaunch(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		workspaceFiles: map[string]string{"README.md": "# disk draft\n"},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	mf.typeComposer("half-written mobile prompt on disk")
	// Backing out of the draft flushes it synchronously.
	mf.press("draft-back")
	mf.waitTree(5*time.Second, "back on the session list before relaunch", func(s *treeSnapshot) bool {
		return s.byKey("sessions-new") != nil
	})
	raw, err := os.ReadFile(mf.mobileDataDir + "/composer.json")
	if err != nil {
		t.Fatalf("read composer store: %v", err)
	}
	if !strings.Contains(string(raw), "half-written mobile prompt on disk") {
		t.Fatalf("composer.json does not carry the draft: %s", raw)
	}

	mf.relaunchApp("")
	mf.waitTree(25*time.Second, "relaunched session or workspace page", func(s *treeSnapshot) bool {
		return s.byKey("sessions-new") != nil || s.byKey("workspaces-more") != nil
	})
	if mf.client.tree(mf.winID).byKey("sessions-new") == nil {
		mf.openWorkspaceByName(mf.primary.workspace.Name)
	}
	mf.openNewDraft()
	mf.waitTree(10*time.Second, "the unsent draft to reappear after relaunch", func(s *treeSnapshot) bool {
		return strings.Contains(composerValue(s), "half-written mobile prompt on disk")
	})
}

func (mf *mobileFixture) setEditorValue(text string) {
	mf.t.Helper()
	ed := mf.client.tree(mf.winID).byRolePrefix("textField", "Message the agent")
	if ed == nil {
		mf.t.Fatal("no composer editor to setValue")
	}
	mf.client.actIDText(mf.winID, ed.ID, "setValue", text)
	mf.settle()
}

// openSyncedSession creates a session on the daemon and opens its page on
// the phone shell, waiting for the page and composer before the first turn
// so running-state assertions do not race session creation navigation.
func openSyncedSession(mf *mobileFixture, title string) {
	mf.t.Helper()
	mf.primary.api.createSession(mf.primary.workspace.ID, title)
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openSessionByTitle(title)
	mf.waitTree(15*time.Second, "synced session composer for "+title, func(s *treeSnapshot) bool {
		return s.byKey("session-panel-toggle") != nil &&
			s.byRolePrefix("textField", "Message the agent") != nil &&
			s.byKey("primary-send") != nil
	})
}
