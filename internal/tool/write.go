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

	"github.com/ijkzen/artemis/internal/memory"
	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/protocol"
)

// maxWriteContent is the model-supplied content cap from the core-tool
// contract.
const maxWriteContent = 1 << 20

// Write is the write tool: it creates or overwrites a UTF-8 text file with BOM
// and line-ending preservation. Existing non-NUL files decode lossily for the
// preview and line-ending check; identical output bytes are not rewritten.
type Write struct{}

// Name implements Tool.
func (*Write) Name() string { return "write" }

// Description implements Tool.
func (*Write) Description() string {
	return "Write a UTF-8 text file, creating it or overwriting it. Missing parent " +
		"directories are created. Use edit for partial changes. Non-UTF-8 bytes in " +
		"an existing file are treated lossily as U+FFFD; NUL/binary files are refused."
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

// Prepare implements Tool. It validates input and builds the diff preview the
// ask shows.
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
	if memoryIndexRoot(env, target.Canonical) != "" {
		return nil, &Error{Type: "memory_write_rejected", Message: memory.IndexEditMessage}
	}

	state, stateErr := inspectWriteState(target, in.Path, in.Content)
	if stateErr != nil {
		return nil, stateErr
	}
	if memRoot := memoryFactRoot(env, target.Canonical); memRoot != "" {
		var prev *string
		if state.existed {
			before := state.beforeText
			prev = &before
		}
		prep, perr := prepareMemoryForTool(env, memRoot, target.Canonical, in.Content, prev)
		if perr != nil {
			return nil, perr
		}
		applyWriteProposedContent(&state, prep.Content)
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
	original   []byte
	bom        bool
	changed    bool
	info       os.FileInfo
}

func (s writeState) status() string {
	if s.existed {
		return "modified"
	}
	return "added"
}

// inspectWriteState inspects the current target and computes the bytes a
// write would produce. Prepare uses it for the preview; Run repeats it under
// the path lock so the write matches the latest on-disk content.
func inspectWriteState(target *pathjail.Target, display, content string) (writeState, *Error) {
	var state writeState
	info, err := target.Info()
	switch {
	case err == nil:
	case errors.Is(err, os.ErrNotExist):
		_, state.bom = splitBOM(content)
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

	original, openErr := readMutationBytes(target, display)
	if openErr != nil {
		return state, openErr
	}
	before, bom, decodeErr := decodeText(original, display)
	if decodeErr != nil {
		return state, decodeErr
	}

	state.existed = true
	state.info = info
	state.original = original
	state.bom = bom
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

// readMutationBytes opens the target through os.Root and returns the bytes of
// the regular file it opened.
func readMutationBytes(target *pathjail.Target, display string) ([]byte, *Error) {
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
	if opened.IsDir() {
		return nil, &Error{
			Type:     "path_is_directory",
			Message:  fmt.Sprintf("%s is a directory, not a file.", display),
			Metadata: pathMetadata(display),
		}
	}
	if !opened.Mode().IsRegular() {
		return nil, &Error{
			Type:     "not_a_regular_file",
			Message:  fmt.Sprintf("%s is not a regular file.", display),
			Metadata: pathMetadata(display),
		}
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, readError(display, err)
	}
	return data, nil
}

func applyWriteProposedContent(state *writeState, proposed string) {
	state.afterText, state.final = buildWriteContent(state.beforeText, state.bom, state.existed, proposed)
	state.changed = !bytes.Equal(state.final, state.original)
}

// runWrite performs the mutation after approval. Memory files lock per-root
// mutex BEFORE PathLocks so lock order is globally rootMutex -> PathLocks.
func runWrite(ctx context.Context, env *Env, target *pathjail.Target, display, content string) (*Result, error) {
	memRoot := memoryFactRoot(env, target.Canonical)
	if memRoot == "" {
		return runWriteInner(ctx, env, target, display, content, "")
	}
	var res *Result
	err := memoryStoreFor(env).WithRootLock(memRoot, func() error {
		var err error
		res, err = runWriteInner(ctx, env, target, display, content, memRoot)
		return err
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

func runWriteInner(ctx context.Context, env *Env, target *pathjail.Target, display, content, memRoot string) (*Result, error) {
	unlock := env.Locks.Lock(target.Canonical)
	defer unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	state, stateErr := inspectWriteState(target, display, content)
	if stateErr != nil {
		return nil, stateErr
	}
	var prep *memory.PreparedFact
	if memRoot != "" {
		var prev *string
		if state.existed {
			before := state.beforeText
			prev = &before
		}
		var perr *Error
		prep, perr = prepareMemoryForTool(env, memRoot, target.Canonical, content, prev)
		if perr != nil {
			return nil, perr
		}
		applyWriteProposedContent(&state, prep.Content)
	}
	info := state.info
	if state.existed && !state.changed {
		// Identical content: keep the existing inode and mtime.
	} else {
		mode := pathjail.CreateMode()
		if state.existed {
			mode = info.Mode().Perm()
		}
		if _, err := target.WriteDirect(state.final, mode, true); err != nil {
			return nil, writeFailedError(display, err)
		}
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
	if memRoot != "" {
		note := memoryStoreFor(env).AfterWriteLocked(ctx, memRoot, target.Canonical, state.beforeText, state.existed, state.afterText, env.SessionID)
		message += "\n" + note + legacyWrapSuffix(prep)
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

// writeFailedError maps a direct-write failure to the model-facing error.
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
