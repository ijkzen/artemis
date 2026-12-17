package definition

import "github.com/ijkzen/artemis/internal/config"

// InitCommandID is the reserved ID of the built-in /init prompt command.
const InitCommandID = "init"

// builtinCommands returns the server's built-in prompt commands. Their names
// are reserved: they apply after user and plugin definitions and replace a
// same-ID custom command.
func builtinCommands() map[string]Command {
	return map[string]Command{
		InitCommandID: {
			ID:          InitCommandID,
			Description: "Create or update workspace AGENTS.md instructions.",
			Template:    initCommandTemplate,
			Scope:       config.ScopeGlobal,
			Builtin:     true,
		},
	}
}

// initCommandTemplate is the guided prompt /init expands to. It follows
// OpenCode's and ZCode's /init contract: one workspace-root AGENTS.md, created
// or improved in place, with only repo-specific high-signal guidance.
const initCommandTemplate = `You are running Artemis's built-in /init command.

Create or update AGENTS.md at the root of the current workspace so future Artemis sessions can work in this repository safely and efficiently.

User-provided focus or constraints (honor them when present):
$ARGUMENTS

Process:
1. Inspect the repository before writing. Read README files, manifests, build/test/lint/typecheck configuration, CI workflows, existing instruction files (AGENTS.md, CLAUDE.md), and .artemis configuration. Prefer executable sources of truth over prose.
2. If AGENTS.md already exists at the workspace root, read it first and update it in place. Preserve verified useful guidance and remove stale or generic content.
3. If it does not exist, create it at the workspace root. Target only this workspace; do not write user-global instruction files.
4. Keep the file concise and high-signal. Include only repo-specific facts an agent would otherwise miss:
   - the repository's purpose and major directory ownership
   - exact build, lint, typecheck, and focused test commands, including non-obvious order
   - architecture boundaries and conventions that differ from defaults
   - setup requirements, generated-code rules, and known gotchas
   - docs that must be read before changing sensitive areas
5. Exclude generic software advice, long tutorials, exhaustive file trees, and speculative or unverified claims.
6. Ask the user only when a repo-specific decision cannot be inferred from the repository and materially changes AGENTS.md.

After creating or editing the file, summarize the main sections you wrote and name the file path.`
