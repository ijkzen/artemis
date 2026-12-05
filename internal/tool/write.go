package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/protocol"
)

// maxWriteContent is the model-supplied content cap from the core-tool
// contract.
const maxWriteContent = 1 << 20

// Write is the write tool: it creates or overwrites a UTF-8 text file behind
// read-before-write, with BOM and line-ending preservation.
type Write struct{}

// Name implements Tool.
func (*Write) Name() string { return "write" }

// Description implements Tool.
func (*Write) Description() string {
	return "Write a UTF-8 text file, creating it or overwriting it. Missing parent " +
		"directories are created. An existing file must have been read in this " +
		"session first; a blind overwrite fails with read_before_write. Use edit for " +
		"partial changes."
}

// InputSchema implements Tool.
func (*Write) InputSchema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "path":    {"type": "string", "minLength": 1, "description": "File to write, resolved against the session directory. Absolute paths and a leading ~ are accepted."},
    "content": {"type": "string", "description": "Full UTF-8 file content, at most 1 MiB and without NUL bytes."}
  },
  "required": ["path", "content"]
}`)
}

type writeInput struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

type writePayload struct {
	Path    *string `json:"path"`
	Content *string `json:"content"`
}

// parseWriteInput decodes and validates the strict input shape.
func parseWriteInput(input json.RawMessage) (writeInput, *Error) {
	var in writeInput
	if len(input) == 0 {
		return in, invalidInput("write", "input must be a JSON object")
	}
	var payload writePayload
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return in, invalidInput("write", "%v", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return in, invalidInput("write", "unexpected trailing data")
	}
	if payload.Path == nil {
		return in, invalidInput("write", "path is required")
	}
	if payload.Content == nil {
		return in, invalidInput("write", "content is required")
	}
	in = writeInput{Path: *payload.Path, Content: *payload.Content}
	switch {
	case in.Path == "":
		return in, invalidInput("write", "path is required")
	case len(in.Path) > maxPathLen:
		return in, invalidInput("write", "path is longer than %d bytes", maxPathLen)
	case strings.ContainsRune(in.Path, 0):
		return in, invalidInput("write", "path contains a NUL byte")
	}
	if len(in.Content) > maxWriteContent {
		return in, &Error{Type: "content_too_large", Message: "Content is larger than 1 MiB."}
	}
	if strings.ContainsRune(in.Content, 0) {
		return in, &Error{Type: "content_not_text", Message: "Content contains a NUL byte; write only handles UTF-8 text."}
	}
	return in, nil
}

// Prepare implements Tool. It validates input, enforces read-before-write
// before the permission request, and builds the diff preview the ask shows.
func (w *Write) Prepare(input json.RawMessage, env *Env) (*Plan, error) {
	in, inputErr := parseWriteInput(input)
	if inputErr != nil {
		return nil, inputErr
	}
	if env == nil || env.Jail == nil {
		return nil, &Error{Type: "internal_error", Message: "The write tool has no session context."}
	}

	target, err := env.Jail.Resolve(in.Path)
	if err != nil {
		return nil, &Error{
			Type:     "invalid_path",
			Message:  fmt.Sprintf("Invalid path %s: %v", in.Path, err),
			Metadata: pathMetadata(in.Path),
		}
	}
	if target.ReadOnly {
		return nil, readOnlyRootError(in.Path)
	}

	state, stateErr := inspectWriteState(env, target, in.Path, in.Content)
	if stateErr != nil {
		return nil, stateErr
	}

	checks := pathPermissionChecks(env, target, permission.ActionEdit)
	metadata, metadataErr := approvalMetadata(buildFileDiff(
		target.Canonical, state.beforeText, state.afterText, state.status()))
	if metadataErr != nil {
		return nil, metadataErr
	}

	return &Plan{
		Checks:   checks,
		Metadata: metadata,
		Run: func(ctx context.Context) (*Result, error) {
			return runWrite(ctx, env, target, in.Path, in.Content)
		},
	}, nil
}

// writeState is what one inspection of the target observed. final is the
// on-disk byte sequence (BOM included); afterText is the decoded text.
type writeState struct {
	existed    bool
	beforeText string
	afterText  string
	final      []byte
	changed    bool
	info       os.FileInfo
}

func (s writeState) status() string {
	if s.existed {
		return "modified"
	}
	return "added"
}

// inspectWriteState performs the read-before-write checks and computes the
// bytes a write would produce. Prepare uses it for the preview; Run repeats it
// under the path lock and compares identity again.
func inspectWriteState(env *Env, target *pathjail.Target, display, content string) (writeState, *Error) {
	var state writeState
	info, err := target.Info()
	switch {
	case err == nil:
	case errors.Is(err, os.ErrNotExist):
		state.afterText, state.final = buildWriteContent("", false, false, content)
		state.changed = true
		return state, nil
	default:
		return state, openError(display, err)
	}

	if info.IsDir() {
		return state, &Error{
			Type:     "path_is_directory",
			Message:  fmt.Sprintf("%s is a directory, not a file.", display),
			Metadata: pathMetadata(display),
		}
	}
	if !info.Mode().IsRegular() {
		return state, &Error{
			Type:     "not_a_regular_file",
			Message:  fmt.Sprintf("%s is not a regular file.", display),
			Metadata: pathMetadata(display),
		}
	}

	tracked, read := env.Tracker.Lookup(env.SessionID, target.Canonical)
	if !read {
		return state, readBeforeWriteError(display)
	}
	if identityOf(info) != tracked {
		return state, fileChangedError(display)
	}

	original, openErr := readMutationBytes(target, info, display)
	if openErr != nil {
		return state, openErr
	}
	before, bom, decodeErr := decodeText(original, display)
	if decodeErr != nil {
		return state, decodeErr
	}

	state.existed = true
	state.info = info
	state.beforeText = before
	state.afterText, state.final = buildWriteContent(before, bom, true, content)
	state.changed = !bytes.Equal(state.final, original)
	return state, nil
}

// buildWriteContent applies the BOM and dominant-CRLF rules to new content.
func buildWriteContent(existing string, existingBOM, existed bool, content string) (string, []byte) {
	text, contentBOM := splitBOM(content)
	if existed && dominantEnding(existing) == "\r\n" && !strings.Contains(text, "\r") {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	return text, encodeText(text, existingBOM || contentBOM)
}

// readMutationBytes opens the target, verifies it is the file that was
// checked, and returns its bytes.
func readMutationBytes(target *pathjail.Target, info os.FileInfo, display string) ([]byte, *Error) {
	file, opened, err := target.Open()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &Error{
				Type:     "file_not_found",
				Message:  fmt.Sprintf("File not found: %s", display),
				Metadata: pathMetadata(display),
			}
		}
		return nil, openError(display, err)
	}
	defer func() { _ = file.Close() }()
	if !os.SameFile(info, opened) {
		return nil, fileChangedError(display)
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, readError(display, err)
	}
	return data, nil
}

// runWrite performs the mutation after approval, under the path lock.
func runWrite(ctx context.Context, env *Env, target *pathjail.Target, display, content string) (*Result, error) {
	unlock := env.Locks.Lock(target.Canonical)
	defer unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	state, stateErr := inspectWriteState(env, target, display, content)
	if stateErr != nil {
		return nil, stateErr
	}
	info := state.info
	if state.existed && !state.changed {
		// Identical content: keep the existing inode and mtime.
	} else {
		mode := pathjail.CreateMode()
		if state.existed {
			mode = info.Mode().Perm()
		}
		written, err := target.WriteAtomic(state.final, mode, true)
		if err != nil {
			return nil, writeFailedError(display, err)
		}
		info = written
	}
	if info != nil {
		env.Tracker.Record(env.SessionID, target.Canonical, info)
	}

	diff := buildFileDiff(display, state.beforeText, state.afterText, state.status())
	metadata, err := json.Marshal(map[string]any{
		"path":    display,
		"existed": state.existed,
		"changed": state.changed,
		"bytes":   len(state.final),
		"lines":   countLines(state.afterText),
		"files":   []FileDiff{diff},
	})
	if err != nil {
		return nil, &Error{Type: "internal_error", Message: "The write tool could not encode its metadata."}
	}

	message := "Created file successfully: " + display
	if state.existed {
		message = "Wrote file successfully: " + display
	}
	return &Result{
		Content:  []protocol.ToolContentPart{{Type: "text", Text: message}},
		Metadata: metadata,
	}, nil
}

// pathPermissionChecks builds the checks a file tool needs for one resolved
// target: the external-directory boundary first, then the tool's action on
// the canonical path. The sensitive-file rules match the edit action.
func pathPermissionChecks(env *Env, target *pathjail.Target, action string) []permission.Check {
	fold := env.Jail.FoldCase()
	checks := make([]permission.Check, 0, 2)
	if target.External {
		boundary := externalBoundary(target)
		checks = append(checks, permission.Check{
			Action:     permission.ActionExternalDirectory,
			Resource:   boundary,
			Candidates: []string{boundary},
			FoldCase:   fold,
			ReasonHint: permission.ReasonExternalDirectory,
		})
	}
	candidates := []string{target.Canonical}
	if !target.External {
		candidates = append([]string{target.Relative}, candidates...)
	}
	checks = append(checks, permission.Check{
		Action:     action,
		Resource:   target.Canonical,
		Candidates: candidates,
		FoldCase:   fold,
	})
	return checks
}

// approvalMetadata wraps the preview diff in the ask's metadata shape.
func approvalMetadata(diff FileDiff) (json.RawMessage, *Error) {
	raw, err := json.Marshal(map[string]any{"files": []FileDiff{diff}})
	if err != nil {
		return nil, &Error{Type: "internal_error", Message: "The tool could not encode its approval metadata."}
	}
	return raw, nil
}

// readOnlyRootError refuses a mutation under an Artemis-owned root.
func readOnlyRootError(display string) *Error {
	return &Error{
		Type:     "read_only_root",
		Message:  fmt.Sprintf("%s is under an Artemis-owned read-only root.", display),
		Metadata: pathMetadata(display),
	}
}

// readBeforeWriteError is the cheap failure for a file the session never read.
func readBeforeWriteError(display string) *Error {
	return &Error{
		Type:     "read_before_write",
		Message:  fmt.Sprintf("Read %s before editing it.", display),
		Metadata: pathMetadata(display),
	}
}

// fileChangedError reports that the file moved since it was read.
func fileChangedError(display string) *Error {
	return &Error{
		Type:     "file_changed",
		Message:  fmt.Sprintf("%s changed since it was read. Read it again.", display),
		Metadata: pathMetadata(display),
	}
}

// writeFailedError maps an atomic-write failure to the model-facing error.
func writeFailedError(display string, err error) *Error {
	switch {
	case errors.Is(err, pathjail.ErrEscapesRoot):
		return &Error{
			Type:     "invalid_path",
			Message:  fmt.Sprintf("%s cannot be accessed through the workspace root.", display),
			Metadata: pathMetadata(display),
		}
	case errors.Is(err, pathjail.ErrIsDirectory):
		return &Error{
			Type:     "path_is_directory",
			Message:  fmt.Sprintf("%s is a directory, not a file.", display),
			Metadata: pathMetadata(display),
		}
	case errors.Is(err, os.ErrPermission):
		return &Error{
			Type:     "access_denied",
			Message:  fmt.Sprintf("Permission denied writing %s.", display),
			Metadata: pathMetadata(display),
		}
	default:
		return &Error{
			Type:     "write_failed",
			Message:  fmt.Sprintf("Could not write %s.", display),
			Metadata: pathMetadata(display),
		}
	}
}
