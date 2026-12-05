// Package worktree manages the Git worktrees Artemis creates for sessions.
//
// A worktree is Git-only, lives outside its workspace root, and is checked out
// on a private artemis/<slug> branch. The database row is the source of truth:
// creation records an in-flight row before Git runs, deletion records a
// removing row before the directory goes, and startup reconciliation compares
// the rows against `git worktree list` and the filesystem.
//
// Every internal Git invocation is hardened. Repository-controlled programs —
// hooks, fsmonitor, filters, textconv, external diff drivers, pagers,
// credential helpers, and signing programs — are replaced through
// GIT_CONFIG_COUNT overrides so no command in this package can execute one.
package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ijkzen/artemis/internal/childenv"
)

// ErrGitUnavailable reports that no git executable could be found.
var ErrGitUnavailable = errors.New("worktree: git is not available")

// gitRunner runs one Git executable with the hardened environment.
type gitRunner struct {
	path    string
	noHooks string
}

// newGitRunner resolves the configured or PATH git binary once. Every later
// invocation uses this absolute path.
func newGitRunner(path, noHooks string) (*gitRunner, error) {
	if path == "" {
		found, err := exec.LookPath("git")
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrGitUnavailable, err)
		}
		path = found
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("worktree: resolve git path: %w", err)
	}
	return &gitRunner{path: absolute, noHooks: noHooks}, nil
}

// run executes git in dir with the hardened source-repository environment.
func (g *gitRunner) run(ctx context.Context, dir string, args ...string) ([]byte, error) {
	env, err := g.env(ctx, dir)
	if err != nil {
		return nil, err
	}
	return g.runEnv(ctx, dir, env, args...)
}

func (g *gitRunner) runEnv(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, g.path, args...)
	cmd.Dir = dir
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if len(detail) > 512 {
			detail = detail[:512] + "..."
		}
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, detail)
	}
	return stdout.Bytes(), nil
}

// env builds the hardened environment for one invocation. It lists the
// repository-local configuration first and neutralizes every executable key
// before Git reads it.
func (g *gitRunner) env(ctx context.Context, dir string) ([]string, error) {
	config := g.staticConfig()
	extra, err := g.localOverrides(ctx, dir)
	if err != nil {
		return nil, err
	}
	config = append(config, extra...)
	env := childenv.Build(stripInheritedGit(os.Environ()), childenv.Options{GitConfig: config})
	values := map[string]string{
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_GLOBAL":   os.DevNull,
		"GIT_OPTIONAL_LOCKS":  "0",
		"GIT_TERMINAL_PROMPT": "0",
		"GIT_ATTR_NOSYSTEM":   "1",
		"GIT_PAGER":           "cat",
		"PAGER":               "cat",
		"GIT_ASKPASS":         "true",
	}
	return withGitEnv(env, values), nil
}

// staticConfig is the unconditional part of the hardening policy.
func (g *gitRunner) staticConfig() [][2]string {
	return [][2]string{
		{"core.hooksPath", g.noHooks},
		{"core.fsmonitor", "false"},
		{"core.sshCommand", "false"},
		{"core.askPass", "true"},
		{"core.editor", "true"},
		{"core.pager", "cat"},
		{"sequence.editor", "true"},
		{"credential.helper", ""},
		{"diff.external", ""},
		{"log.showSignature", "false"},
		{"commit.gpgSign", "false"},
		{"tag.gpgSign", "false"},
		{"gc.auto", "0"},
		{"maintenance.auto", "false"},
		{"protocol.allow", "never"},
	}
}

// localOverrides lists the repository's own configuration and mirrors every
// key whose value is a program or command. GIT_CONFIG_* values win over the
// file, so none of these can run.
func (g *gitRunner) localOverrides(ctx context.Context, dir string) ([][2]string, error) {
	common, err := g.runEnv(ctx, dir, g.baseEnv(), "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		// Not a repository, or a directory Git cannot inspect. The caller's
		// own command reports the useful failure.
		return nil, nil
	}
	commonDir := strings.TrimSpace(string(common))
	configFiles := []string{filepath.Join(commonDir, "config")}
	// A repository with extensions.worktreeConfig keeps checkout-specific
	// values in config.worktree; those can select programs too.
	configFiles = append(configFiles, filepath.Join(commonDir, "config.worktree"))
	var overrides [][2]string
	for _, configFile := range configFiles {
		if _, err := os.Stat(configFile); err != nil {
			continue
		}
		out, err := g.runEnv(ctx, dir, g.baseEnv(), "config", "--file", configFile, "--list", "-z", "--includes")
		if err != nil {
			return nil, fmt.Errorf("worktree: list repository configuration: %w", err)
		}
		for _, raw := range bytes.Split(out, []byte{0}) {
			if len(raw) == 0 {
				continue
			}
			key, _, ok := strings.Cut(string(raw), "\n")
			if !ok || key == "" {
				continue
			}
			if value, neutralized := neutralizeConfigKey(key, g.noHooks); neutralized {
				overrides = append(overrides, [2]string{key, value})
			}
		}
	}
	return overrides, nil
}

// neutralizeConfigKey maps one repository-controlled key to a harmless value.
// The boolean reports whether the key can execute a program or select a
// command.
func neutralizeConfigKey(key, noHooks string) (string, bool) {
	lower := strings.ToLower(key)
	switch lower {
	case "core.hookspath":
		return noHooks, true
	case "core.fsmonitor", "core.fsmonitorhookversion":
		return "false", true
	case "core.sshcommand", "core.askpass":
		return "true", true
	case "core.editor", "sequence.editor":
		return "true", true
	case "core.pager":
		return "cat", true
	case "credential.helper":
		return "", true
	case "diff.external":
		return "", true
	case "log.showsignature":
		return "false", true
	case "gpg.program":
		return "false", true
	case "commit.gpgsign", "tag.gpgsign":
		return "false", true
	}
	switch {
	case strings.HasPrefix(lower, "filter.") &&
		(strings.HasSuffix(lower, ".smudge") || strings.HasSuffix(lower, ".clean")):
		return "cat", true
	case strings.HasPrefix(lower, "filter.") && strings.HasSuffix(lower, ".process"):
		// An empty value disables the long-running filter, so Git falls back
		// to the neutralized smudge/clean command.
		return "", true
	case strings.HasPrefix(lower, "filter.") && strings.HasSuffix(lower, ".required"):
		return "false", true
	case strings.HasPrefix(lower, "diff.") && strings.HasSuffix(lower, ".textconv"):
		return "cat", true
	case strings.HasPrefix(lower, "pager."):
		return "cat", true
	}
	return "", false
}

// baseEnv is the minimal environment used to inspect Git's own configuration.
// It carries no GIT_CONFIG_COUNT, so listing the file cannot recurse into the
// overrides it is about to produce.
func (g *gitRunner) baseEnv() []string {
	env := childenv.Build(stripInheritedGit(os.Environ()), childenv.Options{})
	return withGitEnv(env, map[string]string{
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_GLOBAL":   os.DevNull,
		"GIT_OPTIONAL_LOCKS":  "0",
		"GIT_TERMINAL_PROMPT": "0",
		"GIT_ATTR_NOSYSTEM":   "1",
		"GIT_PAGER":           "cat",
		"PAGER":               "cat",
		"GIT_ASKPASS":         "true",
	})
}

// inheritedGitVars are never passed through. A server launched with one of
// them set must not aim an internal operation at another repository or write
// trace output.
var inheritedGitVars = map[string]bool{
	"GIT_DIR":                          true,
	"GIT_WORK_TREE":                    true,
	"GIT_INDEX_FILE":                   true,
	"GIT_OBJECT_DIRECTORY":             true,
	"GIT_ALTERNATE_OBJECT_DIRECTORIES": true,
	"GIT_COMMON_DIR":                   true,
	"GIT_NAMESPACE":                    true,
	"GIT_CEILING_DIRECTORIES":          true,
	"GIT_CONFIG":                       true,
	"GIT_CONFIG_PARAMETERS":            true,
	"GIT_CONFIG_SYSTEM":                true,
	"GIT_CONFIG_NOSYSTEM":              true,
	"GIT_CONFIG_GLOBAL":                true,
	"GIT_ATTR_NOSYSTEM":                true,
	"GIT_OPTIONAL_LOCKS":               true,
	"GIT_TERMINAL_PROMPT":              true,
	"GIT_ASKPASS":                      true,
	"GIT_SSH":                          true,
	"GIT_SSH_COMMAND":                  true,
	"GIT_EXTERNAL_DIFF":                true,
	"GIT_PAGER":                        true,
	"GIT_EDITOR":                       true,
	"GIT_SEQUENCE_EDITOR":              true,
	"GIT_PREFIX":                       true,
}

// withGitEnv strips inherited Git redirection and overrides and sets values.
// The GIT_CONFIG_* entries childenv.Build adds for this invocation are kept:
// they are the hardening, not inherited state.
func withGitEnv(env []string, values map[string]string) []string {
	out := make([]string, 0, len(env)+len(values))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if _, replace := values[key]; replace {
			continue
		}
		if inheritedGitVars[key] {
			continue
		}
		out = append(out, entry)
	}
	for key, value := range values {
		out = append(out, key+"="+value)
	}
	sort.Strings(out)
	return out
}

// stripInheritedGit removes redirection and override variables from the base
// environment before childenv.Build adds the invocation's own GIT_CONFIG_*
// values. A server launched with one of them set must not aim an internal
// operation at another repository or emit trace output.
func stripInheritedGit(base []string) []string {
	out := make([]string, 0, len(base))
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		if inheritedGitVars[key] ||
			strings.HasPrefix(key, "GIT_CONFIG_KEY_") ||
			strings.HasPrefix(key, "GIT_CONFIG_VALUE_") ||
			strings.HasPrefix(key, "GIT_TRACE") ||
			strings.HasPrefix(key, "GIT_FLUSH") {
			continue
		}
		out = append(out, entry)
	}
	return out
}
