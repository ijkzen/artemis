package tool

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/shelltext"
	"github.com/ijkzen/artemis/protocol"
)

// maxGrepDrainBytes bounds how much extra ripgrep JSON output is scanned after
// limit+1 matches to count total matches without keeping them in memory.
const maxGrepDrainBytes = 4 << 20

// Grep searches file contents with the bundled ripgrep's regular expression or
// literal syntax.
type Grep struct{}

// Name implements Tool.
func (*Grep) Name() string { return "grep" }

// Description implements Tool.
func (*Grep) Description() string {
	return "Search file contents using ripgrep's regular expression syntax or literal text " +
		"matching. Use it to locate specific code, symbols, or text patterns, and narrow " +
		"searches with path or include. Returns matching file paths, line numbers, and line previews."
}

// InputSchema implements Tool.
func (*Grep) InputSchema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "pattern":       {"type": "string", "minLength": 1, "description": "Regular expression or literal text to match in file contents."},
    "path":          {"type": "string", "minLength": 1, "maxLength": 4096, "description": "File or directory to search. Defaults to the session directory."},
    "include":       {"type": "string", "maxLength": 1024, "description": "Glob pattern to filter files (for example, \"*.js\" or \"*.{ts,tsx}\")"},
    "literal":       {"type": "boolean", "description": "Treat pattern as exact text instead of a regular expression (default: false)."},
    "caseSensitive": {"type": "boolean", "description": "Use case-sensitive matching (default: true)."},
    "limit":         {"type": "integer", "minimum": 1, "description": "Maximum number of matching lines to return (default: 100; above 2000 is clamped to 2000)."}
  },
  "required": ["pattern"]
}`)
}

type grepInput struct {
	Pattern       *string `json:"pattern"`
	Path          string  `json:"path"`
	Include       string  `json:"include"`
	Literal       bool    `json:"literal"`
	CaseSensitive *bool   `json:"caseSensitive"`
	Limit         *int    `json:"limit"`
}

type grepMatch struct {
	absPath string
	relPath string
	line    int
	offset  int64
	text    string
}

type rgJSONEvent struct {
	Type string `json:"type"`
	Data struct {
		Path struct {
			Text  string `json:"text"`
			Bytes string `json:"bytes"`
		} `json:"path"`
		Lines struct {
			Text  string `json:"text"`
			Bytes string `json:"bytes"`
		} `json:"lines"`
		LineNumber     int   `json:"line_number"`
		AbsoluteOffset int64 `json:"absolute_offset"`
	} `json:"data"`
}

// Prepare implements Tool.
func (g *Grep) Prepare(input json.RawMessage, env *Env) (*Plan, error) {
	var in grepInput
	if inputErr := decodeToolObject("grep", input, &in); inputErr != nil {
		return nil, inputErr
	}
	if in.Pattern == nil || *in.Pattern == "" {
		return nil, invalidInput("grep", "pattern must not be empty")
	}
	if strings.ContainsRune(*in.Pattern, 0) {
		return nil, invalidInput("grep", "pattern must not contain a NUL byte")
	}
	if len(in.Path) > maxPathLen {
		return nil, invalidInput("grep", "path is longer than %d bytes", maxPathLen)
	}
	if len(in.Include) > 1024 || strings.ContainsRune(in.Include, 0) {
		return nil, invalidInput("grep", "include is too long or contains a NUL byte")
	}
	limit, limitErr := validateSearchLimit("grep", in.Limit)
	if limitErr != nil {
		return nil, limitErr
	}
	caseSensitive := true
	if in.CaseSensitive != nil {
		caseSensitive = *in.CaseSensitive
	}
	if env == nil || env.Jail == nil {
		return nil, &Error{Type: "internal_error", Message: "The grep tool has no session context."}
	}

	target, display, resolveErr := resolveSearchTarget(env, in.Path, ".")
	if resolveErr != nil {
		return nil, resolveErr
	}
	pattern := *in.Pattern
	checks := searchPermissionChecks(env, target, permission.ActionGrep, pattern)
	approvalMeta := map[string]any{
		"root":          ".",
		"literal":       in.Literal,
		"caseSensitive": caseSensitive,
		"limit":         limit,
	}
	if in.Path != "" {
		approvalMeta["path"] = in.Path
	}
	if in.Include != "" {
		approvalMeta["include"] = in.Include
	}
	metadata, metaErr := metadataJSON(approvalMeta)
	if metaErr != nil {
		return nil, metaErr
	}

	return &Plan{
		Checks:   checks,
		Metadata: metadata,
		Run: func(ctx context.Context) (*Result, error) {
			return runGrep(ctx, env, target, display, grepOptions{
				pattern:       pattern,
				include:       in.Include,
				literal:       in.Literal,
				caseSensitive: caseSensitive,
				limit:         limit,
			})
		},
	}, nil
}

type grepOptions struct {
	pattern       string
	include       string
	literal       bool
	caseSensitive bool
	limit         int
}

func runGrep(ctx context.Context, env *Env, target *pathjail.Target, display string, opts grepOptions) (*Result, error) {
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
	if !info.IsDir() && !info.Mode().IsRegular() {
		return nil, &Error{
			Type:     "not_a_regular_file",
			Message:  fmt.Sprintf("Search path is not a regular file or directory: %s", display),
			Metadata: pathMetadata(display),
		}
	}

	root := target.Canonical
	cwd := root
	fileArg := "."
	if !info.IsDir() {
		cwd = filepath.Dir(root)
		fileArg = filepath.Base(root)
	}

	args := []string{"--no-config", "--json", "--hidden", "--no-messages", "--sort=path"}
	if opts.literal {
		args = append(args, "--fixed-strings")
	}
	if !opts.caseSensitive {
		args = append(args, "--ignore-case")
	}
	if opts.include != "" {
		args = append(args, "--glob="+opts.include)
	}
	args = append(args, "--glob=!**/.git/**", "--", opts.pattern, fileArg)

	collected := make([]grepMatch, 0, min(opts.limit+1, maxSearchLimit))
	total := 0
	drainBytes := 0
	totalExact := true
	outcome, runErr := runRipgrep(ctx, env, cwd, args, func(line []byte) (bool, error) {
		var event rgJSONEvent
		if err := json.Unmarshal(line, &event); err != nil {
			return true, err
		}
		if event.Type != "match" {
			return false, nil
		}
		total++
		if len(collected) >= opts.limit+1 {
			drainBytes += len(line)
			if drainBytes > maxGrepDrainBytes {
				totalExact = false
				return true, nil
			}
			return false, nil
		}
		relPath := normalizeSearchRel(rgFieldText(event.Data.Path.Text, event.Data.Path.Bytes))
		lineText := strings.TrimRight(rgFieldText(event.Data.Lines.Text, event.Data.Lines.Bytes), "\r\n")
		// shelltext.Normalize strips ANSI escapes and NULs and clamps at the
		// shared 2,000-rune line budget.
		lineText = shelltext.Normalize([]byte(lineText))
		abs := filepath.Clean(filepath.Join(cwd, filepath.FromSlash(relPath)))
		collected = append(collected, grepMatch{
			absPath: abs,
			relPath: sessionRelativePath(env.Jail.SessionDir(), abs),
			line:    event.Data.LineNumber,
			offset:  event.Data.AbsoluteOffset,
			text:    lineText,
		})
		return false, nil
	})
	if runErr != nil {
		return nil, runErr
	}
	if outcome.Code == 2 && isInvalidRegexStderr(outcome.Stderr) {
		return nil, &Error{
			Type:    "invalid_pattern",
			Message: "Invalid regex pattern: " + boundedSearchReason(outcome.Stderr),
		}
	}
	if outcome.Code == 2 && isInvalidGlobStderr(outcome.Stderr) {
		return nil, &Error{
			Type:    "invalid_pattern",
			Message: "Invalid include glob pattern: " + boundedSearchReason(outcome.Stderr),
		}
	}
	sort.SliceStable(collected, func(i, j int) bool {
		if collected[i].absPath != collected[j].absPath {
			return collected[i].absPath < collected[j].absPath
		}
		if collected[i].line != collected[j].line {
			return collected[i].line < collected[j].line
		}
		return collected[i].offset < collected[j].offset
	})
	if len(collected) > opts.limit {
		collected = collected[:opts.limit]
	}

	matches, lines, truncated := formatGrepMatches(collected, total > len(collected) || !totalExact)
	if len(collected) == 0 {
		matches = []grepMatch{}
	}

	outMetadata, err := metadataJSON(map[string]any{
		"matches":    len(matches),
		"total":      total,
		"totalExact": totalExact,
		"truncated":  truncated,
		"items":      matchesToMetadata(matches),
	})
	if err != nil {
		return nil, err
	}
	return &Result{
		Content:  []protocol.ToolContentPart{{Type: "text", Text: strings.Join(lines, "\n")}},
		Metadata: outMetadata,
	}, nil
}

func rgFieldText(text, encoded string) string {
	if text != "" {
		return text
	}
	if encoded != "" {
		if decoded, err := base64.StdEncoding.DecodeString(encoded); err == nil {
			return string(decoded)
		}
	}
	return text
}

type grepMatchJSON struct {
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Offset int64  `json:"offset"`
	Text   string `json:"text"`
}

func matchesToMetadata(matches []grepMatch) []grepMatchJSON {
	items := make([]grepMatchJSON, 0, len(matches))
	for _, m := range matches {
		items = append(items, grepMatchJSON{
			Path: m.relPath, Line: m.line, Offset: m.offset, Text: m.text,
		})
	}
	return items
}

func formatGrepMatches(matches []grepMatch, more bool) ([]grepMatch, []string, bool) {
	included := make([]grepMatch, 0, len(matches))
	lines := make([]string, 0, len(matches)+len(matches)/4+6)
	usedBytes := searchTextFooterBytes
	currentPath := ""
	for _, m := range matches {
		cost := len(fmt.Sprint(m.line)) + len(m.text) + 16
		isNewFile := m.absPath != currentPath
		if isNewFile {
			cost += len(m.absPath) + 3
		}
		if len(included) > 0 && usedBytes+cost > maxSearchTextBytes {
			more = true
			break
		}
		if isNewFile {
			if currentPath != "" {
				lines = append(lines, "")
				usedBytes++
			}
			lines = append(lines, m.absPath+":")
			currentPath = m.absPath
		}
		lines = append(lines, fmt.Sprintf("  Line %d: %s", m.line, m.text))
		usedBytes += cost
		included = append(included, m)
	}
	truncated := more
	var out []string
	if len(included) == 0 {
		out = append(out, "No matches found")
	} else {
		out = append(out, fmt.Sprintf("Found %d matches", len(included)), "")
		out = append(out, lines...)
	}
	if truncated {
		out = append(out,
			"",
			"(Results are truncated: showing first "+strconv.Itoa(len(included))+
				" results. Consider using a more specific path or pattern.)")
	}
	return included, out, truncated
}
