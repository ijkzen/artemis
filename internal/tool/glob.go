package tool

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/protocol"
)

const maxSearchPatternLen = 4096

// Glob searches file paths with the bundled ripgrep (rg --files), honoring
// .gitignore and other ripgrep ignore rules unless overridden by pattern.
type Glob struct{}

// Name implements Tool.
func (*Glob) Name() string { return "glob" }

// Description implements Tool.
func (*Glob) Description() string {
	return "Search file paths using a glob pattern (examples: \"**/*.ts\", \"src/**/*.tsx\"). " +
		"Respects ignore files such as .gitignore; hidden files are excluded unless hidden " +
		"is true. Returns paths sorted by path, at most limit (default 100, max 2000)."
}

// InputSchema implements Tool.
func (*Glob) InputSchema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "pattern": {"type": "string", "minLength": 1, "maxLength": 4096, "description": "Glob pattern to match files against."},
    "path":    {"type": "string", "minLength": 1, "maxLength": 4096, "description": "Directory to search. Defaults to the session directory."},
    "hidden":  {"type": "boolean", "description": "Include hidden files and directories (default: false)."},
    "limit":   {"type": "integer", "minimum": 1, "description": "Maximum number of matching files to return (default: 100; above 2000 is clamped to 2000)."}
  },
  "required": ["pattern"]
}`)
}

type globInput struct {
	Pattern *string `json:"pattern"`
	Path    string  `json:"path"`
	Hidden  bool    `json:"hidden"`
	Limit   *int    `json:"limit"`
}

type globEntry struct {
	Path string `json:"path"`
	Type string `json:"type"`
}

// Prepare implements Tool.
func (g *Glob) Prepare(input json.RawMessage, env *Env) (*Plan, error) {
	var in globInput
	if inputErr := decodeToolObject("glob", input, &in); inputErr != nil {
		return nil, inputErr
	}
	if in.Pattern == nil || strings.TrimSpace(*in.Pattern) == "" {
		return nil, invalidInput("glob", "pattern must not be empty")
	}
	if len(*in.Pattern) > maxSearchPatternLen || strings.ContainsRune(*in.Pattern, 0) {
		return nil, invalidInput("glob", "pattern is too long or contains a NUL byte")
	}
	if len(in.Path) > maxPathLen {
		return nil, invalidInput("glob", "path is longer than %d bytes", maxPathLen)
	}
	limit, limitErr := validateSearchLimit("glob", in.Limit)
	if limitErr != nil {
		return nil, limitErr
	}
	if env == nil || env.Jail == nil {
		return nil, &Error{Type: "internal_error", Message: "The glob tool has no session context."}
	}

	target, display, resolveErr := resolveSearchTarget(env, in.Path, ".")
	if resolveErr != nil {
		return nil, resolveErr
	}
	pattern := *in.Pattern
	checks := searchPermissionChecks(env, target, permission.ActionGlob, pattern)
	approvalMeta := map[string]any{
		"root":   display,
		"hidden": in.Hidden,
		"limit":  limit,
	}
	if in.Path != "" {
		approvalMeta["path"] = in.Path
	}
	metadata, metaErr := metadataJSON(approvalMeta)
	if metaErr != nil {
		return nil, metaErr
	}

	return &Plan{
		Checks:   checks,
		Metadata: metadata,
		Run: func(ctx context.Context) (*Result, error) {
			return runGlob(ctx, env, target, display, pattern, in.Hidden, limit)
		},
	}, nil
}

func runGlob(ctx context.Context, env *Env, target *pathjail.Target, display, pattern string, hidden bool, limit int) (*Result, error) {
	info, err := target.Info()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &Error{
				Type:     "file_not_found",
				Message:  "Search path does not exist: " + display,
				Metadata: pathMetadata(display),
			}
		}
		return nil, openError(display, err)
	}
	if !info.IsDir() {
		return nil, &Error{
			Type:     "not_a_directory",
			Message:  "Search path is not a directory: " + display,
			Metadata: pathMetadata(display),
		}
	}

	root := target.Canonical
	args := []string{"--no-config", "--sort=path", "--files"}
	if hidden {
		args = append(args, "--hidden")
	}
	args = append(args, "--glob="+pattern)
	if !hidden {
		// Positive globs override rg's hidden-file filter, so keep dotfiles
		// excluded explicitly when hidden is false.
		args = append(args, "--glob=!**/.*")
	}
	args = append(args, "--glob=!**/.git/**", "--", ".")

	rels := make([]string, 0, limit+1)
	outcome, runErr := runRipgrep(ctx, env, root, args, func(line []byte) (bool, error) {
		rel := normalizeSearchRel(string(line))
		if rel != "." {
			rels = append(rels, rel)
		}
		return len(rels) >= limit+1, nil
	})
	if runErr != nil {
		return nil, runErr
	}
	if outcome.Code == 2 && isInvalidGlobStderr(outcome.Stderr) {
		return nil, &Error{
			Type:     "invalid_pattern",
			Message:  "Invalid glob pattern: " + boundedSearchReason(outcome.Stderr),
			Metadata: pathMetadata(pattern),
		}
	}
	if outcome.Code == 1 && !outcome.StoppedEarly {
		rels = nil
	}

	sort.Strings(rels)
	seen := make(map[string]bool, len(rels))
	absPaths := make([]string, 0, len(rels))
	for _, rel := range rels {
		abs := filepath.Clean(filepath.Join(root, filepath.FromSlash(rel)))
		if seen[abs] {
			continue
		}
		seen[abs] = true
		absPaths = append(absPaths, abs)
	}

	totalObserved := len(absPaths)
	truncated := totalObserved > limit
	if len(absPaths) > limit {
		absPaths = absPaths[:limit]
	}

	entries := make([]globEntry, 0, len(absPaths))
	lines := make([]string, 0, len(absPaths))
	usedBytes := searchTextFooterBytes
	included := 0
	for _, abs := range absPaths {
		cost := len(abs) + 1
		if included > 0 && usedBytes+cost > maxSearchTextBytes {
			truncated = true
			break
		}
		usedBytes += cost
		lines = append(lines, abs)
		entries = append(entries, globEntry{
			Path: sessionRelativePath(env.Jail.SessionDir(), abs),
			Type: "file",
		})
		included++
	}

	var text string
	if included == 0 {
		text = "No files found"
	} else {
		text = strings.Join(lines, "\n")
		if truncated {
			text += "\n\n(Results are truncated: showing first " + strconv.Itoa(included) +
				" results. Consider using a more specific path or pattern.)"
		}
	}
	outMetadata, metaErr := metadataJSON(map[string]any{
		"count":      included,
		"total":      totalObserved,
		"totalExact": !outcome.StoppedEarly,
		"truncated":  truncated,
		"entries":    entries,
	})
	if metaErr != nil {
		return nil, metaErr
	}
	return &Result{
		Content:  []protocol.ToolContentPart{{Type: "text", Text: text}},
		Metadata: outMetadata,
	}, nil
}
