package tool_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/media"
	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/tool"
)

// fakeGate records the permission checks a call produced.
type fakeGate struct {
	requests []permission.Request
	err      error
}

func (f *fakeGate) Authorize(_ context.Context, req permission.Request) error {
	f.requests = append(f.requests, req)
	return f.err
}

// newEnv builds a session environment rooted at a fresh temporary directory.
func newEnv(t *testing.T) (*tool.Env, string) {
	t.Helper()
	root := t.TempDir()
	jail, err := pathjail.New(pathjail.Options{SessionDir: root, WorkspaceRoot: root})
	if err != nil {
		t.Fatalf("pathjail.New: %v", err)
	}
	return &tool.Env{SessionID: "ses_1", WorkspaceID: "ws_1", Jail: jail, Tracker: tool.NewTracker()}, root
}

// run executes the read tool with a permissive gate.
func run(t *testing.T, env *tool.Env, input string) (*tool.Result, *tool.Failure) {
	t.Helper()
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	result, failure := runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_1", Name: "read", Input: json.RawMessage(input),
	})
	if failure != nil {
		return nil, failure
	}
	return result, nil
}

func resultText(t *testing.T, result *tool.Result) string {
	t.Helper()
	if len(result.Content) == 0 {
		t.Fatal("result has no content")
	}
	return result.Content[0].Text
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	return path
}

func TestReadTextIsLineNumbered(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	writeFile(t, root, "src/main.go", "package main\n\nfunc main() {}\n")
	result, failure := run(t, env, `{"path":"src/main.go"}`)
	if failure != nil {
		t.Fatalf("read failed: %+v", failure)
	}
	want := "Read file src/main.go, lines 1-3\n1: package main\n2: \n3: func main() {}\n"
	if got := resultText(t, result); got != want {
		t.Errorf("content:\n%q\nwant:\n%q", got, want)
	}

	var metadata struct {
		Path      string `json:"path"`
		Kind      string `json:"kind"`
		Offset    int    `json:"offset"`
		Lines     int    `json:"lines"`
		Bytes     int64  `json:"bytes"`
		Truncated bool   `json:"truncated"`
	}
	if err := json.Unmarshal(result.Metadata, &metadata); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if metadata.Kind != "text" || metadata.Lines != 3 || metadata.Bytes != 29 || metadata.Truncated {
		t.Errorf("metadata = %+v", metadata)
	}
}

func TestReadPagesByOffsetAndLimit(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	writeFile(t, root, "a.txt", "one\ntwo\nthree\nfour\n")

	result, failure := run(t, env, `{"path":"a.txt","offset":2,"limit":2}`)
	if failure != nil {
		t.Fatalf("read failed: %+v", failure)
	}
	got := resultText(t, result)
	if !strings.HasPrefix(got, "Read file a.txt, lines 2-3\n2: two\n3: three\n") {
		t.Errorf("content = %q", got)
	}
	if !strings.Contains(got, "Continue reading with offset: 4") {
		t.Errorf("missing next-offset marker: %q", got)
	}
	var metadata struct {
		Truncated  bool `json:"truncated"`
		NextOffset int  `json:"nextOffset"`
	}
	if err := json.Unmarshal(result.Metadata, &metadata); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if !metadata.Truncated || metadata.NextOffset != 4 {
		t.Errorf("metadata = %+v", metadata)
	}
}

func TestReadOffsetPastEOF(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	writeFile(t, root, "a.txt", "one\ntwo\n")

	_, failure := run(t, env, `{"path":"a.txt","offset":5}`)
	if failure == nil || failure.Type != "offset_out_of_range" {
		t.Fatalf("failure = %+v, want offset_out_of_range", failure)
	}
	if !strings.Contains(failure.Message, "Offset 5 is out of range for this file (2 lines)") {
		t.Errorf("message = %q", failure.Message)
	}
}

func TestReadEmptyFile(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	writeFile(t, root, "empty.txt", "")

	result, failure := run(t, env, `{"path":"empty.txt"}`)
	if failure != nil {
		t.Fatalf("read failed: %+v", failure)
	}
	if got := resultText(t, result); got != "Read file empty.txt, 0 lines" {
		t.Errorf("content = %q", got)
	}

	if _, failure := run(t, env, `{"path":"empty.txt","offset":2}`); failure == nil || failure.Type != "offset_out_of_range" {
		t.Fatalf("offset 2 on empty = %+v, want offset_out_of_range", failure)
	}
}

func TestReadNormalizesLineEndingsAndBOM(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	writeFile(t, root, "crlf.txt", "\ufeffone\r\ntwo\r\n")

	result, failure := run(t, env, `{"path":"crlf.txt"}`)
	if failure != nil {
		t.Fatalf("read failed: %+v", failure)
	}
	want := "Read file crlf.txt, lines 1-2\n1: one\n2: two\n"
	if got := resultText(t, result); got != want {
		t.Errorf("content = %q, want %q", got, want)
	}
}

func TestReadClampsLongLines(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	writeFile(t, root, "long.txt", strings.Repeat("a", 2500)+"\n")

	result, failure := run(t, env, `{"path":"long.txt"}`)
	if failure != nil {
		t.Fatalf("read failed: %+v", failure)
	}
	lines := strings.Split(strings.TrimSpace(resultText(t, result)), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %d", len(lines))
	}
	body := strings.TrimPrefix(lines[1], "1: ")
	if !strings.HasSuffix(body, "... (line truncated to 2000 chars)") {
		t.Errorf("clamp marker missing: %q", body[len(body)-50:])
	}
	if runes := []rune(body); len(runes) != 2000+len("... (line truncated to 2000 chars)") {
		t.Errorf("clamped line is %d runes", len(runes))
	}
}

func TestReadPagesByLineCount(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	var content strings.Builder
	for i := 1; i <= 2500; i++ {
		fmt.Fprintf(&content, "line %d\n", i)
	}
	writeFile(t, root, "big.txt", content.String())

	result, failure := run(t, env, `{"path":"big.txt"}`)
	if failure != nil {
		t.Fatalf("read failed: %+v", failure)
	}
	text := resultText(t, result)
	if !strings.HasPrefix(text, "Read file big.txt, lines 1-2000\n") {
		t.Errorf("header = %q", strings.SplitN(text, "\n", 2)[0])
	}
	if !strings.Contains(text, "Continue reading with offset: 2001") {
		t.Errorf("missing continuation marker")
	}
	var metadata struct {
		Lines      int `json:"lines"`
		NextOffset int `json:"nextOffset"`
	}
	if err := json.Unmarshal(result.Metadata, &metadata); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if metadata.Lines != 2000 || metadata.NextOffset != 2001 {
		t.Errorf("metadata = %+v", metadata)
	}
}

func TestReadDirectoryListing(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	writeFile(t, root, "README.md", "x")
	writeFile(t, root, "cmd/main.go", "x")
	writeFile(t, root, "internal/a.go", "x")
	writeFile(t, root, ".env", "x")
	if err := os.Symlink("README.md", filepath.Join(root, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	result, failure := run(t, env, `{"path":"."}`)
	if failure != nil {
		t.Fatalf("read failed: %+v", failure)
	}
	want := "Read directory ., entries 1-5\ncmd/\ninternal/\n.env\nREADME.md\nlink@\n"
	if got := resultText(t, result); got != want {
		t.Errorf("content = %q, want %q", got, want)
	}
}

func TestReadDirectoryPages(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	for i := 0; i < 5; i++ {
		writeFile(t, root, fmt.Sprintf("f%d.txt", i), "x")
	}
	result, failure := run(t, env, `{"path":".","offset":2,"limit":2}`)
	if failure != nil {
		t.Fatalf("read failed: %+v", failure)
	}
	want := "Read directory ., entries 2-3\nf1.txt\nf2.txt\n[Output truncated. Continue reading with offset: 4]"
	if got := resultText(t, result); got != want {
		t.Errorf("content = %q, want %q", got, want)
	}
}

func TestReadRefusesBinaryAndUnsupportedEncoding(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	cases := []struct {
		name    string
		content []byte
		want    string
	}{
		{"nulls.bin", []byte("hello\x00world"), "binary_file"},
		{"latin1.txt", []byte{'c', 'a', 'f', 0xe9, '\n'}, "binary_file"},
		{"utf16.txt", []byte{0xff, 0xfe, 'h', 0, 'i', 0}, "unsupported_encoding"},
		{"blob.dat", append([]byte{0x00, 0x01, 0x02, 0x03}, make([]byte, 16)...), "binary_file"},
	}
	for _, tc := range cases {
		if err := os.WriteFile(filepath.Join(root, tc.name), tc.content, 0o600); err != nil {
			t.Fatalf("write: %v", err)
		}
		_, failure := run(t, env, fmt.Sprintf(`{"path":%q}`, tc.name))
		if failure == nil || failure.Type != tc.want {
			t.Errorf("%s failure = %+v, want %s", tc.name, failure, tc.want)
		}
	}
}

func TestReadMissingFileSuggestsSiblings(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	writeFile(t, root, "main.go", "x")
	writeFile(t, root, "main_test.go", "x")
	writeFile(t, root, "other.txt", "x")

	_, failure := run(t, env, `{"path":"main"}`)
	if failure == nil || failure.Type != "file_not_found" {
		t.Fatalf("failure = %+v, want file_not_found", failure)
	}
	if !strings.HasPrefix(failure.Message, "File not found: main") {
		t.Errorf("message = %q", failure.Message)
	}
	if !strings.Contains(failure.Message, "main.go") {
		t.Errorf("suggestions missing main.go: %q", failure.Message)
	}
	if strings.Contains(failure.Message, "other.txt") {
		t.Errorf("unrelated sibling suggested: %q", failure.Message)
	}
}

func TestReadInvalidInput(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	writeFile(t, root, "a.txt", "x")
	cases := []string{
		``,
		`[]`,
		`{}`,
		`{"path":""}`,
		`{"path":"a.txt","offset":0}`,
		`{"path":"a.txt","limit":0}`,
		`{"path":"a.txt","unknown":true}`,
		`{"path":123}`,
		`{"path":"a.txt"} trailing`,
	}
	for _, input := range cases {
		_, failure := run(t, env, input)
		if failure == nil || failure.Type != "invalid_tool_input" {
			t.Errorf("%s failure = %+v, want invalid_tool_input", input, failure)
		}
	}
}

func TestReadUnknownTool(t *testing.T) {
	t.Parallel()

	env, _ := newEnv(t)
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	_, failure := runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_1", Name: "does_not_exist", Input: json.RawMessage(`{}`),
	})
	if failure == nil || failure.Type != "unknown_tool" {
		t.Fatalf("failure = %+v, want unknown_tool", failure)
	}
}

func TestReadExternalFileAsksForExternalDirectoryThenRead(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	sessionDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "notes.txt")
	if err := os.WriteFile(outsideFile, []byte("outside\n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	jail, err := pathjail.New(pathjail.Options{SessionDir: sessionDir, WorkspaceRoot: sessionDir})
	if err != nil {
		t.Fatalf("pathjail.New: %v", err)
	}
	gate := &fakeGate{}
	runtime := tool.NewRuntime(tool.Options{Gate: gate})
	env := &tool.Env{SessionID: "ses_1", WorkspaceID: "ws_1", Jail: jail, Tracker: tool.NewTracker()}

	result, failure := runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_1", Name: "read", Input: json.RawMessage(fmt.Sprintf(`{"path":%q}`, outsideFile)),
	})
	if failure != nil {
		t.Fatalf("read failed: %+v", failure)
	}
	if got := resultText(t, result); !strings.Contains(got, "1: outside") {
		t.Errorf("content = %q", got)
	}
	if len(gate.requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(gate.requests))
	}
	checks := gate.requests[0].Checks
	if len(checks) != 2 {
		t.Fatalf("checks = %+v, want external_directory then read", checks)
	}
	if checks[0].Action != permission.ActionExternalDirectory {
		t.Errorf("first check = %q", checks[0].Action)
	}
	if checks[0].ReasonHint != permission.ReasonExternalDirectory {
		t.Errorf("external reason = %q", checks[0].ReasonHint)
	}
	canonicalOutside, err := filepath.EvalSymlinks(outsideFile)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	if checks[1].Action != permission.ActionRead || checks[1].Resource != canonicalOutside {
		t.Errorf("read check = %+v", checks[1])
	}
}

func TestReadIsDeniedWhenTheGateDenies(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	writeFile(t, root, ".env", "SECRET=1\n")
	gate := &fakeGate{err: &permission.RejectedError{Message: "no secrets"}}
	runtime := tool.NewRuntime(tool.Options{Gate: gate})
	_, failure := runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_1", Name: "read", Input: json.RawMessage(`{"path":".env"}`),
	})
	if failure == nil || failure.Type != "permission_rejected" {
		t.Fatalf("failure = %+v, want permission_rejected", failure)
	}
	if failure.Message != "no secrets" {
		t.Errorf("message = %q", failure.Message)
	}
}

func TestReadRecordsTheFileIdentity(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	path := writeFile(t, root, "a.txt", "one\n")
	if _, failure := run(t, env, `{"path":"a.txt"}`); failure != nil {
		t.Fatalf("read failed: %+v", failure)
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	if _, ok := env.Tracker.Lookup("ses_1", canonical); !ok {
		t.Errorf("tracker has no entry for %s", canonical)
	}
}

func TestReadMacOSAlternateName(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("alternate-name retry is macOS-specific")
	}
	t.Parallel()

	env, root := newEnv(t)
	writeFile(t, root, "café.txt", "hello\n")
	// A decomposed form is what a NFC-normalizing client may send.
	result, failure := run(t, env, `{"path":"cafe\u0301.txt"}`)
	if failure != nil {
		t.Fatalf("read failed: %+v", failure)
	}
	if !strings.Contains(resultText(t, result), "1: hello") {
		t.Errorf("content = %q", resultText(t, result))
	}
}

func TestReadFailureMetadataCarriesThePath(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	if err := os.WriteFile(filepath.Join(root, "nul.bin"), []byte("a\x00b"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	_, failure := run(t, env, `{"path":"nul.bin"}`)
	if failure == nil {
		t.Fatal("expected a failure")
	}
	var metadata map[string]string
	if err := json.Unmarshal(failure.Metadata, &metadata); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if metadata["path"] != "nul.bin" {
		t.Errorf("metadata = %+v", metadata)
	}
}

func TestReadAbortsWhenTheContextIsDone(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	writeFile(t, root, "a.txt", "one\n")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	_, failure := runtime.Execute(ctx, env, tool.Call{
		ID: "call_1", Name: "read", Input: json.RawMessage(`{"path":"a.txt"}`),
	})
	if failure == nil || failure.Type != "aborted" {
		t.Fatalf("failure = %+v, want aborted", failure)
	}
}

func TestDefinitionsAreSortedAndDescribeEveryTool(t *testing.T) {
	t.Parallel()

	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	definitions := runtime.Definitions()
	if len(definitions) != 16 {
		t.Fatalf("definitions = %+v", definitions)
	}
	names := make([]string, len(definitions))
	for i, definition := range definitions {
		names[i] = definition.Name
	}
	want := []string{
		"CronCreate", "CronDelete", "CronList", "CronPauseSelf", "CronUpdate",
		"edit", "glob", "grep", "patch", "question", "read", "shell", "skill", "subagent", "todo", "write",
	}
	for i, name := range want {
		if names[i] != name {
			t.Errorf("names = %v, want %v", names, want)
			break
		}
	}
	description := func(name string) string {
		for _, definition := range definitions {
			if definition.Name == name {
				return definition.Description
			}
		}
		return ""
	}
	if !strings.Contains(description("read"), "line-number") {
		t.Errorf("read description = %q", description("read"))
	}
	if !strings.Contains(description("write"), "read in this session") {
		t.Errorf("write description = %q", description("write"))
	}
}

// TestReadDoesNotFollowSymlinkEscape proves the jail refuses a path that
// resolves outside the workspace before any content is read.
func TestReadDoesNotFollowSymlinkEscape(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs developer mode on Windows")
	}
	root := t.TempDir()
	sessionDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(sessionDir, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	jail, err := pathjail.New(pathjail.Options{SessionDir: sessionDir, WorkspaceRoot: sessionDir})
	if err != nil {
		t.Fatalf("pathjail.New: %v", err)
	}
	gate := &fakeGate{err: errors.New("denied")}
	runtime := tool.NewRuntime(tool.Options{Gate: gate})
	env := &tool.Env{SessionID: "ses_1", WorkspaceID: "ws_1", Jail: jail, Tracker: tool.NewTracker()}
	_, failure := runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_1", Name: "read", Input: json.RawMessage(`{"path":"link/secret.txt"}`),
	})
	if failure == nil {
		t.Fatal("a symlink escape was read without a decision")
	}
	if len(gate.requests) != 1 || gate.requests[0].Checks[0].Action != permission.ActionExternalDirectory {
		t.Fatalf("checks = %+v, want an external-directory check", gate.requests)
	}
}

func TestReadEmptyDirectoryReportsOffsetOne(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	if err := os.Mkdir(filepath.Join(root, "empty"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	result, failure := run(t, env, `{"path":"empty"}`)
	if failure != nil {
		t.Fatalf("read failed: %+v", failure)
	}
	if got := resultText(t, result); got != "Read directory empty, 0 entries" {
		t.Errorf("content = %q", got)
	}
	var metadata struct {
		Offset int `json:"offset"`
	}
	if err := json.Unmarshal(result.Metadata, &metadata); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if metadata.Offset != 1 {
		t.Errorf("offset = %d, want 1", metadata.Offset)
	}
}

// fakeAttachmentStore records stored media and returns metadata without a
// blob store.
type fakeAttachmentStore struct {
	inputs  []tool.AttachmentInput
	content [][]byte
	err     error
}

func (f *fakeAttachmentStore) StoreAttachment(_ context.Context, in tool.AttachmentInput) (*tool.Attachment, error) {
	if f.err != nil {
		return nil, f.err
	}
	data, err := io.ReadAll(in.Reader)
	if err != nil {
		return nil, err
	}
	f.inputs = append(f.inputs, in)
	f.content = append(f.content, data)
	info := media.Sniff(data)
	return &tool.Attachment{
		ID:       "att_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
		Filename: in.Filename,
		MIME:     info.MIME,
		Kind:     string(info.Kind),
		Size:     int64(len(data)),
		SHA256:   strings.Repeat("ab", 32),
	}, nil
}

// pngBytes returns a real 2x2 PNG, which the image decoder can classify.
func pngBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	for i := range img.Pix {
		img.Pix[i] = 0x80
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode PNG: %v", err)
	}
	return buf.Bytes()
}

func TestReadImageStoresAnAttachment(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	store := &fakeAttachmentStore{}
	env.Attachments = store
	data := pngBytes(t)
	writeFile(t, root, "assets/logo.png", string(data))

	result, failure := run(t, env, `{"path":"assets/logo.png"}`)
	if failure != nil {
		t.Fatalf("read failed: %+v", failure)
	}
	if len(result.Content) != 2 {
		t.Fatalf("content parts = %d, want a notice and a file part", len(result.Content))
	}
	if got := result.Content[0].Text; got != "Image read successfully: assets/logo.png" {
		t.Errorf("notice = %q", got)
	}
	file := result.Content[1]
	if file.Type != "file" || file.AttachmentID == "" || file.MIME != "image/png" || file.Name != "logo.png" {
		t.Errorf("file part = %+v", file)
	}
	if len(store.inputs) != 1 {
		t.Fatalf("stored attachments = %d, want 1", len(store.inputs))
	}
	stored := store.inputs[0]
	if stored.SessionID != "ses_1" || stored.Filename != "logo.png" {
		t.Errorf("stored input = %+v", stored)
	}
	if stored.RefType != tool.AttachmentRefToolCall || stored.RefID != "call_1" {
		t.Errorf("attachment owner = %q/%q, want tool_call/call_1", stored.RefType, stored.RefID)
	}
	if !bytes.Equal(store.content[0], data) {
		t.Errorf("stored bytes differ from the file")
	}

	var metadata struct {
		Kind         string `json:"kind"`
		MIME         string `json:"mime"`
		SHA256       string `json:"sha256"`
		AttachmentID string `json:"attachmentID"`
	}
	if err := json.Unmarshal(result.Metadata, &metadata); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if metadata.Kind != "image" || metadata.MIME != "image/png" ||
		metadata.SHA256 == "" || metadata.AttachmentID != file.AttachmentID {
		t.Errorf("metadata = %+v", metadata)
	}
}

func TestReadPDFStoresAnAttachment(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	store := &fakeAttachmentStore{}
	env.Attachments = store
	writeFile(t, root, "docs/spec.pdf", "%PDF-1.7\nbody\n")

	result, failure := run(t, env, `{"path":"docs/spec.pdf"}`)
	if failure != nil {
		t.Fatalf("read failed: %+v", failure)
	}
	if got := resultText(t, result); got != "PDF read successfully: docs/spec.pdf" {
		t.Errorf("notice = %q", got)
	}
	if len(result.Content) != 2 || result.Content[1].Type != "file" || result.Content[1].MIME != "application/pdf" {
		t.Errorf("content = %+v", result.Content)
	}
	if len(store.inputs) != 1 || store.inputs[0].Filename != "spec.pdf" {
		t.Errorf("stored = %+v", store.inputs)
	}
}

func TestReadMediaOverTheLimitIsRefused(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	env.Attachments = &fakeAttachmentStore{}
	path := filepath.Join(root, "huge.png")
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := file.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := file.Truncate(media.MaxUploadBytes + 1); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	_ = file.Close()

	_, failure := run(t, env, `{"path":"huge.png"}`)
	if failure == nil || failure.Type != "media_too_large" {
		t.Fatalf("failure = %+v, want media_too_large", failure)
	}
}

func TestReadMediaWithoutAStoreFailsClosed(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	writeFile(t, root, "logo.png", string(pngBytes(t)))

	_, failure := run(t, env, `{"path":"logo.png"}`)
	if failure == nil || failure.Type != "internal_error" {
		t.Fatalf("failure = %+v, want internal_error", failure)
	}
}
