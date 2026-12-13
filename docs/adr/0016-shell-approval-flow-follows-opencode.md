# Shell approval flow follows OpenCode

**Status:** accepted (2026-12-14). Owner decision: the bash command approval path matches OpenCode V2 exactly; Artemis keeps no scanner or permission check that OpenCode does not have.

Earlier decisions kept Artemis's shell path deliberately stricter than OpenCode: read-path inference, wrapper unwrapping and nested `-c` parsing, whole-command asks for unanalyzable programs, exact patterns for compound commands, literal rule actions, and per-resource `always` saves. Together they made routine commands ask, made "always" behave differently, and still let the same commands through under different rules. This ADR removes those differences.

The scanner now extracts resources the way OpenCode's scanner does. Every simple command other than `cd`/`chdir`/`pushd`/`popd` is one shell resource, taken from its original source span including redirections; declarations, function bodies, loops, and command/process substitutions are walked. There is no wrapper unwrapping, no nested `-c` parsing, no read-path inference, and no fail-closed wildcard for dynamic paths. `cd` targets resolve against the workdir the command starts in (not an earlier `cd`), expand only `~`/`~/`, and an unexpandable target is skipped. A command that cannot be parsed fails the tool call; it never produces an approval.

Each command carries OpenCode's ARITY prefix (`git push *`, `rm *`, `FOO=bar *`, `git -C *`) and every command has one, including compound programs. The call authorizes in OpenCode's order: the workdir and `cd` targets as one `external_directory` request, then all command resources as one `shell` request. An external directory's `always` pattern is the enclosing project root (`Project.root` semantics: nearest `.git`/`.hg`), not the directory boundary.

The permission engine matches OpenCode's: rule actions are wildcard patterns and backslashes normalize to `/`. `always` saves the request's whole save list, including resources a rule already allowed; a resource with no pattern contributes nothing and the reply still succeeds. After an `always` reply, the session's other open requests are re-evaluated and resolved if they now allow. A `reject` reply rejects the session's other open requests with the same feedback.

## Consequences

Shell commands have no read checks, so `cat .env`, `rg secret .env`, and `git show HEAD:.env` run like any other command under the default policy. Wrappers are opaque (`sudo ls` is one resource), `$CMD --help` and `eval "$X"` are ordinary commands, and `bash -c '…'` is one resource whose script is not inspected. Parse failures and scanner limits fail the call without an approval. The external and shell checks can produce two sequential requests for one call, as OpenCode does. External-directory saving broadens to the enclosing project root.

This supersedes the relevant parts of ADR-0014 and ADR-0015 and issue #10's scanner divergences. Remaining differences are implementation boundaries, not choices in this flow: mvdan/sh parses strictly instead of tree-sitter's partial recovery (a malformed program fails rather than partially runs), Artemis has no plugin `permission.evaluate` hook or session-level permission rules, and the protocol keeps Artemis's `409 already_replied` race contract and per-resource pattern display.
