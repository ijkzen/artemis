package definition_test

import (
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/definition"
)

// Invariant: the primary build system prompt carries an explicit verified
// delivery contract (run real checks before claiming success), minimal-change
// discipline, shell cwd semantics, parallel calls, and bounded delegation.
func TestBuildAndGeneralPromptsEncodeVerificationAndToolContract(t *testing.T) {
	t.Parallel()

	agents := definition.LoadAgents(definition.Options{Home: t.TempDir()}).Agents
	build := agents["build"].Prompt
	lower := strings.ToLower(build)

	needles := []string{
		"verify with real evidence",
		"never claim a check passed",
		"real exit codes",
		"no persistent shell state",
		"workdir",
		"parallel",
		"minimal",
		"todo",
		"subagent",
		"never report success while core checks are failing",
	}
	for _, n := range needles {
		if !strings.Contains(lower, strings.ToLower(n)) {
			t.Errorf("build prompt missing contract phrase %q", n)
		}
	}
	if len(build) < 1500 {
		t.Errorf("build prompt too thin (%d bytes), want structured contract", len(build))
	}

	general := strings.ToLower(agents["general"].Prompt)
	for _, n := range []string{"parent's conversation", "file paths", "checks you actually ran"} {
		if !strings.Contains(general, strings.ToLower(n)) {
			t.Errorf("general prompt missing delegation contract phrase %q", n)
		}
	}
}

// Invariant: the build prompt counters smoke-test-only verification, leaving
// unfinished deliverables on timeout, overfitting to sample data, and blind
// large-timeout retries, without hardcoding task-specific recipes.
func TestBuildPromptEncouragesGeneralVerificationAndEarlyDeliverables(t *testing.T) {
	t.Parallel()

	agents := definition.LoadAgents(definition.Options{Home: t.TempDir()}).Agents
	build := strings.ToLower(agents["build"].Prompt)
	needles := []string{
		"working deliverable in place early",
		"final path missing",
		"smoke test",
		"varied self-generated inputs",
		"hardcode values, sizes, or answers",
		"diagnose why before retrying",
		"complete every deliverable on disk",
		"right away instead of leaving it in temporary",
		"finalize rather than endlessly polishing",
		"batch experiments and keep outputs compact",
		"instead of many tiny print-and-think round trips",
	}
	for _, n := range needles {
		if !strings.Contains(build, n) {
			t.Errorf("build prompt missing generalization/verification clause %q", n)
		}
	}
	if strings.Contains(build, "rerun or broaden them only for a new change") {
		t.Errorf("build prompt still discourages broadening verification after a passing smoke check")
	}
}
