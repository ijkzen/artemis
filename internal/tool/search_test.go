package tool_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/tool"
)

// searchGate records permission requests behind a mutex so concurrent search
// and patch calls can share one gate under -race.
type searchGate struct {
	mu         sync.Mutex
	requests   []permission.Request
	denyAction string
	hook       func(permission.Request)
}

func (g *searchGate) Authorize(_ context.Context, req permission.Request) error {
	g.mu.Lock()
	g.requests = append(g.requests, req)
	g.mu.Unlock()
	if g.denyAction != "" {
		for _, check := range req.Checks {
			if check.Action == g.denyAction {
				return permission.ErrDeniedByRule
			}
		}
	}
	if g.hook != nil {
		g.hook(req)
	}
	return nil
}

func (g *searchGate) count() int {
	return g.countForTool("")
}

func (g *searchGate) countForTool(name string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if name == "" {
		return len(g.requests)
	}
	count := 0
	for _, req := range g.requests {
		if req.Tool == name {
			count++
		}
	}
	return count
}

// newSearchEnv installs a bundled-rg link into a temporary SearchBinDir so
// glob and grep exercise the real ripgrep through the tool runtime.
func newSearchEnv(t *testing.T) (*tool.Runtime, *tool.Env, string, *searchGate) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("bundled-rg symlink fixture runs on Unix test hosts")
	}
	hostRG, err := exec.LookPath("rg")
	if err != nil {
		t.Fatalf("ripgrep is required on PATH for search tests: %v", err)
	}
	env, _ := newEnv(t)
	root := env.Jail.SessionDir()
	binDir := t.TempDir()
	if err := os.Symlink(hostRG, filepath.Join(binDir, "rg")); err != nil {
		t.Fatalf("symlink rg: %v", err)
	}
	env.SearchBinDir = binDir
	gate := &searchGate{}
	runtimeTool := tool.NewRuntime(tool.Options{Gate: gate, SearchBinDir: binDir})
	return runtimeTool, env, root, gate
}

type globResultMeta struct {
	Count      int  `json:"count"`
	Total      int  `json:"total"`
	TotalExact bool `json:"totalExact"`
	Truncated  bool `json:"truncated"`
	Entries    []struct {
		Path string `json:"path"`
		Type string `json:"type"`
	} `json:"entries"`
}

func decodeGlobMeta(t *testing.T, result *tool.Result) globResultMeta {
	t.Helper()
	var meta globResultMeta
	if err := json.Unmarshal(result.Metadata, &meta); err != nil {
		t.Fatalf("decode glob metadata %s: %v", result.Metadata, err)
	}
	return meta
}

type grepResultMeta struct {
	Matches    int  `json:"matches"`
	Total      int  `json:"total"`
	TotalExact bool `json:"totalExact"`
	Truncated  bool `json:"truncated"`
	Items      []struct {
		Path string `json:"path"`
		Line int    `json:"line"`
		Text string `json:"text"`
	} `json:"items"`
}

func decodeGrepMeta(t *testing.T, result *tool.Result) grepResultMeta {
	t.Helper()
	var meta grepResultMeta
	if err := json.Unmarshal(result.Metadata, &meta); err != nil {
		t.Fatalf("decode grep metadata %s: %v", result.Metadata, err)
	}
	return meta
}

// TestGlobHiddenIgnoreLimitAndSorting protects deterministic glob ordering,
// hidden-file filtering, .gitignore rules, .git exclusion, and limit truncation.
func TestGlobHiddenIgnoreLimitAndSorting(t *testing.T) {
	t.Parallel()

	rt, env, root, _ := newSearchEnv(t)
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, ".gitignore", "ignored.log\n")
	writeFile(t, root, "b.go", "package b\n")
	writeFile(t, root, "a.go", "package a\n")
	writeFile(t, root, ".hidden.go", "package h\n")
	writeFile(t, root, "ignored.log", "log\n")
	writeFile(t, root, "sub/c.go", "package c\n")
	writeFile(t, root, ".git/tracked.go", "package git\n")

	res := mustSucceed(t, rt, env, "glob", `{"pattern":"**/*.go"}`)
	meta := decodeGlobMeta(t, res)
	if meta.Truncated || meta.Count != 3 || !meta.TotalExact {
		t.Fatalf("glob metadata = %+v, want 3 untruncated results", meta)
	}
	wantPaths := []string{"a.go", "b.go", "sub/c.go"}
	for i, path := range wantPaths {
		if meta.Entries[i].Path != path || meta.Entries[i].Type != "file" {
			t.Fatalf("entries = %+v, want %v at %d", meta.Entries, path, i)
		}
		abs := filepath.Join(root, filepath.FromSlash(path))
		if !strings.Contains(resultText(t, res), abs) {
			t.Errorf("model text %q lacks absolute path %q", resultText(t, res), abs)
		}
	}

	hidden := decodeGlobMeta(t, mustSucceed(t, rt, env, "glob", `{"pattern":"**/*.go","hidden":true}`))
	if hidden.Count != 4 || hidden.Entries[0].Path != ".hidden.go" {
		t.Fatalf("hidden glob = %+v, want .hidden.go included and .git excluded", hidden.Entries)
	}
	for _, entry := range hidden.Entries {
		if strings.HasPrefix(entry.Path, ".git/") {
			t.Errorf("glob returned .git entry: %+v", entry)
		}
	}

	limited := decodeGlobMeta(t, mustSucceed(t, rt, env, "glob", `{"pattern":"**/*.go","limit":1}`))
	if !limited.Truncated || limited.Count != 1 || limited.Entries[0].Path != "a.go" {
		t.Fatalf("limited glob = %+v, want a.go and truncated", limited)
	}
	limitedResult := mustSucceed(t, rt, env, "glob", `{"pattern":"**/*.go","limit":1}`)
	if !strings.Contains(resultText(t, limitedResult), "(Results are truncated: showing first 1 results.") {
		t.Errorf("limited text = %q, want truncation notice", resultText(t, limitedResult))
	}

	again := mustSucceed(t, rt, env, "glob", `{"pattern":"**/*.go"}`)
	if resultText(t, res) != resultText(t, again) {
		t.Error("glob output changed across identical calls")
	}
}

// TestGlobPathErrorsAndPermissions protects missing/non-directory path
// messages and external_directory + read + glob permission ordering.
func TestGlobPathErrorsAndPermissions(t *testing.T) {
	t.Parallel()

	rt, env, root, gate := newSearchEnv(t)
	writeFile(t, root, "a.go", "package a\n")

	_, failure := executeTool(t, rt, env, "glob", `{"pattern":"*","path":"no-such-dir"}`)
	if failure == nil || failure.Type != "file_not_found" ||
		!strings.Contains(failure.Message, "Search path does not exist: no-such-dir") {
		t.Fatalf("missing dir failure = %+v", failure)
	}
	_, failure = executeTool(t, rt, env, "glob", `{"pattern":"*","path":"a.go"}`)
	if failure == nil || failure.Type != "not_a_directory" ||
		!strings.Contains(failure.Message, "Search path is not a directory: a.go") {
		t.Fatalf("file-as-dir failure = %+v", failure)
	}

	extDir := t.TempDir()
	writeFile(t, extDir, "outside.txt", "outside\n")
	payload, _ := json.Marshal(map[string]any{"pattern": "*.txt", "path": extDir})
	res, failure := executeTool(t, rt, env, "glob", string(payload))
	if failure != nil {
		t.Fatalf("external glob failed: %+v", failure)
	}
	if !strings.Contains(resultText(t, res), filepath.Join(canonicalPath(t, extDir), "outside.txt")) {
		t.Errorf("external glob text = %q", resultText(t, res))
	}

	gate.mu.Lock()
	last := gate.requests[len(gate.requests)-1]
	gate.mu.Unlock()
	if len(last.Checks) != 3 || last.Checks[0].Action != permission.ActionExternalDirectory ||
		last.Checks[1].Action != permission.ActionRead || last.Checks[2].Action != permission.ActionGlob ||
		last.Checks[2].Resource != "*.txt" {
		t.Fatalf("external glob checks = %+v, want external_directory -> read -> glob", last.Checks)
	}

	for _, deny := range []string{permission.ActionRead, permission.ActionExternalDirectory, permission.ActionGlob} {
		gate.denyAction = deny
		_, failure := executeTool(t, rt, env, "glob", string(payload))
		if failure == nil || failure.Type != "permission_denied" {
			t.Fatalf("deny %s failure = %+v, want permission_denied", deny, failure)
		}
	}
	gate.denyAction = ""

	noBinEnv := *env
	noBinEnv.SearchBinDir = t.TempDir()
	_, failure = executeTool(t, rt, &noBinEnv, "glob", `{"pattern":"*"}`)
	if failure == nil || failure.Type != "search_unavailable" {
		t.Fatalf("missing bundled rg failure = %+v, want search_unavailable", failure)
	}
}

// TestGrepModesIncludeCaseHiddenAndLimit protects regex/literal/case/include
// options, single-file search, hidden search without .git, and total reporting.
func TestGrepModesIncludeCaseHiddenAndLimit(t *testing.T) {
	t.Parallel()

	rt, env, root, _ := newSearchEnv(t)
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "src/a.go", "Alpha start\nbeta\na.b here\naxb here\nalpha tail\n")
	writeFile(t, root, "src/b.txt", "Alpha in txt\n")
	writeFile(t, root, ".hidden.go", "Alpha hidden\n")
	writeFile(t, root, ".git/secret.go", "Alpha git\n")
	writeFile(t, root, "crlf.txt", "Alpha crlf\r\nsecond\r\n")

	sensitive := mustSucceed(t, rt, env, "grep", `{"pattern":"Alpha","include":"*.go"}`)
	sm := decodeGrepMeta(t, sensitive)
	// Case-sensitive "Alpha" matches a.go line 1 and .hidden.go (grep includes
	// hidden by default); lowercase "alpha tail" does not, and .git is skipped.
	if sm.Matches != 2 || sm.Total != 2 || sm.Truncated {
		t.Fatalf("case-sensitive Alpha *.go = %+v, want 2 matches", sm)
	}
	for _, item := range sm.Items {
		if strings.HasPrefix(item.Path, ".git/") {
			t.Errorf("grep searched .git: %+v", item)
		}
	}

	insensitive := decodeGrepMeta(t, mustSucceed(t, rt, env, "grep", `{"pattern":"alpha","caseSensitive":false,"include":"*.go"}`))
	if insensitive.Total != 3 {
		t.Errorf("case-insensitive total = %d, want 3: %+v", insensitive.Total, insensitive.Items)
	}

	literal := decodeGrepMeta(t, mustSucceed(t, rt, env, "grep", `{"pattern":"a.b","literal":true}`))
	if literal.Total != 1 || !strings.Contains(literal.Items[0].Text, "a.b here") {
		t.Fatalf("literal a.b = %+v, want only the literal line", literal)
	}

	singleFile := decodeGrepMeta(t, mustSucceed(t, rt, env, "grep", `{"pattern":"Alpha","path":"src/a.go"}`))
	if singleFile.Total != 1 || singleFile.Items[0].Path != "src/a.go" || singleFile.Items[0].Line != 1 {
		t.Fatalf("single file grep = %+v", singleFile)
	}

	crlf := decodeGrepMeta(t, mustSucceed(t, rt, env, "grep", `{"pattern":"Alpha","path":"crlf.txt"}`))
	if crlf.Items[0].Text != "Alpha crlf" {
		t.Errorf("CRLF line text = %q, want 'Alpha crlf'", crlf.Items[0].Text)
	}

	limited := decodeGrepMeta(t, mustSucceed(t, rt, env, "grep", `{"pattern":"Alpha","limit":1}`))
	if limited.Matches != 1 || limited.Total != 4 || !limited.Truncated {
		t.Fatalf("limited grep = %+v, want matches=1, total=4, truncated", limited)
	}
	if !strings.Contains(resultText(t, mustSucceed(t, rt, env, "grep", `{"pattern":"zzz-no-match"}`)), "No matches found") {
		t.Error("no-match grep did not return 'No matches found'")
	}
}

// TestGrepClampsLinesAndTotalOutput protects the 2,000-rune line clamp and
// total inline text budget.
func TestGrepClampsLinesAndTotalOutput(t *testing.T) {
	t.Parallel()

	rt, env, root, _ := newSearchEnv(t)
	writeFile(t, root, "long.txt", strings.Repeat("x", 5000)+"\n")
	longRes := mustSucceed(t, rt, env, "grep", `{"pattern":"x"}`)
	lm := decodeGrepMeta(t, longRes)
	if len(lm.Items) != 1 || !strings.Contains(lm.Items[0].Text, "truncated") || len([]rune(lm.Items[0].Text)) > 2100 {
		t.Errorf("long line not clamped: %d runes", len([]rune(lm.Items[0].Text)))
	}

	var b strings.Builder
	for i := 0; i < 100; i++ {
		b.WriteString(strings.Repeat("y", 1900) + "\n")
	}
	writeFile(t, root, "many.txt", b.String())
	manyRes := mustSucceed(t, rt, env, "grep", `{"pattern":"y"}`)
	mm := decodeGrepMeta(t, manyRes)
	if !mm.Truncated || len(resultText(t, manyRes)) > 60*1024 {
		t.Errorf("total output not bounded: truncated=%v bytes=%d", mm.Truncated, len(resultText(t, manyRes)))
	}
}

// TestGrepInvalidRegexAndInputValidation protects model-facing invalid regex
// errors and strict input validation before any permission ask.
func TestGrepInvalidRegexAndInputValidation(t *testing.T) {
	t.Parallel()

	rt, env, root, gate := newSearchEnv(t)
	writeFile(t, root, "a.txt", "bracket [ here\n")

	_, failure := executeTool(t, rt, env, "grep", `{"pattern":"["}`)
	if failure == nil || failure.Type != "invalid_pattern" ||
		!strings.Contains(failure.Message, "Invalid regex pattern:") ||
		len(failure.Content) == 0 || failure.Content[0].Text != failure.Message {
		t.Fatalf("invalid regex failure = %+v, want model-facing invalid_pattern", failure)
	}
	if res, failure := executeTool(t, rt, env, "grep", `{"pattern":"[","literal":true}`); failure != nil || decodeGrepMeta(t, res).Total != 1 {
		t.Fatalf("literal '[' should match literally: res=%+v failure=%+v", res, failure)
	}
	_, failure = executeTool(t, rt, env, "grep", `{"pattern":"x","include":"["}`)
	if failure == nil || failure.Type != "invalid_pattern" {
		t.Fatalf("invalid include glob failure = %+v", failure)
	}

	before := gate.count()
	for _, bad := range []string{
		`{}`, `{"pattern":""}`, `{"pattern":"x","limit":0}`, `{"pattern":"x","unknown":1}`, `{"pattern":"x"} trailing`,
	} {
		_, failure := executeTool(t, rt, env, "grep", bad)
		if failure == nil || failure.Type != "invalid_tool_input" {
			t.Errorf("input %s failure = %+v, want invalid_tool_input", bad, failure)
		}
	}
	if gate.count() != before {
		t.Error("invalid grep input reached the permission gate")
	}
}

// TestSearchNeverInvokesShell protects against shell and flag injection via
// paths and patterns containing spaces, quotes, and $(...).
func TestSearchNeverInvokesShell(t *testing.T) {
	t.Parallel()

	rt, env, root, _ := newSearchEnv(t)
	pwnDir := t.TempDir()
	marker := filepath.Join(pwnDir, "pwned")
	weirdDir := filepath.Join(root, `dir with spaces and 'quotes'`)
	pattern := `$(touch pwned)`
	writeFile(t, weirdDir, pattern+".txt", "needle --fixed-strings "+pattern+" literal\n")

	globPayload, _ := json.Marshal(map[string]any{"pattern": pattern + "*", "path": weirdDir})
	if res, failure := executeTool(t, rt, env, "glob", string(globPayload)); failure != nil {
		t.Fatalf("glob with $(...) failed: %+v", failure)
	} else if !strings.Contains(resultText(t, res), pattern+".txt") {
		t.Fatalf("glob did not find literal-named file: %q", resultText(t, res))
	}

	grepPayload, _ := json.Marshal(map[string]any{
		"pattern": pattern, "path": weirdDir, "literal": true,
	})
	if res, failure := executeTool(t, rt, env, "grep", string(grepPayload)); failure != nil || decodeGrepMeta(t, res).Total != 1 {
		t.Fatalf("grep with $(...) literal = res %+v failure %+v, want 1 literal match", res, failure)
	}
	grepFlagPayload, _ := json.Marshal(map[string]any{
		"pattern": "--fixed-strings", "path": weirdDir, "literal": true,
	})
	if res, failure := executeTool(t, rt, env, "grep", string(grepFlagPayload)); failure != nil {
		t.Fatalf("grep pattern starting with -- failed: %+v", failure)
	} else if decodeGrepMeta(t, res).Total != 1 {
		t.Fatalf("flag-like pattern did not match file content: %q", resultText(t, res))
	}

	for _, path := range []string{filepath.Join(weirdDir, "pwned"), marker} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("injection payload executed and created %s (err=%v)", path, err)
		}
	}
}

// TestSearchCancellationKillsBundledRipgrep protects prompt cancellation of a
// hung bundled rg without waiting for the 30s search timeout.
func TestSearchCancellationKillsBundledRipgrep(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("shell script rg fixture runs on Unix")
	}
	env, _ := newEnv(t)
	binDir := t.TempDir()
	script := filepath.Join(binDir, "rg")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	gate := &searchGate{}
	rt := tool.NewRuntime(tool.Options{Gate: gate, SearchBinDir: binDir})

	ctx, cancel := context.WithCancel(context.Background())
	timer := time.AfterFunc(200*time.Millisecond, cancel)
	defer timer.Stop()

	done := make(chan *tool.Failure, 1)
	go func() {
		_, failure := rt.Execute(ctx, env, tool.Call{ID: "call_cancel", Name: "grep", Input: json.RawMessage(`{"pattern":"x"}`)})
		done <- failure
	}()
	select {
	case failure := <-done:
		if failure == nil || failure.Type != "aborted" {
			t.Fatalf("cancelled grep failure = %+v, want aborted", failure)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancelled grep did not return promptly")
	}
}
