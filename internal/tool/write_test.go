package tool_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/tool"
)

func TestWriteCreatesFileAndParentDirectories(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	result := mustSucceed(t, runtime, env, "write", `{"path":"src/deep/new.go","content":"package main\n"}`)

	if got := resultText(t, result); got != "Created file successfully: src/deep/new.go" {
		t.Errorf("content = %q", got)
	}
	if got := readFile(t, filepath.Join(root, "src/deep/new.go")); got != "package main\n" {
		t.Errorf("file = %q", got)
	}

	var metadata struct {
		Path    string `json:"path"`
		Existed bool   `json:"existed"`
		Changed bool   `json:"changed"`
		Bytes   int    `json:"bytes"`
		Lines   int    `json:"lines"`
	}
	if err := json.Unmarshal(result.Metadata, &metadata); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if metadata.Path != "src/deep/new.go" || metadata.Existed || !metadata.Changed ||
		metadata.Bytes != 13 || metadata.Lines != 1 {
		t.Errorf("metadata = %+v", metadata)
	}
	diffs := decodeDiffs(t, result.Metadata)
	if len(diffs.Files) != 1 || diffs.Files[0].Status != "added" || diffs.Files[0].Additions != 1 {
		t.Fatalf("files = %+v", diffs.Files)
	}
	if !strings.Contains(diffs.Files[0].Patch, "+package main") {
		t.Errorf("patch = %q", diffs.Files[0].Patch)
	}
}

func TestWriteRequiresReadBeforeOverwrite(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	path := writeFile(t, root, "a.txt", "old\n")

	_, failure := executeTool(t, runtime, env, "write", `{"path":"a.txt","content":"new\n"}`)
	if failure == nil || failure.Type != "read_before_write" {
		t.Fatalf("failure = %+v, want read_before_write", failure)
	}
	if failure.Message != "Read a.txt before editing it." {
		t.Errorf("message = %q", failure.Message)
	}
	if got := readFile(t, path); got != "old\n" {
		t.Errorf("file changed after a refused write: %q", got)
	}

	mustSucceed(t, runtime, env, "read", `{"path":"a.txt"}`)
	result := mustSucceed(t, runtime, env, "write", `{"path":"a.txt","content":"new\n"}`)
	if got := resultText(t, result); got != "Wrote file successfully: a.txt" {
		t.Errorf("content = %q", got)
	}
	if got := readFile(t, path); got != "new\n" {
		t.Errorf("file = %q", got)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if os.PathSeparator == '/' && info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want the existing 0600 mode preserved", info.Mode())
	}

	// A write records the new identity, so the next write needs no read.
	mustSucceed(t, runtime, env, "write", `{"path":"a.txt","content":"newer\n"}`)
	if got := readFile(t, path); got != "newer\n" {
		t.Errorf("file = %q", got)
	}
}

func TestWriteFailsWhenTheFileChangedSinceItWasRead(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	path := writeFile(t, root, "a.txt", "read me\n")
	mustSucceed(t, runtime, env, "read", `{"path":"a.txt"}`)

	// An external writer changes identity and bytes.
	if err := os.WriteFile(path, []byte("external change\n"), 0o600); err != nil {
		t.Fatalf("external write: %v", err)
	}

	_, failure := executeTool(t, runtime, env, "write", `{"path":"a.txt","content":"clobber\n"}`)
	if failure == nil || failure.Type != "file_changed" {
		t.Fatalf("failure = %+v, want file_changed", failure)
	}
	if got := readFile(t, path); got != "external change\n" {
		t.Errorf("external content was clobbered: %q", got)
	}
}

func TestWriteAdaptsCRLFAndPreservesOneBOM(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	path := writeFile(t, root, "crlf.txt", "\ufeffone\r\ntwo\r\n")
	mustSucceed(t, runtime, env, "read", `{"path":"crlf.txt"}`)
	mustSucceed(t, runtime, env, "write", `{"path":"crlf.txt","content":"uno\ndos\n"}`)
	if got := readFile(t, path); got != "\ufeffuno\r\ndos\r\n" {
		t.Errorf("file = %q", got)
	}

	// Content that already has CRLF is written as given, still with one BOM.
	mustSucceed(t, runtime, env, "write", `{"path":"crlf.txt","content":"\ufefftres\r\ncuatro\r\n"}`)
	if got := readFile(t, path); got != "\ufefftres\r\ncuatro\r\n" {
		t.Errorf("file = %q", got)
	}
}

func TestWriteUnchangedContentReportsChangedFalse(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	path := writeFile(t, root, "same.txt", "same\n")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	mustSucceed(t, runtime, env, "read", `{"path":"same.txt"}`)
	result := mustSucceed(t, runtime, env, "write", `{"path":"same.txt","content":"same\n"}`)

	var metadata struct {
		Changed bool `json:"changed"`
	}
	if err := json.Unmarshal(result.Metadata, &metadata); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if metadata.Changed {
		t.Error("changed = true for identical content")
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if !os.SameFile(before, after) {
		t.Error("an identical write replaced the inode")
	}
}

func TestWriteRefusesDirectoriesBinariesAndReadOnlyRoots(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})

	if err := os.Mkdir(filepath.Join(root, "dir"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if _, failure := executeTool(t, runtime, env, "write", `{"path":"dir","content":"x"}`); failure == nil || failure.Type != "path_is_directory" {
		t.Errorf("directory failure = %+v, want path_is_directory", failure)
	}

	binaryPath := filepath.Join(root, "blob.bin")
	if err := os.WriteFile(binaryPath, []byte("a\x00b"), 0o600); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	info, err := os.Stat(binaryPath)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	canonical := canonicalPath(t, binaryPath)
	env.Tracker.Record(env.SessionID, canonical, info)
	if _, failure := executeTool(t, runtime, env, "write", `{"path":"blob.bin","content":"text"}`); failure == nil || failure.Type != "binary_file" {
		t.Errorf("binary failure = %+v, want binary_file", failure)
	}

	// A NUL after the head read is still binary content.
	lateNUL := filepath.Join(root, "late-nul.bin")
	if err := os.WriteFile(lateNUL, append([]byte("a"), append(make([]byte, 9000), 0, 'b')...), 0o600); err != nil {
		t.Fatalf("write late NUL: %v", err)
	}
	lateInfo, err := os.Stat(lateNUL)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	env.Tracker.Record(env.SessionID, canonicalPath(t, lateNUL), lateInfo)
	if _, failure := executeTool(t, runtime, env, "write", `{"path":"late-nul.bin","content":"text"}`); failure == nil || failure.Type != "binary_file" {
		t.Errorf("late NUL failure = %+v, want binary_file", failure)
	}

	readOnly := filepath.Join(root, "tool-output")
	if err := os.Mkdir(readOnly, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	jail, err := pathjail.New(pathjail.Options{
		SessionDir: root, WorkspaceRoot: root, ReadOnlyRoots: []string{readOnly},
	})
	if err != nil {
		t.Fatalf("pathjail.New: %v", err)
	}
	roEnv := &tool.Env{SessionID: "ses_1", WorkspaceID: "ws_1", Jail: jail, Tracker: tool.NewTracker()}
	if _, failure := executeTool(t, runtime, roEnv, "write", `{"path":"tool-output/out.txt","content":"x"}`); failure == nil || failure.Type != "read_only_root" {
		t.Errorf("read-only failure = %+v, want read_only_root", failure)
	}
}

func TestWriteApprovalShowsCanonicalPathAndDiff(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	gate := &fakeGate{}
	runtime := tool.NewRuntime(tool.Options{Gate: gate})
	path := writeFile(t, root, ".env", "SECRET=1\n")
	mustSucceed(t, runtime, env, "read", `{"path":".env"}`)
	mustSucceed(t, runtime, env, "write", `{"path":".env","content":"SECRET=2\n"}`)

	if len(gate.requests) != 2 {
		t.Fatalf("requests = %d, want read then write", len(gate.requests))
	}
	request := gate.requests[1]
	if len(request.Checks) != 1 {
		t.Fatalf("checks = %+v", request.Checks)
	}
	canonical := canonicalPath(t, path)
	if request.Checks[0].Action != permission.ActionEdit || request.Checks[0].Resource != canonical {
		t.Errorf("check = %+v, want edit on %s", request.Checks[0], canonical)
	}
	diffs := decodeDiffs(t, request.Metadata)
	if len(diffs.Files) != 1 {
		t.Fatalf("approval files = %+v", diffs.Files)
	}
	if diffs.Files[0].File != canonical {
		t.Errorf("diff file = %q, want canonical %q", diffs.Files[0].File, canonical)
	}
	if !strings.Contains(diffs.Files[0].Patch, "-SECRET=1") || !strings.Contains(diffs.Files[0].Patch, "+SECRET=2") {
		t.Errorf("patch = %q", diffs.Files[0].Patch)
	}
}

func TestWriteExternalPathAsksForExternalDirectoryThenEdit(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	sessionDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	jail, err := pathjail.New(pathjail.Options{SessionDir: sessionDir, WorkspaceRoot: sessionDir})
	if err != nil {
		t.Fatalf("pathjail.New: %v", err)
	}
	gate := &fakeGate{}
	runtime := tool.NewRuntime(tool.Options{Gate: gate})
	env := &tool.Env{SessionID: "ses_1", WorkspaceID: "ws_1", Jail: jail, Tracker: tool.NewTracker()}

	outside := filepath.Join(t.TempDir(), "notes.txt")
	mustSucceed(t, runtime, env, "write", `{"path":`+quote(outside)+`,"content":"hello\n"}`)
	if got := readFile(t, outside); got != "hello\n" {
		t.Errorf("outside file = %q", got)
	}
	if len(gate.requests) != 1 || len(gate.requests[0].Checks) != 2 {
		t.Fatalf("checks = %+v", gate.requests)
	}
	if gate.requests[0].Checks[0].Action != permission.ActionExternalDirectory {
		t.Errorf("first check = %+v, want external_directory", gate.requests[0].Checks[0])
	}
	if gate.requests[0].Checks[1].Action != permission.ActionEdit {
		t.Errorf("second check = %+v, want edit", gate.requests[0].Checks[1])
	}
}

// TestWriteFailureLeavesNoStrayFile proves a failed write leaves the session
// directory with only the conflicting entry and no temporary file.
func TestWriteFailureLeavesNoStrayFile(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	// The approval hook creates a directory at the target path, so the write
	// runs against a directory instead of a file.
	gate := &hookGate{hook: func(permission.Request) {
		if err := os.Mkdir(filepath.Join(root, "late"), 0o755); err != nil {
			t.Errorf("mkdir: %v", err)
		}
	}}
	runtime := tool.NewRuntime(tool.Options{Gate: gate})
	_, failure := executeTool(t, runtime, env, "write", `{"path":"late","content":"data"}`)
	if failure == nil || failure.Type != "path_is_directory" {
		t.Fatalf("failure = %+v, want path_is_directory", failure)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "late" || !entries[0].IsDir() {
		t.Errorf("session directory = %+v, want only the late directory", entries)
	}
}

// TestWritePreservesInodeAndHardlink proves write mutates the target in place
// rather than replacing it with a renamed temporary file.
func TestWritePreservesInodeAndHardlink(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	path := writeFile(t, root, "a.txt", "old\n")
	link := filepath.Join(root, "a-hardlink.txt")
	if err := os.Link(path, link); err != nil {
		t.Fatalf("link: %v", err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat before: %v", err)
	}
	mustSucceed(t, runtime, env, "read", `{"path":"a.txt"}`)
	mustSucceed(t, runtime, env, "write", `{"path":"a.txt","content":"new content\n"}`)

	after, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat after: %v", err)
	}
	if !os.SameFile(before, after) {
		t.Error("write replaced the inode instead of writing in place")
	}
	if got := readFile(t, link); got != "new content\n" {
		t.Errorf("hardlink content = %q, want the new content", got)
	}
}

// TestDirectFilesystemReadDoesNotSatisfyReadBeforeWrite proves only read (not
// an out-of-band shell-style read) populates the tracker.
func TestDirectFilesystemReadDoesNotSatisfyReadBeforeWrite(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	writeFile(t, root, "a.txt", "seen through a shell\n")
	if got := readFile(t, filepath.Join(root, "a.txt")); got == "" {
		t.Fatal("fixture is empty")
	}
	if _, failure := executeTool(t, runtime, env, "write", `{"path":"a.txt","content":"x"}`); failure == nil || failure.Type != "read_before_write" {
		t.Fatalf("failure = %+v, want read_before_write", failure)
	}
}

func TestWriteRevalidatesIdentityAfterTheApprovalWait(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	path := writeFile(t, root, "a.txt", "before\n")
	mustSucceed(t, tool.NewRuntime(tool.Options{Gate: &fakeGate{}}), env, "read", `{"path":"a.txt"}`)

	gate := &hookGate{hook: func(permission.Request) {
		if err := os.WriteFile(path, []byte("external while waiting\n"), 0o600); err != nil {
			t.Errorf("rewrite: %v", err)
		}
	}}
	runtime := tool.NewRuntime(tool.Options{Gate: gate})
	_, failure := executeTool(t, runtime, env, "write", `{"path":"a.txt","content":"approved\n"}`)
	if failure == nil || failure.Type != "file_changed" {
		t.Fatalf("failure = %+v, want file_changed", failure)
	}
	if got := readFile(t, path); got != "external while waiting\n" {
		t.Errorf("file = %q", got)
	}
}

// TestReadTrackerIsPerSession proves a fork-like new session starts without
// the parent's reads.
func TestReadTrackerIsPerSession(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	writeFile(t, root, "a.txt", "one\n")
	mustSucceed(t, runtime, env, "read", `{"path":"a.txt"}`)

	forkEnv := *env
	forkEnv.SessionID = "ses_fork"
	if _, failure := executeTool(t, runtime, &forkEnv, "write", `{"path":"a.txt","content":"two\n"}`); failure == nil || failure.Type != "read_before_write" {
		t.Fatalf("fork failure = %+v, want read_before_write", failure)
	}
}

func TestWriteInvalidInputRequiresContent(t *testing.T) {
	t.Parallel()

	env, _ := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	for _, input := range []string{
		`{"path":"a.txt"}`,
		`{"path":"a.txt","content":null}`,
		`{"content":"x"}`,
		`{"path":"a.txt","content":"x","unknown":true}`,
	} {
		if _, failure := executeTool(t, runtime, env, "write", input); failure == nil || failure.Type != "invalid_tool_input" {
			t.Errorf("%s failure = %+v, want invalid_tool_input", input, failure)
		}
	}
}

func quote(value string) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}
