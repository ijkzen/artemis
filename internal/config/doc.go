// Package config resolves Artemis configuration.
//
// Resolution is low to high with no ancestor walk and no worktree config:
// built-ins, global compatibility skills, global definition directories,
// global artemis.json then artemis.jsonc, project compatibility skills,
// project definition directories under .artemis/, project artemis.json then
// artemis.jsonc, project .artemis/artemis.json then .artemis/artemis.jsonc,
// and finally an explicit file or in-memory override.
//
// JSONC accepts comments and trailing commas. Scalars overwrite, objects merge
// recursively, arrays replace, the ordered permission and instruction lists
// concatenate, agents, commands, and providers merge by ID, and
// disabled: true removes a definition even when a higher layer declares it.
// OpenCode V1 keys normalize at load and are never written back.
//
// The one-way OpenCode import (ImportOpenCode, run by `artemisd import`)
// converts OpenCode configuration and definition files into the regular
// Artemis paths once, with the same alias, substitution, and tighten-only
// rules a resolution applies. OpenCode files are never a runtime source.
//
// Validation never prevents startup: an unreadable or malformed document is
// skipped with a structured diagnostic, invalid leaves are dropped, and the
// remaining layers still load. Project config is literal-only and may only
// tighten authority (ADR-0002); a widening key is dropped with a diagnostic.
//
// A resolved configuration is immutable and carries a cfg_ revision derived
// from its source content. The Manager watches the global and workspace
// sources recursively, debounces edits, resolves single-flight per root, and
// publishes one config.updated event per changed revision.
package config
