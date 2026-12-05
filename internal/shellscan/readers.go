package shellscan

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// readerSpec describes how a content-reading command takes its path
// operands.
type readerSpec struct {
	// leadingNonPath is the number of leading operands that are not paths,
	// such as grep's pattern or sed's script.
	leadingNonPath int
	// patternFlags take a value that is a pattern or script, not a path.
	patternFlags map[string]bool
	// valueFlags take a value that is not a path.
	valueFlags map[string]bool
	// pathFlags take a value that is a path.
	pathFlags map[string]bool
	// patternPathFlags take a path value that replaces the positional
	// pattern or script (grep -f, sed -f, jq -f).
	patternPathFlags map[string]bool
	// twoValueFlags take two values, neither a path (jq --arg name value).
	twoValueFlags map[string]bool
	// twoPathFlags take two values where the second is a path (jq
	// --slurpfile name file).
	twoPathFlags map[string]bool
}

// contentReaders is the curated content-reader table from the threat model
// (SH-4).
var contentReaders = map[string]readerSpec{
	"rg": {
		leadingNonPath:   1,
		patternFlags:     flagSet("-e", "--regexp"),
		patternPathFlags: flagSet("-f", "--file"),
		valueFlags: flagSet(
			"-g", "--glob", "-t", "--type", "-T", "--type-not", "-m", "--max-count",
			"-A", "--after-context", "-B", "--before-context", "-C", "--context",
			"-j", "--threads", "--max-depth", "--max-filesize", "--encoding",
			"--pre", "--pre-glob", "--sort", "--sortr", "--replace", "-r",
			"--context-separator", "--field-context-separator",
			"--field-match-separator", "--path-separator", "--type-add",
			"--type-clear", "--dfa-size-limit", "--regex-size-limit",
		),
	},
	"grep": {
		leadingNonPath:   1,
		patternFlags:     flagSet("-e", "--regexp"),
		patternPathFlags: flagSet("-f", "--file"),
		valueFlags: flagSet(
			"-m", "--max-count", "-A", "--after-context", "-B", "--before-context",
			"-C", "--context", "-d", "--directories", "-D", "--devices",
			"--exclude", "--include", "--exclude-dir", "--label",
			"--binary-files", "--color", "--colour", "--group-separator",
			"--initial-tab",
		),
	},
	"sed": {
		leadingNonPath:   1,
		patternFlags:     flagSet("-e", "--expression"),
		patternPathFlags: flagSet("-f", "--file"),
		valueFlags:       flagSet("-l", "--line-length"),
	},
	"awk": {
		leadingNonPath:   1,
		patternPathFlags: flagSet("-f", "--file"),
		valueFlags:       flagSet("-F", "--field-separator", "-v", "--assign"),
	},
	"jq": {
		leadingNonPath:   1,
		patternPathFlags: flagSet("-f", "--from-file"),
		twoValueFlags:    flagSet("--arg", "--argjson"),
		twoPathFlags:     flagSet("--slurpfile", "--rawfile"),
		valueFlags:       flagSet("--indent", "-L", "--library-path"),
	},
	"cat":     {},
	"strings": {valueFlags: flagSet("-n", "-t", "-e", "-f", "--bytes", "--radix", "--encoding")},
	"xxd":     {valueFlags: flagSet("-c", "-g", "-l", "-s", "-o", "-n")},
	"od":      {valueFlags: flagSet("-A", "-j", "-N", "-t", "-w", "-S")},
	"base64":  {valueFlags: flagSet("-w", "--wrap")},
	"file": {
		pathFlags:  flagSet("-f", "--files-from", "-m", "--magic-file"),
		valueFlags: flagSet("-P", "-F", "--separator", "--exclude", "--extension"),
	},
	"stat": {valueFlags: flagSet("-c", "--format", "--printf")},
	"wc":   {pathFlags: flagSet("--files0-from")},
	"sort": {
		pathFlags:  flagSet("--files0-from", "--random-source"),
		valueFlags: flagSet("-k", "--key", "-t", "--field-separator", "-o", "--output", "-S", "--buffer-size", "-T", "--temporary-directory", "--parallel", "--batch-size", "--compress-program", "--sort"),
	},
	"uniq": {
		valueFlags: flagSet("-f", "--skip-fields", "-s", "--skip-chars", "-w", "--check-chars"),
	},
	"cut": {
		valueFlags: flagSet("-d", "--delimiter", "-f", "--fields", "-c", "--characters", "-b", "--bytes", "--output-delimiter"),
	},
	"tr": {},
	"head": {
		valueFlags: flagSet("-n", "--lines", "-c", "--bytes", "-s", "--sleep-interval", "--pid"),
	},
	"tail": {
		valueFlags: flagSet("-n", "--lines", "-c", "--bytes", "-s", "--sleep-interval", "--pid"),
	},
}

func flagSet(names ...string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[name] = true
	}
	return set
}

// readerOperands returns the words a content reader treats as file paths.
// A word that cannot be classified statically is returned so the caller fails
// closed.
func readerOperands(spec readerSpec, argv []*syntax.Word) []*syntax.Word {
	var operands []*syntax.Word
	leading := spec.leadingNonPath
	patternSeen := false
	afterDashes := false

	appendOperand := func(word *syntax.Word) {
		if !patternSeen && leading > 0 {
			leading--
			return
		}
		operands = append(operands, word)
	}

	for i := 0; i < len(argv); i++ {
		word := argv[i]
		lit, static := literalWord(word)
		if !static {
			if !afterDashes && strings.HasPrefix(wordText(word), "-") {
				// An unresolved flag cannot be parsed; it cannot be a path.
				continue
			}
			appendOperand(word)
			continue
		}
		if !afterDashes {
			if lit == "--" {
				afterDashes = true
				continue
			}
			if strings.HasPrefix(lit, "-") && lit != "-" {
				name, attached, hasValue := splitFlag(lit)
				if spec.patternFlags[name] {
					patternSeen = true
					if !hasValue && i+1 < len(argv) {
						i++
					}
					continue
				}
				if spec.patternPathFlags[name] {
					patternSeen = true
					if hasValue {
						operands = append(operands, literalWordOf(attached))
					} else if i+1 < len(argv) {
						i++
						operands = append(operands, argv[i])
					}
					continue
				}
				if spec.pathFlags[name] {
					if hasValue {
						operands = append(operands, literalWordOf(attached))
					} else if i+1 < len(argv) {
						i++
						operands = append(operands, argv[i])
					}
					continue
				}
				if spec.twoPathFlags[name] {
					if hasValue {
						// --slurpfile=name file
						if i+1 < len(argv) {
							i++
							operands = append(operands, argv[i])
						}
					} else {
						if i+2 < len(argv) {
							operands = append(operands, argv[i+2])
						}
						i += 2
					}
					continue
				}
				if spec.twoValueFlags[name] {
					if hasValue {
						i++
					} else {
						i += 2
					}
					continue
				}
				if spec.valueFlags[name] {
					if !hasValue {
						i++
					}
					continue
				}
				// A boolean flag, or an attached value such as -A3.
				continue
			}
		}
		appendOperand(word)
	}
	return operands
}

// splitFlag separates a flag's name from an attached value. --flag=value and
// -A3 are both reported as having an attached value.
func splitFlag(lit string) (name, value string, attached bool) {
	if strings.HasPrefix(lit, "--") {
		if index := strings.IndexByte(lit, '='); index >= 0 {
			return lit[:index], lit[index+1:], true
		}
		return lit, "", false
	}
	if len(lit) > 2 {
		return lit[:2], lit[2:], true
	}
	return lit, "", false
}

// literalWordOf turns an already-literal value into a word.
func literalWordOf(value string) *syntax.Word {
	return &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: value}}}
}
