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

// scanAt scans one bash command with a fixed session directory.
func scanAt(t *testing.T, workdir, command string) shellscan.Analysis {
	t.Helper()
	return shellscan.Scan(command, shellscan.LanguageBash, workdir)
}

// commandResources returns the normalized command resources.
func commandResources(a shellscan.Analysis) []string {
	out := make([]string, len(a.Commands))
	for i, command := range a.Commands {
		out[i] = command.Resource
	}
	return out
}

// commandPatterns returns the per-command saved patterns.
func commandPatterns(a shellscan.Analysis) []string {
	out := make([]string, len(a.Commands))
	for i, command := range a.Commands {
		out[i] = command.Pattern
	}
	return out
}

func TestScanResources(t *testing.T) {
	workdir := t.TempDir()
	tests := []struct {
		name     string
		command  string
		want     []string
		patterns []string
	}{
		{
			name:     "simple command",
			command:  "echo   hi",
			want:     []string{"echo hi"},
			patterns: []string{"echo *"},
		},
		{
			name:     "quoted argument stays one word",
			command:  `echo "a b"`,
			want:     []string{`echo "a b"`},
			patterns: []string{"echo *"},
		},
		{
			name:     "git subcommand is kept in the pattern",
			command:  "git push origin main",
			want:     []string{"git push origin main"},
			patterns: []string{"git push *"},
		},
		{
			name:     "single tool keeps only the executable",
			command:  "rm -rf build",
			want:     []string{"rm -rf build"},
			patterns: []string{"rm *"},
		},
		{
			name:     "pipeline is two resources",
			command:  "git status | head -n 5",
			want:     []string{"git status", "head -n 5"},
			patterns: []string{"git status *", "head *"},
		},
		{
			name:     "command substitution is scanned",
			command:  "echo $(rm -rf /tmp/x)",
			want:     []string{"rm -rf /tmp/x", "echo $(rm -rf /tmp/x)"},
			patterns: []string{"rm *", "echo *"},
		},
		{
			name:     "transparent wrapper is unwrapped",
			command:  "env FOO=1 git status",
			want:     []string{"git status"},
			patterns: []string{"git status *"},
		},
		{
			name:     "security wrapper and inner are both checked",
			command:  "sudo ls -la",
			want:     []string{"sudo ls -la", "ls -la"},
			patterns: []string{"sudo *", "ls *"},
		},
		{
			name:     "sudo value option does not hide the command",
			command:  "sudo -D /tmp ls -la",
			want:     []string{"sudo -D /tmp ls -la", "ls -la"},
			patterns: []string{"sudo *", "ls *"},
		},
		{
			name:     "sudo attached value does not hide the command",
			command:  "sudo -uroot ls -la",
			want:     []string{"sudo -uroot ls -la", "ls -la"},
			patterns: []string{"sudo *", "ls *"},
		},
		{
			name:     "nested shell script is parsed",
			command:  `bash -c 'rm -rf /tmp/x'`,
			want:     []string{"bash -c 'rm -rf /tmp/x'", "rm -rf /tmp/x"},
			patterns: []string{"bash *", "rm *"},
		},
		{
			name:     "prefix assignment has no deterministic pattern",
			command:  "FOO=bar git status",
			want:     []string{"FOO=bar git status"},
			patterns: []string{""},
		},
		{
			name:     "global option has no deterministic pattern",
			command:  "git -C /tmp status",
			want:     []string{"git -C /tmp status"},
			patterns: []string{""},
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

func TestScanUnanalyzable(t *testing.T) {
	workdir := t.TempDir()
	commands := []string{
		`$CMD --help`,
		`echo $(date) | $CMD`,
		`eval "$X"`,
		`source script.sh`,
		`. ./script.sh`,
		`trap 'rm -rf /' EXIT`,
		`xargs rm`,
		`parallel rm`,
		`find . -exec rm {} \;`,
		`f() { rm -rf /; }; f`,
		`cat $FILE`,
		`cat *.go`,
	}
	for _, command := range commands {
		t.Run(command, func(t *testing.T) {
			analysis := scanAt(t, workdir, command)
			if !analysis.Unanalyzable {
				t.Fatalf("Scan(%q) = %q, want unanalyzable", command, commandResources(analysis))
			}
			if analysis.WholeCommand == "" {
				t.Fatal("unanalyzable analysis has no whole command")
			}
			if len(analysis.Commands) != 0 {
				t.Fatalf("unanalyzable analysis kept commands %q", commandResources(analysis))
			}
		})
	}
}

func TestScanParseError(t *testing.T) {
	analysis := shellscan.Scan("if true; then", shellscan.LanguageBash, t.TempDir())
	if !analysis.Unanalyzable {
		t.Fatalf("incomplete command was analyzable: %q", commandResources(analysis))
	}
}

func TestScanCwdTracking(t *testing.T) {
	workdir := t.TempDir()
	sub := filepath.Join(workdir, "sub")
	analysis := scanAt(t, workdir, "cd sub && cat ./file.txt")
	if analysis.Unanalyzable {
		t.Fatalf("unanalyzable: %s", analysis.Reason)
	}
	if !slices.ContainsFunc(analysis.Directories, func(c shellscan.PathCandidate) bool {
		return c.Path == sub
	}) {
		t.Fatalf("directories = %+v, want %s", analysis.Directories, sub)
	}
	if len(analysis.ReadPaths) != 1 || analysis.ReadPaths[0] != filepath.Join(sub, "file.txt") {
		t.Fatalf("read paths = %q, want [%s]", analysis.ReadPaths, filepath.Join(sub, "file.txt"))
	}
}

func TestScanSubshellDoesNotLeakCwd(t *testing.T) {
	workdir := t.TempDir()
	tmp := absoluteTmp(t)
	analysis := scanAt(t, workdir, "(cd "+tmp+"); cat ./file.txt")
	if analysis.Unanalyzable {
		t.Fatalf("unanalyzable: %s", analysis.Reason)
	}
	if !slices.ContainsFunc(analysis.Directories, func(c shellscan.PathCandidate) bool {
		return c.Path == filepath.Clean(tmp)
	}) {
		t.Fatalf("directories = %+v, want %s", analysis.Directories, tmp)
	}
	if len(analysis.ReadPaths) != 1 || analysis.ReadPaths[0] != filepath.Join(workdir, "file.txt") {
		t.Fatalf("read paths = %q, want [%s]", analysis.ReadPaths, filepath.Join(workdir, "file.txt"))
	}
}

func TestScanDynamicPath(t *testing.T) {
	workdir := t.TempDir()
	for _, command := range []string{
		"cd $DIR", "cd +1", "cd ~other", "echo hi > $OUT", "echo hi > ./$OUT", "echo hi > ~other/x",
	} {
		analysis := scanAt(t, workdir, command)
		if analysis.Unanalyzable {
			t.Fatalf("Scan(%q) unanalyzable: %s", command, analysis.Reason)
		}
		if !analysis.DynamicPath {
			t.Fatalf("Scan(%q) dynamic path = false, want true", command)
		}
	}
}

func TestScanRedirects(t *testing.T) {
	workdir := t.TempDir()
	outside := filepath.ToSlash(filepath.Join(absoluteTmp(t), "out.txt"))
	analysis := scanAt(t, workdir, "echo hi > "+outside+" 2>&1 < in.txt")
	if analysis.Unanalyzable {
		t.Fatalf("unanalyzable: %s", analysis.Reason)
	}
	paths := make([]string, len(analysis.Directories))
	for i, candidate := range analysis.Directories {
		paths[i] = candidate.Path
	}
	if !slices.Contains(paths, filepath.Clean(outside)) {
		t.Fatalf("directories = %q, want %s", paths, outside)
	}
	if !slices.Contains(paths, filepath.Join(workdir, "in.txt")) {
		t.Fatalf("directories = %q, want %s", paths, filepath.Join(workdir, "in.txt"))
	}
	if analysis.DynamicPath {
		t.Fatal("static redirects marked dynamic")
	}
}

func TestScanReadInference(t *testing.T) {
	workdir := t.TempDir()
	tests := []struct {
		command string
		want    []string
	}{
		{`cat .env`, []string{filepath.Join(workdir, ".env")}},
		{`cat < .env`, []string{filepath.Join(workdir, ".env")}},
		{`rg secret .env`, []string{filepath.Join(workdir, ".env")}},
		{`grep -n TODO src`, []string{filepath.Join(workdir, "src")}},
		{`grep -e secret .env`, []string{filepath.Join(workdir, ".env")}},
		{`head -n 5 .env`, []string{filepath.Join(workdir, ".env")}},
		{`sed 's/a/b/' .env`, []string{filepath.Join(workdir, ".env")}},
		{`sed -e 's/a/b/' .env`, []string{filepath.Join(workdir, ".env")}},
		{`jq -r '.x' data.json`, []string{filepath.Join(workdir, "data.json")}},
		{`jq --slurpfile data extras.json '.x' input.json`, []string{filepath.Join(workdir, "extras.json"), filepath.Join(workdir, "input.json")}},
		{`awk '{print}' .env`, []string{filepath.Join(workdir, ".env")}},
		{`git show HEAD:.env`, []string{filepath.Join(workdir, ".env")}},
		{`git show origin/main:.env`, []string{filepath.Join(workdir, ".env")}},
		{`git diff -- .env`, []string{filepath.Join(workdir, ".env")}},
		{`cat .env README.md`, []string{filepath.Join(workdir, ".env"), filepath.Join(workdir, "README.md")}},
		{`rg --files`, nil},
	}
	for _, tc := range tests {
		t.Run(tc.command, func(t *testing.T) {
			analysis := scanAt(t, workdir, tc.command)
			if analysis.Unanalyzable {
				t.Fatalf("unanalyzable: %s", analysis.Reason)
			}
			if !slices.Equal(analysis.ReadPaths, tc.want) {
				t.Fatalf("read paths = %q, want %q", analysis.ReadPaths, tc.want)
			}
		})
	}
}

func TestScanPathArguments(t *testing.T) {
	workdir := t.TempDir()
	analysis := scanAt(t, workdir, "tar -czf backup.tar.gz ./sub && cp x ../other")
	if analysis.Unanalyzable {
		t.Fatalf("unanalyzable: %s", analysis.Reason)
	}
	var paths []string
	for _, candidate := range analysis.Directories {
		paths = append(paths, candidate.Path)
	}
	if !slices.Contains(paths, filepath.Join(workdir, "sub")) {
		t.Fatalf("directories = %q, want ./sub", paths)
	}
	if !slices.Contains(paths, filepath.Join(filepath.Dir(workdir), "other")) {
		t.Fatalf("directories = %q, want ../other", paths)
	}
}

func TestScanHeredocDataIsNotAScript(t *testing.T) {
	analysis := scanAt(t, t.TempDir(), "cat <<'EOF'\n.env\nEOF")
	if analysis.Unanalyzable {
		t.Fatalf("unanalyzable: %s", analysis.Reason)
	}
	if got := commandResources(analysis); !slices.Equal(got, []string{"cat"}) {
		t.Fatalf("commands = %q, want cat", got)
	}
}

func TestScanRedirectTargetSubstitution(t *testing.T) {
	analysis := scanAt(t, t.TempDir(), `printf x > "$(touch /tmp/pwn)"`)
	if analysis.Unanalyzable {
		t.Fatalf("unanalyzable: %s", analysis.Reason)
	}
	if !slices.Contains(commandResources(analysis), "touch /tmp/pwn") {
		t.Fatalf("commands = %q, want the redirect target substitution", commandResources(analysis))
	}
	if !analysis.DynamicPath {
		t.Fatal("dynamic redirect target was not marked")
	}
}

func TestScanShellOptionValues(t *testing.T) {
	workdir := t.TempDir()
	commands := []string{
		`bash -o pipefail -c 'rm -rf /tmp/x'`,
		`bash -euo pipefail -c 'rm -rf /tmp/x'`,
		`bash --rcfile /tmp/rc -c 'rm -rf /tmp/x'`,
		`bash --init-file=/tmp/rc -c 'rm -rf /tmp/x'`,
	}
	for _, command := range commands {
		t.Run(command, func(t *testing.T) {
			analysis := scanAt(t, workdir, command)
			if analysis.Unanalyzable {
				t.Fatalf("unanalyzable: %s", analysis.Reason)
			}
			if !slices.Contains(commandResources(analysis), "rm -rf /tmp/x") {
				t.Fatalf("commands = %q, want the -c script", commandResources(analysis))
			}
		})
	}
}

func TestScanHereStringSubstitution(t *testing.T) {
	analysis := scanAt(t, t.TempDir(), `cat <<< "$(rm -rf /tmp/x)"`)
	if analysis.Unanalyzable {
		t.Fatalf("unanalyzable: %s", analysis.Reason)
	}
	if !slices.Contains(commandResources(analysis), "rm -rf /tmp/x") {
		t.Fatalf("commands = %q, want the here-string substitution", commandResources(analysis))
	}
}

func TestScanPOSIX(t *testing.T) {
	analysis := shellscan.Scan("for f in a b; do cat \"$f\"; done", shellscan.LanguagePOSIX, t.TempDir())
	// "$f" is a dynamic read operand: fail closed.
	if !analysis.Unanalyzable {
		t.Fatalf("dynamic POSIX read was analyzable: %q", commandResources(analysis))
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

func TestScanReparseEquivalence(t *testing.T) {
	workdir := t.TempDir()
	commands := []string{
		"echo 'a b' \"c d\"",
		"git commit -m 'message with spaces'",
		"rg -n 'func main' ./internal",
		"sudo -u root ls -la /tmp",
		`bash -c 'echo hi | cat'`,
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

func FuzzScan(f *testing.F) {
	for _, seed := range []string{
		"echo hi", "git status", "cat .env", "cd /tmp && ls",
		"echo $(rm -rf /)", "sudo ls", "bash -c 'rm -rf /'",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, command string) {
		// A panic or a resource that does not reparse is a scanner bug.
		analysis := shellscan.Scan(command, shellscan.LanguageBash, t.TempDir())
		if analysis.Unanalyzable {
			return
		}
		for _, scanned := range analysis.Commands {
			if scanned.Resource == "" {
				t.Fatal("empty resource")
			}
		}
	})
}
