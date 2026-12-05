//go:build unix

package tool_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/searchbin"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// unixShellPath returns bash when available, then sh. The shell tool's
// language follows the invoked name.
func unixShellPath(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"bash", "sh"} {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			continue
		}
		return absolute
	}
	t.Skip("no bash or sh available")
	return ""
}

// shellEnv returns a session environment with the shell resolved explicitly.
func shellEnv(t *testing.T) (*tool.Env, string, *fakeGate) {
	t.Helper()
	env, root := newEnv(t)
	env.ShellPath = unixShellPath(t)
	return env, root, &fakeGate{}
}

// runShellTool executes one shell call through the runtime.
func runShellTool(t *testing.T, gate *fakeGate, env *tool.Env, input json.RawMessage) (*tool.Result, *tool.Failure) {
	t.Helper()
	rt := tool.NewRuntime(tool.Options{Gate: gate})
	return rt.Execute(context.Background(), env, tool.Call{
		ID: "call_shell", Name: "shell", Input: input,
	})
}

// shellInputJSON builds the shell input object.
func shellInputJSON(t *testing.T, values map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(values)
	if err != nil {
		t.Fatalf("marshal shell input: %v", err)
	}
	return raw
}

// shellMetadataOf decodes a result's metadata.
func shellMetadataOf(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var metadata map[string]any
	if err := json.Unmarshal(raw, &metadata); err != nil {
		t.Fatalf("decode metadata: %v", err)
	}
	return metadata
}

// writeExecutable writes a small executable script.
func writeExecutable(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestShellBackgroundWithoutManagerFails(t *testing.T) {
	env, _, gate := shellEnv(t)
	_, failure := runShellTool(t, gate, env, shellInputJSON(t, map[string]any{
		"command": "printf hi", "background": true,
	}))
	if failure == nil || failure.Type != "internal_error" {
		t.Fatalf("background without a job manager = %+v, want internal_error", failure)
	}
}

func TestShellRunsCommand(t *testing.T) {
	env, _, gate := shellEnv(t)
	result, failure := runShellTool(t, gate, env, shellInputJSON(t, map[string]any{
		"command": "printf 'hi\\n'",
	}))
	if failure != nil {
		t.Fatalf("shell failed: %+v", failure)
	}
	if got := resultText(t, result); strings.TrimSpace(got) != "hi" {
		t.Fatalf("output = %q, want hi", got)
	}
	metadata := shellMetadataOf(t, result.Metadata)
	if metadata["shell"] != env.ShellPath {
		t.Fatalf("metadata shell = %v, want %s", metadata["shell"], env.ShellPath)
	}
	if metadata["exitCode"] != float64(0) {
		t.Fatalf("exitCode = %v, want 0", metadata["exitCode"])
	}
	if metadata["timedOut"] != false || metadata["truncated"] != false {
		t.Fatalf("unexpected flags: %+v", metadata)
	}
}

func TestShellNonzeroExitIsSuccessful(t *testing.T) {
	env, _, gate := shellEnv(t)
	result, failure := runShellTool(t, gate, env, shellInputJSON(t, map[string]any{
		"command": "printf out; exit 7",
	}))
	if failure != nil {
		t.Fatalf("non-zero exit failed the call: %+v", failure)
	}
	text := resultText(t, result)
	if !strings.Contains(text, "out") || !strings.Contains(text, "Exited with code 7") {
		t.Fatalf("output = %q, want the command output and exit notice", text)
	}
	metadata := shellMetadataOf(t, result.Metadata)
	if metadata["exitCode"] != float64(7) {
		t.Fatalf("exitCode = %v, want 7", metadata["exitCode"])
	}
}

func TestShellTimeoutKillsProcessGroup(t *testing.T) {
	env, root, gate := shellEnv(t)
	started := time.Now()
	_, failure := runShellTool(t, gate, env, shellInputJSON(t, map[string]any{
		"command": "echo early; (sleep 1; echo late > late.txt) & wait",
		"timeout": 100,
	}))
	if failure == nil {
		t.Fatal("timeout command succeeded")
	}
	if failure.Type != "shell_timeout" {
		t.Fatalf("failure type = %q, want shell_timeout (%s)", failure.Type, failure.Message)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("timeout took %v", elapsed)
	}
	if !strings.Contains(failure.Message, "early") {
		t.Fatalf("timeout message dropped the partial output: %q", failure.Message)
	}
	if !strings.Contains(failure.Message, "Timed out after 100 ms") {
		t.Fatalf("message = %q, want the timeout notice", failure.Message)
	}
	metadata := shellMetadataOf(t, failure.Metadata)
	if metadata["timedOut"] != true {
		t.Fatalf("timedOut = %v, want true", metadata["timedOut"])
	}
	if _, ok := metadata["signal"]; ok {
		t.Fatalf("timeout reported a signal: %+v", metadata)
	}
	// The background subshell must die with the group.
	time.Sleep(1200 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(root, "late.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a process-group child survived the timeout: %v", err)
	}
}

func TestShellSignalIsFailure(t *testing.T) {
	env, _, gate := shellEnv(t)
	_, failure := runShellTool(t, gate, env, shellInputJSON(t, map[string]any{
		"command": "kill -SEGV $$",
	}))
	if failure == nil {
		t.Fatal("signal-terminated command succeeded")
	}
	if failure.Type != "shell_signal" {
		t.Fatalf("failure type = %q, want shell_signal (%s)", failure.Type, failure.Message)
	}
	if !strings.Contains(failure.Message, "SIGSEGV") {
		t.Fatalf("message = %q, want SIGSEGV", failure.Message)
	}
	metadata := shellMetadataOf(t, failure.Metadata)
	if metadata["signal"] != "SIGSEGV" {
		t.Fatalf("signal = %v, want SIGSEGV", metadata["signal"])
	}
}

func TestShellSanitizesChildEnvironment(t *testing.T) {
	t.Setenv("ARTEMIS_PROVIDER_KEY", "sk-canary")
	t.Setenv("BASH_ENV", "/tmp/artemis-hostile-rc")
	env, _, gate := shellEnv(t)
	result, failure := runShellTool(t, gate, env, shellInputJSON(t, map[string]any{
		"command": "env",
	}))
	if failure != nil {
		t.Fatalf("env failed: %+v", failure)
	}
	text := resultText(t, result)
	if strings.Contains(text, "ARTEMIS_PROVIDER_KEY") || strings.Contains(text, "sk-canary") {
		t.Fatalf("an Artemis secret reached the child:\n%s", text)
	}
	if strings.Contains(text, "BASH_ENV=") {
		t.Fatalf("BASH_ENV reached the child:\n%s", text)
	}
	for _, want := range []string{
		"ARTEMIS=1",
		"ARTEMIS_SESSION_ID=ses_1",
		"ARTEMIS_WORKSPACE_ID=ws_1",
		"ARTEMIS_AGENT=build",
		"TERM=dumb",
		"PAGER=cat",
		"GIT_PAGER=cat",
		"GIT_TERMINAL_PROMPT=0",
		"NO_COLOR=1",
	} {
		if !strings.Contains(text, want+"\n") && !strings.HasSuffix(text, want) {
			t.Fatalf("child environment is missing %q:\n%s", want, text)
		}
	}
}

func TestShellBundledRgPrecedesHostPath(t *testing.T) {
	hostDir := t.TempDir()
	writeExecutable(t, filepath.Join(hostDir, "rg"), "#!/bin/sh\necho host\n")
	t.Setenv("PATH", hostDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	// Install the pinned binary through the real installer, then prove the
	// shell resolves it ahead of the host decoy.
	content := []byte("#!/bin/sh\necho pinned\n")
	sum := sha256.Sum256(content)
	installer := searchbin.Installer{
		GOOS:   runtime.GOOS,
		GOARCH: runtime.GOARCH,
		Assets: fstest.MapFS{"rg-fixture": {Data: content, Mode: 0o644}},
		Pins: map[string]searchbin.Pin{
			runtime.GOOS + "-" + runtime.GOARCH: {Asset: "rg-fixture", SHA256: hex.EncodeToString(sum[:])},
		},
	}
	bundledDir, err := installer.Install(t.TempDir())
	if err != nil {
		t.Fatalf("install pinned rg: %v", err)
	}

	env, _, gate := shellEnv(t)
	env.SearchBinDir = bundledDir
	result, failure := runShellTool(t, gate, env, shellInputJSON(t, map[string]any{
		"command": "rg --version",
	}))
	if failure != nil {
		t.Fatalf("rg call failed: %+v", failure)
	}
	if got := strings.TrimSpace(resultText(t, result)); got != "pinned" {
		t.Fatalf("rg resolved to %q, want the bundled binary", got)
	}
}

func TestShellReportsScannerResources(t *testing.T) {
	env, root, gate := shellEnv(t)
	writeFile(t, root, ".env", "SECRET=1\n")
	if _, failure := runShellTool(t, gate, env, shellInputJSON(t, map[string]any{
		"command": "cat .env",
	})); failure != nil {
		t.Fatalf("cat .env failed: %+v", failure)
	}
	if len(gate.requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(gate.requests))
	}
	request := gate.requests[0]
	if request.Required {
		t.Fatal("an analyzable command was required")
	}
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	var readCheck, shellCheck bool
	for _, check := range request.Checks {
		switch {
		case check.Action == permission.ActionRead && check.Resource == filepath.Join(canonicalRoot, ".env"):
			readCheck = true
		case check.Action == permission.ActionShell && check.Resource == "cat .env":
			shellCheck = true
			if len(check.SavedPatterns) != 1 || check.SavedPatterns[0] != "cat *" {
				t.Fatalf("shell saved patterns = %q, want [cat *]", check.SavedPatterns)
			}
		}
	}
	if !readCheck || !shellCheck {
		t.Fatalf("checks = %+v, want a read check for .env and the shell command", request.Checks)
	}

	var metadata map[string]string
	if err := json.Unmarshal(request.Metadata, &metadata); err != nil {
		t.Fatalf("approval metadata: %v", err)
	}
	if metadata["program"] != "cat .env" {
		t.Fatalf("metadata program = %q", metadata["program"])
	}
	if metadata["workdir"] != canonicalRoot || metadata["shell"] != env.ShellPath {
		t.Fatalf("metadata = %+v", metadata)
	}
}

func TestShellUnanalyzableIsRequiredAndUnsaveable(t *testing.T) {
	env, _, gate := shellEnv(t)
	if _, failure := runShellTool(t, gate, env, shellInputJSON(t, map[string]any{
		"command": "$CMD --help",
	})); failure != nil {
		// The command itself fails at runtime (empty command name), which is a
		// successful tool call with a non-zero exit. A failure here is not the
		// subject of this test.
		t.Logf("command execution: %+v", failure)
	}
	if len(gate.requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(gate.requests))
	}
	request := gate.requests[0]
	if !request.Required {
		t.Fatal("an unanalyzable command was not required")
	}
	var shellCheck, externalCheck bool
	for _, check := range request.Checks {
		if len(check.SavedPatterns) != 0 || !check.NoSavedPattern {
			t.Fatalf("unanalyzable check can be saved: %+v", check)
		}
		switch check.Action {
		case permission.ActionShell:
			shellCheck = true
			if check.Resource != "$CMD --help" {
				t.Fatalf("whole command = %q", check.Resource)
			}
		case permission.ActionExternalDirectory:
			externalCheck = check.Resource == "*"
		}
	}
	if !shellCheck || !externalCheck {
		t.Fatalf("checks = %+v, want the whole command and external_directory:*", request.Checks)
	}
}

func TestShellCompoundCommandsSaveExactPatterns(t *testing.T) {
	env, _, gate := shellEnv(t)
	if _, failure := runShellTool(t, gate, env, shellInputJSON(t, map[string]any{
		"command": "git status | head -n 1",
	})); failure != nil {
		t.Fatalf("pipeline failed: %+v", failure)
	}
	if len(gate.requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(gate.requests))
	}
	patterns := map[string][]string{}
	for _, check := range gate.requests[0].Checks {
		if check.Action == permission.ActionShell {
			patterns[check.Resource] = check.SavedPatterns
		}
	}
	if got := patterns["git status"]; len(got) != 1 || got[0] != "git status" {
		t.Fatalf("git status patterns = %q, want the exact command", got)
	}
	if got := patterns["head -n 1"]; len(got) != 1 || got[0] != "head -n 1" {
		t.Fatalf("head patterns = %q, want the exact command", got)
	}
}

func TestShellCompoundWildcardResourceHasNoPattern(t *testing.T) {
	env, _, gate := shellEnv(t)
	if _, failure := runShellTool(t, gate, env, shellInputJSON(t, map[string]any{
		"command": "printf '*' | cat",
	})); failure != nil {
		t.Fatalf("pipeline failed: %+v", failure)
	}
	if len(gate.requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(gate.requests))
	}
	for _, check := range gate.requests[0].Checks {
		if check.Action == permission.ActionShell && check.Resource == "printf '*'" {
			if len(check.SavedPatterns) != 0 {
				t.Fatalf("wildcard resource saved a pattern: %q", check.SavedPatterns)
			}
			return
		}
	}
	t.Fatalf("checks = %+v, want printf '*'", gate.requests[0].Checks)
}

func TestShellWorkdirIsCheckedAsExternal(t *testing.T) {
	env, _, gate := shellEnv(t)
	outside := t.TempDir()
	result, failure := runShellTool(t, gate, env, shellInputJSON(t, map[string]any{
		"command": "pwd",
		"workdir": outside,
	}))
	if failure != nil {
		t.Fatalf("pwd failed: %+v", failure)
	}
	canonical, err := filepath.EvalSymlinks(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(gate.requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(gate.requests))
	}
	found := false
	for _, check := range gate.requests[0].Checks {
		if check.Action == permission.ActionExternalDirectory &&
			check.Resource == canonical+"/*" {
			found = true
		}
	}
	if !found {
		t.Fatalf("checks = %+v, want the external workdir boundary", gate.requests[0].Checks)
	}
	metadata := shellMetadataOf(t, result.Metadata)
	if metadata["workdir"] != canonical {
		t.Fatalf("metadata workdir = %v, want %s", metadata["workdir"], canonical)
	}
	if metadata["shell"] != env.ShellPath {
		t.Fatalf("metadata shell = %v", metadata["shell"])
	}
}

func TestShellCdTargetIsCheckedAsExternal(t *testing.T) {
	env, _, gate := shellEnv(t)
	if _, failure := runShellTool(t, gate, env, shellInputJSON(t, map[string]any{
		"command": "cd /tmp && pwd",
	})); failure != nil {
		t.Fatalf("cd failed: %+v", failure)
	}
	if len(gate.requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(gate.requests))
	}
	found := false
	for _, check := range gate.requests[0].Checks {
		if check.Action == permission.ActionExternalDirectory && strings.HasSuffix(check.Resource, "/*") {
			found = true
		}
	}
	if !found {
		t.Fatalf("checks = %+v, want an external-directory check for the cd target", gate.requests[0].Checks)
	}
}

func TestShellOutputTruncationSpillsToToolOutput(t *testing.T) {
	env, _, gate := shellEnv(t)
	env.ToolOutputDir = t.TempDir()
	result, failure := runShellTool(t, gate, env, shellInputJSON(t, map[string]any{
		"command": "yes x | head -n 3000",
	}))
	if failure != nil {
		t.Fatalf("output command failed: %+v", failure)
	}
	metadata := shellMetadataOf(t, result.Metadata)
	if metadata["truncated"] != true {
		t.Fatalf("truncated = %v, want true", metadata["truncated"])
	}
	outputPath, _ := metadata["outputPath"].(string)
	if outputPath == "" {
		t.Fatal("truncated result has no outputPath")
	}
	if filepath.Dir(outputPath) != env.ToolOutputDir {
		t.Fatalf("outputPath = %q, want a file under %q", outputPath, env.ToolOutputDir)
	}
	data, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("read spilled output: %v", err)
	}
	if lines := strings.Count(string(data), "\n"); lines != 3000 {
		t.Fatalf("spilled output has %d lines, want 3000", lines)
	}
	text := resultText(t, result)
	if !strings.Contains(text, "[showing lines 1-2000 of 3000") {
		t.Fatalf("result lacks the truncation marker: %q", text)
	}
}

func TestShellReadDoesNotSatisfyReadBeforeWrite(t *testing.T) {
	env, root, gate := shellEnv(t)
	writeFile(t, root, "a.txt", "old\n")
	if _, failure := runShellTool(t, gate, env, shellInputJSON(t, map[string]any{
		"command": "cat a.txt",
	})); failure != nil {
		t.Fatalf("cat failed: %+v", failure)
	}
	rt := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	_, failure := rt.Execute(context.Background(), env, tool.Call{
		ID: "call_write", Name: "write",
		Input: json.RawMessage(fmt.Sprintf(`{"path":%q,"content":"new\n"}`, "a.txt")),
	})
	if failure == nil || failure.Type != "read_before_write" {
		t.Fatalf("write after a shell read = %+v, want read_before_write", failure)
	}
}

func TestShellCancellationKillsProcess(t *testing.T) {
	env, _, gate := shellEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	rt := tool.NewRuntime(tool.Options{Gate: gate})
	started := time.Now()
	_, failure := rt.Execute(ctx, env, tool.Call{
		ID: "call_shell", Name: "shell",
		Input: shellInputJSON(t, map[string]any{"command": "sleep 30"}),
	})
	if failure == nil || failure.Type != "aborted" {
		t.Fatalf("cancelled shell = %+v, want aborted", failure)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("cancellation took %v", elapsed)
	}
}

func TestShellTimeoutZeroMeansNoTimeout(t *testing.T) {
	env, _, gate := shellEnv(t)
	result, failure := runShellTool(t, gate, env, shellInputJSON(t, map[string]any{
		"command": "sleep 0.05; echo done",
		"timeout": 0,
	}))
	if failure != nil {
		t.Fatalf("timeout 0 failed: %+v", failure)
	}
	if !strings.Contains(resultText(t, result), "done") {
		t.Fatalf("output = %q", resultText(t, result))
	}
}

// TestShellSensitiveReadStillAsksWhenTheCommandIsAllowed is the SH-4 check:
// rg is on the read-only allowlist, but a .env operand must still produce a
// read ask.
func TestShellSensitiveReadStillAsksWhenTheCommandIsAllowed(t *testing.T) {
	env, root, _ := shellEnv(t)
	bundled := t.TempDir()
	writeExecutable(t, filepath.Join(bundled, "rg"), "#!/bin/sh\nexit 0\n")
	env.SearchBinDir = bundled
	writeFile(t, root, ".env", "SECRET=1\n")

	gate := permission.NewGate(permission.Options{})
	rt := tool.NewRuntime(tool.Options{Gate: gate})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan *tool.Failure, 1)
	go func() {
		_, failure := rt.Execute(ctx, env, tool.Call{
			ID: "call_shell", Name: "shell",
			Input: shellInputJSON(t, map[string]any{"command": "rg secret .env"}),
		})
		done <- failure
	}()

	deadline := time.Now().Add(5 * time.Second)
	var request protocol.PermissionRequestData
	for {
		pending := gate.Pending("ses_1")
		if len(pending) == 1 {
			request = pending[0]
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("pending requests = %d, want 1", len(pending))
		}
		time.Sleep(5 * time.Millisecond)
	}
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(canonicalRoot, ".env")
	if len(request.Resources) != 1 {
		t.Fatalf("resources = %+v, want only the read ask", request.Resources)
	}
	if request.Resources[0].Action != permission.ActionRead || request.Resources[0].Resource != want {
		t.Fatalf("resource = %+v, want read %s", request.Resources[0], want)
	}
	if _, err := gate.Reply(ctx, "ses_1", request.ID, permission.DecisionOnce, "", "test"); err != nil {
		t.Fatalf("reply: %v", err)
	}
	if failure := <-done; failure != nil {
		t.Fatalf("allowed rg command failed after approval: %+v", failure)
	}
}

func TestShellOutputIsNormalized(t *testing.T) {
	env, _, gate := shellEnv(t)
	result, failure := runShellTool(t, gate, env, shellInputJSON(t, map[string]any{
		"command": `printf '\033[31mred\033[0m\r\nprogress 10%%\rprogress 20%%\n'`,
	}))
	if failure != nil {
		t.Fatalf("normalization command failed: %+v", failure)
	}
	got := resultText(t, result)
	if strings.Contains(got, "\x1b") {
		t.Fatalf("ANSI escape survived: %q", got)
	}
	if !strings.Contains(got, "red\n") {
		t.Fatalf("output = %q, want the stripped line", got)
	}
	if !strings.Contains(got, "progress 20%") || strings.Contains(got, "progress 10%") {
		t.Fatalf("output = %q, want only the last carriage-return segment", got)
	}
}

func TestShellLongLineIsClamped(t *testing.T) {
	env, _, gate := shellEnv(t)
	result, failure := runShellTool(t, gate, env, shellInputJSON(t, map[string]any{
		"command": `awk 'BEGIN{for(i=0;i<3000;i++)printf "a"; print ""}'`,
	}))
	if failure != nil {
		t.Fatalf("long line command failed: %+v", failure)
	}
	if !strings.Contains(resultText(t, result), "... (line truncated to 2000 chars)") {
		t.Fatalf("output = %q, want the line clamp marker", resultText(t, result))
	}
}
