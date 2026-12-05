// Package command expands a server-side command template into a prompt.
//
// Expansion is a pure text operation plus permission-gated shell blocks. The
// template is parsed once, before any argument is substituted, so user
// arguments cannot introduce a new shell block. Supported forms are
// $ARGUMENTS, positional $1..$N placeholders, and the appended-arguments rule:
// when the template has no placeholder, the arguments follow the template as a
// separate paragraph.
package command

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/protocol"
)

// Expansion errors, matched with errors.Is.
var (
	// ErrUnterminated reports a shell block with no closing backtick.
	ErrUnterminated = errors.New("command: unterminated shell block")
	// ErrShellUnavailable reports a shell block without a gate or runner. It
	// fails closed.
	ErrShellUnavailable = errors.New("command: shell blocks are unavailable")
)

// MaxShellOutput bounds one shell block's contribution to the prompt.
const MaxShellOutput = 64 << 10

// Gate decides a shell block before it runs. *permission.Gate satisfies it.
type Gate interface {
	Authorize(ctx context.Context, req permission.Request) error
}

// ShellRunner runs one permission-approved shell block and returns its output.
type ShellRunner interface {
	Run(ctx context.Context, command string) (string, error)
}

// Options configures one expansion.
type Options struct {
	Arguments   string
	SessionID   string
	WorkspaceID string
	// ToolCallID names the call a shell block's permission ask belongs to. A
	// block is not a model tool call, so an empty or invalid value mints a
	// fresh call_ ID for every block: the wire schema requires the ask to
	// carry a valid ID.
	ToolCallID string
	Gate       Gate
	RunShell   ShellRunner
}

// segment is one piece of a parsed template.
type segment struct {
	text  string
	shell bool
}

// Expand expands template with opts.Arguments.
func Expand(ctx context.Context, template string, opts Options) (string, error) {
	segments, err := parseTemplate(template)
	if err != nil {
		return "", err
	}
	positional := splitArguments(opts.Arguments)
	hasPlaceholder := false
	var body strings.Builder
	for _, segment := range segments {
		if segment.shell {
			output, err := runBlock(ctx, segment.text, opts)
			if err != nil {
				return "", err
			}
			body.WriteString(output)
			continue
		}
		text, replaced := substitute(segment.text, opts.Arguments, positional)
		hasPlaceholder = hasPlaceholder || replaced
		body.WriteString(text)
	}
	expanded := body.String()
	if !hasPlaceholder && strings.TrimSpace(opts.Arguments) != "" {
		expanded = strings.TrimRight(expanded, "\n") + "\n\n" + strings.TrimSpace(opts.Arguments)
	}
	return expanded, nil
}

// parseTemplate splits a template into literal text and shell blocks. A block
// is written !`command`; it is parsed before substitution, so an argument can
// never become a block.
func parseTemplate(template string) ([]segment, error) {
	var segments []segment
	for index := 0; index < len(template); {
		start := strings.Index(template[index:], "!`")
		if start < 0 {
			segments = append(segments, segment{text: template[index:]})
			break
		}
		start += index
		if start > index {
			segments = append(segments, segment{text: template[index:start]})
		}
		commandStart := start + 2
		end := strings.IndexByte(template[commandStart:], '`')
		if end < 0 {
			return nil, ErrUnterminated
		}
		segments = append(segments, segment{text: template[commandStart : commandStart+end], shell: true})
		index = commandStart + end + 1
	}
	return segments, nil
}

// runBlock asks the gate and then runs one shell block.
func runBlock(ctx context.Context, shellCommand string, opts Options) (string, error) {
	shellCommand = strings.TrimSpace(shellCommand)
	if shellCommand == "" {
		return "", nil
	}
	if opts.Gate == nil || opts.RunShell == nil {
		return "", ErrShellUnavailable
	}
	// Every permission ask must name a call with a prefixed ID, and a command
	// block has no model tool call to borrow one from. Mint one per block so a
	// client can always list and answer the ask.
	callID := opts.ToolCallID
	if !protocol.ValidID(callID) {
		callID = protocol.NewID(protocol.PrefixToolCall)
	}
	if err := opts.Gate.Authorize(ctx, permission.Request{
		SessionID:   opts.SessionID,
		WorkspaceID: opts.WorkspaceID,
		ToolCallID:  callID,
		Tool:        "command",
		Checks: []permission.Check{{
			Action:   permission.ActionShell,
			Resource: shellCommand,
		}},
	}); err != nil {
		return "", fmt.Errorf("command: shell block %q was not approved: %w", shellCommand, err)
	}
	output, err := opts.RunShell.Run(ctx, shellCommand)
	if err != nil {
		return "", fmt.Errorf("command: shell block %q failed: %w", shellCommand, err)
	}
	output = strings.TrimRight(output, "\r\n")
	if len(output) > MaxShellOutput {
		output = output[:MaxShellOutput] + "\n[truncated]"
	}
	return output, nil
}

// substitute replaces $ARGUMENTS and $1..$N in one text segment. A backslash
// before the dollar keeps it literal. It reports whether any placeholder was
// present, even when the replacement is empty.
func substitute(text, arguments string, positional []string) (string, bool) {
	var body strings.Builder
	replaced := false
	for index := 0; index < len(text); {
		if text[index] == '\\' && index+1 < len(text) && text[index+1] == '$' {
			body.WriteByte('$')
			index += 2
			continue
		}
		if text[index] != '$' {
			body.WriteByte(text[index])
			index++
			continue
		}
		if strings.HasPrefix(text[index+1:], "ARGUMENTS") {
			after := index + 1 + len("ARGUMENTS")
			if after == len(text) || !isWordByte(text[after]) {
				body.WriteString(arguments)
				replaced = true
				index = after
				continue
			}
		}
		if index+1 < len(text) && text[index+1] >= '0' && text[index+1] <= '9' {
			end := index + 1
			for end < len(text) && text[end] >= '0' && text[end] <= '9' {
				end++
			}
			number := 0
			for _, digit := range text[index+1 : end] {
				number = number*10 + int(digit-'0')
			}
			if number > 0 && number <= len(positional) {
				body.WriteString(positional[number-1])
			}
			replaced = true
			index = end
			continue
		}
		body.WriteByte('$')
		index++
	}
	return body.String(), replaced
}

func isWordByte(value byte) bool {
	return value == '_' || (value >= 'a' && value <= 'z') ||
		(value >= 'A' && value <= 'Z') || (value >= '0' && value <= '9')
}

// splitArguments splits an argument string into shell-like words. Single and
// double quotes group words; a backslash escapes the next character outside
// single quotes. An unterminated quote takes the rest of the string.
func splitArguments(arguments string) []string {
	var (
		words   []string
		current strings.Builder
		inWord  bool
		quote   byte
	)
	flush := func() {
		if inWord {
			words = append(words, current.String())
			current.Reset()
			inWord = false
		}
	}
	for index := 0; index < len(arguments); index++ {
		char := arguments[index]
		if quote != 0 {
			if char == quote {
				quote = 0
				inWord = true
				continue
			}
			if char == '\\' && quote == '"' && index+1 < len(arguments) {
				index++
				current.WriteByte(arguments[index])
				inWord = true
				continue
			}
			current.WriteByte(char)
			inWord = true
			continue
		}
		switch char {
		case ' ', '\t', '\n', '\r':
			flush()
		case '\'', '"':
			quote = char
			inWord = true
		case '\\':
			if index+1 < len(arguments) {
				index++
				current.WriteByte(arguments[index])
				inWord = true
			}
		default:
			current.WriteByte(char)
			inWord = true
		}
	}
	flush()
	return words
}
