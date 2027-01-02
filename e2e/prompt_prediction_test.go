//go:build e2e

package e2e_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// promptSuggestionGhostIs reports the editor carrying want as its grey
// placeholder (or not carrying want when want is "").
func promptSuggestionEditorPlaceholder(s *treeSnapshot) string {
	ed := s.byRolePrefix("textField", composerInputPrefix)
	if ed == nil {
		return ""
	}
	return ed.Placeholder
}

func userTextFromStubMessages(r stubRequest) string {
	var out string
	for _, m := range r.Messages {
		if m.Role != "user" {
			continue
		}
		var text string
		if json.Unmarshal(m.Content, &text) == nil {
			out += text + "\n"
		}
	}
	return out
}

// TestPromptPredictionGhostTabAcceptAndTyping protects the desktop real-window
// contract: turn 1 never triggers a model prediction (context gate), turn 2
// shows grey placeholder ghost text, typing dismisses it and clearing restores
// it without a new model call, Tab accepts into the draft without sending,
// and a subsequent Enter sends it as an ordinary user turn.
func TestPromptPredictionGhostTabAcceptAndTyping(t *testing.T) {
	// Not parallel: Tab/Enter editor keys need this window to hold macOS focus.
	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Match: "fix the login bug", Text: []string{"fixed the bug"}},
			{Match: "run the unit tests", Text: []string{"unit tests green"}},
			{Match: "run the tests again", Text: []string{"all tests ran"}},
		},
		workspaceFiles:    map[string]string{"README.md": "# prompt prediction e2e\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()

	// Turn 1: below the 2-turn minimum — zero prediction model calls.
	f.typeComposer("fix the login bug")
	f.press("primary-send")
	f.waitTree(20*time.Second, "turn 1 to finish", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("fixed the bug")
	})
	f.focusComposer()
	f.settle()
	if got := f.stub.predictionCallCount(); got != 0 {
		t.Fatalf("prediction model calls after turn 1 = %d, want 0", got)
	}

	// Turn 2: ghost suggestion appears in the empty composer.
	f.typeComposer("run the unit tests")
	f.press("primary-send")
	f.waitTree(20*time.Second, "turn 2 to finish", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("unit tests green")
	})
	f.focusComposer()
	f.waitTree(10*time.Second, "prediction ghost placeholder", func(s *treeSnapshot) bool {
		return promptSuggestionEditorPlaceholder(s) == "run the tests again"
	})

	// Prediction request itself: tool-free and carrying recent user/assistant turns.
	preds := f.stub.predictionRequests()
	if len(preds) == 0 {
		t.Fatal("ghost shown without a recorded prediction request")
	}
	lastPred := preds[len(preds)-1]
	if lastPred.HasTools {
		t.Errorf("prediction request advertised tools: %v", lastPred.ToolNames)
	}
	ctxText := userTextFromStubMessages(lastPred)
	for _, want := range []string{"fix the login bug", "run the unit tests", "fixed the bug"} {
		if !strings.Contains(ctxText, want) {
			t.Errorf("prediction context missing %q; context=%.300s", want, ctxText)
		}
	}

	// Typing dismisses the ghost; clearing restores the cached suggestion
	// without a second model call for the same revision.
	callsBeforeType := f.stub.predictionCallCount()
	f.typeRaw("x")
	f.waitTree(5*time.Second, "typing to clear the ghost", func(s *treeSnapshot) bool {
		ed := s.byRolePrefix("textField", composerInputPrefix)
		return ed != nil && ed.Value == "x" && ed.Placeholder != "run the tests again"
	})
	f.typeComposer("")
	f.waitTree(5*time.Second, "cached ghost restored on empty draft", func(s *treeSnapshot) bool {
		return promptSuggestionEditorPlaceholder(s) == "run the tests again"
	})
	if got := f.stub.predictionCallCount(); got != callsBeforeType {
		t.Errorf("cached restore fired extra prediction calls: before=%d after=%d", callsBeforeType, got)
	}

	// Tab accepts into the draft without sending a prompt.
	f.focusComposer()
	f.pressKey("Tab")
	f.waitTree(5*time.Second, "Tab to fill the suggestion into the draft", func(s *treeSnapshot) bool {
		ed := s.byRolePrefix("textField", composerInputPrefix)
		return ed != nil && ed.Value == "run the tests again"
	})
	if got := f.stub.consumed(); got != 2 {
		t.Fatalf("Tab acceptance started a model turn: scripted consumed=%d, want 2", got)
	}

	// Enter now sends the accepted draft and runs the third scripted turn.
	f.pressKey("Enter")
	f.waitTree(20*time.Second, "accepted prompt to complete as turn 3", func(s *treeSnapshot) bool {
		return f.stub.consumed() == 3 && s.hasText("all tests ran")
	})
}

// TestPromptPredictionSettingsToggleStopsAndRestores protects the real
// Agents settings switch and server PATCH allowlist: turning prediction off
// removes the ghost and stops all later model calls, and turning it back on
// restores suggestions.
func TestPromptPredictionSettingsToggleStopsAndRestores(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Match: "turn one alpha", Text: []string{"alpha done"}},
			{Match: "turn two beta", Text: []string{"beta done"}},
			{Match: "turn three gamma", Text: []string{"gamma done"}},
		},
		workspaceFiles:    map[string]string{"README.md": "# toggle prediction\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()

	f.typeComposer("turn one alpha")
	f.press("primary-send")
	f.waitTree(20*time.Second, "turn one reply", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("alpha done")
	})
	f.typeComposer("turn two beta")
	f.press("primary-send")
	f.waitTree(20*time.Second, "turn two reply", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("beta done")
	})
	f.waitTree(10*time.Second, "ghost placeholder before toggling off", func(s *treeSnapshot) bool {
		return promptSuggestionEditorPlaceholder(s) == "run the tests again"
	})

	// Toggle off in Agents settings and wait for the server to persist false.
	openSettings(f)
	gotoSettingsPage(f, "agents", "agents-default-model-picker")
	f.waitTree(10*time.Second, "prompt prediction switch", func(s *treeSnapshot) bool {
		return s.byKey("settings-prompt-prediction-switch") != nil
	})
	f.pressNode(f.client.tree(f.winID).byKey("settings-prompt-prediction-switch"))
	f.waitTree(10*time.Second, "promptPrediction=false on the server", func(s *treeSnapshot) bool {
		return configValue(f, "promptPrediction") == "false"
	})
	f.press("settings-back")
	f.waitTree(10*time.Second, "composer back from settings", func(s *treeSnapshot) bool {
		return s.byRolePrefix("textField", composerInputPrefix) != nil && composerIdle(s)
	})
	f.waitTree(10*time.Second, "ghost hidden after toggle off", func(s *treeSnapshot) bool {
		return promptSuggestionEditorPlaceholder(s) != "run the tests again"
	})

	// A third completed turn with prediction disabled makes zero new model calls.
	callsWhileOff := f.stub.predictionCallCount()
	f.typeComposer("turn three gamma")
	f.press("primary-send")
	f.waitTree(20*time.Second, "turn three reply with prediction off", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("gamma done")
	})
	f.settle()
	if got := f.stub.predictionCallCount(); got != callsWhileOff {
		t.Fatalf("prediction model calls fired while disabled: before=%d after=%d", callsWhileOff, got)
	}
	if got := promptSuggestionEditorPlaceholder(f.client.tree(f.winID)); got == "run the tests again" {
		t.Fatal("ghost shown while promptPrediction=false")
	}

	// Toggle back on restores suggestions.
	openSettings(f)
	gotoSettingsPage(f, "agents", "agents-default-model-picker")
	f.waitTree(10*time.Second, "switch back on", func(s *treeSnapshot) bool {
		return s.byKey("settings-prompt-prediction-switch") != nil
	})
	f.pressNode(f.client.tree(f.winID).byKey("settings-prompt-prediction-switch"))
	f.waitTree(10*time.Second, "promptPrediction=true on the server", func(s *treeSnapshot) bool {
		return configValue(f, "promptPrediction") == "true"
	})
	f.press("settings-back")
	f.waitTree(15*time.Second, "ghost restored after re-enabling", func(s *treeSnapshot) bool {
		return promptSuggestionEditorPlaceholder(s) == "run the tests again"
	})
}

// TestPromptPredictionInFlightCanceledByTyping proves cancellation is causal
// across the whole chain: a prediction model request held open by the stub is
// aborted on the provider HTTP side as soon as the user types into the draft,
// and the late suggestion never lands over the user's words.
func TestPromptPredictionInFlightCanceledByTyping(t *testing.T) {
	t.Parallel()

	gate := make(chan struct{})
	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Match: "inflight turn one", Text: []string{"inflight reply one"}},
			{Match: "inflight turn two", Text: []string{"inflight reply two"}},
		},
		workspaceFiles:    map[string]string{"README.md": "# cancel prediction\n"},
		registerWorkspace: true,
	})
	f.stub.setPredictionGate(gate)
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()

	f.typeComposer("inflight turn one")
	f.press("primary-send")
	f.waitTree(20*time.Second, "inflight turn one done", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("inflight reply one")
	})
	f.typeComposer("inflight turn two")
	f.press("primary-send")
	f.waitTree(20*time.Second, "inflight turn two done", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("inflight reply two")
	})
	// Wait until the parked prediction request has reached the model stub.
	f.waitTree(10*time.Second, "parked prediction request to reach stub", func(s *treeSnapshot) bool {
		return f.stub.predictionCallCount() >= 1
	})

	// Typing a draft via setValue changes the draft text: client cancels ctx.
	f.typeComposer("user typed while predicting")
	f.waitTree(10*time.Second, "upstream model request canceled by draft typing", func(s *treeSnapshot) bool {
		return f.stub.predictionAbortedCount() >= 1
	})
	// Releasing the gate after cancellation must never surface a ghost or
	// overwrite the draft — even after returning to an empty draft.
	close(gate)
	f.stub.setPredictionGate(nil)
	f.typeComposer("")
	f.settle()
	ed := f.client.tree(f.winID).byRolePrefix("textField", composerInputPrefix)
	if ed == nil || ed.Value != "" {
		t.Fatalf("draft was not cleared cleanly after cancellation: %+v", ed)
	}
	if got := promptSuggestionEditorPlaceholder(f.client.tree(f.winID)); got == "run the tests again" {
		t.Fatalf("canceled prediction leaked as ghost text: %q", got)
	}
}
