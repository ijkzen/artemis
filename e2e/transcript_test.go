//go:build e2e

package e2e_test

import (
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The transcript's real-window behavior: tool cards fold and copy, the
// turn rail jumps, and the failure banner opens and dismisses. The
// clipboard assertions serialize: the app writes the real macOS
// clipboard, which parallel tests would race.

var clipboardMu sync.Mutex

func pbpaste(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("pbpaste").Output()
	if err != nil {
		t.Fatalf("pbpaste: %v", err)
	}
	return string(out)
}

// runTurnWithTool sends a prompt whose scripted turn reads .env and
// finishes with a text reply, waiting for the completed turn.
func runTurnWithTool(f *appFixture, prompt, reply string) {
	f.t.Helper()
	f.waitComposer()
	f.typeComposer(prompt)
	f.press("primary-send")
	f.waitTree(20*time.Second, "the turn to complete", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText(reply)
	})
}

// TestTranscriptToolCardExpandsAndCopies protects the tool card's fold and
// the copy actions: the folded tool row expands to the output card, the
// output's copy button fills the real clipboard with the read content, the
// prompt bubble's copy fills it with the prompt, and a failed tool row
// expands to its error.
func TestTranscriptToolCardExpandsAndCopies(t *testing.T) {
	t.Parallel()

	// A plain file's read runs without an approval; the .env read would
	// raise the approval dock instead. The second turn's read misses, so
	// the tool exchange records a real failure.
	readme := "# e2e workspace\n"
	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Tools: []stubTool{{Name: "read", Args: `{"path":"README.md"}`}}},
			{Text: []string{"done reading"}},
			{Tools: []stubTool{{Name: "read", Args: `{"path":"missing.md"}`}}},
			{Text: []string{"the miss is honest"}},
		},
		workspaceFiles:    map[string]string{"README.md": readme},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	runTurnWithTool(f, "read the readme", "done reading")

	// The tool row lives inside the turn's work-history fold: expand it,
	// then the tool row's fold, which reveals the output card.
	f.waitTree(5*time.Second, "the work history fold", func(s *treeSnapshot) bool {
		return s.byKeyPrefix("disclosure-history-") != nil
	})
	history := f.client.tree(f.winID).byKeyPrefix("disclosure-history-")
	f.pressNode(history)
	fold := f.waitTree(5*time.Second, "the tool row's fold", func(s *treeSnapshot) bool {
		return s.byKeyPrefix("disclosure-tool-") != nil
	}).byKeyPrefix("disclosure-tool-")
	foldLabel := fold.Label
	f.pressNode(fold)
	output := f.waitTree(5*time.Second, "the tool output card to show the read content", func(s *treeSnapshot) bool {
		return s.hasText("# e2e workspace")
	})
	if output.byLabelPrefix(foldLabel) == nil && output.byKeyPrefix("disclosure-tool-") == nil {
		t.Error("the tool row's fold vanished when expanded")
	}

	// Copy the output: the real clipboard carries the read content.
	clipboardMu.Lock()
	defer clipboardMu.Unlock()
	// The output card's copy button has no stable key; find it by label.
	copyOut := f.client.tree(f.winID).byLabel("Copy output")
	if copyOut == nil {
		t.Fatal("no Copy output button on the expanded tool card")
	}
	f.pressNode(copyOut)
	f.settle()
	if got := pbpaste(t); !strings.Contains(got, readme) {
		t.Errorf("the clipboard after Copy output = %q, want the README content", got)
	}

	// Copy the prompt bubble: the clipboard carries the prompt text.
	copyPrompt := f.client.tree(f.winID).byKeyPrefix("copy:msg_")
	if copyPrompt == nil {
		t.Fatal("no Copy button on the prompt bubble")
	}
	f.pressNode(copyPrompt)
	f.settle()
	if got := pbpaste(t); got != "read the readme" {
		t.Errorf("the clipboard after the prompt's Copy = %q, want the prompt", got)
	}

	// The second turn's read misses the file: expand that turn's own
	// history fold, then the failed row expands to the real error the
	// server recorded. The folds share the "Worked" label, so the newest
	// turn's is the last one drawn.
	runTurnWithTool(f, "read what is missing", "the miss is honest")
	snap := f.waitTree(10*time.Second, "the second turn", func(s *treeSnapshot) bool {
		return s.hasText("the miss is honest") && strings.Count(s.summarize(400), "disclosure-history-") >= 2
	})
	var histories []*treeNode
	for i := range snap.Nodes {
		if strings.HasPrefix(snap.Nodes[i].keyString, "disclosure-history-") {
			histories = append(histories, &snap.Nodes[i])
		}
	}
	if len(histories) < 2 {
		t.Fatalf("the second turn's history fold is missing: %d folds", len(histories))
	}
	f.pressNode(histories[len(histories)-1])
	failed := f.waitTree(5*time.Second, "the failed row", func(s *treeSnapshot) bool {
		return s.find(func(n *treeNode) bool {
			return strings.HasPrefix(n.keyString, "disclosure-tool-") &&
				strings.Contains(n.Label, "Failed")
		}) != nil
	}).find(func(n *treeNode) bool {
		return strings.HasPrefix(n.keyString, "disclosure-tool-") &&
			strings.Contains(n.Label, "Failed")
	})
	f.pressNode(failed)
	f.waitTree(5*time.Second, "the failed row's error", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).hasText("File not found: missing.md")
	})
}

// TestTranscriptReasoningFolds protects the reasoning fold: a scripted
// reasoning stream renders a folded thought that expands to its text.
func TestTranscriptReasoningFolds(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub: []stubTurn{{
			Reasoning: []string{"I should greet the user politely."},
			Text:      []string{"Hello there."},
		}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	runTurnWithTool(f, "say hello", "Hello there.")

	// The thought lives inside the turn's work-history fold.
	history := f.waitTree(10*time.Second, "the work history fold", func(s *treeSnapshot) bool {
		return s.byKeyPrefix("disclosure-history-") != nil
	}).byKeyPrefix("disclosure-history-")
	f.pressNode(history)
	fold := f.waitTree(5*time.Second, "the reasoning fold", func(s *treeSnapshot) bool {
		return s.byKeyPrefix("disclosure-reason-") != nil
	}).byKeyPrefix("disclosure-reason-")
	f.pressNode(fold)
	f.waitTree(5*time.Second, "the thought text to show", func(s *treeSnapshot) bool {
		return s.hasText("I should greet the user politely.")
	})
}

// TestTranscriptRailMarksJumpToTurns protects the turn rail: the marks
// name each turn, jumping to the first scrolls up enough for the
// jump-to-latest control to appear, and it returns the view.
func TestTranscriptRailMarksJumpToTurns(t *testing.T) {
	t.Parallel()

	// Three turns: the transcript overflows the window, so jumping to the
	// first scroll truly leaves the bottom.
	long := strings.Repeat("a very long reply line.\n", 60)
	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Text: []string{long}},
			{Text: []string{long}},
			{Text: []string{"third reply"}},
		},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	for _, prompt := range []string{"alpha prompt", "beta prompt", "gamma prompt"} {
		f.typeComposer(prompt)
		f.press("primary-send")
		f.waitTree(20*time.Second, "the turn to complete for "+prompt, composerIdle)
	}

	// Three rail marks, one per turn.
	f.waitTree(5*time.Second, "three rail marks", func(s *treeSnapshot) bool {
		marks := 0
		for i := range s.Nodes {
			if strings.HasPrefix(s.Nodes[i].keyString, "rail-msg_") {
				marks++
			}
		}
		return marks >= 3
	})

	// Jump to the first turn: the view leaves the bottom, so the
	// jump-to-latest control appears; pressing it returns.
	first := f.client.tree(f.winID).find(func(n *treeNode) bool {
		return strings.HasPrefix(n.keyString, "rail-msg_")
	})
	f.pressNode(first)
	if latest := f.waitTree(5*time.Second, "the jump-to-latest control to appear", func(s *treeSnapshot) bool {
		return s.byLabel("Jump to latest") != nil
	}).byLabel("Jump to latest"); latest != nil {
		f.pressNode(latest)
	}
	f.waitTree(5*time.Second, "the jump-to-latest control to disappear", func(s *treeSnapshot) bool {
		return s.byLabel("Jump to latest") == nil
	})
}

// TestTranscriptFailureBannerFlows protects the failure banner: a failed
// provider call raises the banner above the composer with the provider's
// message, Details opens and closes the modal with the error, Copy fills
// the real clipboard with the failure facts, and Dismiss clears it.
func TestTranscriptFailureBannerFlows(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		// A 400 invalid_request_error is non-retryable, so the failure
		// lands on the first attempt without provider retry backoff.
		stub:              []stubTurn{{Status: 400, Err: "the scripted provider is down"}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	f.typeComposer("break the provider")
	f.press("primary-send")

	f.waitTree(20*time.Second, "the failure banner to appear", func(s *treeSnapshot) bool {
		return s.byKey("session-failure-details") != nil &&
			s.byKey("session-failure-copy") != nil &&
			s.byKey("session-failure-dismiss") != nil
	})

	f.press("session-failure-details")
	f.waitTree(5*time.Second, "the failure details modal to open", func(s *treeSnapshot) bool {
		return s.byKey("failure-details-panel") != nil &&
			s.byKey("session-failure-details-close") != nil &&
			s.hasText("the scripted provider is down")
	})
	f.press("session-failure-details-close")
	f.waitTree(5*time.Second, "the failure details modal to close", func(s *treeSnapshot) bool {
		return s.byKey("session-failure-details-close") == nil
	})

	got := func() string {
		clipboardMu.Lock()
		defer clipboardMu.Unlock()
		f.press("session-failure-copy")
		f.waitTree(5*time.Second, "the copy button to flip to Copied", func(s *treeSnapshot) bool {
			copyBtn := s.byKey("session-failure-copy")
			return copyBtn != nil && copyBtn.Label == "Copied"
		})
		return pbpaste(t)
	}()
	if !strings.Contains(got, "the scripted provider is down") {
		t.Errorf("the failure copy clipboard = %q, want the provider message", got)
	}

	f.press("session-failure-dismiss")
	f.waitTree(5*time.Second, "the banner to disappear", func(s *treeSnapshot) bool {
		return s.byKey("session-failure-dismiss") == nil && s.byKey("primary-send") != nil
	})
}

// TestTranscriptWorkingTicksAndStaysOpenDuringSilentStream protects the live
// running rules in a real window against a real daemon: while a model stream
// has delivered its text prefix and then stays silent on a gate, the reply
// text never folds, no Worked history header mounts, and the Working elapsed
// seconds keep advancing on their own without further model events. Closing
// the gate finishes the turn and folds the history around the final reply.
func TestTranscriptWorkingTicksAndStaysOpenDuringSilentStream(t *testing.T) {
	t.Parallel()

	gate := make(chan struct{})
	var closeOnce sync.Once
	release := func() { closeOnce.Do(func() { close(gate) }) }
	t.Cleanup(release)

	const heldText = "partial reply held on the stream"
	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{heldText}, Gate: gate}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	f.typeComposer("hold the stream open")
	f.press("primary-send")

	f.waitTree(15*time.Second, "the Working row and held reply text to appear", func(s *treeSnapshot) bool {
		return s.byKey("transcript-loading") != nil && s.hasText(heldText)
	})
	if !f.stub.waitScriptTurn(0, 10*time.Second) {
		t.Fatal("the held model request never reached the stub")
	}
	// Let the prefix settle and the markdown reveal pass so checks below read
	// stable settled text rather than reveal frames.
	deadline := time.Now().Add(3 * time.Second)
	secondsRe := regexp.MustCompile(`([0-9]+)s\b`)
	readSeconds := func(s *treeSnapshot) (int, bool) {
		status := s.byKey("transcript-loading")
		if status == nil {
			return 0, false
		}
		var labels []string
		for _, n := range s.subtreeOf("transcript-loading") {
			if n.Label != "" {
				labels = append(labels, n.Label)
			}
		}
		m := secondsRe.FindStringSubmatch(strings.Join(labels, " "))
		if m == nil {
			return 0, false
		}
		v, err := strconv.Atoi(m[1])
		return v, err == nil
	}

	// Poll the real window for 3.4s of silence: record distinct elapsed
	// seconds values and assert at least three distinct values are observed
	// (the timer ticks repeatedly on its own, not frozen until an event).
	var observed []int
	for time.Now().Before(deadline) {
		snap := f.client.tree(f.winID)
		sec, ok := readSeconds(snap)
		if !ok {
			t.Fatalf("Working row lost its elapsed seconds: %+v", snap.Nodes)
		}
		if len(observed) == 0 || observed[len(observed)-1] != sec {
			observed = append(observed, sec)
		}
		if !snap.hasText(heldText) {
			t.Fatal("held reply text vanished during the silent stream")
		}
		if snap.byKeyPrefix("disclosure-history-") != nil {
			t.Fatal("running turn mounted a foldable Worked header while still running")
		}
		time.Sleep(120 * time.Millisecond)
	}
	if len(observed) < 3 {
		t.Fatalf("Working seconds observed %v over 3s of silence, want at least 3 distinct ticks", observed)
	}
	for i := 1; i < len(observed); i++ {
		if observed[i] <= observed[i-1] {
			t.Fatalf("Working seconds went backwards: %v", observed)
		}
	}

	// Release the model stream: the turn finishes and its history folds.
	release()
	f.waitTree(15*time.Second, "the turn to complete and fold under a history header", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.byKeyPrefix("disclosure-history-") != nil
	})
	f.waitTree(10*time.Second, "the final reply text to remain outside the folded history", func(s *treeSnapshot) bool {
		return s.hasText(heldText)
	})
}
