package command_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/command"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/protocol"
)

type fakeGate struct {
	requests []permission.Request
	err      error
}

func (g *fakeGate) Authorize(_ context.Context, req permission.Request) error {
	g.requests = append(g.requests, req)
	return g.err
}

type fakeRunner struct {
	commands []string
	output   map[string]string
	err      error
}

func (r *fakeRunner) Run(_ context.Context, shellCommand string) (string, error) {
	r.commands = append(r.commands, shellCommand)
	if r.err != nil {
		return "", r.err
	}
	return r.output[shellCommand], nil
}

func expand(t *testing.T, template, arguments string, opts command.Options) (string, error) {
	t.Helper()
	opts.Arguments = arguments
	return command.Expand(context.Background(), template, opts)
}

func TestArgumentsPlaceholderIsReplaced(t *testing.T) {
	t.Parallel()

	text, err := expand(t, "Review $ARGUMENTS carefully.", "src/main.go", command.Options{})
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if got, want := text, "Review src/main.go carefully."; got != want {
		t.Errorf("expansion = %q, want %q", got, want)
	}
}

func TestPositionalPlaceholders(t *testing.T) {
	t.Parallel()

	text, err := expand(t, "Compare $1 with $2 and $3.", `one "two words"`, command.Options{})
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if got, want := text, "Compare one with two words and ."; got != want {
		t.Errorf("expansion = %q, want %q", got, want)
	}
}

func TestArgumentsAreAppendedWhenNoPlaceholderExists(t *testing.T) {
	t.Parallel()

	text, err := expand(t, "Run the full test suite.", "pkg/...", command.Options{})
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if got, want := text, "Run the full test suite.\n\npkg/..."; got != want {
		t.Errorf("expansion = %q, want %q", got, want)
	}
}

func TestEmptyArgumentsAreNotAppended(t *testing.T) {
	t.Parallel()

	text, err := expand(t, "Run the full test suite.", "  ", command.Options{})
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if got, want := text, "Run the full test suite."; got != want {
		t.Errorf("expansion = %q, want %q", got, want)
	}
}

func TestEscapedPlaceholderStaysLiteral(t *testing.T) {
	t.Parallel()

	text, err := expand(t, `Write \$ARGUMENTS literally.`, "x", command.Options{})
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if got, want := text, "Write $ARGUMENTS literally.\n\nx"; got != want {
		t.Errorf("expansion = %q, want %q", got, want)
	}
}

func TestShellBlockIsPermissionGatedAndReplaced(t *testing.T) {
	t.Parallel()

	gate := &fakeGate{}
	runner := &fakeRunner{output: map[string]string{"git ls-files": "a.go\nb.go\n"}}
	text, err := expand(t, "Files:\n!`git ls-files`\nEnd.", "", command.Options{
		SessionID:   "ses_1",
		WorkspaceID: "ws_1",
		Gate:        gate,
		RunShell:    runner,
	})
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if got, want := text, "Files:\na.go\nb.go\nEnd."; got != want {
		t.Errorf("expansion = %q, want %q", got, want)
	}
	if len(gate.requests) != 1 {
		t.Fatalf("gate requests = %d, want one", len(gate.requests))
	}
	check := gate.requests[0].Checks[0]
	if check.Action != permission.ActionShell || check.Resource != "git ls-files" {
		t.Errorf("check = %+v, want a shell check for the block", check)
	}
	if got, want := strings.Join(runner.commands, ","), "git ls-files"; got != want {
		t.Errorf("ran %q, want %q", got, want)
	}
}

func TestEveryShellBlockAskCarriesACallID(t *testing.T) {
	t.Parallel()

	gate := &fakeGate{}
	runner := &fakeRunner{output: map[string]string{"first": "1", "second": "2"}}
	if _, err := expand(t, "!`first` !`second`", "", command.Options{
		Gate: gate, RunShell: runner,
	}); err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if len(gate.requests) != 2 {
		t.Fatalf("gate requests = %d, want one per block", len(gate.requests))
	}
	seen := map[string]bool{}
	for _, request := range gate.requests {
		if !protocol.ValidID(request.ToolCallID) || !strings.HasPrefix(request.ToolCallID, protocol.PrefixToolCall) {
			t.Errorf("toolCallID = %q, want a call_ ID", request.ToolCallID)
		}
		if seen[request.ToolCallID] {
			t.Errorf("toolCallID %q reused across blocks, want one per block", request.ToolCallID)
		}
		seen[request.ToolCallID] = true
	}
}

func TestAnExplicitToolCallIDIsPreserved(t *testing.T) {
	t.Parallel()

	gate := &fakeGate{}
	runner := &fakeRunner{output: map[string]string{"ok": "ok"}}
	callID := protocol.NewID(protocol.PrefixToolCall)
	if _, err := expand(t, "!`ok`", "", command.Options{
		ToolCallID: callID, Gate: gate, RunShell: runner,
	}); err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if got := gate.requests[0].ToolCallID; got != callID {
		t.Errorf("toolCallID = %q, want the caller's %q", got, callID)
	}
}

func TestRejectedShellBlockDoesNotRun(t *testing.T) {
	t.Parallel()

	gate := &fakeGate{err: errors.New("denied")}
	runner := &fakeRunner{}
	_, err := expand(t, "!`rm -rf /`", "", command.Options{Gate: gate, RunShell: runner})
	if err == nil {
		t.Fatal("Expand succeeded, want the rejected block to fail")
	}
	if len(runner.commands) != 0 {
		t.Errorf("ran %v, want nothing after a rejection", runner.commands)
	}
}

func TestArgumentsCannotInjectAShellBlock(t *testing.T) {
	t.Parallel()

	gate := &fakeGate{}
	runner := &fakeRunner{output: map[string]string{"echo fixed": "fixed"}}
	text, err := expand(t, "!`echo fixed`\n$ARGUMENTS", "!`evil`", command.Options{Gate: gate, RunShell: runner})
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if got, want := text, "fixed\n!`evil`"; got != want {
		t.Errorf("expansion = %q, want %q", got, want)
	}
	if got, want := strings.Join(runner.commands, ","), "echo fixed"; got != want {
		t.Errorf("ran %q, want only the template's own block", got)
	}
}

func TestUnterminatedShellBlockFails(t *testing.T) {
	t.Parallel()

	if _, err := expand(t, "before !`unterminated", "", command.Options{
		Gate: &fakeGate{}, RunShell: &fakeRunner{},
	}); err == nil {
		t.Fatal("Expand succeeded, want an unterminated block error")
	}
}

func TestShellBlockWithoutGateFailsClosed(t *testing.T) {
	t.Parallel()

	if _, err := expand(t, "!`echo hi`", "", command.Options{RunShell: &fakeRunner{}}); err == nil {
		t.Fatal("Expand succeeded, want a missing gate to fail closed")
	}
}

func TestShellFailureFailsTheExpansion(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{err: errors.New("boom")}
	if _, err := expand(t, "!`false`", "", command.Options{Gate: &fakeGate{}, RunShell: runner}); err == nil {
		t.Fatal("Expand succeeded, want a shell failure")
	}
}
