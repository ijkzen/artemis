# Shell scanner checks external directories like OpenCode

**Status:** accepted (2026-12-14). Owner decision: external-directory inference covers the shell workdir and `cd` targets only; redirect targets and general path arguments are no longer inferred.

Issue #10 deliberately made Artemis's scanner stricter than OpenCode V2's: besides the workdir and `cd` targets, it treated every static redirection target and every absolute, `~`, or `./` argument as an external-directory candidate. With the OpenCode-parity shell default (ADR-0014), that extra inference was the remaining source of routine asks: `sed -n 1,200p file 2>/dev/null` asked for `/dev/*` because of the discard redirect, and `> /tmp/out` or `tar -czf /tmp/a` asked before the command even ran.

OpenCode V2's shell scanner pushes directories only for `cd`/`chdir`/`pushd`/`popd`; the tool adds its resolved workdir. Redirect targets are part of the command resource, not directory candidates. Artemis now matches that: the scanner records static `cd` targets and nothing else as directory candidates. [ADR-0016](0016-shell-approval-flow-follows-opencode.md) later removed the remaining Artemis-only inference (read paths, dynamic-path wildcard), so this ADR records only the redirect/argument removal.

## Consequences

`2>/dev/null`, `> /tmp/out`, `cp file /tmp/x`, and `tar -czf /tmp/a` no longer ask on the directory alone; `cd /tmp` and a shell `workdir` outside the workspace still do. Since the base policy also allows shell (ADR-0014), shell commands that write outside the workspace through a redirect or an argument now run without a decision — the same exposure OpenCode V2 accepts. The rule set can still ask for shell globally or per program. External containment remains best effort and is not a jail (S4); WS-8 and its scanner test (ST-08) record the contract. Issue #10's "redirection targets and existing absolute path arguments" inference is superseded.
