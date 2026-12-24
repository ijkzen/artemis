package tool

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/procgroup"
	"github.com/ijkzen/artemis/internal/searchbin"
	"github.com/ijkzen/artemis/internal/shelltext"
)

// Search limits from OpenCode V2's FileSystem contract. limit above
// maxSearchLimit is clamped, like read's line limit.
const (
	defaultSearchLimit    = 100
	maxSearchLimit        = 2000
	searchTimeout         = 30 * time.Second
	maxRgStderrBytes      = 8 * 1024
	maxRgLineBytes        = 4 << 20
	maxSearchTextBytes    = 50 * 1024
	searchTextFooterBytes = 256
)

type rgOutcome struct {
	Code         int
	Stderr       string
	StoppedEarly bool
}

// runRipgrep executes the bundled ripgrep directly (never through a shell) in
// cwd, streaming non-empty stdout lines to onLine. onLine returns stop=true to
// end the run early once enough results have been observed. Process groups and
// the sanitized child environment match shell runs, and a 30s timeout bounds
// the child.
func runRipgrep(ctx context.Context, env *Env, cwd string, args []string, onLine func([]byte) (bool, error)) (rgOutcome, error) {
	binPath, err := ripgrepBinary(env)
	if err != nil {
		return rgOutcome{}, err
	}
	if err := ctx.Err(); err != nil {
		return rgOutcome{}, err
	}

	cmd := exec.Command(binPath, args...)
	cmd.Dir = cwd
	cmd.Env = shellChildEnv(env)
	cmd.Stdin = nil
	procgroup.Configure(cmd)

	// Explicit pipes (like shell.go) keep Wait from closing the parent's read
	// descriptors before the stderr goroutine has drained rg's error text.
	stdout, stdoutWrite, err := os.Pipe()
	if err != nil {
		return rgOutcome{}, searchStartError(err)
	}
	stderrPipe, stderrWrite, err := os.Pipe()
	if err != nil {
		_ = stdout.Close()
		_ = stdoutWrite.Close()
		return rgOutcome{}, searchStartError(err)
	}
	cmd.Stdout = stdoutWrite
	cmd.Stderr = stderrWrite
	stderrCapture := newCaptureBuffer(maxRgStderrBytes)

	runCtx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()

	if err := cmd.Start(); err != nil {
		_ = stdout.Close()
		_ = stdoutWrite.Close()
		_ = stderrPipe.Close()
		_ = stderrWrite.Close()
		return rgOutcome{}, searchStartError(err)
	}
	_ = stdoutWrite.Close()
	_ = stderrWrite.Close()

	stderrDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(stderrCapture, stderrPipe)
		_ = stderrPipe.Close()
		close(stderrDone)
	}()

	watchDone := make(chan struct{})
	watchExited := make(chan struct{})
	go func() {
		defer close(watchExited)
		select {
		case <-runCtx.Done():
			procgroup.Kill(cmd, procgroup.KillGrace)
		case <-watchDone:
		}
	}()

	stoppedEarly := false
	var visitErr error
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), maxRgLineBytes)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		stop, lineErr := onLine(line)
		if lineErr != nil {
			visitErr = lineErr
			stoppedEarly = true
			killSearchProcess(cmd)
			break
		}
		if stop {
			stoppedEarly = true
			killSearchProcess(cmd)
			break
		}
	}
	scanErr := scanner.Err()
	if scanErr != nil && !stoppedEarly {
		stoppedEarly = true
		killSearchProcess(cmd)
	}

	waitErr := cmd.Wait()
	close(watchDone)
	<-watchExited
	_ = stdout.Close()
	select {
	case <-stderrDone:
	case <-time.After(procgroup.DrainGrace):
		_ = stderrPipe.Close()
		<-stderrDone
	}
	stderrText := strings.TrimSpace(shelltext.Normalize(stderrCapture.Bytes()))
	code, signal := shellExit(waitErr)

	if ctxErr := ctx.Err(); ctxErr != nil {
		return rgOutcome{}, ctxErr
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return rgOutcome{}, &Error{
			Type:    "search_timeout",
			Message: "Search timed out after 30 seconds. Consider using a more specific path or pattern.",
		}
	}
	if visitErr != nil {
		var toolErr *Error
		if errors.As(visitErr, &toolErr) {
			return rgOutcome{}, toolErr
		}
		return rgOutcome{}, &Error{Type: "search_failed", Message: "Search failed while reading ripgrep output."}
	}
	if scanErr != nil && !errors.Is(scanErr, os.ErrClosed) {
		return rgOutcome{}, &Error{
			Type:    "search_failed",
			Message: fmt.Sprintf("Unable to read search output from ripgrep: %s", boundedSearchReason(scanErr.Error())),
		}
	}
	if stoppedEarly {
		return rgOutcome{Code: 0, Stderr: stderrText, StoppedEarly: true}, nil
	}
	if signal != "" || code == nil {
		return rgOutcome{}, &Error{
			Type:    "search_failed",
			Message: "ripgrep failed" + stderrSuffix(stderrText),
		}
	}
	if *code != 0 && *code != 1 && *code != 2 {
		return rgOutcome{}, &Error{
			Type:    "search_failed",
			Message: "ripgrep failed" + stderrSuffix(stderrText),
		}
	}
	return rgOutcome{Code: *code, Stderr: stderrText}, nil
}

func killSearchProcess(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	procgroup.Kill(cmd, 0)
}

func ripgrepBinary(env *Env) (string, error) {
	if env == nil || env.SearchBinDir == "" {
		return "", &Error{
			Type:    "search_unavailable",
			Message: "Bundled ripgrep is not available on this server. Use shell with an installed rg instead.",
		}
	}
	bin := filepath.Join(env.SearchBinDir, searchbin.LinkName(runtime.GOOS))
	info, err := os.Stat(bin)
	if err != nil || !info.Mode().IsRegular() {
		return "", &Error{
			Type:    "search_unavailable",
			Message: "Bundled ripgrep is not installed in the server's search binary directory.",
		}
	}
	return bin, nil
}

func searchStartError(err error) error {
	return &Error{
		Type:    "search_failed",
		Message: fmt.Sprintf("Could not start bundled ripgrep: %s", boundedSearchReason(err.Error())),
	}
}

func isInvalidRegexStderr(stderr string) bool {
	return strings.Contains(stderr, "regex parse error") || strings.Contains(stderr, "error parsing regex")
}

func isInvalidGlobStderr(stderr string) bool {
	return strings.Contains(stderr, "error parsing glob")
}

func boundedSearchReason(reason string) string {
	reason = strings.TrimSpace(reason)
	runes := []rune(reason)
	if len(runes) > 500 {
		reason = string(runes[:500]) + "..."
	}
	return reason
}

func stderrSuffix(stderr string) string {
	if stderr == "" {
		return "."
	}
	return ": " + boundedSearchReason(stderr)
}

// normalizeSearchRel converts a path emitted by ripgrep inside cwd to a clean
// slash-separated relative path.
func normalizeSearchRel(value string) string {
	value = strings.ReplaceAll(value, `\`, "/")
	for strings.HasPrefix(value, "./") {
		value = value[2:]
	}
	value = strings.TrimLeft(value, "/")
	if value == "" {
		return "."
	}
	return value
}
