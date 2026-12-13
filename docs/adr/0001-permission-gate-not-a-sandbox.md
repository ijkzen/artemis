# Permission gate, not a sandbox

**Status:** accepted (2026-12-04)

Artemis gates tool calls — read, edit, shell, external directories, MCP — with user-visible permission decisions, but an approved command runs with the user's full OS authority. v1 deliberately does not provide OS-level containment (Seatbelt, bubblewrap, Landlock/seccomp, per-tool network egress): the charter fixes host tool execution, and a credible sandbox across macOS, Linux, and Windows is its own product-sized effort. The security claim is therefore "no side effect without an explicit decision, or a shipped default or rule the user created", not "safe to run against hostile code". [ADR-0014](0014-shell-default-follows-opencode.md) records the shipped default: shell runs without an ask like OpenCode V2. Prompt injection is contained by the gate, not by detecting it. Anyone who needs isolation must use a separate OS user, VM, or container; container and remote execution remain a reserved seam.

Consequences: approval UI must show the exact command and canonical path; untrusted repository content may never widen permissions (see [ADR-0002](0002-project-config-tightens-only.md)); secrets stay out of model context and child environments because an approved command can read anything the user can.
