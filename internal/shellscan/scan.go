// Package shellscan is the fail-closed shell command scanner behind the shell
// permission gate. It parses a command with the same grammar the execution
// shell uses, extracts the simple commands and paths the command mentions, and
// reports an unanalyzable program whenever it cannot account for what will run.
//
// The scanner is for matching only. Execution always uses the original bytes;
// a normalized resource is never executed. It is a gate, not a sandbox: an
// approved command runs with the server user's authority.
package shellscan

import (
	"fmt"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Scanner limits from the threat model (SH-1).
const (
	// MaxInputBytes bounds the command the scanner parses.
	MaxInputBytes = 1 << 20
	// MaxNodes bounds the AST node count.
	MaxNodes = 100_000
	// MaxNesting bounds structural nesting.
	MaxNesting = 100
)

// Language is the scanner grammar. It must match the shell that will execute
// the command.
type Language int

// Shell languages the scanner can analyze.
const (
	// LanguageUnknown makes every command unanalyzable. It is used for shells
	// with no supported grammar, such as cmd.exe and fish.
	LanguageUnknown Language = iota
	// LanguageBash covers bash and zsh.
	LanguageBash
	// LanguagePOSIX covers sh and dash.
	LanguagePOSIX
)

// Analysis is one command's permission-relevant structure.
type Analysis struct {
	// Unanalyzable reports that no safe resource extraction was possible. The
	// caller must ask once for WholeCommand and add an all-directories
	// external check; no saved pattern may be offered.
	Unanalyzable bool
	// Reason explains an unanalyzable result. It is for logs, never a rule.
	Reason string
	// WholeCommand is the whitespace-normalized original program, set when
	// Unanalyzable is true.
	WholeCommand string
	// Commands are the normalized simple commands that are shell resources, in
	// execution order.
	Commands []Command
	// Directories are static path candidates that may be external.
	Directories []PathCandidate
	// ReadPaths are static operands of content-reading commands.
	ReadPaths []string
	// DynamicPath reports a cd or redirection target the scanner could not
	// resolve. The caller adds a single external_directory:* check.
	DynamicPath bool
}

// Command is one simple command.
type Command struct {
	// Resource is the canonical printed command, for example "git status".
	Resource string
	// Pattern is the deterministic saved pattern for this command alone, empty
	// when none exists.
	Pattern string
}

// PathCandidate is one static path the command mentions.
type PathCandidate struct {
	// Path is an absolute lexical path. Relative words were resolved against
	// the inferred working directory.
	Path string
	// RequireExists suppresses an external check when the path does not exist:
	// a general argument or cd target that does not exist cannot reach
	// anything. Redirection targets are kept even when missing.
	RequireExists bool
}

// Scan analyzes command with language. workdir is the absolute directory the
// command starts in; relative words are resolved against the inferred shell
// working directory, never against the server's own.
func Scan(command string, language Language, workdir string) Analysis {
	s := &scanner{workdir: workdir}
	return s.scan(command, language)
}

// Unanalyzable builds the whole-command analysis for a program the caller
// already knows it cannot analyze (an unsupported shell).
func Unanalyzable(command, reason string) Analysis {
	return Analysis{
		Unanalyzable: true,
		Reason:       reason,
		WholeCommand: normalizeRaw(command),
	}
}

// scanner carries the extraction state.
type scanner struct {
	workdir string
	// nodes counts AST nodes across the command and every nested -c script.
	nodes  int
	bad    bool
	reason string

	commands    []Command
	directories []PathCandidate
	readPaths   []string
	dynamicPath bool
}

// scanState is the inferred shell state along one linear execution path.
type scanState struct {
	cwd      string
	cwdKnown bool
}

func (s *scanner) scan(command string, language Language) Analysis {
	if language == LanguageUnknown {
		return Unanalyzable(command, "the shell language is not analyzable")
	}
	if len(command) > MaxInputBytes {
		return Unanalyzable(command, "the command exceeds the 1 MiB scanner limit")
	}
	parser := syntax.NewParser(syntax.Variant(language.variant()))
	file, err := parser.Parse(strings.NewReader(command), "<command>")
	if err != nil {
		return Unanalyzable(command, "the command could not be parsed")
	}
	s.nodes = s.countNodes(file)
	if s.nodes > MaxNodes {
		return Unanalyzable(command, "the command exceeds the AST node limit")
	}

	s.walkStmts(file.Stmts, scanState{cwd: s.workdir, cwdKnown: true}, 1)
	if s.bad {
		return Unanalyzable(command, s.reason)
	}
	return Analysis{
		Commands:    s.commands,
		Directories: s.directories,
		ReadPaths:   s.readPaths,
		DynamicPath: s.dynamicPath,
	}
}

// countNodes counts every node in the tree, stopping once the limit is
// exceeded.
func (s *scanner) countNodes(node syntax.Node) int {
	count := 0
	syntax.Walk(node, func(syntax.Node) bool {
		count++
		return count <= MaxNodes
	})
	return count
}

// variant maps the scanner language to the parser grammar.
func (l Language) variant() syntax.LangVariant {
	if l == LanguagePOSIX {
		return syntax.LangPOSIX
	}
	return syntax.LangBash
}

// fail marks the whole program unanalyzable and records why.
func (s *scanner) fail(reason string) {
	if s.bad {
		return
	}
	s.bad = true
	s.reason = reason
}

// walkStmts walks a statement list in order. Working-directory changes
// propagate along the sequence.
func (s *scanner) walkStmts(stmts []*syntax.Stmt, st scanState, depth int) scanState {
	for _, stmt := range stmts {
		if s.bad {
			return st
		}
		st = s.walkStmt(stmt, st, depth)
	}
	return st
}

// walkStmt walks one statement: its redirections, then its command. A
// background statement runs in a subshell-like copy, so its state never leaks.
func (s *scanner) walkStmt(stmt *syntax.Stmt, st scanState, depth int) scanState {
	if stmt == nil || s.bad {
		return st
	}
	if !s.entered(depth) {
		return st
	}
	if call, ok := stmt.Cmd.(*syntax.CallExpr); ok && len(call.Args) > 0 {
		if program, ok := literalWord(call.Args[0]); ok && scriptInterpreters[program] && hasStdinScript(stmt.Redirs) {
			s.fail("an interpreter reading a heredoc is not analyzable")
			return st
		}
	}
	for _, redir := range stmt.Redirs {
		s.walkRedirect(redir, st, depth+1)
	}
	if stmt.Background || stmt.Coprocess {
		s.walkCommand(stmt.Cmd, st, depth+1)
		return st
	}
	return s.walkCommand(stmt.Cmd, st, depth+1)
}

// walkCommand walks one command node and returns the state after it.
func (s *scanner) walkCommand(cmd syntax.Command, st scanState, depth int) scanState {
	if cmd == nil || s.bad {
		return st
	}
	if !s.entered(depth) {
		return st
	}
	switch c := cmd.(type) {
	case *syntax.CallExpr:
		return s.call(c, st, depth)
	case *syntax.BinaryCmd:
		return s.binary(c, st, depth)
	case *syntax.Subshell:
		s.walkStmts(c.Stmts, st, depth+1)
		return st
	case *syntax.Block:
		return s.walkStmts(c.Stmts, st, depth+1)
	case *syntax.IfClause:
		return s.ifClause(c, st, depth)
	case *syntax.ForClause:
		return s.forClause(c, st, depth)
	case *syntax.WhileClause:
		return s.whileClause(c, st, depth)
	case *syntax.CaseClause:
		return s.caseClause(c, st, depth)
	case *syntax.FuncDecl:
		// A function body can run at any later point, possibly under another
		// name. It cannot be accounted for statically.
		s.fail("function definitions are not analyzable")
		return st
	case *syntax.CoprocClause:
		s.fail("coprocesses are not analyzable")
		return st
	case *syntax.TimeClause:
		if c.Stmt != nil {
			return s.walkStmt(c.Stmt, st, depth+1)
		}
		return st
	case *syntax.DeclClause:
		s.walkSubstitutions(c, st, depth+1)
		return st
	case *syntax.LetClause:
		s.walkSubstitutions(c, st, depth+1)
		return st
	case *syntax.ArithmCmd:
		s.walkSubstitutions(c, st, depth+1)
		return st
	case *syntax.TestClause:
		s.walkSubstitutions(c, st, depth+1)
		return st
	default:
		s.fail(fmt.Sprintf("unsupported shell construct %T", cmd))
		return st
	}
}

// binary walks `&&` and `||` linearly; pipeline stages (and their implicit
// subshells) start from the state before the pipeline.
func (s *scanner) binary(c *syntax.BinaryCmd, st scanState, depth int) scanState {
	switch c.Op {
	case syntax.AndStmt, syntax.OrStmt:
		st = s.walkStmt(c.X, st, depth+1)
		return s.walkStmt(c.Y, st, depth+1)
	default:
		s.walkStmt(c.X, st, depth+1)
		s.walkStmt(c.Y, st, depth+1)
		return st
	}
}

// ifClause walks both branches from the same incoming state and merges the
// outcomes. A branch that may not run makes the directory uncertain.
func (s *scanner) ifClause(c *syntax.IfClause, st scanState, depth int) scanState {
	st = s.walkStmts(c.Cond, st, depth+1)
	thenState := s.walkStmts(c.Then, st, depth+1)
	ends := []scanState{st, thenState}
	if c.Else != nil {
		ends = append(ends, s.walkCommand(c.Else, st, depth+1))
	}
	return mergeStates(ends)
}

// forClause walks the loop body in a copy. Zero iterations is possible, so a
// body that changes the directory leaves it unknown.
func (s *scanner) forClause(c *syntax.ForClause, st scanState, depth int) scanState {
	s.walkLoop(c.Loop, st, depth+1)
	body := s.walkStmts(c.Do, st, depth+1)
	return mergeStates([]scanState{st, body})
}

// whileClause walks condition and body in copies; either may run zero times.
func (s *scanner) whileClause(c *syntax.WhileClause, st scanState, depth int) scanState {
	cond := s.walkStmts(c.Cond, st, depth+1)
	body := s.walkStmts(c.Do, st, depth+1)
	return mergeStates([]scanState{st, cond, body})
}

// caseClause walks one item per possible branch and merges with the no-match
// path.
func (s *scanner) caseClause(c *syntax.CaseClause, st scanState, depth int) scanState {
	s.walkWordSubstitutions(c.Word, st, depth+1)
	ends := []scanState{st}
	for _, item := range c.Items {
		ends = append(ends, s.walkStmts(item.Stmts, st, depth+1))
	}
	return mergeStates(ends)
}

// walkLoop walks a for loop's words or arithmetic expressions for command
// substitutions.
func (s *scanner) walkLoop(loop syntax.Loop, st scanState, depth int) {
	switch l := loop.(type) {
	case *syntax.WordIter:
		for _, word := range l.Items {
			s.walkWordSubstitutions(word, st, depth+1)
		}
	case *syntax.CStyleLoop:
		s.walkSubstitutions(l, st, depth+1)
	}
}

// walkRedirect checks a redirection's file target. A dynamic target cannot be
// inferred, so the caller must ask for any external directory.
func (s *scanner) walkRedirect(redir *syntax.Redirect, st scanState, depth int) {
	if redir == nil {
		return
	}
	// The target may contain a substitution that runs even when the path is
	// dynamic; extract it before deciding the target is unanalyzable.
	s.walkWordSubstitutions(redir.Word, st, depth+1)
	switch redir.Op {
	case syntax.Hdoc, syntax.DashHdoc:
		// The body is data, but it may contain command substitutions.
		s.walkWordSubstitutions(redir.Hdoc, st, depth+1)
		return
	case syntax.WordHdoc:
		return
	case syntax.DplIn, syntax.DplOut:
		// File-descriptor duplication names another descriptor, not a path.
		return
	}
	if redir.Word == nil {
		return
	}
	value, ok := s.pathWord(redir.Word, st)
	if !ok {
		s.dynamicPath = true
		return
	}
	s.addDirectory(value, false)
	if redir.Op == syntax.RdrIn || redir.Op == syntax.RdrInOut {
		// A read redirection is a content read, so sensitive-file asks apply
		// here too.
		s.addReadPath(value)
	}
}

// mergeStates keeps a known directory only when every reachable path leaves
// the shell in the same directory.
func mergeStates(states []scanState) scanState {
	if len(states) == 0 {
		return scanState{}
	}
	merged := states[0]
	for _, state := range states[1:] {
		if !merged.cwdKnown || !state.cwdKnown || merged.cwd != state.cwd {
			merged.cwdKnown = false
			return merged
		}
	}
	return merged
}

// entered reports whether the walker may descend to depth, failing the whole
// program when it nests too far.
func (s *scanner) entered(depth int) bool {
	if depth > MaxNesting {
		s.fail("the command nests deeper than the scanner limit")
		return false
	}
	return true
}

// hasStdinScript reports a redirect that feeds program text on stdin.
func hasStdinScript(redirs []*syntax.Redirect) bool {
	for _, redir := range redirs {
		if redir == nil {
			continue
		}
		switch redir.Op {
		case syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc:
			return true
		}
	}
	return false
}

// normalizeRaw collapses the whitespace of a program that could not be parsed
// into a single-line permission resource.
func normalizeRaw(command string) string {
	return strings.Join(strings.Fields(command), " ")
}
