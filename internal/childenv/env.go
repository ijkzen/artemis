// Package childenv builds the sanitized environment every child process
// Artemis starts — shell commands, jobs, PTYs, and stdio MCP servers — uses.
// It strips loader, rc, pager, editor, askpass, and Artemis-owned variables,
// cleans PATH, and adds the fixed values the shell contract promises.
package childenv

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

// denied names are removed from every child environment. Loader and rc
// variables can execute code the scanner never saw; pagers and editors
// hijack tool output; askpass programs can capture credentials.
var denied = map[string]bool{
	"BASH_ENV": true, "ENV": true, "PROMPT_COMMAND": true,
	"SHELLOPTS": true, "BASHOPTS": true, "PS4": true, "CDPATH": true,
	"LD_PRELOAD": true, "LD_LIBRARY_PATH": true, "LD_AUDIT": true,
	"NODE_OPTIONS": true, "PERL5OPT": true, "PERL5LIB": true,
	"RUBYOPT": true, "RUBYLIB": true, "JAVA_TOOL_OPTIONS": true,
	"_JAVA_OPTIONS": true, "JDK_JAVA_OPTIONS": true,

	"PAGER": true, "MANPAGER": true, "SYSTEMD_PAGER": true, "GIT_PAGER": true,
	"EDITOR": true, "VISUAL": true, "GIT_EDITOR": true, "GIT_SEQUENCE_EDITOR": true,
	"SSH_ASKPASS": true, "SUDO_ASKPASS": true, "GIT_ASKPASS": true,

	// PWD and OLDPWD would describe the server's directory, not the child's.
	"PWD": true, "OLDPWD": true,

	// NO_COLOR is re-added for non-terminal children below. An interactive PTY
	// must not inherit the server's setting and lose color.
	"NO_COLOR": true,
}

// deniedPrefixes remove whole variable families.
var deniedPrefixes = []string{
	"ARTEMIS_",
	"DYLD_",
	"BASH_FUNC_",
}

// Options configures one build.
type Options struct {
	// BinDirs are prepended to PATH in order. The shell tool passes the
	// directory holding the pinned ripgrep; stdio MCP servers pass none.
	BinDirs []string
	// SessionID, WorkspaceID, and AgentID become ARTEMIS_* values. Empty
	// values are omitted.
	SessionID   string
	WorkspaceID string
	AgentID     string
	// Terminal marks an interactive PTY child: TERM becomes xterm-256color and
	// color is not disabled. Non-interactive children keep TERM=dumb and
	// NO_COLOR=1.
	Terminal bool
	// GitConfig, when non-empty, is applied as the GIT_CONFIG_COUNT /
	// GIT_CONFIG_KEY_n / GIT_CONFIG_VALUE_n overrides internal git runs need
	// (WS-7). The user shell passes none: a typed git command keeps the
	// user's own configuration.
	GitConfig [][2]string
}

// Build returns a sorted, duplicate-free environment. The base is normally
// os.Environ().
func Build(base []string, opts Options) []string {
	values := make(map[string]string, len(base)+16)
	order := make([]string, 0, len(base)+16)
	set := func(key, value string) {
		if _, exists := values[key]; !exists {
			order = append(order, key)
		}
		values[key] = value
	}

	for _, entry := range base {
		key, value, found := strings.Cut(entry, "=")
		if !found || key == "" {
			continue
		}
		if isDenied(key) {
			continue
		}
		if key == "PATH" {
			inherited := cleanPath(value, nil)
			if inherited == "" {
				inherited = DefaultPath()
			}
			value = cleanPath(inherited, opts.BinDirs)
		}
		set(key, value)
	}
	if _, ok := values["PATH"]; !ok {
		set("PATH", cleanPath(DefaultPath(), opts.BinDirs))
	}

	if opts.Terminal {
		set("TERM", "xterm-256color")
	} else {
		set("TERM", "dumb")
		set("NO_COLOR", "1")
		set("MANPAGER", "cat")
		set("LESS", "-R")
		set("PIP_PROGRESS_BAR", "off")
		set("TQDM_DISABLE", "1")
		set("PYTHONUNBUFFERED", "1")
	}
	set("PAGER", "cat")
	set("GIT_PAGER", "cat")
	set("GIT_TERMINAL_PROMPT", "0")
	set("ARTEMIS", "1")
	if opts.SessionID != "" {
		set("ARTEMIS_SESSION_ID", opts.SessionID)
	}
	if opts.WorkspaceID != "" {
		set("ARTEMIS_WORKSPACE_ID", opts.WorkspaceID)
	}
	if opts.AgentID != "" {
		set("ARTEMIS_AGENT", opts.AgentID)
	}
	if len(opts.GitConfig) > 0 {
		set("GIT_CONFIG_COUNT", strconv.Itoa(len(opts.GitConfig)))
		for index, entry := range opts.GitConfig {
			set(fmt.Sprintf("GIT_CONFIG_KEY_%d", index), entry[0])
			set(fmt.Sprintf("GIT_CONFIG_VALUE_%d", index), entry[1])
		}
	}

	// The fixed values above override whatever the base had, so a caller
	// cannot smuggle a hostile TERM or pager through the inherited env.
	sort.Strings(order)
	out := make([]string, 0, len(order))
	for _, key := range order {
		out = append(out, key+"="+values[key])
	}
	return out
}

// isDenied reports whether key must not reach a child.
func isDenied(key string) bool {
	if denied[key] {
		return true
	}
	for _, prefix := range deniedPrefixes {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// cleanPath removes empty and "." components and prepends binDirs. It keeps
// the first occurrence of each directory.
func cleanPath(value string, binDirs []string) string {
	var out []string
	seen := map[string]bool{}
	add := func(dir string) {
		if dir == "" || dir == "." {
			return
		}
		if seen[dir] {
			return
		}
		seen[dir] = true
		out = append(out, dir)
	}
	for _, dir := range binDirs {
		add(dir)
	}
	for _, dir := range filepath.SplitList(value) {
		add(dir)
	}
	return strings.Join(out, string(os.PathListSeparator))
}

// DefaultPath is the fallback when the inherited PATH is unusable.
func DefaultPath() string {
	if runtime.GOOS == "windows" {
		return `C:\Windows\System32;C:\Windows`
	}
	return "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
}

// Lookup returns one variable from a built environment, for tests and
// diagnostics.
func Lookup(env []string, key string) (string, bool) {
	prefix := key + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			return strings.TrimPrefix(entry, prefix), true
		}
	}
	return "", false
}

// PathDirs returns PATH's components from a built environment.
func PathDirs(env []string) []string {
	value, _ := Lookup(env, "PATH")
	return filepath.SplitList(value)
}
