package tool

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"

	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
)

// decodeToolObject decodes a strict JSON object (no unknown fields, no
// trailing data) into dst.
func decodeToolObject(toolName string, input json.RawMessage, dst any) *Error {
	if len(bytes.TrimSpace(input)) == 0 {
		return invalidInput(toolName, "input must be a JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return invalidInput(toolName, "%v", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return invalidInput(toolName, "unexpected trailing data")
	}
	return nil
}

func validateSearchLimit(toolName string, limit *int) (int, *Error) {
	resolved := defaultSearchLimit
	if limit != nil {
		if *limit < 1 {
			return 0, invalidInput(toolName, "limit must be at least 1")
		}
		resolved = *limit
		if resolved > maxSearchLimit {
			resolved = maxSearchLimit
		}
	}
	return resolved, nil
}

// resolveSearchTarget resolves an optional search path against the session
// directory, mapping invalid paths to model-facing errors.
func resolveSearchTarget(env *Env, requested, defaultPath string) (*pathjail.Target, string, error) {
	display := requested
	if display == "" || display == "undefined" || display == "null" {
		display = defaultPath
	}
	target, err := env.Jail.Resolve(display)
	if err != nil {
		return nil, display, &Error{
			Type:     "invalid_path",
			Message:  "Invalid path " + display + ": " + err.Error(),
			Metadata: pathMetadata(display),
		}
	}
	return target, display, nil
}

// searchPermissionChecks builds the checks shared by glob and grep:
// external_directory (when external), read on the search root, then the
// tool's own action on the pattern (saved rule "*", matching OpenCode V2).
func searchPermissionChecks(env *Env, target *pathjail.Target, action, pattern string) []permission.Check {
	checks := pathPermissionChecks(env, target, permission.ActionRead)
	checks = append(checks, permission.Check{
		Action:        action,
		Resource:      pattern,
		SavedPatterns: []string{"*"},
	})
	return checks
}

func metadataJSON(value any) (json.RawMessage, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, &Error{Type: "internal_error", Message: "The tool could not encode its metadata."}
	}
	return raw, nil
}

// sessionRelativePath returns canonical's path relative to the session
// directory, slash-separated, or the slash-separated canonical path when it
// lives outside the session directory.
func sessionRelativePath(sessionDir, canonical string) string {
	rel, err := filepath.Rel(sessionDir, canonical)
	if err != nil {
		return filepath.ToSlash(canonical)
	}
	return filepath.ToSlash(rel)
}
