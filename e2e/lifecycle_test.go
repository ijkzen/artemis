//go:build e2e

package e2e_test

import (
	"fmt"
	"testing"
	"time"
)

// The session lifecycle's long arcs: the manual compaction's transcript
// marker, an open session the server deleted yielding the view, the
// transcript's load-earlier pager over a long history, and a quit-and-
// relaunch round-trip that keeps the server's sessions and the composer's
// draft.

// TestComposerCompactMarksTheTranscript protects the manual compaction: a
// /compact action on an idle session asks the server to compress it, and
// the transcript marks where the compaction ran.
func TestComposerCompactMarksTheTranscript(t *testing.T) {
	t.Parallel()

	// The third turn answers the server's own summarization request: the
	// compaction runs it through the model like any completion, and only
	// accepts a summary that carries the compaction agent's fixed
	// headings.
	summary := "## Objective\ncover the compaction flow\n" +
		"## Requirements\nNone.\n## Decisions\nNone.\n## Work State\nDone.\n" +
		"## Next Move\nNone.\n## Relevant Files\nNone.\n## Important Context\nNone.\n" +
		"## Active Skills\nNone.\n## Background Work\nNone."
	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Text: []string{"first reply"}},
			{Text: []string{"second reply"}},
			{Text: []string{summary}},
		},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()

	for i, prompt := range []string{"first prompt", "second prompt"} {
		f.typeComposer(prompt)
		f.press("primary-send")
		reply := []string{"first reply", "second reply"}[i]
		f.waitTree(30*time.Second, "turn "+fmt.Sprint(i+1)+" to complete", func(s *treeSnapshot) bool {
			return composerIdle(s) && s.hasText(reply)
		})
	}

	// The slash panel lists the compact action; choosing it runs the
	// compaction instead of filling a token.
	f.focusComposer()
	f.typeRaw("/compact")
	row := f.waitTree(5*time.Second, "the compact action row", func(s *treeSnapshot) bool {
		return s.byKey("slash-row-command-compact") != nil
	}).byKey("slash-row-command-compact")
	f.clickNode(row)

	// The compaction runs server-side through the model; the transcript
	// marks where it landed.
	f.waitTree(45*time.Second, "the compacted marker", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("Context compressed")
	})
}

// TestDeletedOpenSessionYieldsTheView protects the delete path: a session
// deleted on the server while it is open leaves the sidebar at once, and
// the open view degrades to the emptied session — its projection drops
// the deleted content, no stale-notice, no ghost row.
func TestDeletedOpenSessionYieldsTheView(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	sessionID := f.api.createSession(f.workspaceID, "Doomed session")
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitTree(10*time.Second, "the session to list", func(s *treeSnapshot) bool {
		return s.byKey("ses-row-"+sessionID) != nil
	})
	f.pressNode(f.client.tree(f.winID).byKey("ses-row-" + sessionID))
	f.waitTree(10*time.Second, "the session to open", func(s *treeSnapshot) bool {
		return s.byKey("transcript-list") != nil
	})

	// The server deletes it; the client learns through the live stream.
	f.api.deleteSession(sessionID)

	// The row leaves the sidebar and the emptied session keeps the view:
	// the transcript renders its empty state under the untitled header.
	f.waitTree(15*time.Second, "the view to degrade", func(s *treeSnapshot) bool {
		tree := f.client.tree(f.winID)
		return tree.byKey("ses-row-"+sessionID) == nil &&
			tree.hasText("No sessions yet") &&
			tree.byKey("transcript-list") != nil &&
			tree.hasText("No messages yet")
	})
}

// TestTranscriptRailReachesTheOldestTurn protects the wide transcript's
// history surface: a long session's rail hydrates the complete query
// directory, a rail jump reaches the oldest turn, and the narrow layout's
// load-earlier pager stays retired — no manual paging offers itself.
func TestTranscriptRailReachesTheOldestTurn(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})

	// A 48-turn session through the daemon's own admission: each prompt
	// runs one scripted-less turn, and the stub answers every one.
	sessionID := f.api.createSession(f.workspaceID, "Long history")
	for i := 1; i <= 48; i++ {
		f.api.prompt(sessionID, fmt.Sprintf("history item %d of forty-eight", i))
	}
	f.waitTree(150*time.Second, "all 48 turns to run", func(s *treeSnapshot) bool {
		return f.stub.completions() >= 48
	})

	// The session opens on its newest page; the rail's jump is the way
	// back to the oldest turn.
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitTree(10*time.Second, "the session to list", func(s *treeSnapshot) bool {
		return s.byKey("ses-row-"+sessionID) != nil
	})
	f.pressNode(f.client.tree(f.winID).byKey("ses-row-" + sessionID))
	f.waitTree(15*time.Second, "the transcript to open", func(s *treeSnapshot) bool {
		return s.byKey("transcript-list") != nil
	})

	// The rail's first query jumps to the oldest turn.
	jump := f.waitTree(15*time.Second, "the rail's oldest query", func(s *treeSnapshot) bool {
		return s.byLabel("Jump to query 1") != nil
	}).byLabel("Jump to query 1")
	f.pressNode(jump)

	// The oldest turn renders, and the load-earlier pager stays retired.
	f.waitTree(10*time.Second, "the oldest turn to render", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).hasText("history item 1 of forty-eight")
	})
	if f.client.tree(f.winID).byLabel("Load earlier messages") != nil {
		t.Error("the load-earlier pager offered itself beside the hydrated rail")
	}
}

// TestRestartKeepsServerSessionAndDraft protects the quit-and-relaunch
// round-trip: the running daemon keeps the server's durable state, and the
// fresh client restores the session list, the workspace, the open
// conversation's content, and the composer's unsent draft.
func TestRestartKeepsServerSessionAndDraft(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"the durable reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	f.typeComposer("keep this prompt")
	f.press("primary-send")
	f.waitTree(30*time.Second, "the turn to complete", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("the durable reply")
	})

	// An unsent draft, flushed before the quit: the composer's durable
	// store writes it debounced.
	f.typeComposer("a draft to keep")
	time.Sleep(1500 * time.Millisecond)

	// Quit through the app's own menu; the server keeps its state.
	f.quitViaMenu()
	select {
	case <-f.done:
	case <-time.After(20 * time.Second):
		f.t.Fatal("the first app did not quit in 20s")
	}

	// The fresh client attaches the same server and restores the shell.
	f.launch(f.bin, f.env())
	f.winID = int(waitForWindow(f.t, f.client, f.done, &f.waitErr, "Artemis", 30*time.Second).ID)
	f.waitConnected(45 * time.Second)

	// The workspace and the session survive the restart.
	f.waitProjectRow("workspace", 15*time.Second)
	f.waitTree(15*time.Second, "the session to list again", func(s *treeSnapshot) bool {
		return s.hasText("keep this prompt")
	})

	// The conversation's content survives: open the session and read the
	// reply.
	f.waitTree(15*time.Second, "the session row to open", func(s *treeSnapshot) bool {
		return s.byKeyPrefix("ses-row-") != nil
	})
	row := f.client.tree(f.winID).byKeyPrefix("ses-row-")
	f.pressNode(row)
	f.waitTree(15*time.Second, "the reply to render again", func(s *treeSnapshot) bool {
		return s.byKey("transcript-list") != nil && s.hasText("the durable reply")
	})

	// The unsent draft survives: the shell's draft carries it.
	f.press("new-session")
	f.waitTree(10*time.Second, "the draft to restore", func(s *treeSnapshot) bool {
		editor := s.byRolePrefix("textField", composerInputPrefix)
		return editor != nil && editor.Value == "a draft to keep"
	})
}
