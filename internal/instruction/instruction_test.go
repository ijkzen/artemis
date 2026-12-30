package instruction_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/instruction"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// newTree creates a home, config home, workspace root, and nested session dir.
func newTree(t *testing.T) (home, configHome, root, session string) {
	t.Helper()
	base := t.TempDir()
	home = filepath.Join(base, "home")
	configHome = filepath.Join(base, "config")
	root = filepath.Join(base, "workspace")
	session = filepath.Join(root, "packages", "app")
	for _, dir := range []string{home, configHome, root, session} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	return home, configHome, root, session
}

func TestPrefixOrderMatchesTheSpecification(t *testing.T) {
	t.Parallel()

	home, configHome, root, session := newTree(t)
	writeFile(t, filepath.Join(root, "docs", "style.md"), "STYLE_RULES")
	writeFile(t, filepath.Join(configHome, "AGENTS.md"), "GLOBAL_RULES")
	writeFile(t, filepath.Join(root, "AGENTS.md"), "ROOT_RULES")
	writeFile(t, filepath.Join(session, "CLAUDE.md"), "SESSION_RULES")

	prefix := instruction.Build(context.Background(), instruction.Options{
		Home:         home,
		ConfigHome:   configHome,
		Root:         root,
		SessionDir:   session,
		AgentPrompt:  "AGENT_PROMPT",
		Instructions: []string{"docs/style.md", "https://example.com/remote.md"},
		Fetch: func(_ context.Context, rawURL string) ([]byte, error) {
			if rawURL != "https://example.com/remote.md" {
				t.Fatalf("fetch URL = %q", rawURL)
			}
			return []byte("REMOTE_RULES"), nil
		},
		MCPServers: []string{"github"},
		Skills: []instruction.SkillCatalog{
			{ID: "pdf", Name: "PDF", Description: "Read PDFs"},
		},
		AgentID: "build",
		Model:   "provider/model",
		Now:     func() time.Time { return time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC) },
	})

	wantOrder := []string{
		"AGENT_PROMPT", "You are powered by the model named model. The exact model ID is provider/model",
		"<env>", "Working directory: " + session, "Workspace root folder: " + root,
		"Is directory a git repo: no", "Platform: " + runtime.GOOS, "Today's date: Sun Dec 06 2026", "</env>",
		"Instructions from: ", "GLOBAL_RULES", "ROOT_RULES", "SESSION_RULES", "STYLE_RULES",
		"REMOTE_RULES", "github", "pdf",
	}
	position := 0
	for _, marker := range wantOrder {
		index := strings.Index(prefix.Text[position:], marker)
		if index < 0 {
			t.Fatalf("marker %q is missing or out of order in:\n%s", marker, prefix.Text)
		}
		position += index + len(marker)
	}
	if kinds := partKinds(prefix); !equalStrings(kinds, []string{
		"agent", "environment", "global_instructions", "workspace_instructions", "workspace_instructions",
		"configured_instructions", "configured_instructions", "mcp_guidance",
		"skills_catalog",
	}) {
		t.Errorf("part kinds = %v", kinds)
	}
	for _, outerHeader := range []string{"# Agent instructions", "# Environment", "# Global instructions", "# Workspace instructions"} {
		if strings.Contains(prefix.Text, outerHeader) {
			t.Errorf("aligned prefix still contains outer markdown header %q", outerHeader)
		}
	}
	if strings.Contains(prefix.Text, "\n\n") {
		t.Errorf("aligned OpenCode-style parts should be joined by single newlines, got:\n%s", prefix.Text)
	}
}

func partKinds(prefix *instruction.Prefix) []string {
	out := make([]string, len(prefix.Parts))
	for i, part := range prefix.Parts {
		out[i] = string(part.Kind)
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestAgentsMarkdownWinsOverClaudeAtEveryLevel(t *testing.T) {
	t.Parallel()

	home, configHome, root, session := newTree(t)
	writeFile(t, filepath.Join(configHome, "AGENTS.md"), "GLOBAL_AGENTS")
	writeFile(t, filepath.Join(configHome, "CLAUDE.md"), "GLOBAL_CLAUDE")
	writeFile(t, filepath.Join(root, "AGENTS.md"), "ROOT_AGENTS")
	writeFile(t, filepath.Join(root, "CLAUDE.md"), "ROOT_CLAUDE")
	writeFile(t, filepath.Join(session, "AGENTS.md"), "SESSION_AGENTS")
	writeFile(t, filepath.Join(session, "CLAUDE.md"), "SESSION_CLAUDE")

	prefix := instruction.Build(context.Background(), instruction.Options{
		Home: home, ConfigHome: configHome, Root: root, SessionDir: session,
	})
	for _, unwanted := range []string{"GLOBAL_CLAUDE", "ROOT_CLAUDE", "SESSION_CLAUDE"} {
		if strings.Contains(prefix.Text, unwanted) {
			t.Errorf("prefix contains %q, want AGENTS.md preferred", unwanted)
		}
	}
	for _, wanted := range []string{"GLOBAL_AGENTS", "ROOT_AGENTS", "SESSION_AGENTS"} {
		if !strings.Contains(prefix.Text, wanted) {
			t.Errorf("prefix is missing %q:\n%s", wanted, prefix.Text)
		}
	}
}

func TestGlobalClaudeIsTheFallback(t *testing.T) {
	t.Parallel()

	home, configHome, root, session := newTree(t)
	writeFile(t, filepath.Join(configHome, "CLAUDE.md"), "GLOBAL_CLAUDE_FALLBACK")
	prefix := instruction.Build(context.Background(), instruction.Options{
		Home: home, ConfigHome: configHome, Root: root, SessionDir: session,
	})
	if !strings.Contains(prefix.Text, "GLOBAL_CLAUDE_FALLBACK") {
		t.Errorf("prefix = %q, want the global Claude fallback", prefix.Text)
	}
}

func TestDuplicateContentIsIncludedOnce(t *testing.T) {
	t.Parallel()

	home, configHome, root, session := newTree(t)
	writeFile(t, filepath.Join(configHome, "AGENTS.md"), "SAME RULES")
	writeFile(t, filepath.Join(root, "AGENTS.md"), "SAME RULES")

	prefix := instruction.Build(context.Background(), instruction.Options{
		Home: home, ConfigHome: configHome, Root: root, SessionDir: session,
	})
	if count := strings.Count(prefix.Text, "SAME RULES"); count != 1 {
		t.Errorf("duplicate content appears %d times, want once", count)
	}
}

func TestPerFileBudgetTruncatesAtALineBoundary(t *testing.T) {
	t.Parallel()

	home, configHome, root, session := newTree(t)
	var body strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&body, "line-%04d-%s\n", i, strings.Repeat("x", 80))
	}
	writeFile(t, filepath.Join(root, "AGENTS.md"), body.String())

	prefix := instruction.Build(context.Background(), instruction.Options{
		Home: home, ConfigHome: configHome, Root: root, SessionDir: session,
	})
	workspace := findPart(prefix, instruction.PartWorkspace)
	if workspace == nil {
		t.Fatal("workspace instructions part missing")
	}
	if !workspace.Truncated {
		t.Error("workspace part is not marked truncated")
	}
	content := workspace.Text
	if strings.Contains(content, "line-0000") == false {
		t.Fatalf("content = %q, want the head of the file", content)
	}
	// Every line but the truncation marker must be a complete source line.
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line == "[truncated]" || strings.HasPrefix(line, "<untrusted-") || strings.HasPrefix(line, "</untrusted-") {
			continue
		}
		if !strings.HasPrefix(line, "line-") || len(line) != len("line-0000-")+80 {
			t.Errorf("partial or unexpected line %q, want only complete lines", line)
		}
	}
	if marker := strings.Index(content, "[truncated]"); marker < 0 {
		t.Error("truncated part has no marker")
	}
}

func TestTotalBudgetIsEnforced(t *testing.T) {
	t.Parallel()

	home, configHome, root, session := newTree(t)
	var prompt strings.Builder
	for i := 0; i < 2000; i++ {
		fmt.Fprintf(&prompt, "prompt-%04d-%s\n", i, strings.Repeat("p", 80))
	}
	prefix := instruction.Build(context.Background(), instruction.Options{
		Home: home, ConfigHome: configHome, Root: root, SessionDir: session,
		AgentPrompt: prompt.String(),
	})
	if len(prefix.Text) > instruction.MaxTotalBytes {
		t.Errorf("prefix is %d bytes, want at most %d", len(prefix.Text), instruction.MaxTotalBytes)
	}
	if !strings.Contains(prefix.Text, "Working directory") {
		t.Errorf("prefix = %q, want the environment block last", prefix.Text)
	}
	last := promptLine(prefix.Text)
	if last != "" && !strings.HasPrefix(last, "prompt-") {
		t.Errorf("last prompt line = %q, want a complete line", last)
	}
}

// promptLine returns the last prompt- line in text.
func promptLine(text string) string {
	last := ""
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "prompt-") {
			last = line
		}
	}
	return last
}

func TestEnvironmentBlockFollowsAgentPromptInOpenCodeFormat(t *testing.T) {
	t.Parallel()

	home, configHome, root, session := newTree(t)
	prefix := instruction.Build(context.Background(), instruction.Options{
		Home: home, ConfigHome: configHome, Root: root, SessionDir: session,
		AgentPrompt: "AGENT_BODY",
		AgentID:     "plan",
		Model:       "local/model",
		Now:         func() time.Time { return time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC) },
	})
	if len(prefix.Parts) != 2 {
		t.Fatalf("parts = %+v, want agent and environment", prefix.Parts)
	}
	if prefix.Parts[0].Kind != instruction.PartAgent || prefix.Parts[1].Kind != instruction.PartEnvironment {
		t.Errorf("part order = %q, %q, want agent then environment", prefix.Parts[0].Kind, prefix.Parts[1].Kind)
	}
	env := prefix.Parts[1].Text
	for _, want := range []string{
		"You are powered by the model named model. The exact model ID is local/model",
		"<env>", "Working directory: " + session, "Workspace root folder: " + root,
		"Platform: " + runtime.GOOS, "Today's date: Sun Dec 06 2026", "</env>",
	} {
		if !strings.Contains(env, want) {
			t.Errorf("environment block = %q, want %q", env, want)
		}
	}
	if !strings.HasPrefix(prefix.Text, "AGENT_BODY\n"+env) {
		t.Errorf("prefix should be agent prompt then newline then environment, got:\n%s", prefix.Text)
	}
}

func TestUnavailableInstructionIsADiagnostic(t *testing.T) {
	t.Parallel()

	home, configHome, root, session := newTree(t)
	prefix := instruction.Build(context.Background(), instruction.Options{
		Home: home, ConfigHome: configHome, Root: root, SessionDir: session,
		Instructions: []string{"missing.md", "https://example.com/nope.md"},
		Fetch: func(context.Context, string) ([]byte, error) {
			return nil, fmt.Errorf("blocked")
		},
	})
	if len(prefix.Diagnostics) < 2 {
		t.Errorf("diagnostics = %+v, want one per missing instruction", prefix.Diagnostics)
	}
	for _, diagnostic := range prefix.Diagnostics {
		if diagnostic.Code != instruction.CodeInstructionUnavailable {
			t.Errorf("diagnostic code = %q, want %q", diagnostic.Code, instruction.CodeInstructionUnavailable)
		}
	}
}

func TestSkillCatalogListsIdentityOnly(t *testing.T) {
	t.Parallel()

	home, configHome, root, session := newTree(t)
	prefix := instruction.Build(context.Background(), instruction.Options{
		Home: home, ConfigHome: configHome, Root: root, SessionDir: session,
		Skills: []instruction.SkillCatalog{
			{ID: "pdf", Name: "PDF tools", Description: "Read PDFs"},
		},
	})
	if !strings.Contains(prefix.Text, "pdf") || !strings.Contains(prefix.Text, "Read PDFs") {
		t.Errorf("prefix = %q, want the skill identity and description", prefix.Text)
	}
}

func findPart(prefix *instruction.Prefix, kind instruction.PartKind) *instruction.Part {
	for i := range prefix.Parts {
		if prefix.Parts[i].Kind == kind {
			return &prefix.Parts[i]
		}
	}
	return nil
}

func TestWorktreeSessionOutsideRootReadsOnlyTheSessionDirectory(t *testing.T) {
	t.Parallel()

	home, configHome, root, _ := newTree(t)
	worktree := filepath.Join(t.TempDir(), "worktree")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "AGENTS.md"), "ROOT_RULES")
	writeFile(t, filepath.Join(worktree, "AGENTS.md"), "WORKTREE_RULES")

	prefix := instruction.Build(context.Background(), instruction.Options{
		Home: home, ConfigHome: configHome, Root: root, SessionDir: worktree,
	})
	if strings.Contains(prefix.Text, "ROOT_RULES") {
		t.Errorf("prefix = %q, want no workspace-root instructions for a worktree session", prefix.Text)
	}
	if !strings.Contains(prefix.Text, "WORKTREE_RULES") {
		t.Errorf("prefix = %q, want the worktree instructions", prefix.Text)
	}
}

func TestSymlinkedInstructionIntoASensitiveFileIsRefused(t *testing.T) {
	t.Parallel()

	home, configHome, root, session := newTree(t)
	secret := filepath.Join(home, ".ssh", "id_ed25519")
	writeFile(t, secret, "SECRET KEY MATERIAL")
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(root, "AGENTS.md")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if err := os.Symlink(secret, filepath.Join(root, "docs", "api.md")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	prefix := instruction.Build(context.Background(), instruction.Options{
		Home:         home,
		ConfigHome:   configHome,
		Root:         root,
		SessionDir:   session,
		Instructions: []string{"docs/*.md"},
	})
	if strings.Contains(prefix.Text, "SECRET KEY MATERIAL") {
		t.Errorf("prefix = %q, want the symlinked secret kept out of the context", prefix.Text)
	}
	if len(prefix.Diagnostics) != 2 {
		t.Fatalf("diagnostics = %+v, want one for the workspace file and one for the glob match", prefix.Diagnostics)
	}
	for _, diagnostic := range prefix.Diagnostics {
		if diagnostic.Code != instruction.CodeInstructionUnavailable {
			t.Errorf("diagnostic code = %q, want %q", diagnostic.Code, instruction.CodeInstructionUnavailable)
		}
		if !strings.Contains(diagnostic.Message, "sensitive") {
			t.Errorf("diagnostic message = %q, want the sensitive-file reason", diagnostic.Message)
		}
	}
}

func TestSymlinkedInstructionToAPlainFileStillLoads(t *testing.T) {
	t.Parallel()

	home, configHome, root, session := newTree(t)
	writeFile(t, filepath.Join(home, "team.md"), "TEAM_RULES")
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "team.md"), filepath.Join(root, "docs", "team.md")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	prefix := instruction.Build(context.Background(), instruction.Options{
		Home:         home,
		ConfigHome:   configHome,
		Root:         root,
		SessionDir:   session,
		Instructions: []string{"docs/team.md"},
	})
	if !strings.Contains(prefix.Text, "TEAM_RULES") {
		t.Errorf("prefix = %q, want the symlinked plain file still read", prefix.Text)
	}
	if len(prefix.Diagnostics) != 0 {
		t.Errorf("diagnostics = %+v, want none", prefix.Diagnostics)
	}
}
