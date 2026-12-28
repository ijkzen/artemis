package tool_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// TestEditWithoutPriorRead proves edit matches the current file content
// without requiring a prior read in the session.
func TestEditWithoutPriorRead(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	path := writeFile(t, root, "a.txt", "hello\n")

	result := mustSucceed(t, runtime, env, "edit",
		`{"path":"a.txt","oldString":"hello","newString":"hi"}`)
	if got := resultText(t, result); strings.SplitN(got, "\n", 2)[0] != "Edited a.txt (1 replacement)" {
		t.Errorf("content first line = %q, want Edited a.txt (1 replacement)", got)
	}
	if got := readFile(t, path); got != "hi\n" {
		t.Errorf("file = %q", got)
	}

	var metadata struct {
		Path         string `json:"path"`
		Replacements int    `json:"replacements"`
	}
	if err := json.Unmarshal(result.Metadata, &metadata); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if metadata.Path != "a.txt" || metadata.Replacements != 1 {
		t.Errorf("metadata = %+v", metadata)
	}
	diffs := decodeDiffs(t, result.Metadata)
	if len(diffs.Files) != 1 || !strings.Contains(diffs.Files[0].Patch, "-hello") ||
		!strings.Contains(diffs.Files[0].Patch, "+hi") {
		t.Errorf("files = %+v", diffs.Files)
	}

	mustSucceed(t, runtime, env, "write", `{"path":"a.txt","content":"done\n"}`)
	if got := readFile(t, path); got != "done\n" {
		t.Errorf("file = %q", got)
	}
}

func TestEditRejectsEmptyIdenticalAndAmbiguousMatches(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	writeFile(t, root, "a.txt", "one\none\n")
	mustSucceed(t, runtime, env, "read", `{"path":"a.txt"}`)

	if _, failure := executeTool(t, runtime, env, "edit",
		`{"path":"a.txt","oldString":"","newString":"x"}`); failure == nil || failure.Type != "old_string_empty" {
		t.Errorf("empty failure = %+v, want old_string_empty", failure)
	}
	if _, failure := executeTool(t, runtime, env, "edit",
		`{"path":"a.txt","oldString":"one","newString":"one"}`); failure == nil || failure.Type != "no_change" {
		t.Errorf("identical failure = %+v, want no_change", failure)
	}
	if _, failure := executeTool(t, runtime, env, "edit",
		`{"path":"a.txt","oldString":"one","newString":"two"}`); failure == nil || failure.Type != "old_string_not_unique" {
		t.Fatalf("ambiguous failure = %+v, want old_string_not_unique", failure)
	}

	result := mustSucceed(t, runtime, env, "edit",
		`{"path":"a.txt","oldString":"one","newString":"two","replaceAll":true}`)
	if got := resultText(t, result); strings.SplitN(got, "\n", 2)[0] != "Edited a.txt (2 replacements)" {
		t.Errorf("content first line = %q, want Edited a.txt (2 replacements)", got)
	}
	if got := readFile(t, filepath.Join(root, "a.txt")); got != "two\ntwo\n" {
		t.Errorf("file = %q", got)
	}
}

func TestEditNotFoundHintsAtReadLinePrefix(t *testing.T) {
	t.Parallel()

	// Default (EditPrefixStrip nil) auto-strips the read prefix and applies the
	// edit instead of failing (P1-4 line_number_prefix_stripped).
	env, root := newEnv(t)
	defaultRuntime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	path := writeFile(t, root, "a.txt", "hello\n")
	mustSucceed(t, defaultRuntime, env, "read", `{"path":"a.txt"}`)
	mustSucceed(t, defaultRuntime, env, "edit",
		`{"path":"a.txt","oldString":"1: hello","newString":"bye"}`)
	if got := readFile(t, path); got != "bye\n" {
		t.Errorf("auto-stripped edit file = %q, want bye", got)
	}

	// Explicit opt-out (EditPrefixStrip=false) keeps old_string_not_found and
	// still explains the read-prefix mistake.
	off := false
	envOff, rootOff := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}, EditPrefixStrip: &off})
	writeFile(t, rootOff, "a.txt", "hello\n")
	_, failure := executeTool(t, runtime, envOff, "edit",
		`{"path":"a.txt","oldString":"1: hello","newString":"bye"}`)
	if failure == nil || failure.Type != "old_string_not_found" {
		t.Fatalf("opt-out failure = %+v, want old_string_not_found", failure)
	}
	if !strings.Contains(failure.Message, "line-number prefix") {
		t.Errorf("opt-out message = %q, want the read-prefix hint", failure.Message)
	}
}

func TestEditTypographyFallback(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	path := writeFile(t, root, "typo.txt", "\u201chi\u201d \u2013 there\n")
	mustSucceed(t, runtime, env, "read", `{"path":"typo.txt"}`)

	mustSucceed(t, runtime, env, "edit",
		`{"path":"typo.txt","oldString":"\"hi\" - there","newString":"bye"}`)
	if got := readFile(t, path); got != "bye\n" {
		t.Errorf("file = %q", got)
	}
}

func TestEditLineTrimFallbackRequiresIndentation(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	path := writeFile(t, root, "trim.txt", "  foo   \nbar\n")
	mustSucceed(t, runtime, env, "read", `{"path":"trim.txt"}`)

	// Leading indentation still matters.
	if _, failure := executeTool(t, runtime, env, "edit",
		`{"path":"trim.txt","oldString":"foo\nbar","newString":"x"}`); failure == nil || failure.Type != "old_string_not_found" {
		t.Errorf("unindented failure = %+v, want old_string_not_found", failure)
	}

	mustSucceed(t, runtime, env, "edit",
		`{"path":"trim.txt","oldString":"  foo\nbar","newString":"  baz\nqux"}`)
	if got := readFile(t, path); got != "  baz\nqux\n" {
		t.Errorf("file = %q", got)
	}
}

func TestEditPreservesBOMAndCRLF(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	path := writeFile(t, root, "crlf.txt", "\ufeffa\r\nb\r\n")
	mustSucceed(t, runtime, env, "read", `{"path":"crlf.txt"}`)

	mustSucceed(t, runtime, env, "edit",
		`{"path":"crlf.txt","oldString":"a\nb","newString":"x\ny"}`)
	if got := readFile(t, path); got != "\ufeffx\r\ny\r\n" {
		t.Errorf("file = %q", got)
	}
}

func TestEditRevalidatesAfterTheApprovalWait(t *testing.T) {
	t.Parallel()

	t.Run("content changed but the match stays unique", func(t *testing.T) {
		t.Parallel()

		env, root := newEnv(t)
		path := writeFile(t, root, "a.txt", "one\ntwo\n")

		gate := &hookGate{hook: func(permission.Request) {
			if err := os.WriteFile(path, []byte("zero\none\ntwo\n"), 0o600); err != nil {
				t.Errorf("rewrite: %v", err)
			}
		}}
		runtime := tool.NewRuntime(tool.Options{Gate: gate})
		mustSucceed(t, runtime, env, "edit", `{"path":"a.txt","oldString":"one","newString":"ONE"}`)
		if got := readFile(t, path); got != "zero\nONE\ntwo\n" {
			t.Errorf("file = %q", got)
		}
	})

	t.Run("content changed into an ambiguous match", func(t *testing.T) {
		t.Parallel()

		env, root := newEnv(t)
		path := writeFile(t, root, "b.txt", "one\n")

		gate := &hookGate{hook: func(permission.Request) {
			if err := os.WriteFile(path, []byte("one\none\n"), 0o600); err != nil {
				t.Errorf("rewrite: %v", err)
			}
		}}
		runtime := tool.NewRuntime(tool.Options{Gate: gate})
		_, failure := executeTool(t, runtime, env, "edit",
			`{"path":"b.txt","oldString":"one","newString":"two"}`)
		if failure == nil || failure.Type != "old_string_not_unique" {
			t.Fatalf("failure = %+v, want old_string_not_unique", failure)
		}
		if got := readFile(t, path); got != "one\none\n" {
			t.Errorf("file was written: %q", got)
		}
	})

	t.Run("content changed removing oldString", func(t *testing.T) {
		t.Parallel()

		env, root := newEnv(t)
		path := writeFile(t, root, "c.txt", "hello\n")

		gate := &hookGate{hook: func(permission.Request) {
			if err := os.WriteFile(path, []byte("external rewrite\n"), 0o600); err != nil {
				t.Errorf("rewrite: %v", err)
			}
		}}
		runtime := tool.NewRuntime(tool.Options{Gate: gate})
		_, failure := executeTool(t, runtime, env, "edit",
			`{"path":"c.txt","oldString":"hello","newString":"hi"}`)
		if failure == nil || failure.Type != "old_string_not_found" {
			t.Fatalf("failure = %+v, want old_string_not_found", failure)
		}
		if got := readFile(t, path); got != "external rewrite\n" {
			t.Errorf("file was written: %q", got)
		}
	})
}

func TestEditRejectsMissingStrings(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	writeFile(t, root, "a.txt", "hello\n")
	mustSucceed(t, runtime, env, "read", `{"path":"a.txt"}`)

	for _, input := range []string{
		`{"path":"a.txt","newString":"x"}`,
		`{"path":"a.txt","oldString":"hello"}`,
		`{"path":"a.txt","oldString":null,"newString":"x"}`,
	} {
		if _, failure := executeTool(t, runtime, env, "edit", input); failure == nil || failure.Type != "invalid_tool_input" {
			t.Errorf("%s failure = %+v, want invalid_tool_input", input, failure)
		}
	}
}

func TestSensitiveEditAskShowsCanonicalPathAndDiff(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	path := writeFile(t, root, ".env", "SECRET=1\n")

	asked := make(chan *protocol.PermissionAskedData, 4)
	gate := permission.NewGate(permission.Options{
		Publish: func(eventType, _, _ string, data protocol.EventData) {
			if eventType == protocol.EventPermissionAsked {
				asked <- data.(*protocol.PermissionAskedData)
			}
		},
	})
	runtime := tool.NewRuntime(tool.Options{Gate: gate})

	readResult := make(chan struct {
		failure *tool.Failure
	}, 1)
	go func() {
		_, failure := runtime.Execute(context.Background(), env, tool.Call{
			ID: "call_1", Name: "read", Input: json.RawMessage(`{"path":".env"}`),
		})
		readResult <- struct{ failure *tool.Failure }{failure: failure}
	}()
	readAsk := awaitAsk(t, asked)
	if readAsk.Request.Reason != string(permission.ReasonSensitiveFile) {
		t.Errorf("read reason = %q", readAsk.Request.Reason)
	}
	if _, err := gate.Reply(context.Background(), env.SessionID, readAsk.Request.ID, permission.DecisionOnce, "", "test"); err != nil {
		t.Fatalf("reply read: %v", err)
	}
	if outcome := <-readResult; outcome.failure != nil {
		t.Fatalf("read failed: %+v", outcome.failure)
	}

	editResult := make(chan struct {
		failure *tool.Failure
	}, 1)
	go func() {
		_, failure := runtime.Execute(context.Background(), env, tool.Call{
			ID: "call_2", Name: "edit",
			Input: json.RawMessage(`{"path":".env","oldString":"SECRET=1","newString":"SECRET=2"}`),
		})
		editResult <- struct{ failure *tool.Failure }{failure: failure}
	}()
	editAsk := awaitAsk(t, asked)
	if editAsk.Request.Reason != string(permission.ReasonSensitiveFile) {
		t.Errorf("edit reason = %q, want sensitive_file", editAsk.Request.Reason)
	}
	if len(editAsk.Request.Resources) != 1 || len(editAsk.Request.Resources[0].Action) == 0 {
		t.Fatalf("resources = %+v", editAsk.Request.Resources)
	}
	canonical := canonicalPath(t, path)
	if editAsk.Request.Resources[0].Action != permission.ActionEdit ||
		editAsk.Request.Resources[0].Resource != canonical {
		t.Errorf("resource = %+v, want edit on %s", editAsk.Request.Resources[0], canonical)
	}
	diffs := decodeDiffs(t, editAsk.Request.Metadata)
	if len(diffs.Files) != 1 || diffs.Files[0].File != canonical {
		t.Fatalf("approval files = %+v", diffs.Files)
	}
	if !strings.Contains(diffs.Files[0].Patch, "-SECRET=1") ||
		!strings.Contains(diffs.Files[0].Patch, "+SECRET=2") {
		t.Errorf("patch = %q", diffs.Files[0].Patch)
	}
	if _, err := gate.Reply(context.Background(), env.SessionID, editAsk.Request.ID, permission.DecisionOnce, "", "test"); err != nil {
		t.Fatalf("reply edit: %v", err)
	}
	if outcome := <-editResult; outcome.failure != nil {
		t.Fatalf("edit failed: %+v", outcome.failure)
	}
	if got := readFile(t, path); got != "SECRET=2\n" {
		t.Errorf("file = %q", got)
	}
}

// awaitAsk waits for one permission ask.
func awaitAsk(t *testing.T, asked <-chan *protocol.PermissionAskedData) *protocol.PermissionAskedData {
	t.Helper()
	select {
	case request := <-asked:
		return request
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for a permission ask")
		return nil
	}
}
