package shellscan_test

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/shellscan"
)

// absoluteTmp is a platform-absolute directory the scanner treats as external.
func absoluteTmp(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		return "C:/tmp"
	}
	return "/tmp"
}

// scanAt scans one bash command with a fixed starting directory.
func scanAt(t *testing.T, workdir, command string) shellscan.Analysis {
	t.Helper()
	return shellscan.Scan(command, shellscan.LanguageBash, workdir)
}

// commandResources returns the command source spans.
func commandResources(a shellscan.Analysis) []string {
	out := make([]string, len(a.Commands))
	for i, command := range a.Commands {
		out[i] = command.Resource
	}
	return out
}

// commandPatterns returns the OpenCode save patterns.
func commandPatterns(a shellscan.Analysis) []string {
	out := make([]string, len(a.Commands))
	for i, command := range a.Commands {
		out[i] = command.Pattern
	}
	return out
}

// directoryPaths returns the directory-builtin candidates.
func directoryPaths(a shellscan.Analysis) []string {
	out := make([]string, len(a.Directories))
	for i, candidate := range a.Directories {
		out[i] = candidate.Path
	}
	return out
}

// TestScanResources protects OpenCode's command extraction: one resource per
// simple command, with its source text including redirections, and its
// ARITY-derived saved pattern.
func TestScanResources(t *testing.T) {
	workdir := t.TempDir()
	tests := []struct {
		name     string
		command  string
		want     []string
		patterns []string
	}{
		{
			name:     "simple command keeps its source spacing",
			command:  "echo   hi",
			want:     []string{"echo   hi"},
			patterns: []string{"echo *"},
		},
		{
			name:     "git keeps its subcommand",
			command:  "git status",
			want:     []string{"git status"},
			patterns: []string{"git status *"},
		},
		{
			name:     "a flag in the subcommand position keeps the flag",
			command:  "git -C /tmp status",
			want:     []string{"git -C /tmp status"},
			patterns: []string{"git -C *"},
		},
		{
			name:     "a prefix assignment is the first token",
			command:  "FOO=bar git status",
			want:     []string{"FOO=bar git status"},
			patterns: []string{"FOO=bar *"},
		},
		{
			name:     "redirections stay in the resource",
			command:  "sed -n 1,200p f 2>/dev/null",
			want:     []string{"sed -n 1,200p f 2>/dev/null"},
			patterns: []string{"sed *"},
		},
		{
			name:     "an absolute redirect stays in the resource",
			command:  "ls > /tmp/out",
			want:     []string{"ls > /tmp/out"},
			patterns: []string{"ls *"},
		},
		{
			name:     "sudo is not unwrapped",
			command:  "sudo ls -la /tmp",
			want:     []string{"sudo ls -la /tmp"},
			patterns: []string{"sudo *"},
		},
		{
			name:     "a nested shell script is not parsed",
			command:  `bash -c 'rm -rf /tmp/x'`,
			want:     []string{`bash -c 'rm -rf /tmp/x'`},
			patterns: []string{"bash *"},
		},
		{
			name:     "a declaration is a command",
			command:  "export FOO=bar",
			want:     []string{"export FOO=bar"},
			patterns: []string{"export *"},
		},
		{
			name:     "pipelines keep one resource per command",
			command:  "ls -la | grep foo",
			want:     []string{"ls -la", "grep foo"},
			patterns: []string{"ls *", "grep *"},
		},
		{
			name:     "a dynamic command name is a resource",
			command:  "$CMD --help",
			want:     []string{"$CMD --help"},
			patterns: []string{"$CMD *"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			analysis := scanAt(t, workdir, tc.command)
			if analysis.Unanalyzable {
				t.Fatalf("Scan(%q) unanalyzable: %s", tc.command, analysis.Reason)
			}
			if got := commandResources(analysis); !slices.Equal(got, tc.want) {
				t.Fatalf("resources = %q, want %q", got, tc.want)
			}
			if got := commandPatterns(analysis); !slices.Equal(got, tc.patterns) {
				t.Fatalf("patterns = %q, want %q", got, tc.patterns)
			}
		})
	}
}

func TestScanCommandSubstitution(t *testing.T) {
	analysis := scanAt(t, t.TempDir(), "echo $(date)")
	if analysis.Unanalyzable {
		t.Fatalf("unanalyzable: %s", analysis.Reason)
	}
	// OpenCode visits the outer command before the substitution it contains.
	want := []string{"echo $(date)", "date"}
	if got := commandResources(analysis); !slices.Equal(got, want) {
		t.Fatalf("resources = %q, want %q", got, want)
	}
	want = []string{"echo *", "date *"}
	if got := commandPatterns(analysis); !slices.Equal(got, want) {
		t.Fatalf("patterns = %q, want %q", got, want)
	}
}

// TestScanDirectoryBuiltins protects the OpenCode directory contract: cd
// targets are external candidates and never shell resources, relative targets
// resolve against the starting workdir, and an unexpandable target is skipped.
func TestScanDirectoryBuiltins(t *testing.T) {
	workdir := t.TempDir()
	sub := filepath.Join(workdir, "sub")
	outside := absoluteTmp(t)
	tests := []struct {
		command string
		want    []string
	}{
		{"cd sub && cat ./file", []string{sub}},
		{"cd " + outside + " && pwd", []string{filepath.Clean(outside)}},
		{"(cd " + outside + "); cat file", []string{filepath.Clean(outside)}},
		{"cd $DIR && ls", nil},
		{"cd ~other", []string{filepath.Join(workdir, "~other")}},
		{"cd -", nil},
		{"cd -P " + outside, []string{filepath.Clean(outside)}},
	}
	for _, tc := range tests {
		analysis := scanAt(t, workdir, tc.command)
		if analysis.Unanalyzable {
			t.Fatalf("Scan(%q) unanalyzable: %s", tc.command, analysis.Reason)
		}
		if got := directoryPaths(analysis); !slices.Equal(got, tc.want) {
			t.Fatalf("Scan(%q) directories = %q, want %q", tc.command, got, tc.want)
		}
	}
}

// TestScanDoesNotTrackCwd protects OpenCode's fixed-cwd resolution: relative
// directory arguments use the command's starting workdir, not an earlier cd.
func TestScanDoesNotTrackCwd(t *testing.T) {
	workdir := t.TempDir()
	analysis := scanAt(t, workdir, "cd sub && cd ..")
	want := []string{filepath.Join(workdir, "sub"), filepath.Dir(workdir)}
	if got := directoryPaths(analysis); !slices.Equal(got, want) {
		t.Fatalf("directories = %q, want %q", got, want)
	}
}

// TestScanRedirectsAreNotDirectories protects the OpenCode scanner contract:
// redirect targets are part of the command resource, never directory
// candidates.
func TestScanRedirectsAreNotDirectories(t *testing.T) {
	workdir := t.TempDir()
	outside := filepath.ToSlash(filepath.Join(absoluteTmp(t), "out.txt"))
	analysis := scanAt(t, workdir, "echo hi > "+outside+" 2>&1 < in.txt")
	if analysis.Unanalyzable {
		t.Fatalf("unanalyzable: %s", analysis.Reason)
	}
	if len(analysis.Directories) != 0 {
		t.Fatalf("directories = %+v, want none", analysis.Directories)
	}
	want := []string{"echo hi > " + outside + " 2>&1 < in.txt"}
	if got := commandResources(analysis); !slices.Equal(got, want) {
		t.Fatalf("resources = %q, want %q", got, want)
	}
}

// TestScanFunctionsAndLoops protects the descendant walk: OpenCode extracts
// commands inside function bodies and loops.
func TestScanFunctionsAndLoops(t *testing.T) {
	analysis := scanAt(t, t.TempDir(), "f() { rm -rf x; }; f")
	if analysis.Unanalyzable {
		t.Fatalf("unanalyzable: %s", analysis.Reason)
	}
	want := []string{"rm -rf x", "f"}
	if got := commandResources(analysis); !slices.Equal(got, want) {
		t.Fatalf("resources = %q, want %q", got, want)
	}

	analysis = scanAt(t, t.TempDir(), "for f in a b; do cat \"$f\"; done")
	if analysis.Unanalyzable {
		t.Fatalf("unanalyzable: %s", analysis.Reason)
	}
	want = []string{`cat "$f"`}
	if got := commandResources(analysis); !slices.Equal(got, want) {
		t.Fatalf("resources = %q, want %q", got, want)
	}
}

func TestScanRedirectTargetSubstitution(t *testing.T) {
	analysis := scanAt(t, t.TempDir(), `printf x > "$(touch /tmp/pwn)"`)
	if analysis.Unanalyzable {
		t.Fatalf("unanalyzable: %s", analysis.Reason)
	}
	want := []string{`printf x > "$(touch /tmp/pwn)"`, "touch /tmp/pwn"}
	if got := commandResources(analysis); !slices.Equal(got, want) {
		t.Fatalf("resources = %q, want %q", got, want)
	}
}

func TestScanParseErrorIsUnanalyzable(t *testing.T) {
	analysis := shellscan.Scan("if true; then", shellscan.LanguageBash, t.TempDir())
	if !analysis.Unanalyzable {
		t.Fatalf("incomplete command was analyzable: %q", commandResources(analysis))
	}
	if analysis.Reason == "" {
		t.Fatal("unanalyzable analysis has no reason")
	}
}

func TestScanUnsupportedLanguage(t *testing.T) {
	analysis := shellscan.Scan("dir", shellscan.LanguageUnknown, t.TempDir())
	if !analysis.Unanalyzable {
		t.Fatal("unknown language was analyzable")
	}
}

func TestScanCommandLimit(t *testing.T) {
	analysis := shellscan.Scan(strings.Repeat("a", shellscan.MaxInputBytes+1), shellscan.LanguageBash, t.TempDir())
	if !analysis.Unanalyzable {
		t.Fatal("oversized command was analyzable")
	}
}

func TestScanPOSIX(t *testing.T) {
	analysis := shellscan.Scan("cat \"$f\"", shellscan.LanguagePOSIX, t.TempDir())
	if analysis.Unanalyzable {
		t.Fatalf("unanalyzable: %s", analysis.Reason)
	}
	if got := commandResources(analysis); !slices.Equal(got, []string{`cat "$f"`}) {
		t.Fatalf("resources = %q", got)
	}
}

func TestScanReparseEquivalence(t *testing.T) {
	workdir := t.TempDir()
	commands := []string{
		"echo 'a b' \"c d\"",
		"git commit -m 'message with spaces'",
		"rg -n 'func main' ./internal",
		"sudo -u root ls -la /tmp",
		`bash -c 'echo hi | cat'`,
		"sed -n 1,10p f 2>/dev/null",
	}
	for _, command := range commands {
		analysis := scanAt(t, workdir, command)
		if analysis.Unanalyzable {
			t.Fatalf("Scan(%q) unanalyzable: %s", command, analysis.Reason)
		}
		for _, scanned := range analysis.Commands {
			again := shellscan.Scan(scanned.Resource, shellscan.LanguageBash, workdir)
			if again.Unanalyzable {
				t.Fatalf("resource %q did not reparse: %s", scanned.Resource, again.Reason)
			}
			if len(again.Commands) == 0 || again.Commands[0].Resource != scanned.Resource {
				t.Fatalf("resource %q reprinted as %q", scanned.Resource, commandResources(again))
			}
		}
	}
}

func TestScanHeredocDataIsNotAScript(t *testing.T) {
	analysis := scanAt(t, t.TempDir(), "cat <<'EOF'\n.env\nEOF")
	if analysis.Unanalyzable {
		t.Fatalf("unanalyzable: %s", analysis.Reason)
	}
	if got := commandResources(analysis); len(got) != 1 || !strings.HasPrefix(got[0], "cat <<'EOF'") {
		t.Fatalf("commands = %q, want one cat heredoc resource", got)
	}
}

func FuzzScan(f *testing.F) {
	for _, seed := range []string{
		"echo hi", "git status", "cat .env", "cd /tmp && ls",
		"echo $(rm -rf /)", "sudo ls", "bash -c 'rm -rf /'",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, command string) {
		analysis := shellscan.Scan(command, shellscan.LanguageBash, t.TempDir())
		if analysis.Unanalyzable {
			return
		}
		for _, scanned := range analysis.Commands {
			if scanned.Resource == "" {
				t.Fatal("empty resource")
			}
			if scanned.Pattern == "" {
				t.Fatalf("command %q has no save pattern", scanned.Resource)
			}
		}
	})
}
