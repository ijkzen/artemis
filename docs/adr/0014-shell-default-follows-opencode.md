# Shell default follows OpenCode

**Status:** accepted (2026-12-14). Owner decision: the base permission policy allows shell commands like OpenCode V2; external directories and credential-bearing files still ask. The scanner and request flow are aligned by [ADR-0016](0016-shell-approval-flow-follows-opencode.md).

The permission engine already follows OpenCode V2: ordered `{action, resource, effect}` rules, wildcard matching, last-match-wins across global/project/agent layers, workspace-scoped saved rules, and scanner-derived `always` patterns. Issue #10 kept one deliberate divergence — Artemis's base policy asked for `shell` and re-allowed a small read-only command list, while OpenCode V2's default agent is `* * allow`, `external_directory * ask`, and `*.env` reads ask. In practice almost every command an agent runs (`go test`, `make`, `cat`, `sed`, `head`, `git add`) fell outside that list, so nearly every call needed an approval and the gate stopped distinguishing risky actions.

The base layer is now OpenCode V2's: `* * allow`, `external_directory * ask`, and the `.env*` read/edit asks. The credential-file asks (`.ssh`, `.aws`, keys, service-account files, and the rest of the built-in sensitive set) stay; they are stricter than OpenCode and are not the source of the shell noise.

**Amended 2026-12-25 (owner decision: strict OpenCode V2 built-in alignment):** the `explore` profile no longer uses the read-only shell command list — matching V2's `explore`, it is limited to search/read tools (`read`, `glob`, `grep` in Artemis's inventory) after a blanket `* * deny` and gets no `shell` tool at all. The `plan` profile no longer keeps `shell * ask` — matching V2's `plan`, `shell` follows the base allow rule and only `edit` is constrained to `<Home>/.artemis/plan/*` (denied elsewhere). The read-only shell rules helper (`permission.ReadOnlyShellRules`) is retained as a permission utility but is no longer attached to a built-in profile.

## Consequences

Shell commands inside the workspace run without an ask. The gate still covers external directories, credential-bearing files, MCP tools, subagents, and required asks: every ask that exists is still answered by the user — there is no auto-answer path. A shell command that cannot be parsed fails the call instead of asking ([ADR-0016](0016-shell-approval-flow-follows-opencode.md)). The threat model's "no auto-approve" guarantee now means "no automatic answer", not "every shell command asks"; S3 already allowed a shipped default to allow an action, and this ADR records that the shipped default does. It supersedes issue #10 §2's shell-ask default and the matching entry in the threat model's divergence list.

A user who wants the previous behavior needs a global `shell * ask` rule. Wiring configured permission layers into the runtime gate is still the pending config ticket, so until it lands the `plan` profile is the available approval-gated profile.
