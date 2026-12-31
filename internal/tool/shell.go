package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/childenv"
	"github.com/ijkzen/artemis/internal/jobs"
	"github.com/ijkzen/artemis/internal/memory"
	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/procgroup"
	"github.com/ijkzen/artemis/internal/shellscan"
	"github.com/ijkzen/artemis/protocol"
)

// Shell limits from the core-tool contract.
const (
	maxShellCommand     = 64 * 1024
	shellDefaultTimeout = 120_000
	shellMaxTimeout     = 600_000
	// maxShellCapture bounds one foreground run's captured bytes. The model
	// result is far smaller; this only keeps a runaway command from consuming
	// unbounded memory before the timeout kills it.
	maxShellCapture = 50 << 20
	shellDrainGrace = 500 * time.Millisecond
)

// Shell is the shell tool: a strict, fail-closed scanner in front of one
// non-interactive child process.
type Shell struct{}

// Name implements Tool.
func (*Shell) Name() string { return "bash" }

// Description implements Tool.
func (*Shell) Description() string {
	return "Run a shell command in the session directory or workdir. The command " +
		"is parsed before it runs; a command the scanner cannot parse fails the call. " +
		"Non-zero exit codes and timeouts are reported on the first line (a timeout " +
		"also appends a retry hint); a signal or spawn failure fails the call. Large " +
		"output keeps its head and tail inline and saves full output to a file. There " +
		"is no persistent shell state; use workdir instead of cd for separate calls. " +
		"With background set, the command becomes an ephemeral session job and the " +
		"call returns at once; you are notified automatically when it finishes, so " +
		"do not poll for completion or write sleep loops to wait on it."
}

// InputSchema implements Tool.
func (*Shell) InputSchema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "command":    {"type": "string", "minLength": 1, "maxLength": 65536, "description": "Shell command to run. Parsed strictly; unanalyzable commands always require approval."},
    "workdir":    {"type": "string", "description": "Working directory, resolved like a tool path. Defaults to the session directory."},
    "timeout":    {"type": "integer", "minimum": 0, "description": "Foreground timeout in milliseconds. Defaults to 120000; 0 disables it. Above 600000 fails."},
    "background": {"type": "boolean", "description": "Run as a background job. Defaults to false. Foreground calls can also be moved to background by a session background control."}
  },
  "required": ["command"]
}`)
}

type shellInput struct {
	Command    string
	Workdir    string
	Timeout    *int64
	Background bool
}

type shellPayload struct {
	Command    *string `json:"command"`
	Workdir    *string `json:"workdir"`
	Timeout    *int64  `json:"timeout"`
	Background bool    `json:"background"`
}

// parseShellInput decodes and validates the strict input shape.
func parseShellInput(input json.RawMessage, maxTimeoutMs int64) (shellInput, *Error) {
	var in shellInput
	if len(input) == 0 {
		return in, invalidInput("bash", "input must be a JSON object")
	}
	var payload shellPayload
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return in, invalidInput("bash", "%v", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return in, invalidInput("bash", "unexpected trailing data")
	}
	if payload.Command == nil || *payload.Command == "" {
		return in, invalidInput("bash", "command is required")
	}
	in.Command = *payload.Command
	in.Timeout = payload.Timeout
	in.Background = payload.Background
	if payload.Workdir != nil {
		in.Workdir = *payload.Workdir
	}
	switch {
	case len(in.Command) > maxShellCommand:
		return in, &Error{
			Type:    "content_too_large",
			Message: "The shell command is larger than 64 KiB.",
		}
	case strings.ContainsRune(in.Command, 0):
		return in, invalidInput("bash", "command contains a NUL byte")
	case len(in.Workdir) > maxPathLen:
		return in, invalidInput("bash", "workdir is longer than %d bytes", maxPathLen)
	case strings.ContainsRune(in.Workdir, 0):
		return in, invalidInput("bash", "workdir contains a NUL byte")
	}
	if in.Timeout != nil {
		if *in.Timeout < 0 {
			return in, invalidInput("bash", "timeout must not be negative")
		}
		if *in.Timeout > maxTimeoutMs {
			return in, &Error{
				Type:    "timeout_exceeds_max",
				Message: fmt.Sprintf("The timeout exceeds the %d ms maximum.", maxTimeoutMs),
			}
		}
	}
	return in, nil
}

// Prepare implements Tool. It resolves the shell and workdir, scans the
// command, and builds every permission check before anything runs.
func (sh *Shell) Prepare(input json.RawMessage, env *Env) (*Plan, error) {
	_, maxTimeoutMs := shellTimeoutLimits(env)
	in, inputErr := parseShellInput(input, maxTimeoutMs)
	if inputErr != nil {
		return nil, inputErr
	}
	if env == nil || env.Jail == nil {
		return nil, &Error{Type: "internal_error", Message: "The shell tool has no session context."}
	}
	shell, err := ResolveShell(env.ShellPath)
	if err != nil {
		return nil, err
	}
	workdir, err := resolveWorkdir(env, in.Workdir)
	if err != nil {
		return nil, err
	}
	invocation, hookErr := prepareShellInvocation(env, shell, workdir, in)
	if hookErr != nil {
		return nil, hookErr
	}
	in = invocation.in
	analysis := shellscan.Scan(in.Command, invocation.shell.Language, invocation.workdir.Canonical)
	if analysis.Unanalyzable {
		return nil, &Error{
			Type:    "invalid_command",
			Message: "The shell command could not be analyzed: " + analysis.Reason + ".",
		}
	}
	if len(env.MemoryRoots) > 0 && memory.HasIndexRedirect(in.Command, invocation.shell.Language == shellscan.LanguagePOSIX, invocation.workdir.Canonical, env.MemoryRoots) {
		return nil, &Error{Type: "memory_index_denied", Message: memory.IndexEditMessage}
	}
	externalChecks, commandChecks := shellChecks(env, invocation.workdir, analysis)
	metadata, err := shellApprovalMetadata(in.Command, invocation.workdir.Canonical, invocation.shell.Path)
	if err != nil {
		return nil, err
	}
	stages := make([]Stage, 0, 2)
	if len(externalChecks) > 0 {
		// OpenCode authorizes the workdir and cd targets before the commands.
		stages = append(stages, Stage{Checks: externalChecks, IncludeAll: true, Metadata: metadata})
	}
	if len(commandChecks) > 0 {
		stages = append(stages, Stage{Checks: commandChecks, IncludeAll: true, Metadata: metadata})
	}
	return &Plan{
		Stages: stages,
		Run: func(ctx context.Context) (*Result, error) {
			var res *Result
			var runErr error
			if in.Background {
				res, runErr = startBackground(ctx, env, invocation)
			} else {
				res, runErr = runShell(ctx, env, invocation)
			}
			if !in.Background {
				res = afterBashMemory(ctx, env, in.Command, invocation.shell.Language == shellscan.LanguagePOSIX, res)
			}
			return res, runErr
		},
	}, nil
}

// ShellSpec is the resolved execution shell and matching scanner grammar.
type ShellSpec struct {
	Path     string
	Language shellscan.Language
	// Args run before the command; the last one is -c or the platform
	// equivalent.
	Args []string
}

// ResolveShell resolves the configured shell or discovers bash then sh.
func ResolveShell(configured string) (ShellSpec, *Error) {
	if configured != "" {
		if !filepath.IsAbs(configured) {
			return ShellSpec{}, &Error{
				Type:    "spawn_failed",
				Message: fmt.Sprintf("Unable to start the shell: %s is not an absolute path.", configured),
			}
		}
		info, err := os.Stat(configured)
		if err != nil || info.IsDir() {
			return ShellSpec{}, &Error{
				Type:    "spawn_failed",
				Message: fmt.Sprintf("Unable to start the shell: %s is not an executable file.", configured),
			}
		}
		return newShellSpec(filepath.Clean(configured)), nil
	}

	candidates := []string{"bash", "sh"}
	if runtime.GOOS == "windows" {
		candidates = []string{"bash", "cmd"}
	}
	for _, name := range candidates {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			continue
		}
		info, err := os.Stat(absolute)
		if err != nil || info.IsDir() {
			continue
		}
		return newShellSpec(absolute), nil
	}
	return ShellSpec{}, &Error{
		Type:    "spawn_failed",
		Message: "Unable to start the shell: neither bash nor sh was found on PATH.",
	}
}

// ResolveInteractiveShell resolves the shell a user's interactive terminal
// runs: the configured shell, else the user's login shell ($SHELL), else
// the platform's usual shell, as the reference terminal does. The caller
// starts it with InteractiveArgs, so the user's own startup files run.
// The agent's shell tool keeps ResolveShell's deterministic bash/sh choice
// and profile-free flags.
func ResolveInteractiveShell(configured string) (ShellSpec, *Error) {
	if configured != "" {
		return ResolveShell(configured)
	}
	candidates := []string{os.Getenv("SHELL")}
	if runtime.GOOS == "windows" {
		candidates = append(candidates, "pwsh", "powershell")
		if comspec := os.Getenv("ComSpec"); comspec != "" {
			candidates = append(candidates, comspec)
		}
		candidates = append(candidates, "cmd")
	} else {
		candidates = append(candidates, "/bin/zsh", "/bin/bash", "/bin/sh")
	}
	for _, name := range candidates {
		if name == "" {
			continue
		}
		if spec, ok := executableShell(name); ok {
			return spec, nil
		}
	}
	if runtime.GOOS == "windows" {
		return ShellSpec{}, &Error{
			Type:    "spawn_failed",
			Message: "Unable to start the shell: no usable Windows shell was found.",
		}
	}
	return ShellSpec{}, &Error{
		Type:    "spawn_failed",
		Message: "Unable to start the shell: no usable shell was found.",
	}
}

// executableShell resolves one shell name or path to a spec, reporting
// whether it is an executable file.
func executableShell(name string) (ShellSpec, bool) {
	path := name
	if !filepath.IsAbs(path) {
		found, err := exec.LookPath(name)
		if err != nil {
			return ShellSpec{}, false
		}
		path = found
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return ShellSpec{}, false
	}
	info, err := os.Stat(absolute)
	if err != nil || info.IsDir() {
		return ShellSpec{}, false
	}
	if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
		return ShellSpec{}, false
	}
	return newShellSpec(filepath.Clean(absolute)), true
}

// newShellSpec derives the scanner language and non-interactive arguments
// from the shell's invoked name.
func newShellSpec(path string) ShellSpec {
	base := strings.ToLower(filepath.Base(path))
	base = strings.TrimSuffix(base, ".exe")
	spec := ShellSpec{Path: path, Language: shellscan.LanguageUnknown, Args: []string{"-c"}}
	switch base {
	case "bash":
		spec.Language = shellscan.LanguageBash
		spec.Args = []string{"--noprofile", "--norc", "-c"}
	case "zsh":
		spec.Language = shellscan.LanguageBash
		spec.Args = []string{"-f", "-c"}
	case "sh", "dash":
		spec.Language = shellscan.LanguagePOSIX
		spec.Args = []string{"-c"}
	case "cmd":
		spec.Args = []string{"/d", "/s", "/c"}
	case "powershell", "pwsh":
		spec.Args = []string{"-NoProfile", "-NonInteractive", "-Command"}
	}
	return spec
}

// InteractiveArgs returns the flags for a user's interactive PTY shell.
// A shell on a terminal is interactive without flags, so the reference's
// terminal starts it bare and the user's startup files (.zshrc, .bashrc)
// load — the prompt, aliases, and PATH the user expects. The shell tool's
// Args stay profile-free: only the terminal is the user's own.
func (s ShellSpec) InteractiveArgs() []string {
	return nil
}

// CommandArgs returns the flags that run command through the shell.
func (s ShellSpec) CommandArgs(command string) []string {
	args := append([]string(nil), s.Args...)
	return append(args, command)
}

// resolveWorkdir resolves the requested directory and requires it to exist.
func resolveWorkdir(env *Env, requested string) (*pathjail.Target, *Error) {
	display := requested
	if display == "" {
		display = env.Jail.SessionDir()
	}
	target, err := env.Jail.Resolve(display)
	if err != nil {
		return nil, invalidWorkdirError(display, err)
	}
	info, err := target.Info()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &Error{
				Type:     "invalid_workdir",
				Message:  fmt.Sprintf("Working directory not found: %s", display),
				Metadata: pathMetadata(display),
			}
		}
		return nil, invalidWorkdirError(display, err)
	}
	if !info.IsDir() {
		return nil, &Error{
			Type:     "invalid_workdir",
			Message:  fmt.Sprintf("%s is not a directory.", display),
			Metadata: pathMetadata(display),
		}
	}
	return target, nil
}

// shellChecks builds OpenCode's checks: the workdir and directory-builtin
// targets as one external-directory group, then one shell check per command.
func shellChecks(env *Env, workdir *pathjail.Target, analysis shellscan.Analysis) ([]permission.Check, []permission.Check) {
	external := make([]permission.Check, 0, 1+len(analysis.Directories))
	seen := map[string]bool{}
	addExternal := func(check permission.Check) {
		if seen[check.Resource] {
			return
		}
		seen[check.Resource] = true
		external = append(external, check)
	}

	if workdir.External {
		addExternal(externalDirectoryCheck(env, workdir))
	}
	for _, candidate := range analysis.Directories {
		target, err := env.Jail.Resolve(candidate.Path)
		if err != nil || !target.External {
			continue
		}
		addExternal(externalDirectoryCheck(env, target))
	}

	commands := make([]permission.Check, 0, len(analysis.Commands))
	for _, command := range analysis.Commands {
		check := permission.Check{
			Action:     permission.ActionShell,
			Resource:   command.Resource,
			Candidates: []string{command.Resource},
		}
		if command.Pattern != "" {
			check.SavedPatterns = []string{command.Pattern}
		}
		commands = append(commands, check)
	}
	return external, commands
}

// externalDirectoryCheck is the external-directory boundary check for one
// resolved path. Its `always` pattern is the enclosing project root, matching
// OpenCode's Project.root save.
func externalDirectoryCheck(env *Env, target *pathjail.Target) permission.Check {
	boundary := externalBoundary(target)
	return permission.Check{
		Action:        permission.ActionExternalDirectory,
		Resource:      boundary,
		Candidates:    []string{boundary},
		FoldCase:      env.Jail.FoldCase(),
		ReasonHint:    permission.ReasonExternalDirectory,
		SavedPatterns: []string{externalSavePattern(target)},
	}
}

// externalSavePattern is the project-root wildcard OpenCode saves for an
// external directory: the nearest enclosing .git or .hg root, or the directory
// itself when neither exists.
func externalSavePattern(target *pathjail.Target) string {
	dir := target.Canonical
	if !target.Exists || !target.IsDir {
		dir = filepath.Dir(target.Canonical)
	}
	for current := dir; ; current = filepath.Dir(current) {
		for _, marker := range []string{".git", ".hg"} {
			if _, err := os.Stat(filepath.Join(current, marker)); err == nil {
				return filepath.ToSlash(current) + "/*"
			}
		}
		parent := filepath.Dir(current)
		if parent == current {
			return filepath.ToSlash(dir) + "/*"
		}
	}
}

// shellApprovalMetadata is the approval sheet's tool metadata.
func shellApprovalMetadata(command, workdir, shell string) (json.RawMessage, *Error) {
	raw, err := json.Marshal(map[string]string{
		"program": command,
		"workdir": workdir,
		"shell":   shell,
	})
	if err != nil {
		return nil, &Error{Type: "internal_error", Message: "The shell tool could not encode its approval metadata."}
	}
	return raw, nil
}

// startBackground launches the command as a session job and returns at once.
// The job outlives the tool call; its completion arrives in the session inbox.
func startBackground(ctx context.Context, env *Env, invocation shellInvocation) (*Result, error) {
	shell, workdir, in := invocation.shell, invocation.workdir, invocation.in
	if err := ctx.Err(); err != nil {
		return nil, &Error{Type: "aborted", Message: "The shell command was cancelled."}
	}
	if env.Jobs == nil {
		return nil, &Error{Type: "internal_error", Message: "Background jobs are not available on this server."}
	}
	// Approval can wait: re-validate the directory the command will start in.
	info, err := workdir.Info()
	if err != nil || !info.IsDir() {
		return nil, &Error{
			Type:     "invalid_workdir",
			Message:  fmt.Sprintf("Working directory %s is no longer a directory.", workdir.Canonical),
			Metadata: pathMetadata(in.Workdir),
		}
	}

	job, err := env.Jobs.Start(jobs.StartRequest{
		SessionID:   env.SessionID,
		WorkspaceID: env.WorkspaceID,
		ToolCallID:  env.CallID,
		Command:     in.Command,
		ShellPath:   shell.Path,
		ShellArgs:   shell.Args,
		Workdir:     workdir.Canonical,
		Env:         invocation.childEnv,
		TimeoutMs:   invocation.timeoutMs,
	})
	if err != nil {
		switch {
		case errors.Is(err, jobs.ErrClosed):
			return nil, &Error{Type: "aborted", Message: "The server is shutting down."}
		default:
			return nil, spawnFailedError(err)
		}
	}

	reportShellProgress(env, map[string]any{
		"shellID": job.ID, "jobID": job.ID, "status": "running", "background": true,
	})
	return backgroundShellResult(invocation, job), nil
}

// reportShellProgress emits a transient shell status update through the
// runtime's per-call progress gate.
func reportShellProgress(env *Env, metadata map[string]any) {
	if env != nil && env.Progress != nil {
		env.Progress(ProgressUpdate{Phase: "status", Metadata: metadata})
	}
}

// backgroundShellResult renders the running acknowledgement returned by both
// background=true shell calls and foreground calls handed off to background.
func backgroundShellResult(invocation shellInvocation, job *jobs.Snapshot) *Result {
	text := fmt.Sprintf("Command moved to the background (job ID: %s).\nOutput is streaming to: %s\nYou will be notified when it completes. Do not poll.",
		job.ID, job.OutputPath)
	metadata := shellResult{
		Command: invocation.in.Command, Workdir: invocation.workdir.Canonical, Shell: invocation.shell.Path,
		JobID: job.ID, OutputPath: job.OutputPath, Status: "running",
	}.metadata()
	return &Result{
		Content:  []protocol.ToolContentPart{{Type: "text", Text: text}},
		Metadata: metadata,
	}
}

// shellChildEnv is the sanitized environment shared by foreground and
// background shell runs.
func shellChildEnv(env *Env) []string {
	agentID := env.AgentID
	if agentID == "" {
		agentID = DefaultAgentID
	}
	return childenv.Build(os.Environ(), childenv.Options{
		BinDirs:     []string{env.SearchBinDir},
		SessionID:   env.SessionID,
		WorkspaceID: env.WorkspaceID,
		AgentID:     agentID,
	})
}

// runShell executes one command after every check allowed it.
func runShell(ctx context.Context, env *Env, invocation shellInvocation) (*Result, error) {
	if mgr, ok := env.Jobs.(ForegroundJobManager); ok {
		return runManagedForeground(ctx, env, invocation, mgr)
	}
	return runDirectForeground(ctx, env, invocation)
}

// runManagedForeground runs a foreground shell through the job manager so a
// session background control can hand off the live process. Until handoff, its
// result, error types, timeout, and interrupt cancellation match runDirectForeground;
// after handoff it returns the running background acknowledgement and the
// durable background notification marker owns completion delivery.
func runManagedForeground(ctx context.Context, env *Env, invocation shellInvocation, mgr ForegroundJobManager) (*Result, error) {
	shell, workdir, in := invocation.shell, invocation.workdir, invocation.in
	timeoutMs := invocation.timeoutMs
	if err := ctx.Err(); err != nil {
		return nil, &Error{Type: "aborted", Message: "The shell command was cancelled."}
	}
	info, err := workdir.Info()
	if err != nil || !info.IsDir() {
		return nil, &Error{
			Type:     "invalid_workdir",
			Message:  fmt.Sprintf("Working directory %s is no longer a directory.", workdir.Canonical),
			Metadata: pathMetadata(in.Workdir),
		}
	}

	started := time.Now()
	job, err := mgr.StartForeground(jobs.StartRequest{
		SessionID:   env.SessionID,
		WorkspaceID: env.WorkspaceID,
		ToolCallID:  env.CallID,
		Command:     in.Command,
		ShellPath:   shell.Path,
		ShellArgs:   shell.Args,
		Workdir:     workdir.Canonical,
		Env:         invocation.childEnv,
		TimeoutMs:   timeoutMs,
	})
	if err != nil {
		switch {
		case errors.Is(err, jobs.ErrClosed):
			return nil, &Error{Type: "aborted", Message: "The server is shutting down."}
		default:
			return nil, spawnFailedError(err)
		}
	}

	reportShellProgress(env, map[string]any{
		"shellID": job.ID, "jobID": job.ID, "status": "running", "background": false,
	})
	finished, backgrounded, blockErr := mgr.Block(ctx, env.SessionID, job.ID)
	if backgrounded {
		reportShellProgress(env, map[string]any{
			"shellID": job.ID, "jobID": job.ID, "status": "running", "background": true,
		})
		return backgroundShellResult(invocation, finished), nil
	}
	if blockErr != nil {
		duration := time.Since(started).Milliseconds()
		return nil, &Error{
			Type:    "aborted",
			Message: "The shell command was cancelled.",
			Metadata: shellResult{
				Command: in.Command, Workdir: workdir.Canonical, Shell: shell.Path,
				OutputBytes: 0, DurationMs: duration,
			}.metadata(),
		}
	}

	normalized := ""
	if finished.OutputPath != "" {
		if file, openErr := os.Open(finished.OutputPath); openErr == nil {
			raw, _ := io.ReadAll(io.LimitReader(file, maxShellCapture))
			_ = file.Close()
			normalized = string(raw)
		}
	}
	duration := finished.EndedMs - finished.StartedMs
	if duration < 0 {
		duration = time.Since(started).Milliseconds()
	}

	exitCode, signal := finished.ExitCode, finished.Signal
	if finished.TimedOut {
		// Our own SIGTERM is not the command's exit condition.
		exitCode, signal = nil, ""
	}
	output, outputPath, truncated := formatShellOutput(env, invocation.childEnv, normalized, finished.TimedOut, timeoutMs, signal, exitCode)

	metadata := shellResult{
		Command: in.Command, Workdir: workdir.Canonical, Shell: shell.Path,
		ExitCode: exitCode, Signal: signal, TimedOut: finished.TimedOut,
		Truncated: truncated, OutputPath: outputPath, OutputBytes: len(normalized), DurationMs: duration,
	}.metadata()

	if finished.Status == jobs.StatusCancelled {
		return nil, &Error{Type: "aborted", Message: "The shell command was cancelled.", Metadata: metadata}
	}
	if !finished.TimedOut {
		switch {
		case signal != "":
			return nil, &Error{Type: "shell_signal", Message: output, Metadata: metadata}
		case exitCode == nil:
			return nil, &Error{Type: "shell_failed", Message: output, Metadata: metadata}
		}
	}
	return &Result{
		Content:  []protocol.ToolContentPart{{Type: "text", Text: output}},
		Metadata: metadata,
	}, nil
}

// runDirectForeground is the standalone foreground shell runner used when no
// foreground-capable job manager is attached.
func runDirectForeground(ctx context.Context, env *Env, invocation shellInvocation) (*Result, error) {
	shell, workdir, in := invocation.shell, invocation.workdir, invocation.in
	timeoutMs := invocation.timeoutMs
	if err := ctx.Err(); err != nil {
		return nil, &Error{Type: "aborted", Message: "The shell command was cancelled."}
	}
	// Approval can wait: re-validate the directory the command will start in.
	info, err := workdir.Info()
	if err != nil || !info.IsDir() {
		return nil, &Error{
			Type:     "invalid_workdir",
			Message:  fmt.Sprintf("Working directory %s is no longer a directory.", workdir.Canonical),
			Metadata: pathMetadata(in.Workdir),
		}
	}

	command := exec.Command(shell.Path, append(append([]string(nil), shell.Args...), in.Command)...)
	command.Dir = workdir.Canonical
	command.Env = invocation.childEnv
	procgroup.Configure(command)

	readEnd, writeEnd, pipeErr := os.Pipe()
	if pipeErr != nil {
		return nil, spawnFailedError(pipeErr)
	}
	command.Stdout = writeEnd
	command.Stderr = writeEnd
	command.Stdin = nil

	started := time.Now()
	if err := command.Start(); err != nil {
		_ = readEnd.Close()
		_ = writeEnd.Close()
		return nil, spawnFailedError(err)
	}
	_ = writeEnd.Close()
	// Unmanaged foreground runs have no job record; the call ID names the run.
	reportShellProgress(env, map[string]any{
		"shellID": env.CallID, "status": "running", "background": false,
	})

	capture := newCaptureBuffer(maxShellCapture)
	readDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(capture, readEnd)
		_ = readEnd.Close()
		close(readDone)
	}()
	waitDone := make(chan error, 1)
	go func() {
		waitDone <- command.Wait()
	}()

	timedOut, cancelled, waited := waitForShell(ctx, command, waitDone, timeoutMs)
	duration := time.Since(started).Milliseconds()

	// A grandchild may still hold the write end; never hang on it.
	select {
	case <-readDone:
	case <-time.After(shellDrainGrace):
		_ = readEnd.Close()
		<-readDone
	}

	exitCode, signal := shellExit(waited)
	if timedOut {
		// Our own SIGTERM is not the command's exit condition.
		exitCode, signal = nil, ""
	}
	// A command killed by a signal may have left children behind; end the
	// group before reporting the failure.
	if !timedOut && !cancelled && signal != "" {
		procgroup.Kill(command, procgroup.KillGrace)
	}

	if cancelled {
		return nil, &Error{
			Type:    "aborted",
			Message: "The shell command was cancelled.",
			Metadata: shellResult{
				Command: in.Command, Workdir: workdir.Canonical, Shell: shell.Path,
				TimedOut: false, Truncated: false, OutputBytes: capture.Len(), DurationMs: duration,
			}.metadata(),
		}
	}

	normalized := normalizedShellOutput(capture.Bytes(), capture.Overflow())

	output, outputPath, truncated := formatShellOutput(env, invocation.childEnv, normalized, timedOut, timeoutMs, signal, exitCode)

	metadata := shellResult{
		Command: in.Command, Workdir: workdir.Canonical, Shell: shell.Path,
		ExitCode: exitCode, Signal: signal, TimedOut: timedOut, Truncated: truncated,
		OutputPath: outputPath, OutputBytes: len(normalized), DurationMs: duration,
	}.metadata()

	if !timedOut {
		switch {
		case signal != "":
			return nil, &Error{Type: "shell_signal", Message: output, Metadata: metadata}
		case waited != nil && exitCode == nil:
			return nil, &Error{Type: "shell_failed", Message: output, Metadata: metadata}
		}
	}
	return &Result{
		Content:  []protocol.ToolContentPart{{Type: "text", Text: output}},
		Metadata: metadata,
	}, nil
}

// waitForShell waits for the process, its timeout, or an interrupt. A timeout
// or an interrupt terminates the whole process group.
func waitForShell(ctx context.Context, command *exec.Cmd, waitDone <-chan error, timeoutMs int64) (timedOut, cancelled bool, waitErr error) {
	if timeoutMs <= 0 {
		select {
		case waitErr = <-waitDone:
			return false, false, waitErr
		case <-ctx.Done():
			procgroup.Kill(command, procgroup.KillGrace)
			return false, true, <-waitDone
		}
	}
	timer := time.NewTimer(time.Duration(timeoutMs) * time.Millisecond)
	defer timer.Stop()
	select {
	case waitErr = <-waitDone:
		return false, false, waitErr
	case <-timer.C:
		procgroup.Kill(command, procgroup.KillGrace)
		return true, false, <-waitDone
	case <-ctx.Done():
		procgroup.Kill(command, procgroup.KillGrace)
		return false, true, <-waitDone
	}
}

// shellExit returns the exit code and signal name of a finished process.
func shellExit(waitErr error) (*int, string) {
	if waitErr == nil {
		code := 0
		return &code, ""
	}
	var exitErr *exec.ExitError
	if !errors.As(waitErr, &exitErr) || exitErr.ProcessState == nil {
		return nil, ""
	}
	if name, ok := procgroup.SignalName(exitErr.ProcessState); ok {
		return nil, name
	}
	code := exitErr.ExitCode()
	if code < 0 {
		return nil, ""
	}
	return &code, ""
}

// shellResult is the result metadata shape from the core-tool contract.
type shellResult struct {
	Command     string
	Workdir     string
	Shell       string
	ExitCode    *int
	Signal      string
	TimedOut    bool
	Truncated   bool
	OutputPath  string
	OutputBytes int
	DurationMs  int64
	JobID       string
	Status      string
}

// metadata encodes the optional fields only when they are set.
func (r shellResult) metadata() json.RawMessage {
	metadata := map[string]any{
		"command":     r.Command,
		"workdir":     r.Workdir,
		"shell":       r.Shell,
		"timedOut":    r.TimedOut,
		"truncated":   r.Truncated,
		"outputBytes": r.OutputBytes,
		"durationMs":  r.DurationMs,
	}
	if r.ExitCode != nil {
		metadata["exitCode"] = *r.ExitCode
	}
	if r.Signal != "" {
		metadata["signal"] = r.Signal
	}
	if r.OutputPath != "" {
		metadata["outputPath"] = r.OutputPath
	}
	if r.JobID != "" {
		metadata["jobID"] = r.JobID
	}
	if r.Status != "" {
		metadata["status"] = r.Status
	}
	raw, err := json.Marshal(metadata)
	if err != nil {
		return nil
	}
	return raw
}

// shellTimeoutNotice is the model-facing retry hint appended to a timed-out
// shell result (OpenCode V2 shell.ts:198-230, alignment #18).
func shellTimeoutNotice(timeoutMs int64) string {
	return fmt.Sprintf(
		"Command exceeded timeout of %d ms. Retry with a larger timeout if the command is expected to take longer. Before retrying, check why it timed out: if it hung on interactive input, searched or wrote excessively, or ran unbounded work, narrow it or make it non-interactive first instead of only increasing the timeout.",
		timeoutMs,
	)
}

// formatShellOutput renders one completed foreground shell run's model-facing
// text: exit code or timeout on the first line, explicit empty-output text,
// PATH guidance on exit 127, and head+tail truncation with full spill to disk.
func formatShellOutput(env *Env, childEnv []string, output string, timedOut bool, timeoutMs int64, signal string, exitCode *int) (string, string, bool) {
	body := strings.TrimRight(output, "\n")
	header, extra := "", ""
	switch {
	case timedOut:
		header = fmt.Sprintf("Timed out after %d ms (process group terminated)", timeoutMs)
		extra = shellTimeoutNotice(timeoutMs)
	case signal != "":
		header = "Killed by " + signal
	case exitCode != nil && *exitCode != 0:
		header = fmt.Sprintf("Exit code: %d", *exitCode)
		if *exitCode == 127 {
			extra = "Hint: exit code 127 usually means a command was not found. Check the command name and PATH (" +
				shellPathSummary(childEnv) + "); install the missing dependency or invoke it by an absolute path."
		}
	}

	join := func(parts ...string) string {
		nonEmpty := make([]string, 0, len(parts))
		for _, part := range parts {
			if part != "" {
				nonEmpty = append(nonEmpty, part)
			}
		}
		return strings.Join(nonEmpty, "\n")
	}
	var full string
	if header != "" && body == "" {
		full = join(header, "(command produced no output)", extra)
	} else {
		full = join(header, body, extra)
	}
	if full == "" {
		full = "Command ran successfully with exit code 0 and produced no output."
	} else if strings.HasSuffix(output, "\n") && !strings.HasSuffix(full, "\n") {
		// Keep the trailing newline so spilled line numbers match the original.
		full += "\n"
	}

	maxLines, maxBytes := outputCaps(env)
	// Pin the status header outside the head+tail window so line 1 is always
	// the status line, even when output is heavily truncated.
	if header != "" {
		rest := strings.TrimPrefix(strings.TrimPrefix(full, header), "\n")
		budgetLines, budgetBytes := maxLines-1, maxBytes-len(header)-1
		if rest == "" {
			return full, "", false
		}
		if budgetLines >= 2 && budgetBytes >= 64 {
			if countLines(rest) <= budgetLines && len(rest) <= budgetBytes {
				return full, "", false
			}
			outputPath := spillToolOutput(env.ToolOutputDir, env.CallID, full)
			bounded, _ := boundShellHeadTail(rest, budgetLines, budgetBytes, outputPath)
			return header + "\n" + bounded, outputPath, true
		}
	}
	if countLines(full) <= maxLines && len(full) <= maxBytes {
		return full, "", false
	}
	outputPath := spillToolOutput(env.ToolOutputDir, env.CallID, full)
	out, truncated := boundShellHeadTail(full, maxLines, maxBytes, outputPath)
	return out, outputPath, truncated
}

// shellPathSummary lists up to the first five PATH directories (bounded to
// 240 bytes) so a 127 error tells the model where commands were looked up.
func shellPathSummary(childEnv []string) string {
	pathVal := ""
	for _, entry := range childEnv {
		if strings.HasPrefix(entry, "PATH=") {
			pathVal = strings.TrimPrefix(entry, "PATH=")
			break
		}
	}
	dirs := filepath.SplitList(pathVal)
	if len(dirs) == 0 {
		return "PATH unset"
	}
	if len(dirs) > 5 {
		dirs = dirs[:5]
	}
	joined := strings.Join(dirs, string(os.PathListSeparator))
	if len(joined) > 240 {
		joined = joined[:240] + "..."
	}
	return joined
}

// spawnFailedError is the documented failure for a shell that cannot start.
func spawnFailedError(err error) *Error {
	return &Error{
		Type:    "spawn_failed",
		Message: fmt.Sprintf("Unable to start the shell: %v", err),
	}
}

// invalidWorkdirError is the failure for an unusable working directory.
func invalidWorkdirError(display string, err error) *Error {
	return &Error{
		Type:     "invalid_workdir",
		Message:  fmt.Sprintf("Invalid working directory %s: %v", display, err),
		Metadata: pathMetadata(display),
	}
}
