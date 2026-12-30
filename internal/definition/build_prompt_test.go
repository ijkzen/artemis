package definition_test

import (
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/definition"
)

// Invariant: the built-in build profile's prompt reuses OpenCode's default
// system prompt text with only the agent name changed to Artemis and
// OpenCode-only sections (help/feedback URLs, WebFetch docs lookup,
// ls-tool example, and <system-reminder> note) omitted; Artemis's legacy
// benchmark-tuned clauses are not mixed back in.
func TestBuildPromptMatchesAlignedOpenCodeContract(t *testing.T) {
	t.Parallel()

	agents := definition.LoadAgents(definition.Options{Home: t.TempDir()}).Agents
	build := agents["build"].Prompt
	lower := strings.ToLower(build)

	mustStart := "You are Artemis, an interactive CLI tool that helps users with software engineering tasks. Use the instructions below and the tools available to you to assist the user."
	if !strings.HasPrefix(build, mustStart) {
		t.Errorf("build prompt must start with %q, got prefix %q", mustStart, build[:min(len(build), 120)])
	}

	present := []string{
		"# Tone and style",
		"# Proactiveness",
		"# Following conventions",
		"# Code style",
		"# Doing tasks",
		"# Tool usage policy",
		"# Code References",
		"IMPORTANT: You must NEVER generate or guess URLs for the user",
		"You MUST answer concisely with fewer than 4 lines",
		"IMPORTANT: DO NOT ADD ***ANY*** COMMENTS unless asked",
		"NEVER commit changes unless the user explicitly asks you to",
		"When doing file search, prefer to use the Task tool",
		"writing it to AGENTS.md",
	}
	for _, s := range present {
		if !strings.Contains(build, s) {
			t.Errorf("build prompt missing aligned OpenCode passage %q", s)
		}
	}

	absent := []string{
		"opencode",
		"webfetch",
		"/help",
		"github.com/anomalyco",
		"opencode.ai",
		"<system-reminder>",
		"system-reminder",
		"ls tool",
		// Legacy Artemis prompt clauses (baseline and r2/r3/r4 additions):
		"verify with real evidence",
		"real exit codes",
		"no persistent shell state",
		"never report success while core checks are failing",
		"working deliverable in place early",
		"complete every deliverable on disk",
		"correctness before optional tuning",
		"match exact conventions and check boundary interpretations",
		"cross-check fine visual perception with pixels",
	}
	for _, s := range absent {
		if strings.Contains(lower, s) {
			t.Errorf("build prompt still contains excluded clause/token %q", s)
		}
	}

	if agents["general"].Prompt != agents["build"].Prompt {
		t.Errorf("general prompt must equal build aligned default prompt verbatim")
	}
	if strings.Contains(strings.ToLower(agents["general"].Prompt), "focused subagent") {
		t.Errorf("general prompt still carries the legacy custom subagent paragraph")
	}
}
