package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/ijkzen/artemis/internal/memory"
	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/protocol"
)

const maxPatchTextBytes = 1 << 20

// Patch applies OpenCode V2's "*** Begin Patch" envelope format with add,
// update (including move), and delete sections.
type Patch struct{}

// Name implements Tool.
func (*Patch) Name() string { return "patch" }

// Description implements Tool.
func (*Patch) Description() string {
	return "Apply a multi-file patch in OpenCode V2's patch envelope format to create, " +
		"update, rename (move), or delete files. Use *** Begin Patch ... *** End Patch with " +
		"*** Add File: <path>, *** Update File: <path> (optional *** Move to: <path>, then " +
		"@@ context lines and ' ', '-' or '+' lines), and *** Delete File: <path>. Existing " +
		"non-UTF-8 text bytes decode lossily to U+FFFD and are written back as UTF-8; " +
		"NUL/binary files are refused. All sections are validated before any write; " +
		"writes are applied sequentially and a failure reports completed files."
}

// InputSchema implements Tool.
func (*Patch) InputSchema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "patchText": {"type": "string", "minLength": 1, "maxLength": 1048576, "description": "The full patch text describing add, update, and delete operations, wrapped in *** Begin Patch and *** End Patch."}
  },
  "required": ["patchText"]
}`)
}

type patchInput struct {
	PatchText *string `json:"patchText"`
}

type patchSimState struct {
	exists bool
	data   []byte
	text   string
	bom    bool
	mode   fs.FileMode
}

type preparedPatchItem struct {
	kind         string // "add", "update", or "delete"
	target       *pathjail.Target
	moveTarget   *pathjail.Target
	resource     string // target path resource (session-relative or absolute)
	destResource string // move destination resource (empty when no move)

	targetExistedBefore bool
	targetBeforeBytes   []byte
	destExistedBefore   bool
	destBeforeBytes     []byte

	content []byte
	mode    fs.FileMode
	diff    FileDiff
}

type patchAppliedItem struct {
	Type     string `json:"type"`
	Resource string `json:"resource"`
	Target   string `json:"target"`
}

// Prepare implements Tool. It parses and validates every hunk, path, and
// derived content before building permission checks and the combined diff
// preview, so verification failure never asks or writes.
func (p *Patch) Prepare(input json.RawMessage, env *Env) (*Plan, error) {
	var in patchInput
	if inputErr := decodeToolObject("patch", input, &in); inputErr != nil {
		return nil, inputErr
	}
	if in.PatchText == nil || strings.TrimSpace(*in.PatchText) == "" {
		return nil, invalidInput("patch", "patchText is required")
	}
	if len(*in.PatchText) > maxPatchTextBytes {
		return nil, &Error{Type: "content_too_large", Message: "Patch text is larger than 1 MiB."}
	}
	if strings.ContainsRune(*in.PatchText, 0) {
		return nil, &Error{Type: "content_not_text", Message: "Patch text must not contain NUL bytes."}
	}
	if env == nil || env.Jail == nil {
		return nil, &Error{Type: "internal_error", Message: "The patch tool has no session context."}
	}

	hunks, parseErr := parsePatchText(*in.PatchText)
	if parseErr != nil {
		return nil, &Error{Type: "patch_verification_failed", Message: "patch verification failed: " + parseErr.Error()}
	}
	if len(hunks) == 0 {
		return nil, &Error{Type: "patch_verification_failed", Message: "patch rejected: empty patch"}
	}

	// Derive the preview under sorted multi-path locks so a concurrent in-place
	// write cannot expose a torn read to this pre-approval validation pass. The
	// locks are released before returning; Run re-acquires them after approval.
	unlockPreview := env.Locks.LockAll(patchLockKeys(env, hunks))
	prepared := make([]preparedPatchItem, 0, len(hunks))
	sim := make(map[string]patchSimState, len(hunks)*2)
	var prepErr error
	for _, hunk := range hunks {
		item, itemErr := preparePatchHunk(env, hunk, sim)
		if itemErr != nil {
			prepErr = itemErr
			break
		}
		prepared = append(prepared, item)
	}
	unlockPreview()
	if prepErr != nil {
		return nil, prepErr
	}
	for _, item := range prepared {
		targets := []*pathjail.Target{item.target, item.moveTarget}
		for _, t := range targets {
			if t != nil && memory.ContainingRoot(env.MemoryRoots, t.Canonical) != "" {
				return nil, &Error{
					Type:    "memory_write_rejected",
					Message: "patch does not edit persistent memory files; use write or edit on a memory .md file, or rm an absolute .md path inside the memory directory via bash.",
				}
			}
		}
	}

	stages, _ := patchPermissionStages(env, prepared)
	lockKeys := make([]string, 0, len(prepared)*2)
	for _, item := range prepared {
		lockKeys = append(lockKeys, item.target.Canonical)
		if item.moveTarget != nil {
			lockKeys = append(lockKeys, item.moveTarget.Canonical)
		}
	}

	return &Plan{
		Stages: stages,
		Run: func(ctx context.Context) (*Result, error) {
			return runPatch(ctx, env, hunks, lockKeys)
		},
	}, nil
}

// patchLockKeys returns every resolvable canonical path touched by hunks.
// Resolution errors are ignored here so preparePatchHunk keeps reporting them
// in hunk order under the lock.
func patchLockKeys(env *Env, hunks []patchHunk) []string {
	keys := make([]string, 0, len(hunks)*2)
	for _, hunk := range hunks {
		if target, err := resolvePatchTarget(env, hunk.path); err == nil {
			keys = append(keys, target.Canonical)
		}
		if hunk.hasMove {
			if target, err := resolvePatchTarget(env, hunk.movePath); err == nil {
				keys = append(keys, target.Canonical)
			}
		}
	}
	return keys
}

func preparePatchHunk(env *Env, hunk patchHunk, sim map[string]patchSimState) (preparedPatchItem, error) {
	var item preparedPatchItem
	target, err := resolvePatchTarget(env, hunk.path)
	if err != nil {
		return item, err
	}
	item.target = target
	item.resource = patchResourceName(env.Jail.SessionDir(), target)
	item.kind = hunk.kind

	switch hunk.kind {
	case "add":
		if strings.ContainsRune(hunk.contents, 0) {
			return item, &Error{Type: "content_not_text", Message: fmt.Sprintf("Content for %s must not contain NUL bytes.", item.resource)}
		}
		st, loadErr := loadPatchSimState(env, target, hunk.path, sim)
		if loadErr != nil {
			return item, loadErr
		}
		content := hunk.contents
		if !strings.HasSuffix(content, "\n") && content != "" {
			content += "\n"
		}
		afterText, finalBytes := buildWriteContent(st.text, st.bom, st.exists, content)
		mode := pathjail.CreateMode()
		status := "added"
		if st.exists {
			mode = st.mode
			status = "modified"
		}
		item.targetExistedBefore = st.exists
		item.targetBeforeBytes = bytes.Clone(st.data)
		item.content = finalBytes
		item.mode = mode
		item.diff = buildFileDiff(item.resource, st.text, afterText, status)
		sim[target.Canonical] = patchSimState{exists: true, data: finalBytes, text: afterText, mode: mode}
		return item, nil

	case "delete":
		st, loadErr := loadPatchSimState(env, target, hunk.path, sim)
		if loadErr != nil {
			return item, loadErr
		}
		if !st.exists {
			return item, &Error{
				Type:     "patch_verification_failed",
				Message:  fmt.Sprintf("patch verification failed: Failed to delete %s: file does not exist", item.resource),
				Metadata: pathMetadata(hunk.path),
			}
		}
		item.targetExistedBefore = true
		item.targetBeforeBytes = bytes.Clone(st.data)
		item.diff = buildFileDiff(item.resource, st.text, "", "deleted")
		sim[target.Canonical] = patchSimState{exists: false, mode: st.mode}
		return item, nil

	case "update":
		st, loadErr := loadPatchSimState(env, target, hunk.path, sim)
		if loadErr != nil {
			return item, loadErr
		}
		if !st.exists {
			return item, &Error{
				Type:     "patch_verification_failed",
				Message:  fmt.Sprintf("patch verification failed: Failed to read file to update %s: file does not exist", target.Canonical),
				Metadata: pathMetadata(hunk.path),
			}
		}
		sourceLF := strings.ReplaceAll(st.text, "\r\n", "\n")
		derived, deriveErr := derivePatch(hunk.path, hunk.chunks, sourceLF)
		if deriveErr != nil {
			return item, &Error{
				Type:     "patch_verification_failed",
				Message:  "patch verification failed: " + deriveErr.Error(),
				Metadata: pathMetadata(hunk.path),
			}
		}
		afterText, finalBytes := buildWriteContent(st.text, st.bom, true, derived)
		item.targetExistedBefore = true
		item.targetBeforeBytes = bytes.Clone(st.data)
		item.content = finalBytes
		item.mode = st.mode

		if hunk.hasMove {
			moveTarget, moveResolveErr := resolvePatchTarget(env, hunk.movePath)
			if moveResolveErr != nil {
				return item, moveResolveErr
			}
			if moveTarget.Canonical == target.Canonical {
				return item, &Error{
					Type:     "patch_verification_failed",
					Message:  fmt.Sprintf("patch verification failed: Move destination resolves to the same path as %s.", hunk.path),
					Metadata: pathMetadata(hunk.movePath),
				}
			}
			dstSim, dstErr := loadPatchSimState(env, moveTarget, hunk.movePath, sim)
			if dstErr != nil {
				return item, dstErr
			}
			item.moveTarget = moveTarget
			item.destResource = patchResourceName(env.Jail.SessionDir(), moveTarget)
			item.destExistedBefore = dstSim.exists
			item.destBeforeBytes = bytes.Clone(dstSim.data)
			if dstSim.exists {
				item.mode = dstSim.mode
			}
			item.diff = buildFileDiff(item.destResource, st.text, afterText, "modified")
			sim[target.Canonical] = patchSimState{exists: false, mode: st.mode}
			sim[moveTarget.Canonical] = patchSimState{exists: true, data: finalBytes, text: afterText, mode: item.mode}
			return item, nil
		}

		item.diff = buildFileDiff(item.resource, st.text, afterText, "modified")
		sim[target.Canonical] = patchSimState{exists: true, data: finalBytes, text: afterText, mode: st.mode}
		return item, nil
	}
	return item, &Error{Type: "patch_verification_failed", Message: "Unsupported patch operation."}
}

func resolvePatchTarget(env *Env, path string) (*pathjail.Target, error) {
	target, err := env.Jail.Resolve(path)
	if err != nil {
		return nil, &Error{
			Type:     "invalid_path",
			Message:  fmt.Sprintf("Invalid path %s: %v", path, err),
			Metadata: pathMetadata(path),
		}
	}
	if target.ReadOnly {
		return nil, readOnlyRootError(path)
	}
	return target, nil
}

func loadPatchSimState(env *Env, target *pathjail.Target, display string, sim map[string]patchSimState) (patchSimState, error) {
	if state, ok := sim[target.Canonical]; ok {
		return state, nil
	}
	info, err := target.Info()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			state := patchSimState{mode: pathjail.CreateMode()}
			sim[target.Canonical] = state
			return state, nil
		}
		return patchSimState{}, openError(display, err)
	}
	if info.IsDir() {
		return patchSimState{}, &Error{
			Type:     "path_is_directory",
			Message:  fmt.Sprintf("%s is a directory, not a file.", display),
			Metadata: pathMetadata(display),
		}
	}
	if !info.Mode().IsRegular() {
		return patchSimState{}, &Error{
			Type:     "not_a_regular_file",
			Message:  fmt.Sprintf("%s is not a regular file.", display),
			Metadata: pathMetadata(display),
		}
	}
	data, readErr := readMutationBytes(target, display)
	if readErr != nil {
		return patchSimState{}, readErr
	}
	text, bom, decodeErr := decodeText(data, display)
	if decodeErr != nil {
		return patchSimState{}, decodeErr
	}
	state := patchSimState{
		exists: true,
		data:   data,
		text:   text,
		bom:    bom,
		mode:   info.Mode().Perm(),
	}
	sim[target.Canonical] = state
	return state, nil
}

func patchResourceName(sessionDir string, target *pathjail.Target) string {
	if target.External {
		return filepath.ToSlash(target.Canonical)
	}
	rel, err := filepath.Rel(sessionDir, target.Canonical)
	if err != nil {
		return filepath.ToSlash(target.Canonical)
	}
	return filepath.ToSlash(rel)
}

// patchPermissionStages builds external-directory checks first (when needed)
// and a single edit stage carrying every distinct target and combined diff.
func patchPermissionStages(env *Env, prepared []preparedPatchItem) ([]Stage, []FileDiff) {
	externalChecks := make([]permission.Check, 0)
	editChecks := make([]permission.Check, 0)
	seenExternal := make(map[string]bool)
	seenEdit := make(map[string]bool)
	resources := make([]string, 0, len(prepared))
	seenResource := make(map[string]bool)
	diffs := make([]FileDiff, 0, len(prepared))

	for _, item := range prepared {
		targets := []*pathjail.Target{item.target}
		if item.moveTarget != nil {
			targets = append(targets, item.moveTarget)
		}
		for _, target := range targets {
			res := patchResourceName(env.Jail.SessionDir(), target)
			if !seenResource[res] {
				seenResource[res] = true
				resources = append(resources, res)
			}
			for _, check := range pathPermissionChecks(env, target, permission.ActionEdit) {
				key := check.Action + "\x00" + check.Resource
				if check.Action == permission.ActionExternalDirectory {
					if !seenExternal[key] {
						seenExternal[key] = true
						externalChecks = append(externalChecks, check)
					}
					continue
				}
				if !seenEdit[key] {
					seenEdit[key] = true
					editChecks = append(editChecks, check)
				}
			}
		}
		diffs = append(diffs, item.diff)
	}

	filepathList := strings.Join(resources, ", ")
	stages := make([]Stage, 0, 2)
	if len(externalChecks) > 0 {
		meta, _ := json.Marshal(map[string]any{"filepath": filepathList})
		stages = append(stages, Stage{Checks: externalChecks, Metadata: meta})
	}
	diffParts := make([]string, 0, len(diffs))
	for _, diff := range diffs {
		diffParts = append(diffParts, diff.Patch+"\n")
	}
	meta, _ := json.Marshal(map[string]any{
		"filepath": filepathList,
		"diff":     strings.Join(diffParts, ""),
		"files":    diffs,
	})
	stages = append(stages, Stage{Checks: editChecks, Metadata: meta})
	return stages, diffs
}

// runPatch serializes all target paths under sorted locks, re-validates and
// re-derives every hunk against the on-disk state observed after the approval
// wait (like edit's post-approval revalidation, and before the first write),
// and only then applies the prepared items sequentially.
func runPatch(ctx context.Context, env *Env, hunks []patchHunk, lockKeys []string) (*Result, error) {
	unlock := env.Locks.LockAll(lockKeys)
	defer unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	sim := make(map[string]patchSimState, len(hunks)*2)
	items := make([]preparedPatchItem, 0, len(hunks))
	for _, hunk := range hunks {
		item, err := preparePatchHunk(env, hunk, sim)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return applyPatchItems(ctx, items)
}

func applyPatchItems(ctx context.Context, items []preparedPatchItem) (*Result, error) {
	applied := make([]patchAppliedItem, 0, len(items))
	diffs := make([]FileDiff, 0, len(items))
	fail := func(operation string, cause error) (*Result, error) {
		completed := make([]string, 0, len(applied))
		for _, item := range applied {
			completed = append(completed, item.Resource)
		}
		message := operation + ": " + patchCauseMessage(cause)
		if len(completed) > 0 {
			message += ". Completed before failure: " + strings.Join(completed, ", ")
		}
		failureType := "patch_failed"
		if len(applied) > 0 {
			failureType = "patch_partial_failure"
		}
		raw, _ := json.Marshal(map[string]any{"applied": applied, "files": diffs})
		return nil, &Error{Type: failureType, Message: message, Metadata: raw}
	}

	for _, item := range items {
		if err := ctx.Err(); err != nil {
			if len(applied) == 0 {
				return nil, err
			}
			return fail("Patch interrupted", err)
		}
		if err := verifyPatchPreState(item.target, item.targetExistedBefore, item.targetBeforeBytes); err != nil {
			return fail("Patch target changed before applying "+item.resource, err)
		}

		switch item.kind {
		case "delete":
			if err := item.target.Remove(); err != nil {
				return fail("Failed to delete "+item.resource, err)
			}
			applied = append(applied, patchAppliedItem{Type: "delete", Resource: item.resource, Target: item.target.Canonical})
			diffs = append(diffs, item.diff)

		case "update":
			if item.moveTarget != nil {
				if err := verifyPatchPreState(item.moveTarget, item.destExistedBefore, item.destBeforeBytes); err != nil {
					return fail("Move destination changed before applying "+item.destResource, err)
				}
				if err := writePatchFileIfChanged(item.moveTarget, item.content, item.destBeforeBytes, item.destExistedBefore, item.mode); err != nil {
					return fail("Failed to write "+item.destResource, err)
				}
				if err := item.target.Remove(); err != nil {
					return fail(fmt.Sprintf("Wrote %s but failed to remove %s", item.destResource, item.resource), err)
				}
				applied = append(applied, patchAppliedItem{Type: "update", Resource: item.destResource, Target: item.moveTarget.Canonical})
				diffs = append(diffs, item.diff)
				continue
			}
			if err := writePatchFileIfChanged(item.target, item.content, item.targetBeforeBytes, item.targetExistedBefore, item.mode); err != nil {
				return fail("Failed to write "+item.resource, err)
			}
			applied = append(applied, patchAppliedItem{Type: item.kind, Resource: item.resource, Target: item.target.Canonical})
			diffs = append(diffs, item.diff)

		default: // add
			if err := writePatchFileIfChanged(item.target, item.content, item.targetBeforeBytes, item.targetExistedBefore, item.mode); err != nil {
				return fail("Failed to write "+item.resource, err)
			}
			applied = append(applied, patchAppliedItem{Type: item.kind, Resource: item.resource, Target: item.target.Canonical})
			diffs = append(diffs, item.diff)
		}
	}

	lines := make([]string, 0, len(applied)+1)
	lines = append(lines, "Success. Updated the following files:")
	for _, item := range applied {
		marker := "M"
		switch item.Type {
		case "add":
			marker = "A"
		case "delete":
			marker = "D"
		}
		lines = append(lines, marker+" "+item.Resource)
	}
	raw, err := json.Marshal(map[string]any{"applied": applied, "files": diffs})
	if err != nil {
		return nil, &Error{Type: "internal_error", Message: "The patch tool could not encode its metadata."}
	}
	return &Result{
		Content:  []protocol.ToolContentPart{{Type: "text", Text: strings.Join(lines, "\n")}},
		Metadata: raw,
	}, nil
}

// writePatchFileIfChanged skips WriteDirect when the derived bytes already
// match the file's current bytes, avoiding mtime/inode churn on no-op patches.
func writePatchFileIfChanged(target *pathjail.Target, content, before []byte, existed bool, mode fs.FileMode) error {
	if existed && bytes.Equal(content, before) {
		return nil
	}
	if _, err := target.WriteDirect(content, mode, true); err != nil {
		return err
	}
	return nil
}

// verifyPatchPreState confirms that a file on disk still has the exact bytes
// (or non-existence) that the current derivation pass read for this item.
func verifyPatchPreState(target *pathjail.Target, existed bool, expected []byte) error {
	info, err := target.Info()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if !existed {
				return nil
			}
			return errors.New("file does not exist")
		}
		return err
	}
	if info.IsDir() || !info.Mode().IsRegular() {
		return errors.New("path is not a regular file")
	}
	if !existed {
		return errors.New("file already exists")
	}
	data, readErr := readMutationBytes(target, target.Canonical)
	if readErr != nil {
		return errors.New(patchCauseMessage(readErr))
	}
	if !bytes.Equal(data, expected) {
		return errors.New("file contents changed since the patch was prepared")
	}
	return nil
}

func patchCauseMessage(err error) string {
	var toolErr *Error
	if errors.As(err, &toolErr) {
		return toolErr.Message
	}
	return err.Error()
}
