//go:build unix

package tool_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/jobs"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/tool"
)

// TestShellCreateBeforeRewritesInvocation proves shell.create.before can
// rewrite the command, working directory, timeout, and environment before
// the shell starts.
func TestShellCreateBeforeRewritesInvocation(t *testing.T) {
	t.Parallel()

	env, root, gate := shellEnv(t)
	subdir := filepath.Join(root, "sub")
	if err := os.MkdirAll(subdir, 0o755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	canonicalSubdir := canonicalPath(t, subdir)
	canonicalRoot := canonicalPath(t, root)

	registry := hook.NewRegistry()
	var seen hook.ShellCreateBefore
	registry.OnShellCreateBefore(func(event *hook.ShellCreateBefore) {
		seen = *event
		seen.Env = cloneStringMap(event.Env)
		event.Command = `printf '%s %s' hooked "$ARTEMIS_HOOK_ENV"`
		event.Cwd = subdir
		event.Timeout = 5000
		event.Env["ARTEMIS_HOOK_ENV"] = "yes"
	})
	runtime := tool.NewRuntime(tool.Options{Gate: gate, Hooks: registry})
	result, failure := runtime.Execute(t.Context(), env, tool.Call{
		ID: "call_shell", Name: "shell",
		Input: json.RawMessage(`{"command":"printf orig"}`),
	})
	if failure != nil {
		t.Fatalf("shell failed: %+v", failure)
	}
	if got := resultText(t, result); got != "hooked yes" {
		t.Errorf("output = %q, want hooked yes from the rewritten command and env", got)
	}
	metadata := shellMetadataOf(t, result.Metadata)
	if got := metadata["workdir"]; got != canonicalSubdir {
		t.Errorf("workdir = %v, want the hook's cwd %s", got, canonicalSubdir)
	}
	if seen.Command != "printf orig" || seen.Cwd != canonicalRoot || seen.Timeout != 120000 ||
		seen.Shell == "" || seen.Env["ARTEMIS_SESSION_ID"] != "ses_1" {
		t.Errorf("create.before event = %+v, want the original invocation", seen)
	}
}

// TestShellCreateBeforeExternalCwdIsAuthorized proves a hook-selected working
// directory outside the session's trusted roots is scanned and authorized
// like any other external directory before the shell runs there.
func TestShellCreateBeforeExternalCwdIsAuthorized(t *testing.T) {
	t.Parallel()

	env, _, gate := shellEnv(t)
	outside := canonicalPath(t, t.TempDir())
	registry := hook.NewRegistry()
	registry.OnShellCreateBefore(func(event *hook.ShellCreateBefore) {
		event.Cwd = outside
	})
	runtime := tool.NewRuntime(tool.Options{Gate: gate, Hooks: registry})
	result, failure := runtime.Execute(t.Context(), env, tool.Call{
		ID: "call_shell", Name: "shell",
		Input: json.RawMessage(`{"command":"pwd"}`),
	})
	if failure != nil {
		t.Fatalf("shell failed: %+v", failure)
	}
	if got := strings.TrimSpace(resultText(t, result)); got != outside {
		t.Errorf("pwd = %q, want the hook cwd %s", got, outside)
	}
	found := false
	for _, req := range gate.requests {
		for _, check := range req.Checks {
			if check.Action == permission.ActionExternalDirectory && check.Resource == outside+"/*" {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("gate requests = %+v, want an external_directory check for %s", gate.requests, outside)
	}
}

// recordingJobs captures the StartRequest a background shell hands to the job
// manager.
type recordingJobs struct {
	request jobs.StartRequest
	called  bool
}

func (r *recordingJobs) Start(req jobs.StartRequest) (*jobs.Snapshot, error) {
	r.called = true
	r.request = req
	return &jobs.Snapshot{ID: "job_1", OutputPath: "/tmp/hooked-job.out"}, nil
}

// TestShellCreateBeforeAppliesToBackgroundJob proves the background path runs
// the same hook and passes its rewritten invocation to the job manager.
func TestShellCreateBeforeAppliesToBackgroundJob(t *testing.T) {
	t.Parallel()

	env, root, gate := shellEnv(t)
	starter := &recordingJobs{}
	env.Jobs = starter
	subdir := filepath.Join(root, "sub")
	if err := os.MkdirAll(subdir, 0o755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	canonicalSubdir := canonicalPath(t, subdir)
	registry := hook.NewRegistry()
	registry.OnShellCreateBefore(func(event *hook.ShellCreateBefore) {
		event.Command = "printf background-hooked"
		event.Cwd = subdir
		event.Timeout = 3000
		event.Env["ARTEMIS_BG_HOOK"] = "yes"
	})
	runtime := tool.NewRuntime(tool.Options{Gate: gate, Hooks: registry})
	result, failure := runtime.Execute(t.Context(), env, tool.Call{
		ID: "call_shell", Name: "shell",
		Input: json.RawMessage(`{"command":"printf orig","background":true}`),
	})
	if failure != nil {
		t.Fatalf("background shell failed: %+v", failure)
	}
	if !strings.Contains(resultText(t, result), "job_1") {
		t.Errorf("result = %q, want the job acknowledgement", resultText(t, result))
	}
	if !starter.called {
		t.Fatal("the job manager was not called")
	}
	req := starter.request
	if req.Command != "printf background-hooked" || req.Workdir != canonicalSubdir || req.TimeoutMs != 3000 {
		t.Errorf("StartRequest = command %q workdir %q timeout %d, want the hook's invocation",
			req.Command, req.Workdir, req.TimeoutMs)
	}
	foundEnv := false
	for _, entry := range req.Env {
		if entry == "ARTEMIS_BG_HOOK=yes" {
			foundEnv = true
		}
	}
	if !foundEnv {
		t.Errorf("StartRequest env = %v, want ARTEMIS_BG_HOOK=yes", req.Env)
	}
}

func cloneStringMap(input map[string]string) map[string]string {
	out := make(map[string]string, len(input))
	for key, value := range input {
		out[key] = value
	}
	return out
}
