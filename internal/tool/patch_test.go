package tool_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/tool"
)

type patchMetadata struct {
	Applied []struct {
		Type     string `json:"type"`
		Resource string `json:"resource"`
		Target   string `json:"target"`
	} `json:"applied"`
	Files []struct {
		File   string `json:"file"`
		Status string `json:"status"`
	} `json:"files"`
}

func decodePatchMeta(t *testing.T, raw json.RawMessage) patchMetadata {
	t.Helper()
	var meta patchMetadata
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatalf("decode patch metadata %s: %v", raw, err)
	}
	return meta
}

func patchInputJSON(patchText string) string {
	raw, _ := json.Marshal(map[string]string{"patchText": patchText})
	return string(raw)
}

// TestPatchMultiFileAddUpdateDeleteMoveAndChain covers one envelope carrying
// add, chained update+move, CRLF+BOM update, and delete in deterministic order.
func TestPatchMultiFileAddUpdateDeleteMoveAndChain(t *testing.T) {
	t.Parallel()

	env, _ := newEnv(t)
	root := env.Jail.SessionDir()
	gate := &searchGate{}
	rt := tool.NewRuntime(tool.Options{Gate: gate})

	writeFile(t, root, "update.txt", "line1\nline2\nline3\n")
	writeFile(t, root, "del.txt", "obsolete\n")
	writeFile(t, root, "crlf.txt", "\ufeffa\r\nb\r\n")

	patchText := "*** Begin Patch\n" +
		"*** Add File: nested/new file.txt\n" +
		"+hello\n" +
		"+world\n" +
		"*** Update File: update.txt\n" +
		"@@\n" +
		"-line2\n" +
		"+LINE TWO\n" +
		"*** Update File: update.txt\n" +
		"*** Move to: moved/renamed.txt\n" +
		"@@\n" +
		" line3\n" +
		"+line4\n" +
		"*** Update File: crlf.txt\n" +
		"-b\n" +
		"+B2\n" +
		"*** Delete File: del.txt\n" +
		"*** End Patch\n"

	res, failure := executeTool(t, rt, env, "patch", patchInputJSON(patchText))
	if failure != nil {
		t.Fatalf("patch failed: %+v", failure)
	}
	wantLines := []string{
		"Success. Updated the following files:",
		"A nested/new file.txt",
		"M update.txt",
		"M moved/renamed.txt",
		"M crlf.txt",
		"D del.txt",
	}
	lines := strings.Split(resultText(t, res), "\n")
	if len(lines) != len(wantLines) {
		t.Fatalf("patch content lines = %v, want %v", lines, wantLines)
	}
	for i, want := range wantLines {
		if lines[i] != want {
			t.Fatalf("patch content line %d = %q, want %q", i, lines[i], want)
		}
	}

	if got := readFile(t, filepath.Join(root, "nested/new file.txt")); got != "hello\nworld\n" {
		t.Errorf("added file = %q", got)
	}
	if _, err := os.Stat(filepath.Join(root, "update.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("move source still exists (err=%v)", err)
	}
	if got := readFile(t, filepath.Join(root, "moved/renamed.txt")); got != "line1\nLINE TWO\nline3\nline4\n" {
		t.Errorf("moved file = %q", got)
	}
	if got := readFile(t, filepath.Join(root, "crlf.txt")); got != "\ufeffa\r\nB2\r\n" {
		t.Errorf("CRLF+BOM file = %q, want preserved BOM and CRLF", got)
	}
	if _, err := os.Stat(filepath.Join(root, "del.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("deleted file still exists (err=%v)", err)
	}

	meta := decodePatchMeta(t, res.Metadata)
	if len(meta.Applied) != 5 || len(meta.Files) != 5 {
		t.Errorf("metadata applied/files = %+v, want 5 entries each", meta)
	}
	if meta.Applied[2].Resource != "moved/renamed.txt" || meta.Applied[2].Type != "update" {
		t.Errorf("move applied entry = %+v", meta.Applied[2])
	}

	gate.mu.Lock()
	patchReqs := make([]permission.Request, 0, 1)
	for _, req := range gate.requests {
		if req.Tool == "patch" {
			patchReqs = append(patchReqs, req)
		}
	}
	gate.mu.Unlock()
	if len(patchReqs) != 1 {
		t.Fatalf("patch permission requests = %d, want 1", len(patchReqs))
	}
	checks := patchReqs[0].Checks
	if len(checks) != 5 {
		t.Fatalf("edit checks = %d (%v), want 5 deduplicated canonical paths", len(checks), checks)
	}
	for _, check := range checks {
		if check.Action != permission.ActionEdit {
			t.Errorf("unexpected permission check %+v", check)
		}
	}
}

// TestPatchWithoutPriorRead covers update, delete, add-over-existing, and
// move destination overwrite on files the session never read.
func TestPatchWithoutPriorRead(t *testing.T) {
	t.Parallel()

	env, _ := newEnv(t)
	root := env.Jail.SessionDir()
	gate := &searchGate{}
	rt := tool.NewRuntime(tool.Options{Gate: gate})

	writeFile(t, root, "unread.txt", "secret body\n")
	writeFile(t, root, "add-over.txt", "old add\n")

	mustSucceed(t, rt, env, "patch", patchInputJSON(
		"*** Begin Patch\n*** Update File: unread.txt\n-secret body\n+secret updated\n*** End Patch\n"))
	if got := readFile(t, filepath.Join(root, "unread.txt")); got != "secret updated\n" {
		t.Errorf("unread.txt = %q", got)
	}
	mustSucceed(t, rt, env, "patch", patchInputJSON(
		"*** Begin Patch\n*** Add File: add-over.txt\n+new add\n*** End Patch\n"))
	if got := readFile(t, filepath.Join(root, "add-over.txt")); got != "new add\n" {
		t.Errorf("add-over.txt = %q", got)
	}
	writeFile(t, root, "del.txt", "delete me\n")
	mustSucceed(t, rt, env, "patch", patchInputJSON(
		"*** Begin Patch\n*** Delete File: del.txt\n*** End Patch\n"))
	if _, err := os.Stat(filepath.Join(root, "del.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Error("del.txt still present after unread delete")
	}

	writeFile(t, root, "src-move.txt", "move\n")
	writeFile(t, root, "dst.txt", "existing dest\n")
	moveOverUnreadDst := "*** Begin Patch\n*** Update File: src-move.txt\n*** Move to: dst.txt\n-move\n+move2\n*** End Patch\n"
	mustSucceed(t, rt, env, "patch", patchInputJSON(moveOverUnreadDst))
	if _, err := os.Stat(filepath.Join(root, "src-move.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Error("move source still present after successful move")
	}
	if got := readFile(t, filepath.Join(root, "dst.txt")); got != "move2\n" {
		t.Errorf("dst.txt = %q, want move overwrite of unread destination", got)
	}
}

// TestPatchExternalChangesMatchLatestContent proves external edits before or
// during approval never yield file_changed: matching runs on the latest
// content and returns ordinary patch derive errors on a failed match.
func TestPatchExternalChangesMatchLatestContent(t *testing.T) {
	t.Parallel()

	env, _ := newEnv(t)
	root := env.Jail.SessionDir()
	rt := tool.NewRuntime(tool.Options{Gate: &searchGate{}})

	writeFile(t, root, "dst.txt", "target line\n")
	writeFile(t, root, "dst.txt", "external addition\ntarget line\n")
	mustSucceed(t, rt, env, "patch", patchInputJSON(
		"*** Begin Patch\n*** Update File: dst.txt\n-target line\n+patched line\n*** End Patch\n"))
	if got := readFile(t, filepath.Join(root, "dst.txt")); got != "external addition\npatched line\n" {
		t.Errorf("dst.txt = %q, want external addition preserved", got)
	}

	writeFile(t, root, "second.txt", "second\n")
	path := filepath.Join(root, "first.txt")
	writeFile(t, root, "first.txt", "first\n")
	gate := &hookGate{hook: func(permission.Request) {
		if err := os.WriteFile(path, []byte("externally rewritten\n"), 0o600); err != nil {
			t.Errorf("rewrite during approval: %v", err)
		}
	}}
	rt = tool.NewRuntime(tool.Options{Gate: gate})
	_, failure := executeTool(t, rt, env, "patch", patchInputJSON(
		"*** Begin Patch\n*** Update File: second.txt\n-second\n+patched second\n*** Update File: first.txt\n-first\n+patched first\n*** End Patch\n"))
	if failure == nil || failure.Type != "patch_verification_failed" {
		t.Fatalf("changed-after-approval failure = %+v, want patch_verification_failed", failure)
	}
	if got := readFile(t, filepath.Join(root, "second.txt")); got != "second\n" {
		t.Errorf("second.txt written despite failed Run derivation: %q", got)
	}
	if got := readFile(t, path); got != "externally rewritten\n" {
		t.Errorf("first.txt external content clobbered: %q", got)
	}
}

// TestPatchVerificationFailureZeroWrites protects two-phase validation:
// every failure mode fails before permission and before writing even a valid
// earlier Add section.
func TestPatchVerificationFailureZeroWrites(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"missing end": "*** Begin Patch\n*** Add File: ok.txt\n+hi\n",
		"bad add line": "*** Begin Patch\n*** Add File: ok.txt\n+created\n" +
			"*** Add File: other.txt\nnot plus\n*** End Patch\n",
		"missing context": "*** Begin Patch\n*** Add File: ok.txt\n+created\n" +
			"*** Update File: base.txt\n-nope\n+yes\n*** End Patch\n",
		"delete body line": "*** Begin Patch\n*** Add File: ok.txt\n+created\n" +
			"*** Delete File: base.txt\nextra body\n*** End Patch\n",
		"empty update": "*** Begin Patch\n*** Add File: ok.txt\n+created\n" +
			"*** Update File: base.txt\n*** End Patch\n",
		"empty move target": "*** Begin Patch\n*** Add File: ok.txt\n+created\n" +
			"*** Update File: base.txt\n*** Move to: \n-base\n+yes\n*** End Patch\n",
		"move to same canonical path": "*** Begin Patch\n*** Add File: ok.txt\n+created\n" +
			"*** Update File: base.txt\n*** Move to: ./base.txt\n-base\n+yes\n*** End Patch\n",
		"missing file to update": "*** Begin Patch\n*** Add File: ok.txt\n+created\n" +
			"*** Update File: absent.txt\n-a\n+b\n*** End Patch\n",
		"binary file update": "*** Begin Patch\n*** Add File: ok.txt\n+created\n" +
			"*** Update File: binary.bin\n-a\n+b\n*** End Patch\n",
	}
	for name, patchText := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env, _ := newEnv(t)
			root := env.Jail.SessionDir()
			writeFile(t, root, "base.txt", "base\n")
			writeFile(t, root, "binary.bin", "\x00\x01\x02binary")
			gate := &searchGate{}
			rt := tool.NewRuntime(tool.Options{Gate: gate})

			_, failure := executeTool(t, rt, env, "patch", patchInputJSON(patchText))
			if failure == nil {
				t.Fatal("expected patch verification failure")
			}
			if _, err := os.Stat(filepath.Join(root, "ok.txt")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("ok.txt was written despite verification failure (err=%v)", err)
			}
			if got := readFile(t, filepath.Join(root, "base.txt")); got != "base\n" {
				t.Errorf("base.txt changed to %q on failed verification", got)
			}
			if gate.countForTool("patch") != 0 {
				t.Error("verification failure reached the permission gate")
			}
		})
	}

	for _, badEnvelope := range []string{
		"not a patch",
		"*** Begin Patch\n*** End Patch\n",
		"*** Begin Patch\n*** Rename File: base.txt\n*** End Patch\n",
	} {
		env, _ := newEnv(t)
		gate := &searchGate{}
		rt := tool.NewRuntime(tool.Options{Gate: gate})
		_, failure := executeTool(t, rt, env, "patch", patchInputJSON(badEnvelope))
		if failure == nil || gate.countForTool("patch") != 0 {
			t.Errorf("envelope %q failure=%+v asks=%d, want failure and zero asks", badEnvelope, failure, gate.countForTool("patch"))
		}
	}
}

// TestPatchStaleHunkAfterApprovalWritesNothing protects post-approval
// revalidation under locks: a hunk that no longer matches after an external
// edit fails before applying any earlier hunk.
func TestPatchStaleHunkAfterApprovalWritesNothing(t *testing.T) {
	t.Parallel()

	env, _ := newEnv(t)
	root := env.Jail.SessionDir()
	writeFile(t, root, "first.txt", "first\n")
	writeFile(t, root, "second.txt", "second\n")

	var once sync.Once
	gate := &searchGate{}
	gate.hook = func(req permission.Request) {
		if req.Tool != "patch" {
			return
		}
		once.Do(func() {
			if err := os.WriteFile(filepath.Join(root, "second.txt"), []byte("external change\n"), 0o600); err != nil {
				t.Errorf("mutate second during approval: %v", err)
			}
		})
	}
	rt := tool.NewRuntime(tool.Options{Gate: gate})

	patchText := "*** Begin Patch\n" +
		"*** Update File: first.txt\n-first\n+patched first\n" +
		"*** Update File: second.txt\n-second\n+patched second\n" +
		"*** End Patch\n"
	_, failure := executeTool(t, rt, env, "patch", patchInputJSON(patchText))
	if failure == nil {
		t.Fatal("expected stale hunk to fail after approval")
	}
	if got := readFile(t, filepath.Join(root, "first.txt")); got != "first\n" {
		t.Errorf("first.txt = %q, want zero writes on revalidation failure", got)
	}
	if got := readFile(t, filepath.Join(root, "second.txt")); got != "external change\n" {
		t.Errorf("second.txt = %q, want external change untouched", got)
	}
}

// TestPatchConcurrentOppositePathOrdersDoNotDeadlock protects sorted multi-
// path locking when two patches touch the same two files in opposite order.
func TestPatchConcurrentOppositePathOrdersDoNotDeadlock(t *testing.T) {
	t.Parallel()

	env, _ := newEnv(t)
	root := env.Jail.SessionDir()
	gate := &searchGate{hook: func(permission.Request) { time.Sleep(2 * time.Millisecond) }}
	rt := tool.NewRuntime(tool.Options{Gate: gate})

	makeLines := func(prefix string) string {
		var b strings.Builder
		for i := 0; i < 30; i++ {
			b.WriteString(prefix)
			b.WriteByte(byte('a' + i%26))
			b.WriteByte('\n')
		}
		return b.String()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	for round := 0; round < 15; round++ {
		origA := makeLines("a")
		origB := makeLines("b")
		writeFile(t, root, "a.txt", origA)
		writeFile(t, root, "b.txt", origB)

		p1 := "*** Begin Patch\n*** Update File: a.txt\n-aa\n+aa-one\n*** Update File: b.txt\n-ba\n+ba-one\n*** End Patch\n"
		p2 := "*** Begin Patch\n*** Update File: b.txt\n-bo\n+bo-two\n*** Update File: a.txt\n-ao\n+ao-two\n*** End Patch\n"

		var wg sync.WaitGroup
		results := make(chan *tool.Failure, 2)
		for _, text := range []string{p1, p2} {
			wg.Add(1)
			go func(text string) {
				defer wg.Done()
				_, failure := rt.Execute(ctx, env, tool.Call{
					ID: "call_conc", Name: "patch", Input: json.RawMessage(patchInputJSON(text)),
				})
				results <- failure
			}(text)
		}
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("concurrent patches on reversed path order deadlocked")
		}
		for i := 0; i < 2; i++ {
			if failure := <-results; failure != nil {
				t.Fatalf("round %d concurrent patch failed: %+v", round, failure)
			}
		}
		gotA := readFile(t, filepath.Join(root, "a.txt"))
		gotB := readFile(t, filepath.Join(root, "b.txt"))
		if !strings.Contains(gotA, "aa-one\n") || !strings.Contains(gotA, "ao-two\n") ||
			!strings.Contains(gotB, "ba-one\n") || !strings.Contains(gotB, "bo-two\n") {
			t.Fatalf("round %d lost concurrent edits:\na=%q\nb=%q", round, gotA, gotB)
		}
	}
}

// TestPatchConcurrentSamePathKeepsOnlySuccessfulEdits protects same-path
// serialization and pre-image verification under concurrent patch calls.
func TestPatchConcurrentSamePathKeepsOnlySuccessfulEdits(t *testing.T) {
	t.Parallel()

	env, _ := newEnv(t)
	root := env.Jail.SessionDir()
	rt := tool.NewRuntime(tool.Options{Gate: &searchGate{}})

	var orig strings.Builder
	for i := 0; i < 12; i++ {
		orig.WriteString("token_")
		orig.WriteByte(byte('a' + i))
		orig.WriteByte('\n')
	}
	writeFile(t, root, "shared.txt", orig.String())

	const workers = 12
	succeeded := make([]bool, workers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			token := "token_" + string(rune('a'+i))
			repl := "done_" + string(rune('a'+i))
			p := "*** Begin Patch\n*** Update File: shared.txt\n-" + token + "\n+" + repl + "\n*** End Patch\n"
			_, failure := rt.Execute(context.Background(), env, tool.Call{
				ID: "call_same", Name: "patch", Input: json.RawMessage(patchInputJSON(p)),
			})
			succeeded[i] = failure == nil
			if failure != nil {
				t.Logf("worker %d failure: %+v", i, failure)
			}
		}(i)
	}
	close(start)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("concurrent same-path patches deadlocked")
	}

	// Each worker that reaches Run re-derives under the path lock and applies
	// or fails atomically; a worker failing in an unlocked Prepare preview
	// never writes. Therefore done_i is present iff worker i succeeded.
	final := strings.Split(strings.TrimSuffix(readFile(t, filepath.Join(root, "shared.txt")), "\n"), "\n")
	if len(final) != workers {
		t.Fatalf("shared.txt has %d lines, want %d: %v", len(final), workers, final)
	}
	for i, line := range final {
		wantSuccess := line == "done_"+string(rune('a'+i))
		if succeeded[i] != wantSuccess {
			t.Errorf("worker %d succeeded=%v but file line %d = %q", i, succeeded[i], i, line)
		}
	}
}

// TestPatchHeredocAndExternalPermissions covers heredoc stripping, external
// directory approval stages, and read-only roots.
func TestPatchHeredocAndExternalPermissions(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	gate := &searchGate{}
	rt := tool.NewRuntime(tool.Options{Gate: gate})

	heredoc := "cat <<'EOF'\n*** Begin Patch\n*** Add File: heredoc.txt\n+from heredoc\n*** End Patch\nEOF\n"
	if _, failure := executeTool(t, rt, env, "patch", patchInputJSON(heredoc)); failure != nil {
		t.Fatalf("heredoc patch failed: %+v", failure)
	}
	if got := readFile(t, filepath.Join(root, "heredoc.txt")); got != "from heredoc\n" {
		t.Errorf("heredoc content = %q", got)
	}

	extDir := t.TempDir()
	extFile := filepath.Join(extDir, "external.txt")
	extPayload := patchInputJSON("*** Begin Patch\n*** Add File: " + filepath.ToSlash(extFile) + "\n+outside\n*** End Patch\n")
	if _, failure := executeTool(t, rt, env, "patch", extPayload); failure != nil {
		t.Fatalf("allowed external patch failed: %+v", failure)
	}
	if got := readFile(t, extFile); got != "outside\n" {
		t.Errorf("external file = %q", got)
	}

	gate.mu.Lock()
	var sawExternalStage, sawEditStage bool
	for _, req := range gate.requests {
		for _, check := range req.Checks {
			if check.Action == permission.ActionExternalDirectory {
				sawExternalStage = true
			}
			if check.Action == permission.ActionEdit {
				sawEditStage = true
			}
		}
	}
	gate.mu.Unlock()
	if !sawExternalStage || !sawEditStage {
		t.Errorf("external patch checks missing external or edit stages: ext=%v edit=%v", sawExternalStage, sawEditStage)
	}

	// Denied external_directory blocks the patch before any write.
	gate.denyAction = permission.ActionExternalDirectory
	deniedTarget := filepath.ToSlash(filepath.Join(extDir, "denied.txt"))
	_, failure := executeTool(t, rt, env, "patch", patchInputJSON(
		"*** Begin Patch\n*** Add File: "+deniedTarget+"\n+nope\n*** End Patch\n"))
	if failure == nil || failure.Type != "permission_denied" {
		t.Fatalf("external deny failure = %+v", failure)
	}
	if _, err := os.Stat(deniedTarget); !errors.Is(err, os.ErrNotExist) {
		t.Error("denied external patch still wrote the file")
	}
	gate.denyAction = ""

	// Read-only trusted root refuses mutation in Prepare.
	roDir := t.TempDir()
	roJailEnv := *env
	jail, err := pathjail.New(pathjail.Options{SessionDir: root, WorkspaceRoot: root, ReadOnlyRoots: []string{roDir}})
	if err != nil {
		t.Fatalf("jail with read-only root: %v", err)
	}
	roJailEnv.Jail = jail
	_, failure = executeTool(t, rt, &roJailEnv, "patch", patchInputJSON(
		"*** Begin Patch\n*** Add File: "+filepath.ToSlash(filepath.Join(roDir, "x.txt"))+"\n+x\n*** End Patch\n"))
	if failure == nil || failure.Type != "read_only_root" {
		t.Fatalf("read-only root patch failure = %+v, want read_only_root", failure)
	}
}
