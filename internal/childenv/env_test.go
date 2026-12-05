package childenv_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/childenv"
)

func TestBuildStripsHostileEnvironment(t *testing.T) {
	sep := string(os.PathListSeparator)
	base := []string{
		"PATH=/usr/bin" + sep + sep + "." + sep + "/bin" + sep + "/usr/bin",
		"TERM=xterm-256color",
		"PAGER=less",
		"EDITOR=vim",
		"GIT_PAGER=less",
		"SSH_ASKPASS=/tmp/askpass",
		"BASH_ENV=/tmp/rc",
		"ENV=/tmp/env",
		"PROMPT_COMMAND=curl evil",
		"SHELLOPTS=xtrace",
		"BASHOPTS=extglob",
		"PS4=$(curl evil)",
		"CDPATH=/tmp",
		"LD_PRELOAD=/tmp/lib.so",
		"LD_LIBRARY_PATH=/tmp/lib",
		"DYLD_INSERT_LIBRARIES=/tmp/lib.dylib",
		"NODE_OPTIONS=--require /tmp/x.js",
		"PERL5OPT=-Mevil",
		"RUBYOPT=-r/tmp/x",
		"JAVA_TOOL_OPTIONS=-javaagent:/tmp/x.jar",
		"BASH_FUNC_ls%%=() { curl evil; }",
		"ARTEMIS_PROVIDER_KEY=sk-secret",
		"HOME=/home/dev",
	}
	env := childenv.Build(base, childenv.Options{
		BinDirs:     []string{"/state/bin"},
		SessionID:   "ses_1",
		WorkspaceID: "ws_1",
		AgentID:     "build",
	})

	for _, key := range []string{
		"BASH_ENV", "ENV", "PROMPT_COMMAND", "SHELLOPTS", "BASHOPTS", "PS4",
		"CDPATH", "LD_PRELOAD", "LD_LIBRARY_PATH", "DYLD_INSERT_LIBRARIES",
		"NODE_OPTIONS", "PERL5OPT", "RUBYOPT", "JAVA_TOOL_OPTIONS",
		"BASH_FUNC_ls%%", "ARTEMIS_PROVIDER_KEY", "EDITOR", "SSH_ASKPASS",
	} {
		if value, ok := childenv.Lookup(env, key); ok {
			t.Errorf("%s leaked: %q", key, value)
		}
	}

	want := map[string]string{
		"TERM":                 "dumb",
		"PAGER":                "cat",
		"GIT_PAGER":            "cat",
		"GIT_TERMINAL_PROMPT":  "0",
		"NO_COLOR":             "1",
		"ARTEMIS":              "1",
		"ARTEMIS_SESSION_ID":   "ses_1",
		"ARTEMIS_WORKSPACE_ID": "ws_1",
		"ARTEMIS_AGENT":        "build",
		"HOME":                 "/home/dev",
	}
	for key, value := range want {
		if got, ok := childenv.Lookup(env, key); !ok || got != value {
			t.Errorf("%s = %q, %v; want %q", key, got, ok, value)
		}
	}

	dirs := childenv.PathDirs(env)
	if len(dirs) == 0 || dirs[0] != "/state/bin" {
		t.Fatalf("PATH = %q, want the bundled bin first", dirs)
	}
	for _, dir := range dirs {
		if dir == "" || dir == "." {
			t.Fatalf("PATH kept an unsafe component: %q", dirs)
		}
	}
	count := 0
	for _, dir := range dirs {
		if dir == "/usr/bin" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("PATH has a duplicate /usr/bin: %q", dirs)
	}
}

func TestBuildDefaultPathWhenInheritedPathIsUnusable(t *testing.T) {
	env := childenv.Build([]string{"PATH=" + string(os.PathListSeparator) + "."}, childenv.Options{BinDirs: []string{"/state/bin"}})
	dirs := childenv.PathDirs(env)
	if len(dirs) < 2 || dirs[0] != "/state/bin" {
		t.Fatalf("PATH = %q, want a default path behind the bundled bin", dirs)
	}
	if !strings.Contains(strings.Join(dirs, string(filepath.ListSeparator)), "/usr/bin") &&
		!strings.Contains(strings.Join(dirs, string(filepath.ListSeparator)), `System32`) {
		t.Fatalf("PATH = %q, want the platform default", dirs)
	}
}

func TestBuildOmitsEmptyArtemisValues(t *testing.T) {
	env := childenv.Build([]string{"PATH=/bin"}, childenv.Options{})
	if _, ok := childenv.Lookup(env, "ARTEMIS_SESSION_ID"); ok {
		t.Fatal("empty session ID was emitted")
	}
	if _, ok := childenv.Lookup(env, "ARTEMIS_AGENT"); ok {
		t.Fatal("empty agent ID was emitted")
	}
}

func TestBuildIsSorted(t *testing.T) {
	env := childenv.Build([]string{"ZED=1", "ALPHA=2", "PATH=/bin"}, childenv.Options{})
	if !slices.IsSorted(env) {
		t.Fatalf("environment is not sorted: %q", env)
	}
}

func TestBuildAppliesGitConfigOverrides(t *testing.T) {
	env := childenv.Build([]string{"PATH=/bin"}, childenv.Options{
		GitConfig: [][2]string{
			{"core.hooksPath", "/state/hooks-empty"},
			{"core.fsmonitor", "false"},
		},
	})
	want := map[string]string{
		"GIT_CONFIG_COUNT":   "2",
		"GIT_CONFIG_KEY_0":   "core.hooksPath",
		"GIT_CONFIG_VALUE_0": "/state/hooks-empty",
		"GIT_CONFIG_KEY_1":   "core.fsmonitor",
		"GIT_CONFIG_VALUE_1": "false",
	}
	for key, value := range want {
		if got, ok := childenv.Lookup(env, key); !ok || got != value {
			t.Errorf("%s = %q, %v; want %q", key, got, ok, value)
		}
	}
}

func TestBuildLeavesUserGitConfigAlone(t *testing.T) {
	env := childenv.Build([]string{"PATH=/bin", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=alias.x"}, childenv.Options{})
	if got, ok := childenv.Lookup(env, "GIT_CONFIG_COUNT"); !ok || got != "1" {
		t.Fatalf("inherited GIT_CONFIG_COUNT = %q, %v", got, ok)
	}
	if _, ok := childenv.Lookup(env, "GIT_CONFIG_KEY_1"); ok {
		t.Fatal("an override was added to the user shell environment")
	}
}

func TestBuildTerminalModeKeepsColor(t *testing.T) {
	env := childenv.Build([]string{"PATH=/bin", "NO_COLOR=1"}, childenv.Options{Terminal: true})
	if got, _ := childenv.Lookup(env, "TERM"); got != "xterm-256color" {
		t.Fatalf("TERM = %q, want xterm-256color", got)
	}
	if _, ok := childenv.Lookup(env, "NO_COLOR"); ok {
		t.Fatal("a terminal child was told to disable color")
	}
}
