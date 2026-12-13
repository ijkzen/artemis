// Package shellscan extracts the commands and directories a shell program
// mentions, for the permission gate.
//
// The extraction follows OpenCode V2's legacy scanner: every simple command
// other than a directory builtin is one shell resource, printed from its
// original source span including redirections; each resource carries the
// deterministic `always` prefix from OpenCode's ARITY table. Directory
// builtins contribute external-directory candidates. Content reads, wrapper
// unwrapping, and read inference are not part of this contract.
//
// The scanner is for matching only. Execution always uses the original bytes;
// a resource is never executed. It is a gate, not a sandbox: an allowed
// command runs with the server user's authority.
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
	// Unanalyzable reports that no resource extraction was possible. The shell
	// tool fails the call; it never runs and never asks.
	Unanalyzable bool
	// Reason explains an unanalyzable result. It is for the failure text.
	Reason string
	// Commands are the shell resources in source order.
	Commands []Command
	// Directories are static directory-builtin targets that may be external.
	Directories []PathCandidate
}

// Command is one simple command.
type Command struct {
	// Resource is the command's exact source text, including redirections.
	Resource string
	// Pattern is the OpenCode `always` prefix for this command.
	Pattern string
}

// PathCandidate is one static directory-builtin target.
type PathCandidate struct {
	// Path is an absolute lexical path. A relative word is resolved against the
	// workdir the command starts in, never against a directory an earlier
	// command changed to.
	Path string
}

// Scan analyzes command with language. workdir is the absolute directory the
// command starts in.
func Scan(command string, language Language, workdir string) Analysis {
	s := &scanner{source: command, workdir: workdir}
	return s.scan(language)
}

// scanner carries the extraction state.
type scanner struct {
	source  string
	workdir string
	// nodes counts AST nodes across the command and every nested substitution.
	nodes  int
	bad    bool
	reason string

	commands    []Command
	directories []PathCandidate
}

func (s *scanner) scan(language Language) Analysis {
	if language == LanguageUnknown {
		return s.unanalyzable("the shell language is not analyzable")
	}
	if len(s.source) > MaxInputBytes {
		return s.unanalyzable("the command exceeds the 1 MiB scanner limit")
	}
	parser := syntax.NewParser(syntax.Variant(language.variant()))
	file, err := parser.Parse(strings.NewReader(s.source), "<command>")
	if err != nil {
		return s.unanalyzable("the command could not be parsed")
	}
	s.nodes = s.countNodes(file)
	if s.nodes > MaxNodes {
		return s.unanalyzable("the command exceeds the AST node limit")
	}

	s.walkStmts(file.Stmts, 1)
	if s.bad {
		return s.unanalyzable(s.reason)
	}
	return Analysis{Commands: s.commands, Directories: s.directories}
}

func (s *scanner) unanalyzable(reason string) Analysis {
	return Analysis{Unanalyzable: true, Reason: reason}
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

// walkStmts walks a statement list in source order.
func (s *scanner) walkStmts(stmts []*syntax.Stmt, depth int) {
	for _, stmt := range stmts {
		if s.bad {
			return
		}
		s.walkStmt(stmt, depth)
	}
}

// walkStmt walks one statement: its command, then its redirection
// substitutions. OpenCode visits the outer command before the substitutions it
// contains.
func (s *scanner) walkStmt(stmt *syntax.Stmt, depth int) {
	if stmt == nil || s.bad {
		return
	}
	if !s.entered(depth) {
		return
	}
	s.walkCommand(stmt, stmt.Cmd, depth+1)
	for _, redir := range stmt.Redirs {
		s.walkRedirect(redir, depth+1)
	}
}

// walkCommand walks one command node.
func (s *scanner) walkCommand(stmt *syntax.Stmt, cmd syntax.Command, depth int) {
	if cmd == nil || s.bad {
		return
	}
	if !s.entered(depth) {
		return
	}
	switch c := cmd.(type) {
	case *syntax.CallExpr:
		if len(c.Args) == 0 {
			// A bare assignment list changes only this shell's variables.
			s.walkCallSubstitutions(c, depth+1)
			return
		}
		if s.cwdCall(c) {
			s.changeDir(c.Args[1:])
			s.walkCallSubstitutions(c, depth+1)
			return
		}
		s.emit(stmt)
		s.walkCallSubstitutions(c, depth+1)
	case *syntax.DeclClause:
		s.emit(stmt)
		s.walkDeclSubstitutions(c, depth+1)
	case *syntax.BinaryCmd:
		s.walkStmt(c.X, depth+1)
		s.walkStmt(c.Y, depth+1)
	case *syntax.Subshell:
		s.walkStmts(c.Stmts, depth+1)
	case *syntax.Block:
		s.walkStmts(c.Stmts, depth+1)
	case *syntax.IfClause:
		s.walkIf(c, depth)
	case *syntax.ForClause:
		s.walkLoop(c.Loop, depth+1)
		s.walkStmts(c.Do, depth+1)
	case *syntax.WhileClause:
		s.walkStmts(c.Cond, depth+1)
		s.walkStmts(c.Do, depth+1)
	case *syntax.CaseClause:
		s.walkWordSubstitutions(c.Word, depth+1)
		for _, item := range c.Items {
			s.walkStmts(item.Stmts, depth+1)
		}
	case *syntax.FuncDecl:
		// OpenCode's scanner descends into the body; the body commands are
		// resources of their own.
		s.walkStmt(c.Body, depth+1)
	case *syntax.CoprocClause:
		s.walkStmt(c.Stmt, depth+1)
	case *syntax.TimeClause:
		s.walkStmt(c.Stmt, depth+1)
	case *syntax.LetClause:
		s.walkSubstitutions(c, depth+1)
	case *syntax.ArithmCmd:
		s.walkSubstitutions(c, depth+1)
	case *syntax.TestClause:
		s.walkSubstitutions(c, depth+1)
	default:
		s.fail(fmt.Sprintf("unsupported shell construct %T", cmd))
	}
}

// walkIf walks both branches in source order.
func (s *scanner) walkIf(c *syntax.IfClause, depth int) {
	s.walkStmts(c.Cond, depth+1)
	s.walkStmts(c.Then, depth+1)
	if c.Else != nil {
		s.walkIf(c.Else, depth+1)
	}
}

// walkLoop walks a for loop's words or arithmetic expressions for command
// substitutions.
func (s *scanner) walkLoop(loop syntax.Loop, depth int) {
	switch l := loop.(type) {
	case *syntax.WordIter:
		for _, word := range l.Items {
			s.walkWordSubstitutions(word, depth+1)
		}
	case *syntax.CStyleLoop:
		s.walkSubstitutions(l, depth+1)
	}
}

// walkRedirect records only the substitutions a redirection target runs.
// Redirect targets are not directory candidates, matching OpenCode's scanner.
func (s *scanner) walkRedirect(redir *syntax.Redirect, depth int) {
	if redir == nil {
		return
	}
	s.walkWordSubstitutions(redir.Word, depth+1)
	if redir.Op == syntax.Hdoc || redir.Op == syntax.DashHdoc {
		s.walkWordSubstitutions(redir.Hdoc, depth+1)
	}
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
