package shellscan

import (
	"os"
	"path/filepath"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// cwdBuiltins change the inferred working directory. OpenCode's scanner treats
// them as directory candidates, not shell resources.
var cwdBuiltins = map[string]bool{
	"cd": true, "chdir": true, "pushd": true, "popd": true,
}

// cwdCall reports whether the call is a directory builtin with no prefix
// assignments. OpenCode's token list starts with the assignment, so
// `FOO=bar cd /tmp` is an ordinary command there too.
func (s *scanner) cwdCall(c *syntax.CallExpr) bool {
	if c == nil || len(c.Assigns) > 0 || len(c.Args) == 0 {
		return false
	}
	return cwdBuiltins[s.text(c.Args[0])]
}

// emit records one command with its OpenCode save pattern.
func (s *scanner) emit(stmt *syntax.Stmt) {
	resource := s.statementText(stmt)
	if resource == "" {
		return
	}
	tokens := s.tokens(stmt)
	if len(tokens) == 0 {
		return
	}
	s.commands = append(s.commands, Command{Resource: resource, Pattern: savePattern(tokens)})
}

// statementText returns the command's source span plus its redirections, like
// OpenCode's redirected_statement text. Statement separators are not part of
// the span.
func (s *scanner) statementText(stmt *syntax.Stmt) string {
	if stmt == nil || stmt.Cmd == nil {
		return ""
	}
	start, end := stmt.Cmd.Pos().Offset(), stmt.Cmd.End().Offset()
	for _, redir := range stmt.Redirs {
		if redir.End().Offset() > end {
			end = redir.End().Offset()
		}
	}
	if int(end) > len(s.source) || end <= start {
		return ""
	}
	return strings.TrimSpace(s.source[start:end])
}

// tokens returns the command's source tokens: prefix assignments first, then
// the words. A declaration clause contributes its variant word.
func (s *scanner) tokens(stmt *syntax.Stmt) []string {
	if stmt == nil {
		return nil
	}
	switch c := stmt.Cmd.(type) {
	case *syntax.CallExpr:
		out := make([]string, 0, len(c.Assigns)+len(c.Args))
		for _, assign := range c.Assigns {
			if text := s.text(assign); text != "" {
				out = append(out, text)
			}
		}
		for _, word := range c.Args {
			if text := s.text(word); text != "" {
				out = append(out, text)
			}
		}
		return out
	case *syntax.DeclClause:
		if c.Variant != nil && c.Variant.Value != "" {
			return []string{c.Variant.Value}
		}
	}
	return nil
}

// text returns the node's original source span, trimmed. Resources keep the
// command's whitespace, quoting, and redirections, like OpenCode's node text.
func (s *scanner) text(node syntax.Node) string {
	if node == nil {
		return ""
	}
	start, end := node.Pos().Offset(), node.End().Offset()
	if int(end) > len(s.source) || end <= start {
		return ""
	}
	return strings.TrimSpace(s.source[start:end])
}

// changeDir records each static directory argument. OpenCode resolves the
// arguments against the workdir the command starts in and skips anything it
// cannot expand; it does not track the shell's directory between commands.
func (s *scanner) changeDir(argv []*syntax.Word) {
	for _, word := range argv {
		value := s.directoryArgument(word)
		if value == "" {
			continue
		}
		s.directories = append(s.directories, PathCandidate{Path: resolveDirectory(s.workdir, value)})
	}
}

// directoryArgument mirrors OpenCode's directoryArgument: strip one pair of
// surrounding quotes, reject flags and unexpandable shell expressions, and
// expand a leading tilde.
func (s *scanner) directoryArgument(word *syntax.Word) string {
	value := strings.TrimSpace(s.text(word))
	if value == "" || strings.HasPrefix(value, "-") {
		return ""
	}
	if len(value) >= 2 {
		quote := value[0]
		if (quote == '\'' || quote == '"') && value[len(value)-1] == quote {
			value = value[1 : len(value)-1]
		}
	}
	if value == "" || strings.HasPrefix(value, "-") {
		return ""
	}
	// Unknown shell expressions cannot be resolved during permission analysis.
	if strings.ContainsAny(value, "$`") || strings.HasPrefix(value, "(") {
		return ""
	}
	if value == "~" || strings.HasPrefix(value, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		if value == "~" {
			return home
		}
		return filepath.Join(home, value[2:])
	}
	return value
}

// resolveDirectory resolves a directory argument against the starting workdir.
func resolveDirectory(workdir, value string) string {
	if filepath.IsAbs(value) {
		return filepath.Clean(value)
	}
	return filepath.Clean(filepath.Join(workdir, value))
}

// walkCallSubstitutions walks the commands inside a call's substitutions.
func (s *scanner) walkCallSubstitutions(c *syntax.CallExpr, depth int) {
	s.walkSubstitutions(c, depth+1)
}

// walkDeclSubstitutions walks a declaration's substitution values.
func (s *scanner) walkDeclSubstitutions(c *syntax.DeclClause, depth int) {
	s.walkSubstitutions(c, depth+1)
}

// walkWordSubstitutions finds and walks every command or process substitution
// inside a word.
func (s *scanner) walkWordSubstitutions(word *syntax.Word, depth int) {
	if word == nil || s.bad {
		return
	}
	s.walkSubstitutions(word, depth+1)
}

// walkSubstitutions walks the substitutions of any node. A substitution runs
// its own statements and cannot change the outer shell's directory.
func (s *scanner) walkSubstitutions(node syntax.Node, depth int) {
	if node == nil || s.bad {
		return
	}
	if !s.entered(depth) {
		return
	}
	syntax.Walk(node, func(child syntax.Node) bool {
		if s.bad {
			return false
		}
		switch n := child.(type) {
		case *syntax.CmdSubst:
			s.walkStmts(n.Stmts, depth+1)
			return false
		case *syntax.ProcSubst:
			s.walkStmts(n.Stmts, depth+1)
			return false
		}
		return true
	})
}
