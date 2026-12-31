package memory

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// HasIndexRedirect reports whether command contains an output-like shell
// redirection whose literal target resolves to a top-level MEMORY.md of roots.
// Pure input operators {RdrIn, Hdoc, DashHdoc, WordHdoc, DplIn} are ignored;
// parse errors return false (normal shell analysis rejects them separately).
func HasIndexRedirect(command string, posixGrammar bool, workdir string, roots []string) bool {
	if len(roots) == 0 {
		return false
	}
	file, err := parseShellAST(command, posixGrammar)
	if err != nil {
		return false
	}
	found := false
	syntax.Walk(file, func(n syntax.Node) bool {
		if found {
			return false
		}
		r, ok := n.(*syntax.Redirect)
		if !ok || r.Word == nil {
			return true
		}
		switch r.Op {
		case syntax.RdrIn, syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc, syntax.DplIn:
			return true
		}
		target, ok := staticWord(r.Word)
		if !ok || target == "" {
			return true
		}
		resolved := resolveLexical(workdir, target)
		for _, root := range roots {
			if root != "" && IsIndexPath(root, resolved) {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func parseShellAST(command string, posixGrammar bool) (*syntax.File, error) {
	variant := syntax.LangBash
	if posixGrammar {
		variant = syntax.LangPOSIX
	}
	return syntax.NewParser(syntax.Variant(variant)).Parse(strings.NewReader(command), "<memory-policy>")
}

// staticWord returns the literal string value of a word only when it contains
// no parameter/command/arith substitution, process substitution, or glob-free
// expansion constructs; unquoted plain Lit (which may include '*' for globs) is
// returned verbatim so callers can apply their own glob rules.
func staticWord(w *syntax.Word) (string, bool) {
	if w == nil {
		return "", false
	}
	var b strings.Builder
	for _, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			b.WriteString(p.Value)
		case *syntax.SglQuoted:
			if p.Dollar {
				return "", false
			}
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			if p.Dollar {
				return "", false
			}
			for _, inner := range p.Parts {
				lit, ok := inner.(*syntax.Lit)
				if !ok {
					return "", false
				}
				b.WriteString(lit.Value)
			}
		default:
			return "", false
		}
	}
	return b.String(), true
}

func resolveLexical(workdir, target string) string {
	if filepath.IsAbs(target) {
		return filepath.Clean(target)
	}
	return filepath.Clean(filepath.Join(workdir, target))
}

// IsAllowedMemoryBash implements the background memory Bash policy: read-only
// AST-approved commands or narrow single rm of absolute .md files in roots.
func IsAllowedMemoryBash(command string, posixGrammar bool, workdir string, roots []string) bool {
	if strings.TrimSpace(command) == "" || len(roots) == 0 {
		return false
	}
	file, err := parseShellAST(command, posixGrammar)
	if err != nil || file == nil {
		return false
	}
	return isNarrowMemoryRMAST(file, workdir, roots) || isReadOnlyBashAST(file)
}

var shortRecursiveFlagRe = regexp.MustCompile(`^-[a-zA-Z]*[rR]`)

func isNarrowMemoryRMAST(file *syntax.File, workdir string, roots []string) bool {
	if len(file.Stmts) != 1 {
		return false
	}
	// No redirects anywhere in the AST, including nested structures.
	redirs := 0
	syntax.Walk(file, func(n syntax.Node) bool {
		if _, ok := n.(*syntax.Redirect); ok {
			redirs++
		}
		return true
	})
	if redirs > 0 {
		return false
	}
	st := file.Stmts[0]
	if st.Background || st.Negated || st.Coprocess || len(st.Redirs) > 0 {
		return false
	}
	call, ok := st.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Assigns) > 0 || len(call.Args) == 0 {
		return false
	}
	argv := make([]string, 0, len(call.Args))
	for _, w := range call.Args {
		s, ok := staticWord(w)
		if !ok {
			return false
		}
		argv = append(argv, s)
	}
	if argv[0] != "rm" {
		return false
	}
	flagsDone := false
	pathCount := 0
	for _, arg := range argv[1:] {
		if !flagsDone {
			if arg == "--" {
				flagsDone = true
				continue
			}
			if strings.HasPrefix(arg, "-") && arg != "-" {
				if arg == "--recursive" || shortRecursiveFlagRe.MatchString(arg) {
					return false
				}
				continue
			}
		}
		if strings.ContainsAny(arg, "*?[") || !filepath.IsAbs(arg) || !strings.HasSuffix(arg, ".md") {
			return false
		}
		if ContainingRoot(roots, arg) == "" {
			return false
		}
		pathCount++
	}
	return pathCount > 0
}

// IsReadOnlyBash reports whether command is proven read-only by the Bash AST
// policy (used to skip post-Bash index reconcile). Narrow rm returns false.
func IsReadOnlyBash(command string, posixGrammar bool) bool {
	if strings.TrimSpace(command) == "" {
		return false
	}
	file, err := parseShellAST(command, posixGrammar)
	if err != nil {
		return false
	}
	return isReadOnlyBashAST(file)
}

func isReadOnlyBashAST(file *syntax.File) bool {
	if file == nil || len(file.Stmts) == 0 {
		return false
	}
	for _, st := range file.Stmts {
		if !stmtReadOnly(st) {
			return false
		}
	}
	// Also verify there are no redirects or proc substitutions hidden anywhere.
	bad := false
	syntax.Walk(file, func(n syntax.Node) bool {
		switch n.(type) {
		case *syntax.Redirect, *syntax.ProcSubst, *syntax.CmdSubst, *syntax.ArithmExp, *syntax.ParamExp:
			bad = true
			return false
		}
		return true
	})
	return !bad
}

func stmtReadOnly(st *syntax.Stmt) bool {
	if st == nil || st.Background || st.Negated || st.Coprocess || st.Disown || len(st.Redirs) > 0 {
		return false
	}
	switch cmd := st.Cmd.(type) {
	case *syntax.CallExpr:
		return callReadOnly(cmd)
	case *syntax.BinaryCmd:
		if cmd.Op != syntax.AndStmt && cmd.Op != syntax.OrStmt && cmd.Op != syntax.Pipe {
			return false
		}
		return stmtReadOnly(cmd.X) && stmtReadOnly(cmd.Y)
	default:
		return false
	}
}

var readOnlySimpleCommands = map[string]bool{
	"pwd": true, "ls": true, "cat": true, "head": true, "tail": true,
	"wc": true, "stat": true, "file": true, "grep": true, "du": true,
	"df": true, "realpath": true, "readlink": true, "basename": true,
	"dirname": true, "cut": true, "tr": true, "which": true, "uname": true,
	"id": true, "whoami": true,
}

func callReadOnly(call *syntax.CallExpr) bool {
	if call == nil || len(call.Assigns) > 0 || len(call.Args) == 0 {
		return false
	}
	argv := make([]string, 0, len(call.Args))
	for _, w := range call.Args {
		s, ok := staticWord(w)
		if !ok {
			return false
		}
		argv = append(argv, s)
	}
	name := argv[0]
	if readOnlySimpleCommands[name] {
		return true
	}
	switch name {
	case "sort":
		for _, a := range argv[1:] {
			if a == "--output" || strings.HasPrefix(a, "--output=") || a == "-o" ||
				(strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsRune(a[1:], 'o')) {
				return false
			}
		}
		return true
	case "rg":
		for _, a := range argv[1:] {
			if a == "--pre" || strings.HasPrefix(a, "--pre=") || a == "--pre-glob" || strings.HasPrefix(a, "--pre-glob=") || a == "--hostname-bin" || strings.HasPrefix(a, "--hostname-bin=") {
				return false
			}
		}
		return true
	case "date":
		for _, a := range argv[1:] {
			if a == "-s" || a == "--set" || strings.HasPrefix(a, "--set=") {
				return false
			}
		}
		return true
	case "find":
		for _, a := range argv[1:] {
			switch a {
			case "-delete", "-exec", "-execdir", "-ok", "-okdir", "-fls", "-fprint", "-fprint0", "-fprintf":
				return false
			}
		}
		return true
	case "git":
		if len(argv) < 2 {
			return false
		}
		switch argv[1] {
		case "status", "diff", "log", "show", "rev-parse", "ls-files":
		default:
			return false
		}
		for _, a := range argv[2:] {
			if a == "-c" || strings.HasPrefix(a, "-c") && !strings.HasPrefix(a, "--") || strings.HasPrefix(a, "--config") {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// EvaluateToolPolicy implements ZCode's background memory tool policy over
// Artemis tool names and schemas. Callers pass the advertised tool name set for
// the extraction request; unregistered tools get the exact no-such-tool string.
func EvaluateToolPolicy(toolName string, input json.RawMessage, roots []string, posixGrammar bool, workdir string, advertised map[string]bool) (bool, string) {
	if advertised != nil && !advertised[toolName] {
		return false, fmt.Sprintf("<tool_use_error>Error: No such tool available: %s</tool_use_error>", toolName)
	}
	switch toolName {
	case "read", "glob", "grep":
		return true, ""
	case "write", "edit":
		var in struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(input, &in)
		if in.Path != "" {
			resolved := resolveLexical(workdir, in.Path)
			if SafePolicyMarkdownPath(roots, resolved) != "" {
				return true, ""
			}
		}
		return false, otherToolDenyReason(roots)
	case "bash":
		var in struct {
			Command    string `json:"command"`
			Background bool   `json:"background"`
		}
		_ = json.Unmarshal(input, &in)
		if in.Background {
			return false, bashDenyReason(roots)
		}
		if IsAllowedMemoryBash(in.Command, posixGrammar, workdir, roots) {
			return true, ""
		}
		return false, bashDenyReason(roots)
	default:
		return false, otherToolDenyReason(roots)
	}
}

func bashDenyReason(roots []string) string {
	return "Only read-only shell commands and rm with all paths inside " + strings.Join(roots, ", ") +
		" are permitted in this context (ls, find, grep, cat, stat, wc, head, tail, and similar)"
}

func otherToolDenyReason(roots []string) string {
	return "only read, glob, grep, read-only bash, and write/edit within " + strings.Join(roots, ", ") + " are allowed"
}

// BashDenyReasonForRoots and ToolDenyReasonForRoots expose the fixed deny texts
// for the defense-in-depth permission authorizer so both paths match verbatim.
func BashDenyReasonForRoots(roots []string) string { return bashDenyReason(roots) }
func ToolDenyReasonForRoots(roots []string) string { return otherToolDenyReason(roots) }
