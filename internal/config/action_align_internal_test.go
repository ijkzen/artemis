package config

import "testing"

// Invariant: canonical permission actions bash and task pass through unchanged
// while legacy shell and subagent action names are NOT remapped onto them
// (no legacy permission-action compatibility).
func TestNormalizeActionBashTaskCanonicalWithoutLegacyAlias(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"bash":     "bash",
		"task":     "task",
		"shell":    "shell",
		"subagent": "subagent",
	}
	for input, want := range cases {
		if got := normalizeAction(input); got != want {
			t.Errorf("normalizeAction(%q) = %q, want %q", input, got, want)
		}
	}
}
