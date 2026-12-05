package shellscan

import (
	"os"
	"path/filepath"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// cwdBuiltins change the inferred working directory and are not shell
// resources of their own.
var cwdBuiltins = map[string]bool{
	"cd": true, "chdir": true, "pushd": true, "popd": true,
}

// declarationBuiltins are shell state changes, not commands to approve. Their
// substitutions are still scanned.
var declarationBuiltins = map[string]bool{
	"export": true, "declare": true, "typeset": true, "readonly": true,
	"local": true, "unset": true, "unsetenv": true, "nameref": true,
	"alias": true, "unalias": true,
}

// unanalyzablePrograms can run arbitrary code or re-split their arguments.
var unanalyzablePrograms = map[string]bool{
	"eval": true, "source": true, ".": true, "trap": true,
	"xargs": true, "parallel": true,
}

// transparentWrappers run another command without changing its meaning.
var transparentWrappers = map[string]bool{
	"command": true, "builtin": true, "env": true, "time": true,
	"nohup": true, "exec": true,
}

// securityWrappers change identity or start a nested shell. Both the wrapper
// and the inner command are checked.
var securityWrappers = map[string]bool{
	"sudo": true, "doas": true, "su": true,
	"sh": true, "bash": true, "zsh": true, "dash": true,
}

// scriptInterpreters run the program text fed on stdin. A heredoc or
// here-string is a script the command string does not expose as arguments.
var scriptInterpreters = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "fish": true,
	"python": true, "python3": true, "node": true, "deno": true, "bun": true,
	"perl": true, "ruby": true, "php": true, "lua": true,
}

// call handles one simple command: substitutions first, then the program.
func (s *scanner) call(c *syntax.CallExpr, st scanState, depth int) scanState {
	if c == nil || s.bad {
		return st
	}
	for _, assign := range c.Assigns {
		s.walkAssign(assign, st, depth+1)
	}
	for _, arg := range c.Args {
		s.walkWordSubstitutions(arg, st, depth+1)
	}
	if len(c.Args) == 0 {
		// A bare assignment list changes only this shell's variables.
		return st
	}
	program, ok := literalWord(c.Args[0])
	if !ok {
		s.fail("the command name is not static")
		return st
	}
	argv := c.Args[1:]

	switch {
	case cwdBuiltins[program]:
		return s.changeDir(program, argv, st)
	case declarationBuiltins[program]:
		return st
	case unanalyzablePrograms[program]:
		s.fail(program + " is not analyzable")
		return st
	case program == "find" && hasFindExec(argv):
		s.fail("find -exec is not analyzable")
		return st
	case transparentWrappers[program]:
		return s.transparent(program, argv, st, depth)
	case securityWrappers[program]:
		return s.security(program, c, argv, st, depth)
	default:
		s.emitOrdinary(c, program, argv, st)
		return st
	}
}

// changeDir resolves a cd/pushd target, records it for the external-directory
// check, and updates the inferred working directory.
func (s *scanner) changeDir(program string, argv []*syntax.Word, st scanState) scanState {
	if program == "popd" {
		// The stack is not tracked statically.
		s.dynamicPath = true
		st.cwdKnown = false
		return st
	}
	move := dirTarget(argv)
	if move.noChange {
		// pushd -n rotates the stack without changing the directory.
		return st
	}
	if move.stack {
		// pushd +N/-N, popd, and an unknown flag move through a stack the
		// scanner does not track.
		s.dynamicPath = true
		st.cwdKnown = false
		return st
	}
	target := move.target
	if target == nil {
		if program == "pushd" {
			// With no argument pushd swaps the top two entries.
			s.dynamicPath = true
			st.cwdKnown = false
			return st
		}
		home, err := os.UserHomeDir()
		if err != nil {
			s.dynamicPath = true
			st.cwdKnown = false
			return st
		}
		s.addDirectory(home, true)
		st.cwd, st.cwdKnown = home, true
		return st
	}
	if lit, ok := literalWord(target); ok && lit == "-" {
		// cd - returns to the previous directory, which is not tracked.
		s.dynamicPath = true
		st.cwdKnown = false
		return st
	}
	path, ok := s.pathWord(target, st)
	if !ok {
		s.dynamicPath = true
		st.cwdKnown = false
		return st
	}
	s.addDirectory(path, true)
	st.cwd, st.cwdKnown = path, true
	return st
}

// dirMove is one cd/pushd argument classification.
type dirMove struct {
	target   *syntax.Word
	noChange bool
	stack    bool
}

// dirTarget returns the first non-flag cd/pushd argument, whether the command
// was a no-change pushd, and whether it moved through the directory stack.
func dirTarget(argv []*syntax.Word) dirMove {
	afterDashes := false
	for _, word := range argv {
		lit, static := literalWord(word)
		if static && !afterDashes {
			switch lit {
			case "--":
				afterDashes = true
				continue
			case "-n":
				return dirMove{noChange: true}
			}
			if strings.HasPrefix(lit, "+") {
				// pushd +N rotates the stack without a directory name.
				return dirMove{stack: true}
			}
			if strings.HasPrefix(lit, "-") && lit != "-" {
				if lit == "-L" || lit == "-P" || lit == "-e" || lit == "-@" {
					continue
				}
				// -N rotates the stack; other unknown flags do the same.
				return dirMove{stack: true}
			}
		}
		return dirMove{target: word}
	}
	return dirMove{}
}

// transparent unwraps command, builtin, env, time, nohup, and exec. The
// permission resource is the inner command; the wrapper itself adds nothing.
func (s *scanner) transparent(program string, argv []*syntax.Word, st scanState, depth int) scanState {
	inner, ok := s.wrapperInner(program, argv, st)
	switch {
	case !ok:
		// command -v, an unknown env option, or another wrapper whose inner
		// command cannot be identified: fail closed to one whole-command ask.
		s.fail(program + " hides its command")
	case len(inner) > 0:
		s.call(&syntax.CallExpr{Args: inner}, st, depth+1)
	default:
		// env/nohup/exec with no inner command changes nothing worth asking
		// about beyond the wrapper's redirections, already checked.
	}
	return st
}

// wrapperInner returns the inner command words and whether unwrapping
// succeeded. env assignments and wrapper options are skipped.
func (s *scanner) wrapperInner(program string, argv []*syntax.Word, st scanState) ([]*syntax.Word, bool) {
	switch program {
	case "command":
		afterDashes := false
		for i, word := range argv {
			lit, ok := literalWord(word)
			if !ok {
				return nil, false
			}
			if !afterDashes && lit == "--" {
				afterDashes = true
				continue
			}
			if !afterDashes && strings.HasPrefix(lit, "-") {
				if lit == "-v" || lit == "-V" {
					return nil, false
				}
				continue
			}
			return argv[i:], true
		}
		return nil, true
	case "builtin":
		return argv, true
	case "env":
		return s.envInner(argv, st)
	case "nohup":
		return nohupInner(argv)
	case "exec":
		return execInner(argv)
	case "time":
		return timeInner(argv)
	default:
		return nil, false
	}
}

// envInner skips env's options and assignments and returns the command words.
func (s *scanner) envInner(argv []*syntax.Word, st scanState) ([]*syntax.Word, bool) {
	afterDashes := false
	for i := 0; i < len(argv); i++ {
		lit, ok := literalWord(argv[i])
		if !ok {
			if afterDashes || !strings.HasPrefix(wordText(argv[i]), "-") {
				return argv[i:], true
			}
			return nil, false
		}
		if !afterDashes {
			if lit == "--" {
				afterDashes = true
				continue
			}
			if strings.HasPrefix(lit, "-") && lit != "-" {
				if lit == "-S" || lit == "--split-string" || strings.HasPrefix(lit, "--split-string=") {
					return nil, false
				}
				if lit == "-u" || lit == "--unset" || lit == "-C" || lit == "--chdir" {
					if i+1 >= len(argv) {
						return nil, false
					}
					if lit == "-C" || lit == "--chdir" {
						if path, ok := s.pathWord(argv[i+1], st); ok {
							s.addDirectory(path, true)
						}
					}
					i++
					continue
				}
				if strings.HasPrefix(lit, "--unset=") || strings.HasPrefix(lit, "--chdir=") {
					if strings.HasPrefix(lit, "--chdir=") {
						if path, ok := s.resolveWord(strings.TrimPrefix(lit, "--chdir="), st); ok {
							s.addDirectory(path, true)
						}
					}
					continue
				}
				if lit == "-i" || lit == "--ignore-environment" || lit == "-0" || lit == "--null" ||
					lit == "-v" || lit == "--debug" {
					continue
				}
				// Unknown option: fail closed rather than guessing whether it
				// consumes a value.
				return nil, false
			}
			if strings.Contains(lit, "=") && !strings.HasPrefix(lit, "=") {
				continue
			}
		}
		return argv[i:], true
	}
	return nil, true
}

func nohupInner(argv []*syntax.Word) ([]*syntax.Word, bool) {
	for i, word := range argv {
		lit, ok := literalWord(word)
		if !ok {
			return argv[i:], true
		}
		if lit == "--" || lit == "--help" || lit == "--version" {
			if lit == "--" {
				if i+1 < len(argv) {
					return argv[i+1:], true
				}
				return nil, true
			}
			continue
		}
		return argv[i:], true
	}
	return nil, true
}

func execInner(argv []*syntax.Word) ([]*syntax.Word, bool) {
	for i := 0; i < len(argv); i++ {
		lit, ok := literalWord(argv[i])
		if !ok {
			return argv[i:], true
		}
		if lit == "--" {
			if i+1 < len(argv) {
				return argv[i+1:], true
			}
			return nil, true
		}
		if strings.HasPrefix(lit, "-") && lit != "-" {
			if lit == "-a" {
				i++
				continue
			}
			if lit == "-c" || lit == "-l" {
				continue
			}
			return nil, false
		}
		return argv[i:], true
	}
	return nil, true
}

func timeInner(argv []*syntax.Word) ([]*syntax.Word, bool) {
	for i, word := range argv {
		lit, ok := literalWord(word)
		if !ok {
			return argv[i:], true
		}
		if lit == "-p" || lit == "--" {
			continue
		}
		return argv[i:], true
	}
	return nil, true
}

// security checks the wrapper command and then the inner command. A wrapper
// whose inner command cannot be identified is unanalyzable.
func (s *scanner) security(program string, outer *syntax.CallExpr, argv []*syntax.Word, st scanState, depth int) scanState {
	s.emitOrdinary(outer, program, argv, st)
	switch program {
	case "sudo", "doas":
		inner, ok := sudoInner(program, argv)
		if !ok {
			s.fail(program + " hides its command")
			return st
		}
		if len(inner) > 0 {
			s.call(&syntax.CallExpr{Args: inner}, st, depth+1)
		}
	case "su":
		script, ok := flagValue(argv, "-c", "--command", "--session-command")
		if !ok || script == nil {
			s.fail("su without -c starts a shell")
			return st
		}
		s.scanScript(script, LanguagePOSIX, st, depth+1)
	default:
		script, hasC, ok := shellCScript(argv)
		if !ok {
			s.fail(program + " hides its command")
			return st
		}
		if !hasC {
			// Without -c the shell runs a script from a file or stdin (a
			// pipeline, a heredoc, or a redirect). That program text is not
			// visible to the scanner, so the call cannot be saved.
			s.fail(program + " without -c is not analyzable")
			return st
		}
		if script == nil {
			// A usage error: the wrapper fails before running anything.
			return st
		}
		s.scanScript(script, shellLanguage(program), st, depth+1)
	}
	return st
}

// sudoInner skips sudo/doas options and assignments and returns the inner
// command words. A shell request or an option the scanner does not know is
// unanalyzable.
func sudoInner(program string, argv []*syntax.Word) ([]*syntax.Word, bool) {
	valueFlags := map[string]bool{
		"-a": true, "--auth-type": true,
		"-c": true, "--login-class": true,
		"-C": true, "--close-from": true,
		"-D": true, "--chdir": true,
		"-g": true, "--group": true,
		"-h": true, "--host": true,
		"-p": true, "--prompt": true,
		"-R": true, "--chroot": true,
		"-r": true, "--role": true,
		"-T": true, "--command-timeout": true,
		"-t": true, "--type": true,
		"-U": true, "--other-user": true,
		"-u": true, "--user": true,
		"-w": true, "--whitelist-environment": true,
	}
	boolFlags := map[string]bool{
		"-A": true, "--askpass": true, "-b": true, "--background": true,
		"-B": true, "--bell": true, "-E": true, "--preserve-env": true,
		"-e": true, "--edit": true, "-H": true, "--set-home": true,
		"-K": true, "--remove-timestamp": true, "-k": true, "--reset-timestamp": true,
		"-l": true, "--list": true, "-n": true, "--non-interactive": true,
		"-P": true, "--preserve-groups": true, "-S": true, "--stdin": true,
		"-V": true, "--version": true, "-v": true, "--validate": true,
		"--help": true,
	}

	afterDashes := false
	for i := 0; i < len(argv); i++ {
		lit, ok := literalWord(argv[i])
		if !ok {
			return argv[i:], true
		}
		if !afterDashes {
			if lit == "--" {
				afterDashes = true
				continue
			}
			if program == "doas" && lit == "-s" {
				return nil, false
			}
			if program == "sudo" && (lit == "-s" || lit == "-i" || lit == "--shell" || lit == "--login") {
				return nil, false
			}
			if strings.HasPrefix(lit, "-") && lit != "-" {
				switch {
				case valueFlags[lit]:
					i++
					continue
				case boolFlags[lit]:
					continue
				case strings.HasPrefix(lit, "--") && strings.Contains(lit, "="):
					continue
				case len(lit) > 2 && !strings.HasPrefix(lit, "--") && valueFlags[lit[:2]]:
					// -uroot, -D/tmp: the value is attached.
					continue
				default:
					// Guessing whether an unknown option consumes the next
					// word could hide the real command.
					return nil, false
				}
			}
			if strings.Contains(lit, "=") && !strings.HasPrefix(lit, "=") {
				continue
			}
		}
		return argv[i:], true
	}
	return nil, true
}

// shellCScript finds the -c script of sh/bash/zsh/dash. A combined short flag
// such as -lc also selects -c; options that take a value (-o pipefail,
// -O extglob, --rcfile FILE) are skipped.
func shellCScript(argv []*syntax.Word) (*syntax.Word, bool, bool) {
	for i := 0; i < len(argv); i++ {
		lit, ok := literalWord(argv[i])
		if !ok {
			return nil, false, false
		}
		if lit == "--" {
			return nil, false, true
		}
		switch {
		case lit == "-O" || lit == "+O" || lit == "-o" || lit == "+o" ||
			lit == "--rcfile" || lit == "--init-file":
			i++
			continue
		case strings.HasPrefix(lit, "--rcfile=") || strings.HasPrefix(lit, "--init-file="):
			continue
		case !strings.HasPrefix(lit, "-") || lit == "-":
			return nil, false, true
		}
		if lit == "-c" || (strings.HasPrefix(lit, "-") && !strings.HasPrefix(lit, "--") && strings.Contains(lit[1:], "c")) {
			if i+1 >= len(argv) {
				return nil, true, true
			}
			return argv[i+1], true, true
		}
		if tail := strings.TrimLeft(lit, "-+"); strings.HasSuffix(tail, "o") || strings.HasSuffix(tail, "O") {
			i++
			continue
		}
	}
	return nil, false, true
}

// flagValue returns the word following one of names, or nil when the flag is
// absent.
func flagValue(argv []*syntax.Word, names ...string) (*syntax.Word, bool) {
	wanted := map[string]bool{}
	for _, name := range names {
		wanted[name] = true
	}
	for i, word := range argv {
		lit, ok := literalWord(word)
		if !ok {
			continue
		}
		if wanted[lit] {
			if i+1 >= len(argv) {
				return nil, false
			}
			return argv[i+1], true
		}
	}
	return nil, true
}

// scanScript parses a literal -c script and adds its commands to the same
// analysis. The nested shell is a child process, so its directory changes do
// not leak to the outer state.
func (s *scanner) scanScript(word *syntax.Word, language Language, st scanState, depth int) {
	script, ok := literalWord(word)
	if !ok {
		s.fail("a -c script is not a literal")
		return
	}
	if len(script) > MaxInputBytes {
		s.fail("a -c script exceeds the 1 MiB scanner limit")
		return
	}
	parser := syntax.NewParser(syntax.Variant(language.variant()))
	file, err := parser.Parse(strings.NewReader(script), "<command>")
	if err != nil {
		s.fail("a -c script could not be parsed")
		return
	}
	s.nodes += s.countNodes(file)
	if s.nodes > MaxNodes {
		s.fail("the command exceeds the AST node limit")
		return
	}
	s.walkStmts(file.Stmts, st, depth+1)
}

func shellLanguage(program string) Language {
	if program == "sh" || program == "dash" {
		return LanguagePOSIX
	}
	return LanguageBash
}

// emitOrdinary records a simple command as a shell resource and infers the
// paths it mentions.
func (s *scanner) emitOrdinary(call *syntax.CallExpr, program string, argv []*syntax.Word, st scanState) {
	resource, ok := printCall(call)
	if !ok {
		s.fail("the command could not be normalized")
		return
	}
	s.commands = append(s.commands, Command{
		Resource: resource,
		Pattern:  commandPattern(call, program, argv),
	})
	s.inferArgs(argv, st)
	s.inferReads(program, argv, st)
}

// inferArgs records path-looking literal arguments for the external-directory
// check. Bare relative names are not inferred; the scanner is not a sandbox.
func (s *scanner) inferArgs(argv []*syntax.Word, st scanState) {
	for _, word := range argv {
		if !pathLike(word) {
			continue
		}
		path, ok := s.pathWord(word, st)
		if !ok {
			continue
		}
		s.addDirectory(path, true)
	}
}

// inferReads emits read resources for the curated content-reader commands.
func (s *scanner) inferReads(program string, argv []*syntax.Word, st scanState) {
	if program == "git" {
		s.inferGitReads(argv, st)
		return
	}
	spec, ok := contentReaders[program]
	if !ok {
		return
	}
	operands := readerOperands(spec, argv)
	for _, word := range operands {
		path, ok := s.pathWord(word, st)
		if !ok {
			s.fail(program + " has a dynamic path operand")
			return
		}
		if path == "" || path == "-" {
			continue
		}
		s.addReadPath(path)
	}
}

// gitContentSubcommands are the git subcommands whose arguments name
// repository content a rev:path form can read.
var gitContentSubcommands = map[string]bool{
	"show": true, "cat-file": true, "diff": true, "log": true, "grep": true,
	"blame": true, "archive": true, "rev-parse": true,
}

// inferGitReads handles git pathspecs after -- and rev:path forms.
func (s *scanner) inferGitReads(argv []*syntax.Word, st scanState) {
	subcommand := gitSubcommand(argv)
	content := gitContentSubcommands[subcommand]
	afterDashes := false
	for _, word := range argv {
		lit, ok := literalWord(word)
		if !ok {
			if afterDashes {
				s.fail("git has a dynamic pathspec")
				return
			}
			continue
		}
		if lit == "--" {
			afterDashes = true
			continue
		}
		if afterDashes {
			path, ok := s.pathWord(word, st)
			if !ok {
				s.fail("git has a dynamic pathspec")
				return
			}
			s.addReadPath(path)
			continue
		}
		if !content {
			continue
		}
		rev, path, found := strings.Cut(lit, ":")
		if !found || rev == "" || path == "" || strings.Contains(rev, "://") || strings.HasPrefix(path, "//") {
			continue
		}
		resolved, ok := s.pathWord(&syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: path}}}, st)
		if !ok {
			s.fail("git has a dynamic pathspec")
			return
		}
		s.addReadPath(resolved)
	}
}

// gitSubcommand returns the first non-option word after git, skipping the
// global options that take a separate value.
func gitSubcommand(argv []*syntax.Word) string {
	for i := 0; i < len(argv); i++ {
		lit, ok := literalWord(argv[i])
		if !ok {
			return ""
		}
		if lit == "--" {
			return ""
		}
		switch lit {
		case "-C", "-c", "--git-dir", "--work-tree", "--namespace", "--exec-path":
			i++
			continue
		}
		if strings.HasPrefix(lit, "--git-dir=") || strings.HasPrefix(lit, "--work-tree=") ||
			strings.HasPrefix(lit, "--namespace=") || strings.HasPrefix(lit, "--exec-path=") ||
			(strings.HasPrefix(lit, "-c") && len(lit) > 2) {
			continue
		}
		if strings.HasPrefix(lit, "-") {
			continue
		}
		return lit
	}
	return ""
}

func (s *scanner) addDirectory(path string, requireExists bool) {
	if path == "" {
		return
	}
	s.directories = append(s.directories, PathCandidate{Path: path, RequireExists: requireExists})
}

func (s *scanner) addReadPath(path string) {
	if path == "" || path == "-" {
		return
	}
	s.readPaths = append(s.readPaths, path)
}

// hasFindExec reports whether find's arguments contain an exec-family action.
func hasFindExec(argv []*syntax.Word) bool {
	for _, word := range argv {
		lit, ok := literalWord(word)
		if !ok {
			continue
		}
		switch lit {
		case "-exec", "-execdir", "-ok", "-okdir":
			return true
		}
	}
	return false
}

// walkAssign walks an assignment's value and array elements for command
// substitutions.
func (s *scanner) walkAssign(assign *syntax.Assign, st scanState, depth int) {
	if assign == nil {
		return
	}
	s.walkWordSubstitutions(assign.Value, st, depth+1)
	if assign.Array != nil {
		for _, elem := range assign.Array.Elems {
			s.walkWordSubstitutions(elem.Value, st, depth+1)
		}
	}
}

// walkWordSubstitutions finds and walks every command or process substitution
// inside a word.
func (s *scanner) walkWordSubstitutions(word *syntax.Word, st scanState, depth int) {
	if word == nil || s.bad {
		return
	}
	s.walkSubstitutions(word, st, depth+1)
}

// walkSubstitutions walks the substitutions of any node. Substitutions run in
// a subshell-like copy, so their directory changes do not leak.
func (s *scanner) walkSubstitutions(node syntax.Node, st scanState, depth int) {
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
			s.walkStmts(n.Stmts, st, depth+1)
			return false
		case *syntax.ProcSubst:
			s.walkStmts(n.Stmts, st, depth+1)
			return false
		}
		return true
	})
}

// printCall returns the canonical single-line form of one simple command.
func printCall(call *syntax.CallExpr) (string, bool) {
	var b strings.Builder
	if err := syntax.NewPrinter().Print(&b, call); err != nil {
		return "", false
	}
	resource := strings.TrimSpace(b.String())
	if resource == "" || strings.ContainsAny(resource, "\n\r\x00") {
		return "", false
	}
	return resource, true
}

// commandPattern derives the deterministic saved pattern for a single
// command: executable plus its subcommand words plus a trailing wildcard.
// Commands with prefix assignments or wildcard tokens have no deterministic
// pattern.
func commandPattern(call *syntax.CallExpr, program string, argv []*syntax.Word) string {
	if len(call.Assigns) > 0 || !safePatternToken(program) {
		return ""
	}
	arity := patternArity(program, argv)
	words := make([]string, 0, arity)
	words = append(words, program)
	for i := 0; i < arity-1 && i < len(argv); i++ {
		lit, ok := literalWord(argv[i])
		if !ok || !safePatternToken(lit) || strings.HasPrefix(lit, "-") {
			// A flag in the subcommand position is not a stable pattern, and
			// guessing one (git -C *) would save a rule broader than the
			// approved command.
			return ""
		}
		words = append(words, lit)
	}
	return strings.Join(words, " ") + " *"
}

// safePatternToken rejects values whose characters would change the meaning of
// the saved rule's pattern language.
func safePatternToken(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		switch r {
		case '*', '?', '\\', '\n', '\r', '\x00':
			return false
		}
	}
	return true
}

// pathLike reports whether a word is one of the path forms the scanner infers
// for general arguments: absolute, ~, $HOME, ./, or ../.
func pathLike(word *syntax.Word) bool {
	lit, ok := literalWord(word)
	if ok {
		switch {
		case lit == "~" || strings.HasPrefix(lit, "~/"):
			return true
		case filepath.IsAbs(lit):
			return true
		case lit == "." || lit == ".." || strings.HasPrefix(lit, "./") || strings.HasPrefix(lit, "../"):
			return true
		}
		return false
	}
	_, ok = homeRest(word)
	return ok
}

// pathWord resolves a word that names a path: any static word for callers
// that know the position is a path. It returns the absolute lexical path.
func (s *scanner) pathWord(word *syntax.Word, st scanState) (string, bool) {
	if word == nil {
		return "", false
	}
	if lit, ok := literalWord(word); ok {
		return s.resolveWord(lit, st)
	}
	rest, ok := homeRest(word)
	if !ok {
		return "", false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", false
	}
	return s.resolveWord(filepath.Join(home, rest), st)
}

// resolveWord expands a leading tilde and resolves the result against the
// inferred working directory.
func (s *scanner) resolveWord(value string, st scanState) (string, bool) {
	if value == "" {
		return "", false
	}
	if strings.HasPrefix(value, "~") {
		if value != "~" && !strings.HasPrefix(value, "~/") {
			// ~user is another account's home; it cannot be expanded without
			// a directory lookup the scanner does not perform.
			return "", false
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return "", false
		}
		if value == "~" {
			value = home
		} else {
			value = filepath.Join(home, value[2:])
		}
	}
	if filepath.IsAbs(value) {
		return filepath.Clean(value), true
	}
	if !st.cwdKnown {
		return "", false
	}
	return filepath.Clean(filepath.Join(st.cwd, value)), true
}

// homeRest reports a word's literal remainder after a leading $HOME or
// ${HOME}.
func homeRest(word *syntax.Word) (string, bool) {
	parts := flatParts(word)
	if len(parts) == 0 {
		return "", false
	}
	param, ok := parts[0].(*syntax.ParamExp)
	if !ok || param.Param == nil || param.Param.Value != "HOME" {
		return "", false
	}
	if param.Exp != nil || param.Slice != nil || param.Repl != nil || param.Index != nil ||
		param.Excl || param.Length || param.Width || param.IsSet || len(param.Modifiers) > 0 ||
		param.NestedParam != nil || len(param.Subscripts) > 0 {
		return "", false
	}
	var b strings.Builder
	for _, part := range parts[1:] {
		lit, ok := part.(*syntax.Lit)
		if !ok {
			return "", false
		}
		b.WriteString(lit.Value)
	}
	rest := b.String()
	if rest != "" && !strings.HasPrefix(rest, "/") {
		return "", false
	}
	return strings.TrimPrefix(rest, "/"), true
}

// literalWord returns a word's value when every part is literal text. An
// unquoted glob is not literal: the shell expands it at runtime. Quoted globs
// are ordinary characters.
func literalWord(word *syntax.Word) (string, bool) {
	return wordValue(word, true)
}

// wordValue renders a word's static text. When rejectGlob is set, an unquoted
// * or ? makes the word non-literal.
func wordValue(word *syntax.Word, rejectGlob bool) (string, bool) {
	if word == nil {
		return "", false
	}
	var b strings.Builder
	var walk func(parts []syntax.WordPart, quoted bool) bool
	walk = func(parts []syntax.WordPart, quoted bool) bool {
		for _, part := range parts {
			switch p := part.(type) {
			case *syntax.Lit:
				if !quoted && rejectGlob && strings.ContainsAny(p.Value, "*?{}") {
					return false
				}
				b.WriteString(p.Value)
			case *syntax.SglQuoted:
				b.WriteString(p.Value)
			case *syntax.DblQuoted:
				if !walk(p.Parts, true) {
					return false
				}
			default:
				return false
			}
		}
		return true
	}
	if !walk(word.Parts, false) {
		return "", false
	}
	return b.String(), true
}

// flatParts expands double-quoted groups into their contained parts. Quoting
// does not change a word's literal text.
func flatParts(word *syntax.Word) []syntax.WordPart {
	if word == nil {
		return nil
	}
	out := make([]syntax.WordPart, 0, len(word.Parts))
	for _, part := range word.Parts {
		if quoted, ok := part.(*syntax.DblQuoted); ok {
			out = append(out, flatParts(&syntax.Word{Parts: quoted.Parts})...)
			continue
		}
		out = append(out, part)
	}
	return out
}

// wordText is a best-effort raw rendering for option detection.
func wordText(word *syntax.Word) string {
	if lit, ok := literalWord(word); ok {
		return lit
	}
	var b strings.Builder
	if err := syntax.NewPrinter().Print(&b, word); err != nil {
		return ""
	}
	return b.String()
}
