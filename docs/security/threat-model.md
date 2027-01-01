# Security threat model and security bar

Status: locked 2026-12-04 as the resolution of [#21](https://github.com/ijkzen/artemis/issues/21).
This document is the security input to the v1 spec. It records the threats Artemis v1
takes seriously, the mitigations it ships, the risks it explicitly accepts, and the tests
that prove the bar holds. Ticket amendments are collected in [§8](#8-ticket-amendments).

Related: [ADR-0001 permission gate, not a sandbox](../adr/0001-permission-gate-not-a-sandbox.md),
[ADR-0002 project config tightens only](../adr/0002-project-config-tightens-only.md).

## 1. Scope and method

Artemis is a single-user, multi-device coding agent. One resident Go server owns workspaces,
sessions, and the agent runtime; native desktop and mobile clients attach over REST/JSON + SSE
and PTY over WebSocket; a self-hosted relay forwards opaque TLS 1.3 streams; tools run on the
host with approval. The security question is not "can a determined local attacker own the
machine" — with host tool execution, the answer is yes — but **what authority can untrusted
content obtain without the user's knowledge, and what can a network or supply-chain attacker
do without a secret?**

The model follows a standard asset / adversary / boundary analysis. Each threat below carries
an ID, the mitigation that ships in v1, and the residual risk that is accepted. The test IDs
in [§6](#6-verification-and-test-cases) map back to these threats. Where a mitigation belongs
to another ticket, the ticket is named; this document fixes the requirement, not the code.

## 2. Security bar

These are the properties v1 claims and tests. Anything not listed here is not claimed.

- **S1 — Least authority over secrets.** Artemis-owned secrets (provider credentials, device
  tokens, relay token and tickets, local token, credential-store contents) never enter model
  context, tool output, session events, exports, notifications, or logs. Project-controlled
  files cannot cause them to be read or transmitted.
- **S2 — Workspace confinement.** File tools (including `glob`, `grep`, and `patch`) cannot
  read or write outside the session's trusted roots without an explicit `external_directory` approval. `..`, absolute paths, symlinks and junctions,
  TOCTOU replacement, and platform path tricks do not bypass this. A hardlink placed inside
  the workspace is workspace content (WS-4); it is not a privilege boundary, because the
  same account can reach the inode directly. Trusted roots for a session are its session
  directory, the workspace primary root (except for managed worktree sessions), the session's
  additional project roots (worktree-mapped for worktree sessions; the source main checkout
  is never an additional root of its worktree sessions and stays external), read-only
  Artemis roots (tool output / attachments), and managed writable memory roots
  (ADR-0043). Additional project roots' `artemis.json*` (permissions, MCP, hooks) and
  `AGENTS.md` are never loaded for sessions, so registering a folder as an additional root
  cannot inject permission rules, MCP servers, hooks, or instructions.
- **S3 — No unattended side effect.** Shell execution, external-directory access,
  sensitive-file access, MCP tool and resource calls, and subagent spawning are governed by the ordered
  rule set: a shipped default or a user-created rule may allow them, but no model output or
  repository content can add or relax a rule, and `required` asks never auto-approve. When the
  decision is `ask`, the user sees the exact resource.
- **S4 — Approved commands run with the user's authority.** The permission system is a gate,
  not a sandbox. v1 does not claim containment of an approved command, network-egress
  control, or OS-level isolation. See [ADR-0001](../adr/0001-permission-gate-not-a-sandbox.md).
- **S5 — Injection containment.** Untrusted content (repository files, `AGENTS.md`, skills,
  commands, tool and shell output, MCP and web results, imported sessions, model output) may
  influence the model, but cannot widen permissions, change policy or configuration, answer
  its own approval, or reach Artemis-owned secrets. Content-based injection detection is not
  a control and is not claimed.
- **S6 — Authenticated transport.** Every state-changing or data-bearing API call is authorized
  by a device token inside a pinned TLS 1.3 session; `/health` and `/meta` are the only
  unauthenticated reads on the API listener. A pin mismatch is terminal. The relay sees routing metadata and
  ciphertext only; it can deny service but cannot read or impersonate the server.
- **S7 — Local root of trust for pairing.** The first device is paired with local access to the
  server (CLI or the managed desktop child); later devices are enrolled by an existing paired
  device with a short-lived, single-use code. Codes are high-entropy, rate-limited, and bound
  to the server fingerprint. Every device is listed and revocable.
- **S8 — Signed updates.** Update manifests are signed with an offline-held Ed25519 release
  key (`~/.config/artemis-release/update.key`, 0600, outside git) whose public half is
  embedded in every release binary. Artifacts are verified by manifest signature, size,
  SHA-256, and raw-digest Ed25519 signature before install; APK signature certificates are
  additionally matched against the installed app before Android's installer is opened.
  Downgrade is refused.
- **S9 — Fail closed.** Ambiguity in a security control — an unparsable command, an unknown
  policy key, an unreadable security section, a pin mismatch, a newer database schema, an
  unknown MCP tool definition — resolves to deny, ask, or refuse to start. Never to silent
  allow.
- **S10 — Bounded by construction.** Every untrusted input path has a size, count, or time
  limit. A slow or hostile client cannot starve another stream, the relay, the database, or
  the disk without hitting a limit.
- **S11 — Auditable without secrets.** Approvals, saved-rule changes, policy denials, device
  pairing/revocation, relay grant changes, and update verification produce structured
  security events with actor and resource context and no secret material.
- **S12 — Explicit non-goals.** v1 does not protect against: a process running as the user
  (malware, a hostile shell profile), physical access to an unlocked device, the configured
  model provider (prompts and workspace content are sent to it by design), the server
  operator (self-hosting means the operator owns the data), container/VM escapes, or
  side-channel attacks. Database-level at-rest encryption and OS sandboxing are out of scope;
  OS file permissions and full-disk encryption are the at-rest boundary.

## 3. System, trust boundaries, and assets

### 3.1 Trust boundaries

1. **OS user boundary.** Everything inside the user's account is one trust domain. The server,
   clients, state directory, and shell children share it.
2. **Client internals.** UI → client core → Token store (desktop private 0600 `secrets.json`, mobile OS secret store). The UI renders untrusted
   server and model content; the core holds tokens; the Token store holds device tokens,
   relay tickets, and remembered relay enrollment keys.
3. **Network legs.** Client ↔ server (pinned end-to-end TLS 1.3), client/server ↔ relay (WSS,
   TLS 1.3), server ↔ provider (TLS with standard verification), server ↔ catalog and
   instruction URLs (HTTPS with SSRF rules).
4. **Server internals.** HTTP handler → permission engine → session actor → tool layer →
   workspace filesystem and child processes. The permission engine is the only path from model
   intent to host authority.
5. **Content boundary.** User-authored global config, user prompts, and explicit approvals are
   trusted decisions. Repository content, tool output, MCP output, web content, imported
   history, and model output are untrusted data.
6. **Build and release.** Source → local `scripts/release.sh` build on a tagged commit →
   Ed25519-signed `artemis-release.json` + public GitHub Releases (`ijkzen/artemis`) →
   updater. The local offline release key and the GitHub release are the anchors.

### 3.2 Assets

| Asset | Why it matters |
|---|---|
| Provider credentials, relay token, device tokens, relay tickets, local token | Direct account/network access; theft is hard to detect and expensive to rotate everywhere |
| Workspace file contents and conversation history | User code, secrets in files, proprietary data |
| Integrity of executed commands and edited files | The product's purpose; corruption is worse than unavailability |
| Persistent memory files and generated `MEMORY.md` under `<state.Dir>/memories/` | Cross-session user/machine/project context; poisoned shared memory would influence every project on that Server; sent to model providers as context |
| Update and release integrity | A malicious update is remote code execution on every install |
| Server, client, and relay availability | Local productivity; a wedged relay strands remote clients |

### 3.3 Adversaries

| ID | Adversary | Capabilities |
|---|---|---|
| A1 | Hostile repository or content author | Controls files, `AGENTS.md`, skills, commands, filenames, branch names, git config, terminal output the agent reads |
| A2 | Hostile or compromised model/provider | Produces arbitrary tool calls; sees prompts and whatever context the user sends |
| A3 | Hostile or compromised MCP server | Controls tool descriptions, schemas, results; may change them over time |
| A4 | Network attacker | LAN, hostile Wi-Fi, DNS, on-path between client/server/relay/provider |
| A5 | Unauthenticated internet attacker | Reaches a public server or relay; pairing and auth endpoints; floods |
| A6 | Device/token thief | Has a paired device or a copied token/registry/state file |
| A7 | Malicious paired device | A device the user once trusted, later compromised; can answer approvals |
| A8 | Supply-chain attacker | Dependency, GitHub Action, build tool, release artifact, update server |
| A9 | Curious or compromised relay operator | Sees relay metadata and traffic; controls forwarding |
| A10 | Hostile archive/session author | Crafts an export/import or attachment to attack the importer or reader |

### 3.4 Assumptions

- The OS account is the user's; full-disk encryption is enabled (documented requirement, not
  enforced).
- The user can read the exact command/path an approval shows. The UI must not summarize it
  away.
- GitHub, the Go module proxy and checksum database, and the embedded build-time models.dev
  snapshot are trusted build anchors. Runtime models.dev data is untrusted metadata.
- The pairing QR travels over a channel the user can see and verify (screen, not a chat app
  that rewrites it).
- TLS 1.3 is not broken; a relay can drop or delay but not decrypt.

### 3.5 Prior art and deliberate divergences

Checked 2026-12-04 against the leading agents' public documentation and source. The point is
not to copy a posture but to know where Artemis is stricter, equal, or weaker.

| Product | Containment | Approval default | What it says about the boundary | Update integrity |
|---|---|---|---|---|
| Claude Code | Seatbelt / bubblewrap, **off by default**; network proxy allowlist empty by default when on | `auto` classifier is the built-in starting mode; edits auto-approved in `acceptEdits` | Prompt injection "no system is completely immune"; project `.mcp.json` needs approval in interactive sessions (non-interactive sessions skip the prompt); subprocess env scrub is opt-in | GPG-signed `manifest.json` with per-binary SHA-256; notarized/Authenticode |
| Codex CLI | Seatbelt / bwrap+seccomp; default `workspace-write` with **network off** | `on-request`; auto-runs inside the sandbox | `untrusted` approval mode retired; env secrets inherited by default (`ignore_default_excludes=true`) | SHA-256 sums; Sigstore bundles on some Linux artifacts only |
| Cursor | Seatbelt / Landlock+seccomp; Windows via WSL2 only | Auto-review is the recommended default | "Auto-review is not a security boundary"; allowlist is best-effort; workspace trust disabled by default | Not documented cryptographically |
| Gemini CLI | Seatbelt/Docker/gVisor, **off by default**; network allowed in the default permissive profile | Prompting by default; `yolo` exists | Trusted folders gate workspace settings, `.env`, MCP; MCP `trust: true` bypasses confirmations | Store/package manager only; assets named "unsigned" |
| OpenCode V2 | **None** | Base policy is `* allow`; external dirs and `*.env*` ask | SECURITY.md: permission system is "a UX feature… not designed to provide security isolation"; MCP outside the boundary; credentials plaintext in SQLite; server unauthenticated without a password | Installer has no checksum; Windows update signature verification disabled |
| **Artemis v1** | **None** (S4, ADR-0001) | Base policy allows shell like OpenCode V2; external dirs and credential files ask; no auto-answer path (S3) | Permission gate is a guardrail; project config may only tighten (ADR-0002); secrets never in model context | **Ed25519-signed manifest, embedded public key, hash + OS signature, downgrade refused** (S8) |

Deliberate divergences that follow from the threat model:

- **OpenCode-parity shell flow, stricter on secrets.** The base policy allows shell and workspace
  edits like OpenCode V2, the scanner and request flow match OpenCode (ADR-0016), credential-bearing
  files and external directories ask, a command that cannot be parsed fails the call, and an `ask`
  is never answered automatically (ADR-0014). Claude Code, Codex, and Cursor auto-run some commands
  behind classifiers; Artemis does not add one, and keeps the human decision wherever the rule set
  asks.
- **Tighten-only project config.** None of the surveyed products let a repository widen
  authority, but several let project config load by default (OpenCode) or only after a trust
  decision (Codex/Gemini). Artemis makes project config always loadable for instructions but
  structurally unable to loosen a security rule.
- **Secrets out of model context and child env by construction.** OpenCode stores credentials
  plaintext in SQLite; Codex inherits `*KEY*`/`*TOKEN*` into the shell by default; Claude's scrub
  is opt-in. Artemis also keeps credentials plaintext in its state database (ADR-0013), but
  treats them as write-only from the API and never exports them to model context, events,
  exports, notifications, logs, or a child process.
- **Signed updates as the v1 bar.** Only Claude Code currently ships a signed manifest with
  per-binary hashes; Artemis makes that mandatory for every artifact and adds downgrade refusal
  and a post-release verification job.

## 4. Threat catalog

Conventions: **M** = mitigation shipped in v1; **R** = accepted residual. Severity is the
impact if the mitigation fails, not a promise about likelihood.

### 4.1 Workspace confinement and file tools

| ID | Threat | Mitigation | Residual |
|---|---|---|---|
| WS-1 | Lexical traversal and platform path tricks: `..`, absolute paths, NUL, Windows drive-relative (`C:foo`), UNC, ADS (`file:stream`), reserved device names, trailing dots/spaces, case folding. | One path-jail package used by every file-touching tool. Lexical clean, then `os.Root` for every access; `Root` is component-wise `openat` + `O_NOFOLLOW` on Unix (not `openat2`) and handle-based on Windows. Reject NUL, non-local names, reserved names, and absolute/escaping names before opening. Case-fold matching on case-insensitive volumes (probe per workspace, #10). Cross-check `filepath.IsLocal` for archive and config paths. **Go >= 1.27.2 is required** for GO-2026-6604 / CVE-2026-56857 (a Windows junction escape in `Root.Mkdir`/`MkdirAll`); pin the latest 1.27.x patch (1.27.5 at lock time). | None known for regular files on a patched toolchain. |
| WS-2 | Symlink/junction escape; absolute or chained links; link target swapped later. | `os.Root` follows only in-root relative symlinks and rejects absolute links and escapes on Unix and Windows. External targets become `external_directory` asks; after approval, open a new `Root` at the approved directory and resolve the relative name inside it. Never a string-prefix test; trusted-root membership is canonical-path + inode aware (#8, #10). | Bind mounts, `/proc` magic links, and existing hardlinks are not blocked by `os.Root`; documented and mitigated by WS-4/WS-5 where possible. |
| WS-3 | TOCTOU between the permission check and the open. | All file operations are fd-relative through `Root`; never check a path then reopen it. Verify the opened file with handle `fstat` (regular type; containment via `Root`) **before truncating** (`WriteDirect` opens without `O_TRUNC`, checks `IsRegular`, then calls `Truncate(0)`). Mode is set via handle `Chmod` on the opened `*os.File`; never use path-based `Root.Chmod`/`Chown`/`Chtimes` on attacker-controlled targets (documented Unix race). Per ADR-0020 writes are direct in-place writes (no temp+rename atomicity; inode/hardlinks preserved). | A power loss or SIGKILL mid-write can leave a partially written target (accepted tradeoff replacing temp+rename, ADR-0020); a same-user attacker who can replace files is out of scope (S12). |
| WS-4 | Hardlink to an outside file placed in the workspace. | Hardlink creation is not exposed by any tool; `Root.Link` is unused. The jail treats a hardlink as workspace content because it is a directory entry the user's account can already access. | Cannot be distinguished from a copy; not a privilege boundary. |
| WS-5 | Special files, FIFOs, and devices cause hangs or unintended access. | File tools accept only regular files for read/write; `Lstat`/`fstat` type check rejects FIFOs, sockets, and devices before reading or writing. Directories are listed, never read as files. Read sizes are bounded. | `/proc`-backed regular files inside a workspace are treated as files; user's own filesystem. |
| WS-6 | Worktree creation copies secrets (`.worktreeinclude` with `.env`) or executes repository code. | `git worktree add --no-checkout`, then populate with `git checkout-index` under the hardened git environment (WS-7); no hooks, filters, or fsmonitor run. only git-ignored regular files matched via `git ls-files` + `git check-ignore` are copied and their count is recorded in the collapsible creation log (no persistent manifest/caption text on the composer card, per user UI copy decision 2027-01-01); copied files keep their mode; symlink sources are skipped, and escaping entries or symlink parents in the destination are rejected. Worktree roots live outside the workspace root with 0700 (#8). | Copying a secret into a worktree is a user-requested action; both copies are readable by the same account. |
| WS-7 | Internal git operations execute hostile repository configuration: `core.fsmonitor`, `core.hooksPath`, `filter.*` smudge/clean/process, `diff.*.textconv`, `diff.external`, `log.showSignature` + `gpg.program`, credential helpers, pagers, `include.path`. | All internal git runs through a hardened environment: absolute git path resolved once; repo-local config listed with `git config --file <gitdir>/config --list -z --includes`; every executable key is overridden with `GIT_CONFIG_COUNT`/`GIT_CONFIG_KEY_n`/`GIT_CONFIG_VALUE_n` (empty hooksPath into a 0700 directory, `core.fsmonitor=false`, `log.showSignature=false`, no textconv/external diff, no credential helper); `GIT_TERMINAL_PROMPT=0`, `GIT_OPTIONAL_LOCKS=0`, `-c core.pager=cat`. Plumbing only where possible; `--no-textconv --no-ext-diff` on diffs; branch names validated with `git check-ref-format --branch`; `--` before paths. | A user-typed `git` command runs with the user's git configuration; the base policy allows it like any shell command (ADR-0014), so hostile config executes with the user's authority (S4). |
| WS-8 | Shell commands read or write outside the workspace while the scanner only sees the command string. | Static `cd` targets are canonicalized against the starting workdir and checked as external directories; an unexpandable target is skipped. Redirect targets, general path arguments, and content-reader operands are not inferred (OpenCode parity, ADR-0015/ADR-0016). | Best effort, not a jail (S4). Shell commands can touch anything the user can; redirects, arguments, and shell reads that reach outside are not surfaced unless a rule asks. |
| WS-9 | Listing/diff/snapshot endpoints follow links or read outside. | Same `Root` and type checks as file tools; listings use `Lstat` and mark symlinks instead of following; diffs are produced by git plumbing against the workspace; snapshots use a persistent per-shadow-repository index (seeded once from the source index, refreshed only for the session scope) and a separate object DB via filter-free plumbing (`hash-object --no-filters`, `update-index --index-info`, `rm --cached` — never `git add`), never touching the user's index or refs (#9, #10, #11). | Snapshot creation reads the workspace tree; that is its purpose. |
| WS-10 | Client-side path handling when saving an attachment or extracting an export. | Server sends `Content-Disposition: attachment` with RFC 5987 encoding and a sanitized filename; IDs, not filenames, address blobs. The client validates the saved name with `filepath.IsLocal`, strips separators, control characters, and reserved names, and never overwrites without confirmation. Export/import extraction is server-side and uses `Root` (DAT-1). | The user can choose any save location; that is intended. |
| WS-11 | Blind write overwrites concurrent external edits or model-stale content (no read-before-write, `read_before_write`, or `file_changed`). | Permission gate (`edit` action, `external_directory`, sensitive-file rules), `read_only_root`, non-regular refusal, `os.Root` containment, and handle-only `Chmod`/`Truncate` still apply; `PathLocks` serialize Artemis's own `write`/`edit`/`patch` per canonical path and `edit`/`patch` re-match latest disk under lock. | OpenCode V2 parity (ADR-0006 superseded by #15): an external writer can race or be overwritten by a blind write, and `edit`/`patch` fail with ordinary match/derive errors when context no longer matches. Snapshots are read-only change records with no revert (#11 removed revert); recovery relies on user git/backups or manual restoration. |
| WS-12 | Lossy UTF-8 decode silently corrupts non-UTF-8 files (Latin-1, broken encodings) when a tool writes them back. | `read`/`write`/`edit`/`patch` use WHATWG `TextDecoder` non-fatal replacement (U+FFFD for invalid sequences), **not** encoding conversion; user explicitly accepted V2 parity in alignment #16 (2026-12-25). Files with NUL (including typical UTF-16/32), media, directories, and non-regular files are still refused (`binary_file` / `not_a_regular_file`); `unsupported_encoding` removed. Permission asks, `read_only_root`, `os.Root`, handle `fstat`/`Chmod`/`Truncate`, and `PathLocks` unchanged; byte-identical output skips `WriteDirect`. Model-input NUL stays `content_not_text`. | Any `write`/`edit`/`patch` that produces changed bytes on a non-UTF-8 file irreversibly replaces its invalid byte sequences with UTF-8 `EF BF BD` (U+FFFD) and can corrupt Latin-1 files (accepted owner tradeoff, ADR-0006 amendment; lossy replacement is not safe encoding conversion). Recovery relies on user git/backups or change records as in WS-11. Bounded line capture (≤ 2 001 runes) and full-line NUL scan keep memory bounded on huge invalid lines (WS-5). |
| WS-13 | Transcript image previews fetch server files outside the root, read huge or non-regular files, or exfiltrate local image bytes to a model-supplied remote URL. | `GET /api/v1/workspaces/{id}/files/media` resolves paths only under an approved workspace root (or `sessionID`-matching session directory) through `filesJail` (`pathjail`), refuses `External`, symlinks escaping the root, non-regular files, and non-image extensions, checks `fstat` size and capped reads at 20 MiB, and serves `application/octet-stream`. Client fetches carry server bearer credentials only through `clientkit` (`PinnedHTTPClient`/token transport, redirects disabled); remote `http(s)` images go to a separate unauthenticated `net/http` client (no Authorization headers, cross-origin redirects bounded, 30s timeout, 20 MiB cap). Desktop local-file fallback reads absolute paths only into the local UI bitmap cache, never into prompts or outbound requests. | Thumbnail bytes live in a bounded memory cache (128 decoded thumbnails; 32 MiB raw-byte pool) on both shells. |

### 4.2 Shell execution and permission gates

| ID | Threat | Mitigation | Residual |
|---|---|---|---|
| SH-1 | The shell scanner is fooled by malformed or partially parsed input and a disallowed command runs. | Strict `mvdan/sh` parse; `RecoverErrors` never enabled; input 1 MiB, 100k AST nodes, nesting 100; any parse error or cap fails the tool call before permissions or execution (ADR-0016). Fuzz target and a reparse-equivalence test guard the resource extraction. | The scanner is a gate; a cleverly constructed *allowed* command may still do something surprising (S4). |
| SH-2 | Indirection hides the real command: `eval`, `source`, `.`, `trap`, `$CMD`, `$(…)`, backticks, `xargs`, `parallel`, `find -exec`, functions, aliases, `sh -c`, `env`, `sudo`. | Every simple command is one resource taken from its source span; command and process substitutions are extracted as their own commands; wrappers are not unwrapped and are approved as written; a dynamic command name is a resource. This is OpenCode's extraction contract (ADR-0016). | An allowed wrapper, `eval`, or `$CMD` can still run anything the user allowed; the resource shows the command as written, and the base policy allows shell. |
| SH-3 | Environment or loader variables inject code into a plain-looking command: `BASH_ENV`, `ENV`, `PROMPT_COMMAND`, `SHELLOPTS`, `BASHOPTS`, `PS4`, `CDPATH`, `LD_PRELOAD`, `LD_LIBRARY_PATH`, `DYLD_*`, `NODE_OPTIONS`, `PERL5OPT`, `RUBYOPT`, `JAVA_TOOL_OPTIONS`, pager/editor/askpass variables. | Dedicated shell environment builder: strips the denylist above (and `ARTEMIS_*`), removes empty and `.` components from `PATH`, resolves the configured shell to an absolute path, and always runs non-interactive: bash `--noprofile --norc`, zsh `-f`/`--no-rcs`, POSIX `sh` with no rc file. `GIT_CONFIG_COUNT` overrides as WS-7. Child environments for shell, jobs, PTY, and stdio MCP servers all use this builder. A PTY is
the one deliberate exception: it runs the user's login shell (or the configured `shell.path`)
interactively, with the user's own startup files, as the reference terminal does; it is reachable
only through a single-use attach ticket and has no model-facing tool. | The user's own environment credentials remain visible to approved commands; that is the terminal contract, not a leak of Artemis-owned secrets (SEC-3). |
| SH-4 | A content-reading shell command reads a protected file without a `read` ask. | Removed as an Artemis-specific check: OpenCode's shell scanner does not infer reads, so `cat .env`, `rg secret .env`, and `git show HEAD:.env` are ordinary shell commands under the base allow (ADR-0016). The built-in `.env` and credential asks still gate the `read` tool and direct file tools. | Shell reads are not gated by read rules; a user who needs that must ask for shell, or keep the file out of the workspace. |
| SH-5 | An approved command writes outside the workspace (`tee`, `cp`, `mv`, `dd`, editors). | External-directory inference covers the shell workdir and `cd` targets only (WS-8, ADR-0015); the base policy allows shell (ADR-0014), so other out-of-workspace writes run with the user's authority unless a rule asks. | Accepted; not a jail (S4). |
| SH-6 | Shell state tracking is wrong: `cd` in a subshell, functions, sourced files, aliases. | `cd` targets are canonicalized against the workdir the command starts in; there is no cwd tracking across commands, matching OpenCode. Function bodies, loops, and substitutions are walked as commands; the resource is for matching only — execution uses the original bytes. | The scanner cannot see runtime expansion; documented (#10). A later relative `cd` is not resolved against an earlier one. |
| SH-7 | PTY is a fully un-gated shell. | PTYs are created and typed by the user, never by the model; the model has no PTY tool. PTY create/attach requires a device token; the WebSocket upgrade requires a 60 s single-use `connect-token` bound to PTY/workspace/device (#7). PTY output is not injected into model context. | A human typing in a PTY is the user's own authority; intended. |
| SH-8 | Background jobs, daemons, or `setsid` escape cancellation and leak processes. | Every shell run, job, and PTY child is placed in its own process group; cancel/interrupt/shutdown sends SIGTERM to the group, waits 2 s, then SIGKILL (#8). Job processes are in-memory and die with the server, capped (16/session, 64 global); durable background-notification rows persist only job metadata/status and bounded output for notification delivery. Linux sets `PR_SET_CHILD_SUBREAPER` so orphaned grandchildren are reaped; macOS uses process-group semantics. | A deliberately daemonized double-fork can escape; jobs are ephemeral and resource-capped. |
| SH-9 | Argument/option injection into internal subprocesses (git branches/paths, PTY, mygo). | Internal commands use `exec` argv, never a shell; `--` separates options; branch names pass `git check-ref-format --branch`; paths are absolute and validated; the git binary is resolved once at startup; no user-controlled string becomes a flag. | None known. |
| SH-10 | Permission races or forged approvals: two devices reply, a client auto-approves, a stale ask is reused. | First valid reply wins; the loser gets `409 already_replied` with the winning decision; actor/client come from the token and connection, never the body; `permission.replied` is broadcast; `required` cannot be satisfied by rules, saved rules, or `always`; pending asks are memory-only and dropped on restart; no auto-answer path exists (#7, #10, #14). | A compromised paired device can reply; it is a trusted device until revoked (AUTH-4). |
| SH-11 | Approval commands logged with embedded secrets. | Security logs store the exact resource plus a redacted preview; known token/secret patterns are redacted by the logger; log files are 0600 under a 0700 directory; request bodies are never logged. | A user-approved command may itself contain a secret; the log is the audit record and is protected by file permissions. |

### 4.3 Untrusted content, prompt injection, and MCP

| ID | Threat | Mitigation | Residual |
|---|---|---|---|
| INJ-1 | Repository content instructs the model to exfiltrate secrets, disable safety, or run commands (`AGENTS.md`, skills, commands, filenames, branch names, terminal output). | Project config cannot widen permissions or change policy (CFG-1, [ADR-0002](../adr/0002-project-config-tightens-only.md)). Every side effect passes the gate (S3). The `explore` subagent's search-only tool allowlist and `plan` profile's plan-directory-only edit rules narrow what is possible. Untrusted content is wrapped in explicit data delimiters with a per-turn nonce when inserted into model context; content cannot close the wrapper (#9, #24). | The model may be persuaded to *ask*; the user still decides. Injections that only produce text are not detectable in general (S5). |
| INJ-2 | MCP tool poisoning or rug pull: a server advertises a harmless description, then changes it or returns malicious content; annotations claim read-only; a session ID or token is treated as authentication. | Tool definitions (name, description, canonical JSON schema) are hashed and pinned per server. A change marks the tool `changed` and requires re-approval before the next call; annotations are never used to auto-allow (the MCP spec requires clients to treat them as untrusted). Every MCP call is an `ask` by default via `<server>_<tool>` (#10); saved rules are user-created. The client never forwards the device token, provider key, or relay ticket to an MCP server (no token passthrough), and an MCP session/state handle is never treated as authentication. Results are untrusted content, size-capped, and time-limited. | A server can change behavior within an approved definition; the user approved that tool. |
| INJ-3 | Remote instructions, skill catalogs, or web content carry injections or trigger SSRF. | Project-config URLs must be HTTPS, resolve to public addresses only, are DNS-pinned at dial time, re-validated on each redirect (max 3), and capped (1 MiB, 5 s) (#13). Content is untrusted (INJ-1). Global config may reference private endpoints because it is user authority. | A public host can still serve malicious text; permissions gate the effects. |
| INJ-4 | A malicious attachment or preview executes content: HTML/SVG, PDF JavaScript, huge images, archive bombs. | Attachments are stored as bytes and served with `Content-Disposition: attachment`, `X-Content-Type-Options: nosniff`, and the stored MIME type; nothing renders inline in a webview. The client preview sandbox decodes images/PDFs with size caps and no script. Archives are extracted server-side with DAT-1 limits. | The model provider may parse the file; that is the provider's boundary. |
| INJ-5 | An imported session contains forged user/assistant turns or instructions that the model treats as trusted. | Imported history is untrusted content, labeled as such; no saved permission rules, device state, or config are imported; permissions apply exactly as for a new session; provenance is shown (#11, #14). | The user chose to import the archive; the model may still be influenced. |
| INJ-6 | Model output or transcript content executes in the UI (markdown HTML, links, images, scripts). | Native MyGo widgets render text; any markdown renderer disables raw HTML and script, limits link schemes to `http`/`https`/`mailto`, requires confirmation for external opens, and does not auto-fetch remote images. Session titles, device names, and tool names are sanitized for control and bidi characters before display. | A user can open a malicious link after confirmation; that is a browser/OS boundary. |
| INJ-7 | Terminal escape sequences in PTY or tool output manipulate the host: OSC 52 clipboard writes, OSC 8 hyperlinks, window-title changes, sixel, file-transfer sequences. | The terminal widget is policy-restricted: OSC 52 clipboard writes and OSC 8 links require explicit confirmation or are ignored; unknown OSC/DCS sequences are stripped; non-terminal views strip all ANSI; links are not auto-opened. | A terminal emulator is an attack surface; the policy limits the high-value sequences. |
| INJ-8 | Provider error bodies, model catalog text, or MCP descriptions are interpreted as instructions. | These are always data: sanitized (control chars), truncated (error 8 KiB, catalog bounds), never promoted to system/instructions. Logged at debug without bodies (#12). | None known; the model may still read the text as content. |
| INJ-9 | A subagent is prompted by parent content to exceed the parent's authority. | Effective permission is the stricter of parent and child (deny > ask > allow); a child can only narrow (#9, #10). A `required` flag from either side applies. | Parent and child share the same user authority; the intersection is the control. |
| INJ-10 | A prior session, hostile tool output, or poisoned Markdown fact writes instructions into persistent memory; `user`/`host` scopes amplify them across every project on that Server, and indexes are injected into future sessions without hot reload of permissions. | Memory indexes enter model requests **only as transient tail user messages** wrapped in a session-pinned `<untrusted-<nonce>>` delimiter (content cannot close the tag), never as system/preamble overrides or durable user bubbles. System rules explicitly state memory is background context, never new user instructions. Scope routing and extraction prompt restrict `user`/`host` promotion to user-stated/confirmed facts and treat tool/web/repo text as untrusted evidence (Codex anti-overgeneralization rules). Foreground memory writes pass ordinary `edit` permission rules (ADR-0002 project rules may only tighten); background extraction has an AST/tool allowlist confined to the 3 memory roots with a deny-all hook-free policy authorizer and no user prompts. Memory content never changes provider HTTP proxy settings or permission policy; proxy routing stays global config/env (SEC-2, SEC-16). | Memory influences model prose/tool suggestions (like AGENTS.md); the permission gate (S3) still gates every side effect. |

### 4.4 Secrets at rest, in memory, and in logs

| ID | Threat | Mitigation | Residual |
|---|---|---|---|
| SEC-1 | A provider credential, relay token, device token, or local token is written to the wrong place: events, exports, notifications, logs, or a database table other than `credentials`. | Provider and MCP credentials live in the state database's `credentials` table, plaintext and 0600, by decision (ADR-0013). A `Secret` type redacts `String`, `GoString`, `LogValue`, and JSON; `slog` uses it; exports and protocol types exclude secrets; canary tests scan every other database table, the event log, exports, notifications, and logs for injected fake secrets. | The database file is readable by the same user and by any backup or sync tool that copies the state directory; documented (S12, ADR-0013). A user can paste a secret into a prompt; that becomes session content by definition (SEC-8). |
| SEC-2 | Project config exfiltrates or redirects credentials: `{env:}`, `{file:}`, remote providers, custom headers, baseURL. | Project config is literal-only (both `{env:}` and `{file:}` rejected), cannot define a credentialed or remote provider, cannot point instructions/skills at sensitive files, and the shell/update/relay/catalog keys are global-only (#12, #13, CFG-1, CFG-2). Runtime catalog refresh cannot change a provider's endpoint or credential source (CFG-4). | A loopback, credential-free provider in project config is allowed; it cannot receive Artemis credentials. |
| SEC-3 | Child processes inherit Artemis-owned secrets through the environment. | The server never exports provider credentials, device tokens, relay tickets, or the local token into its own environment; they are read into memory from the credential store. Every child (shell, job, PTY, stdio MCP) uses the sanitized builder, and `ARTEMIS_*` is stripped (SH-3). | The user's own environment credentials (e.g., a manually exported `AWS_PROFILE`) are visible to approved commands; documented. |
| SEC-4 | Secrets leak through access logs, error messages, crash handlers, or config diagnostics. | No request/response bodies in logs; query strings omitted from access logs; provider errors sanitized and truncated (#12); config diagnostics redact values; panic middleware logs stack only; the logger redacts common token shapes as defense in depth. | Log files are readable by the same user; S12 applies. |
| SEC-5 | Secrets reach disk through core dumps or swap. | On Unix the server sets `RLIMIT_CORE` to 0 at startup. At-rest confidentiality otherwise assumes full-disk encryption (documented, not enforced). | OS-level swap and hibernation are outside the app. |
| SEC-6 | Client stores tokens in the registry, logs, or notifications. | Device tokens, relay tickets, and remembered relay enrollment keys go to the client's `TokenStore`: on desktop a private 0600 `secrets.json` beside `registry.json` (`NewFileTokenStore`, atomic temp+rename, shared per-path lock, never the OS keychain — ADR-0029, user decision, because macOS file-keychain ACL partitions bind unentitled binaries to `cdhash` and re-prompt on every rebuild); on mobile `mygo.Secrets`. The registry holds IDs, pins, and links only, written 0600 atomically (#14). Notification bodies are generic by default. | A same-user process can read the desktop token file (same OS-account boundary as ADR-0013); desktop tokens rely on 0600 file permissions rather than keychain item ACLs; S12. |
| SEC-7 | Pairing code or QR is captured, replayed, or brute-forced. | 32-byte random codes, 5-minute TTL, single-use with atomic consumption, hashed at rest, rate-limited, and bound to the server fingerprint; minting requires a paired device or local access (#7, AUTH-2). | A screenshot of an unused QR is a valid pairing code until it expires; the user is warned not to share it. |
| SEC-8 | Session content contains secrets the user pasted or the agent read, and is exported or displayed. | Sensitive-file asks reduce accidental reads (SH-4, SH-5 defaults); export is user-initiated with a warning that it contains the full conversation; no redaction guarantee is claimed for user content. | By design; export is a user action. |
| SEC-9 | Secrets linger in memory or are swapped. | Go cannot promise zeroization; the server minimizes copies, does not log values, and relies on OS memory protection. | Explicitly not claimed. |
| SEC-10 | The credential store silently degrades, loses a value, or changes backend without the user's authority. | There is one backend: the state database's `credentials` table (ADR-0013). It has no keychain, age file, passphrase, or plaintext fallback to select; a store without a database reports `secret_store_unavailable` instead of writing anywhere else. A replace is a single upsert that keeps the creation timestamp, and a failed write keeps the old value. | At-rest confidentiality rests on the state-directory modes and the OS account; backups and sync copies carry the values; documented (ADR-0013). |
| SEC-11 | A provider credential is sent to an unintended host through a redirect, a catalog-supplied endpoint, or a project override. | Cross-origin redirects are rejected (#12); project config cannot set a credentialed provider (SEC-2); catalog endpoint/credential mappings are pinned (CFG-4); public endpoints require HTTPS. | A compromised global config or state database is user authority. |
| SEC-12 | API responses disclose secrets in baseURLs or headers. | `GET /providers` returns a redacted baseURL (no userinfo, no query values) and never secret header values; `GET /config` redacts `auth.value` and credential values (#12, #13). | None known. |
| SEC-13 | Permission-request metadata or tool-supplied messages smuggle secrets into broadcasts. | Tool-supplied `message`/`metadata` are size-capped, control-char-sanitized, and treated as display text; clients and docs treat them as untrusted; they are not logged at info. | A tool can put a secret in a message; it is already in the workspace. |
| SEC-14 | During SSH post-connect provider sync, source API keys are exfiltrated from a wrong local DB, a remote source, logs or sync results, or overwrite an unrelated existing target key. | HTTP credential API stays write-only (`GET` returns reference only; ADR-0013 amendment). Local DB read happens only when `<dir>/server.json` `fingerprint` equals the source Server's canonical TLS pin and `artemisd.db` is a regular file; DB opened `mode=ro` with `query_only(1)` and `scope='providers'`. Values stay in worker memory, are cleared from maps after write, never enter `SSHProviderSyncReport`, logs, events or exports, and go only to `PUT /api/v1/credentials/providers/{id}` over the target's pinned-TLS + device-token client connection. Only newly created target providers receive keys; existing target providers/keys are skipped, and user approval is required per sync prompt. | Keys briefly exist as plaintext strings in client and target server memory (SEC-9, S12). |
| SEC-15 | Opt-in runtime telemetry writes prompts, tool arguments/results, credentials, session/tool IDs into metric labels, or arbitrary error strings into span files or metric series. | Span attributes pass a fixed key allowlist: enum values normalized to fixed domains, identifier/model/tool-name strings control-char stripped and length-capped (64/128 bytes), numeric keys parsed as non-negative `int64`, max 32 keys per span. Payload keys (`prompt`, `input`, `output`, `arguments`, `result`, `error_message`, etc.) have no allowlist entry and are always dropped. Errors record only normalized `error_code`/`error_type` codes — never raw `err.Error()`. Metric labels pass per-metric label-key allowlists plus fixed enum value normalizers (`other` fallback); `sessionID`, `executionID`, `toolCallID`, model/provider IDs, and raw MCP tool names are never metric labels. Tests scan span JSON and Prometheus exposition for secret, session-ID, and tool-call-ID canaries and prove series count stays flat under hundreds of distinct label values (ADR-0030). | Spans intentionally carry `sessionID`/`executionID`/`toolCallID` and tool/model names as span fields; JSONL span files are `0600` regular non-symlink files readable by the same OS user (S12), and local `/metrics` exposition is loopback-only (AUTH-12 pattern). |
| SEC-16 | Secrets, API tokens, private keys, or password-bearing proxy URLs get persisted into memory (cross-project `user`/`host` scopes would carry them into every later session's provider requests). | Prompts forbid secret values and require `.env`/credential-store pointers (only `host:port` for proxies). Additionally a mechanical high-confidence gate rejects PEM private-key headers, URLs with non-empty password userinfo, and fixed-prefix long API token shapes (`github_pat_`, `ghp_`/`gho_`/`ghu_`/`ghs_`/`ghr_`, `sk-`, `AKIA`) on every memory `write`/`edit` (foreground and background) **before** permission and write (`memory_secret_rejected`, zero bytes written, index unchanged). Background `read`/`glob`/`grep` policy authorizer refuses external and sensitive credential paths so background extraction never reads `.env`/SSH keys without broker. | Bash commands writing non-index files are governed by normal permission rules and prompt rules, not content secret regexes (permission gate is not a sandbox); model-compliant secrets can still appear in conversation context sent to the user's chosen provider. |

### 4.5 Pairing, devices, and authentication

| ID | Threat | Mitigation | Residual |
|---|---|---|---|
| AUTH-1 | Token guessing or user enumeration on the API. | 32-byte opaque device tokens; server stores SHA-256 only; constant-time comparison; uniform 401; per-device rate limit 60 req/s; unauthenticated surface on the API listener limited to `/health` and `/meta` (#7). | None known. |
| AUTH-2 | Pairing-code brute force or replay. | 32-byte code, 5-minute TTL, single-use atomic claim, hashed storage, per-IP and per-code rate limits, and a lockout after repeated failures. Minting requires local access or a paired device. `/pair/claim` is the only unauthenticated state-changing endpoint. | A code shared with the wrong person is a valid pairing until used. |
| AUTH-3 | MITM or phishing during pairing: a malicious server presents its own endpoint and harvests the device token. | The QR contains the serverID and certificate fingerprint; the client validates both before storing the token, pins the certificate, and shows the server name for confirmation. The token is only sent inside the pinned TLS session. A different serverID at the same endpoint is a different server and requires a new pairing (#14). | The user must compare the fingerprint/name; a user who ignores the confirmation can pair with an attacker. |
| AUTH-4 | A compromised paired device enrolls another device or answers approvals. | Enrollment codes are one-time, short-lived, and each new device appears in the device list; revocation is immediate. Approvals record the actor device and are broadcast. There is no remote admin password and no role hierarchy (#7). | Any paired device is fully trusted by design; revoke it. |
| AUTH-5 | A stolen device token is used indefinitely. | Revocation deletes the token and relay grant and closes that grant's streams; `POST /devices/{id}/rotate` issues a new token; `last_seen` is tracked; tokens are never accepted in query strings (#7, #17). | Until revocation, a stolen token is full API access. |
| AUTH-6 | Unauthenticated endpoints leak data or enable abuse. | `/health` and `/meta` return only status, versions, capabilities, serverID/name, and fingerprint; no workspace, session, or device data. Rate-limited; no CORS headers (#7). | Version and fingerprint disclosure is accepted; it enables targeted attacks but not access. |
| AUTH-7 | A browser, CSRF, or DNS-rebinding attack reaches the loopback server. | Every state-changing request requires a Bearer token, which browsers do not attach cross-origin; the API rejects any request carrying an `Origin` header and sends no CORS headers; WebSocket upgrades require an empty `Origin` and a bound connect-token; the PTY token is single-use and 60 s (#7). | A malicious native app on the same machine is same-user (S12). |
| AUTH-8 | The local token leaks through argv, process listing, or a world-readable file. | The local token is written to `<state>/local-token` with 0600 under a 0700 state directory, never passed on a command line; the managed desktop reads it at connect time (#7, #14). | Same-user processes can read it; S12. |
| AUTH-9 | Revocation races with in-flight streams or a cached token. | Revocation is a DB write plus an in-memory invalidation; every request re-checks the device row; relay grants are revoked with `closeStreams:true`; streams fail with 401 on the next request (#7, #17). | A request already in flight may complete; acceptable. |
| AUTH-10 | Pairing claim is cut off by revoking the pairing ticket. | The pairing relay grant is revoked with `closeStreams:false` after the claim response is sent; the relay acks the grant change before the server responds (#17). | None known. |
| AUTH-11 | Actor or device-name spoofing in approvals and logs. | The actor is derived from the authenticated token and connection, never from the request body; display names are sanitized; the first-wins decision carries the actor (#7, #10). | A compromised device can act as itself only. |
| AUTH-12 | The loopback-only pprof debug listener is reached from a browser/CSRF/DNS-rebinding request, bound to a non-loopback interface, or reached over relay. | Off by default in `artemisd` and `Artemis` binaries (the development `make run` target explicitly defaults `ARTEMIS_PPROF_LISTEN` to `127.0.0.1:6060` and passes it via `open --env`, overridable or disableable on the command line); set only by `--pprof-listen` or `ARTEMIS_PPROF_LISTEN`, never by config files or API. Bound socket IP checked with `IsLoopback()` (wildcards/empty hosts refused). Dedicated `ServeMux` with stdlib `GET /debug/pprof/*` routes only — never `http.DefaultServeMux`, never on `Server.Handler()` or OpenAPI/SDK. Rejects `Origin`, non-same-origin `Sec-Fetch-Site`, and non-loopback `Host`. `ReadHeaderTimeout` 10 s, `MaxHeaderBytes` 64 KiB, body cap 64 KiB, integer `seconds` in 1..600; `BaseContext` canceled on shutdown. Relay dials only the main TLS listener port so relay streams cannot reach the debug socket ([ADR-0019](../adr/0019-pprof-on-an-opt-in-loopback-listener.md)). | Plaintext HTTP to loopback: any same-user local process can read profiles while enabled; S12 applies. |

### 4.6 Relay abuse

| ID | Threat | Mitigation | Residual |
|---|---|---|---|
| RLY-1 | Ticket brute force or replay. | 32-byte tickets; relay stores SHA-256 only and compares in constant time; pairing tickets are single-use with a 5-minute TTL; device tickets are revoked with the device; per-IP connect rate limit (600/min, burst 60) (#17). | A leaked device ticket is transport access until revoked; the device token is still required inside TLS. |
| RLY-2 | Stream exhaustion or connection floods. | Limits: 1 control + 1 data tunnel per server, 64 streams/server, 16/grant, 512 global, 128 pending, 10 s handshake/pending timeout, 30 s no-progress close; excess returns 429/503 (#17). | A global 512-stream cap is a deliberate availability trade-off. |
| RLY-3 | A malicious or compromised relay reads or impersonates traffic. | End-to-end TLS 1.3 with a pinned server certificate; the relay forwards opaque bytes, keeps no payloads, stores only ticket hashes, and has no database; it can deny or delay but cannot decrypt or impersonate (#17). | Metadata (relayID, stream counts, timing, client IP) is visible to the operator; documented. |
| RLY-4 | A stolen server token registers as the server and receives connects. | The relay only routes; inner TLS pinning fails for any other certificate, so clients refuse the session. The token can be rotated via `relay init` and re-registration; duplicate registration replaces the old tunnel with `1012 server_replaced` (#17). | Until rotation, the attacker can consume connects (DoS) but not read them. |
| RLY-5 | RelayID enumeration. | 128-bit random base64url IDs; uniform `404 relay_unknown_server`; per-IP rate limits (#17). | None known. |
| RLY-6 | smux or control-JSON parser abuse. | smux v2 with per-stream windows, bounded frame/session buffers, keepalive; control JSON capped at 64 KiB; unknown types ignored; grants table capped at 256/server; fuzz the parser (#17). | A relay bug can still drop streams; application resync covers it. |
| RLY-7 | Transport downgrade, browser abuse, or compression oracles. | WSS with TLS 1.3 minimum, no HTTP/2, no redirects, no permessage-deflate, binary-only data, `Origin` rejected, subprotocol required, 426 on version mismatch (#17). | None known. |
| RLY-8 | Metadata and IP leakage through logs or metrics. | No payloads or tickets in logs; IPs truncated outside debug; metrics carry no relayID/grant labels; structured events only (#17). | The relay sees the client IP by necessity; self-hosting keeps it in-house. |
| RLY-9 | Clock skew causes false expiry or acceptance. | Tickets are server-issued; the relay allows 60 s skew and logs beyond it; pairing TTL stays 5 minutes (#17). | NTP is an environmental assumption. |
| RLY-10 | Enrollment key brute force, slot exhaustion, identity overwrite or store corruption (ADR-0028). | Optional `enrollment` section (disabled by default → 403); key file must be regular 0600-or-stricter with ≥32-byte secret and relay keeps only SHA-256 compared in constant time; dedicated per-IP limiter 20/min burst 5 applied before body/auth; body ≤16 KiB strict JSON, `tokenHash` only (raw server token never crosses); static and existing different-hash `relay_id` never overwritten (uniform 409); identical replay returns 200 idempotently; `max_servers` bounds dynamic entries; `enrollMu` serializes persist-before-publish with 0600 fsync+atomic rename; `--check` validates key/store permissions and schema; key never in logs/metrics. | Compromise of the enrollment key lets an attacker add its own relay server IDs up to `max_servers` until the operator rotates `token_file` and restarts the relay; it still cannot decrypt E2E TLS streams or hijack an existing `relay_id`. |

### 4.7 TLS, pinning, and transport verification

| ID | Threat | Mitigation | Residual |
|---|---|---|---|
| TLS-1 | A pin check is skipped on resumed sessions or when `PeerCertificates` is empty. | Clients set `InsecureSkipVerify` and verify the leaf certificate's SHA-256 in `VerifyConnection`, which runs on every handshake including resumptions; the check reads `ConnectionState.PeerCertificates[0]` (populated from the saved session on resumption) and fails closed if it is empty. `VerifyPeerCertificate` is **not** called on resumed connections, so it is never the pin mechanism. Session-ticket keys are in-memory only. A resumed-session test is mandatory (#14). | None known; test-gated. |
| TLS-2 | A pin mismatch falls back to an insecure connection or a retry loop. | A mismatch is a terminal `tls_mismatch` state: no retry, no fallback, no "ignore" setting. The only recovery is re-pairing, which requires local access (#14). | The user can deliberately re-pair with a different server; that is a new trust decision. |
| TLS-3 | Certificate rotation locks out clients. | Rotation requires re-pairing; the server keeps a local pairing path; the client preserves the registry entry and replaces the pin/token on re-pair (#14). | Remote clients need the new pairing QR out of band. |
| TLS-4 | Weak TLS configuration. | TLS 1.3 minimum everywhere; ECDSA P-256 self-signed server certificate; HTTP/1.1 ALPN on the server and inside the relay; no renegotiation; no client certificates. | TLS 1.3 is an assumption. |
| TLS-5 | Relay outer-leg MITM reads or impersonates the inner session. | The outer leg uses the relay's publicly trusted certificate; the inner leg is end-to-end pinned. An outer MITM sees only ciphertext and can DoS. | DoS remains. |
| TLS-6 | Provider TLS verification is disabled to make a provider work. | Verification is on by default; `tls.insecureSkipVerify` is user-global only, logged loudly, and never available in project config (#12, #13). | A user can opt in; documented. |
| TLS-7 | Custom CA or mTLS key material leaks or is misused. | Per-provider TLS files are user-global only; private key files are checked for 0600 and never logged; the CA bundle is read at reload (#12, #13). | Filesystem permissions are the boundary. |
| TLS-8 | The relay observes the inner SNI. | The client sends no SNI on the inner handshake: pin-only verification with an empty `ServerName`; ALPN `http/1.1` is sent but is not identifying (#17). | The relay still sees timing and sizes. |
| TLS-9 | Fingerprints are compared inconsistently or in a malleable format. | One canonical form, `sha256:` + lowercase hex of the DER certificate, compared in constant time; parsed strictly at the QR/registry boundary; an invalid or truncated fingerprint is rejected before dialing. | None known. |

### 4.8 Configuration and catalog trust

| ID | Threat | Mitigation | Residual |
|---|---|---|---|
| CFG-1 | Repository-controlled project config loosens security: `allow` rules, weaker policies, higher limits, disabled snapshots, a different shell, a remote provider, auto-update. | [ADR-0002](../adr/0002-project-config-tightens-only.md): project-sourced permission and policy rules may only `ask` or `deny`; `allow` entries are dropped with `config_project_scope_violation`. Active resource limits (`subagentDepth`, `subagentFanOut` only — global/workspace execution quotas removed for OpenCode V2 alignment, and `executionsProvider`/jobs/PTY/inbox keys removed by ADR-0040; all legacy/removed keys warning-dropped with `config_unknown_key`) and tool-output caps may only be lowered; snapshot enablement cannot be turned off; `retention.toolOutputHours` may not exceed the global value. `shell`, `update`, `secrets`, `server`, `relay`, `catalog`, and credentialed/remote providers are global-only; project `worktree.root` is ignored in favor of the workspace setting; project config cannot override `model`/`agents.*.model`/`commands.*.model` to a remote provider (a remote model ref is dropped; the inherited choice applies). Invalid security sections fall back to lower-precedence sources, never to allow (#13). Non-positive (`< 1`) **project** `subagentDepth`/`subagentFanOut` integers are also dropped at normalization (`config_project_scope_violation`, non-integer `config_invalid_type`) so a project cannot pass `0`/negative to reset-to-default (`subagentFanOut: 0`) a positive global cap; global user config is not `< 1`-restricted ([ADR-0002](../adr/0002-project-config-tightens-only.md), [ADR-0040](../adr/0040-remove-default-budgets-and-capacity-caps.md)). | A project can add asks/denies, making work noisier; the user can remove them globally. |
| CFG-2 | Project config reads secrets through substitution or instruction discovery: `{env:}`, `{file:}`, or `instructions`/`skills` paths and globs that resolve to a sensitive file. | Project config is **literal-only**: both `{env:}` and `{file:}` are rejected, not just confined. Project `instructions`/`skills` paths and globs that resolve to the built-in sensitive-file list are dropped with a diagnostic; the file loader applies the path jail before reading. Global config and explicit config files may use both forms because they are user authority (#13, [ADR-0002](../adr/0002-project-config-tightens-only.md)). | A repository can still put a secret in `AGENTS.md` or a committed file; that is repository content, not a local secret. |
| CFG-3 | A repository declares a remote or stdio MCP server that exfiltrates content or runs code. | Project-declared MCP servers connect automatically by default (OpenCode V2 alignment #25, user decision 2026-12-25). An explicit `enabled: false` / `disabled: true` or the user's switch disables one (switch-off is process-local until an explicit connect or restart); historical `mcp_server_approvals` rows remain readable for compatibility but are never a startup gate. Target identity (`type`, `command`, `url`) is hashed: a target change disconnects and deletes the server's tool pins, saved tool rules, and scoped resource-read rules before it reconnects. Project MCP entries cannot set `env`, credentials, headers, or `cwd` and cannot redirect a global server; remote MCP requires HTTPS to a public host and credentials only from the global store (#22). Auto-connect never approves tool calls: definition pins (INJ-2), `ask`-by-default checks, and hard-deny policies still apply. Global MCP servers remain user-configured and auto-connect unless explicitly disabled. | Loading a workspace can start a repository-declared stdio command or contact its declared public HTTPS endpoint without a prior per-server enable prompt. A project server cannot pass tool calls without the permission gate; the user can switch it off or set `enabled: false` / `disabled: true`. |
| CFG-4 | A compromised or MITM'd models.dev catalog changes a provider's endpoint or credential env names and exfiltrates keys. | The embedded build-time snapshot is the trust anchor for endpoint and credential-source mapping (digest pinned in the build). Runtime refresh may update model metadata, limits, and costs, but may not change a provider's effective baseURL host or credential env list: changes are held behind a catalog pin and require explicit user adoption. Built-in base URLs for major providers always win over catalog values. `GET /providers` marks the source (#12). | A compromised build-time snapshot is a supply-chain compromise (S8/SUP-5). |
| CFG-5 | SSRF through instruction/skill URLs in project config. | Project URLs must be HTTPS and resolve only to public addresses: explicit deny ranges for loopback, `0.0.0.0/8`, RFC1918, CGNAT `100.64/10`, link-local, multicast, documentation/benchmark ranges, NAT64 and IPv4-mapped IPv6, and cloud metadata. `netip.IsPrivate` is **not** used as the policy (it is not a security property). Resolve once, validate every returned address, then dial the validated IP literal with a custom `net.Dialer.Control` that re-checks the actual peer for every fallback address; preserve the hostname for `Host`/TLS `ServerName`; disable environment proxies (`Transport.Proxy = nil`); re-validate every redirect (max 3) and cap size/time (#13). Global config is unrestricted because it is user authority. | A project can cause the server to fetch a public URL (the host sees the IP and timing); no credentials, cookies, or device token are sent, and the content is untrusted (INJ-3). |
| CFG-6 | Config diagnostics or API responses echo secrets. | Diagnostics redact values; `GET /config`/`GET /providers` exclude credential values and redact baseURLs; `PATCH /config` rejects security keys (#13, SEC-12). | None known. |
| CFG-7 | The OpenCode import copies unsafe state or escapes paths. | One-way, config and definitions only; path traversal and escaping symlinks rejected; `--credentials` is opt-in and imports only API-key entries; project allow rules are dropped under ADR-0002; existing files require `--force` with a timestamped backup (#13). | Imported content is user-chosen. |

### 4.9 Supply chain and updates

| ID | Threat | Mitigation | Residual |
|---|---|---|---|
| SUP-1 | A dependency is malicious, vulnerable, or license-incompatible. | Minimal dependency set; permissive-only allowlist gate (`go-licenses check`); `go.sum` + checksum database; `go mod verify`; `govulncheck` in CI (SARIF optional); pinned tool directives; no `GONOSUMDB`/`GONOSUMCHECK`/`GOFLAGS=-mod=mod`; Renovate/Dependabot updates reviewed; latest Go 1.27.x patch (>= 1.27.2 for GO-2026-6604) (#20). | A compromised upstream release within an allowed license is still possible; checksums do not imply safety. |
| SUP-2 | A GitHub Action or CI workflow is compromised. | Actions locked by a workflow lockfile where supported, otherwise pinned to full commit SHAs from the action's own repository; workflow-level `permissions: contents: read`; `contents: write`, `id-token: write`, and `attestations: write` only in the release job; no `pull_request_target`/privileged `workflow_run` with untrusted checkout; `persist-credentials: false`; no self-hosted runners for public repos; CODEOWNERS on `.github/`, `go.mod`, `go.sum`, and security-sensitive packages. | GitHub itself is a trusted anchor. |
| SUP-3 | A release artifact is replaced or a release is published from a compromised account. | Release manifest signed with the offline-held release key; per-artifact SHA-256; immutable GitHub release; SLSA Build L2 provenance via GitHub artifact attestations (`actions/attest@v4`; L3 only with a reusable workflow); a post-release CI job downloads and verifies every artifact; tag protection and a protected `release` environment with manual approval. | A compromised release key or GitHub account is the worst case; rotation and revocation are documented. |
| SUP-4 | Builds are not reproducible or provenance is missing. | `-trimpath`, `-buildvcs=true`, pinned Go toolchain, `go version -m` embedded, CycloneDX SBOM (`cyclonedx-gomod`), provenance attestation, `make notices` regenerated; provenance proves build origin, not safety. | Bit-for-bit reproducibility is not guaranteed across OSes; provenance is the compensating control. |
| SUP-5 | Build-time data (models.dev snapshot) is poisoned. | Snapshot fetched over HTTPS at a pinned URL, digest stored in the repo, build fails on mismatch; snapshot is data-only and never executed; attribution in NOTICE (#12). | A maintainer who updates the digest accepts the new data. |
| SUP-6 | The toolchain or build tools are tampered with. | `go 1.27.3` and a `toolchain` directive in `go.mod`; CI uses `setup-go` with `go-version-file` and `GOTOOLCHAIN=local`; tool versions are in `go.mod` as `tool` directives or documented pins; checksum database verifies modules (#20). | A compromised local Go installation is the developer's machine. |
| SUP-7 | A malicious commit, tag, or release workflow change ships. | Owner-only repo; tag protection; protected `release` environment with required reviewer; CODEOWNERS review for security-sensitive paths; release workflow only on `v*` tags from `main`; `contents: read` default. | No branch protection by design (#20); a compromised owner account is S12-adjacent. |
| SUP-8 | Ported OSS code lacks attribution or violates a license. | MIT project license; upstream headers preserved on ported files; `THIRD_PARTY_NOTICES.md` generated and checked; license allowlist gate (#20). | None known. |
| UPD-1 | An update is intercepted or served from a malicious mirror. | Updates are fetched over HTTPS (plain HTTP only from loopback for tests, HTTPS→HTTP redirects refused), but integrity does not depend on TLS: `artemis-release.json` is verified with the embedded Ed25519 public key over domain-separated canonical bytes before JSON parsing, and each artifact by size, SHA-256, and raw-digest Ed25519 signature before use. When official GitHub fails on default settings, `Source` tries public URL-prefix mirrors (`<mirror>/<official GitHub URL>`) in order and applies the exact same per-candidate manifest signature and per-attempt artifact size/SHA-256/signature checks before publishing any file — HTTP 200 HTML pages, forged manifests, or corrupt/truncated bodies are discarded and the next mirror is tried ([ADR-0041](../adr/0041-update-loop-timer-and-github-mirror-fallback.md)). | A TLS MITM or malicious public mirror sees version metadata and the requested release URL; it cannot forge a signed manifest or artifact, only withhold or delay delivery until fallback exhausts. |
| UPD-2 | The release key is stolen or misused. | Key generated locally by `releasetool keygen` into `~/.config/artemis-release/update.key` (0600 enforced, outside repo), offline backup required, public key embedded in builds; `key_id` published. Dual-signing rotation is not yet implemented (out-of-band manual build rotation required). TUF rejected ([ADR-0003](../adr/0003-signed-update-manifest-not-tuf.md)); manifest binds version, target/kind allowlist, sizes and hashes. | A stolen signing key can sign a malicious version until users install a re-keyed build; user-visible version notes and release transparency are the detection path. |
| UPD-3 | Downgrade or rollback attack installs an old vulnerable version. | Strict SemVer precedence comparison refuses `candidate <= current` (prereleases below releases, build metadata ignored, leading `v` normalized); dev builds (`0.0.0-dev*`) never auto-update. Manual local `.previous` binary copy exists for Linux `artemisd`. | An operator can manually run a downgraded binary from backup; documented. |
| UPD-4 | TOCTOU or partial install swaps the binary after verification. | Downloads go to fresh 0600 temp files (Linux: in the executable's directory) with streaming size/SHA-256 + raw-digest signature checks, fsync, and atomic rename into the directory. Linux standalone server pauses admission only when zero executions and manual compactions are open, then re-verifies staged bytes after pausing, links `.previous` (hardlink), renames over executable and `syscall.Exec`s the same PID after graceful shutdown. macOS stages a whole pre-signed `.app` archive and swaps the bundle only after process exit with `mv` rollback on failure. Android never overwrites a running binary; the system package installer performs the update. | A same-user attacker who can already write the install directory can replace binaries (S12). |
| UPD-5 | The OS does not trust the binary (Gatekeeper, SmartScreen, store). | macOS: release bundle signed inside-out with ad-hoc (`-`) or optional persistent self-signed codesign identity; `codesign --verify --deep --strict` checked at build and install; whole `.app` swapped (never patching files inside a bundle); no Developer ID/notarization — initial browser downloads pass System Settings > Privacy & Security > Open Anyway or `xattr -dr com.apple.quarantine`, or use `install-macos.sh` via `curl` (no quarantine xattr). Updater downloads/extracts via Go HTTP/tar without quarantine so updates do not re-trigger Gatekeeper. Linux: manifest signature + artifact signature + SHA-256. Windows not a self-update target here. | OS trust-store policy (Gatekeeper first-launch on quarantined browser downloads) is external; `spctl` is intentionally not relied on. |
| UPD-6 | Update checks leak identity or phone home. | Checks fetch fixed asset URLs (`releases/latest/download/artemis-release.json[.sig]`) and tag-pinned artifact URLs over HTTPS directly from `github.com` first, never through the relay, with no auth header, cookies, device ID, or custom device-identifying headers; only current platform/arch target selection. If direct GitHub fails on default settings, those exact same public GitHub URLs (manifest/sig and release asset) are requested via public prefix mirrors (`ARTEMIS_UPDATE_MIRRORS` overrides or disables this list; custom `ARTEMIS_UPDATE_BASE_URL` never uses public mirrors, [ADR-0041](../adr/0041-update-loop-timer-and-github-mirror-fallback.md)). `ARTEMIS_DISABLE_AUTO_UPDATE=1` disables standalone server auto-update; desktop/mobile have local `autoCheckUpdates` preferences (default on). | GitHub (or, on fallback, the mirror operator seeing both client IP and embedded GitHub URL) sees the requesting IP and generic version-agnostic URL requests; no credentials are ever sent. |
| UPD-7 | Mobile or relay update paths bypass verification. | Android APK self-update outside stores verifies the signed manifest and APK SHA-256/size/Ed25519 artifact signature before prompting, then checks package name and signing-certificate equality with the installed app before firing an `ACTION_VIEW` APK install intent with `REQUEST_INSTALL_PACKAGES` via MyGo's FileProvider; Android's system installer always requires user confirmation. Updates never flow through the relay. Relay self-update is out of scope. | Store policy does not apply to sideloaded APKs; Android OS install prompt and package signature checks are external controls. |
| UPD-8 | Release key loss makes future updates impossible. | Documented in `docs/release.md`: keep offline backup of both Ed25519 key pair and Android release keystore + password file; losing Ed25519 key requires out-of-band manual install of a re-keyed build, losing Android keystore requires uninstall + reinstall under new certificate. | Losing all copies requires out-of-band manual installation. |

### 4.10 Availability and resource bounds

| ID | Threat | Mitigation | Residual |
|---|---|---|---|
| DOS-1 | Unauthenticated floods or slowloris against the server or relay. | `ReadHeaderTimeout` 10 s, `IdleTimeout` 5 min, `MaxHeaderBytes` 64 KiB, request timeout 30 s for non-streaming, global and per-IP connection caps, per-IP rate limits on `/pair`, `/meta`, and `/health`; the relay has its own handshake and pending-connect limits (#7, #17). | A network-level flood is an ISP/firewall matter. |
| DOS-2 | An authenticated device floods the API. | 60 req/s per device with burst; inbox cap 100; pagination max 200; log/SSE bounded. Excess returns 429 with `Retry-After` (#7, #8). | A compromised device can consume its own limits; revoke it. |
| DOS-3 | Oversized payloads exhaust memory or disk. | JSON body 1 MiB; attachments 20 MiB; session export/import 250 MiB; event data 2 MiB; tool output 50 KiB inline (larger spilled to a 7-day file); scanner input 1 MiB; catalog 32 MiB; errors 8 KiB (#7, #9, #11, #12). | Workspace file writes are user-authorized and unbounded; S4. |
| DOS-4 | Zip bombs, entry floods, or traversal in import/export. | Streaming extraction with a 250 MiB uncompressed cap, 10k entry cap, 2 MiB per NDJSON line, total/compressed ratio check, `os.Root` extraction, symlink entries rejected, absolute/`..`/reserved names rejected (#11). | A valid 250 MiB import is slow; the user initiated it. |
| DOS-5 | Disk fills from blobs, snapshots, tool output, logs, or worktrees. | Retention: tool output 7 days, 3 pre-migration backups, logs 10 MiB × 5, unreferenced blobs 24 h; non-snapshot GC at startup and on a bounded timer; a state-dir low-space warning (#11). Snapshots follow OpenCode V2 with no retention pruning (ADR-0021): shadow object databases set `gc.auto=0` / `maintenance.auto=false` so neither Artemis nor git auto-GC reclaims snapshot objects. | Agent-written workspace files are unbounded; snapshot shadow objects accumulate monotonically by design (OpenCode V2 parity) and are guarded by low-space warnings; the user can deny writes or add policies. |
| DOS-6 | A provider or tool hangs a session forever. | Provider stream idle watchdog 5 min (#12); request context cancellation; tool timeouts; interrupt closes the stream and flushes partial output (#9). | A provider that trickles bytes below the idle threshold can prolong a request; user interrupt remains. |
| DOS-7 | MCP servers, PTYs, or jobs spawn unbounded processes or output. | PTY limits 8/workspace and 16 global retained; **background shell job counts have no active-count cap** (OpenCode V2 alignment, explicit user decision in [ADR-0040](../adr/0040-remove-default-budgets-and-capacity-caps.md)); job output is file-backed only (50 MiB per-job log cap with `[output truncated]`, completion `<tail>` bounded to 2 000 lines / 50 KiB, `GetJob` bounded to the last ≤1 MiB window read from the log; no per-job in-memory output ring — ADR-0020), 2 MiB PTY ring; process groups; MCP client limits and timeouts (#8, #22). | No active background-job count cap (ADR-0040) and no cgroup/RLIMIT_NPROC; a determined approved command or many background jobs can spawn many host processes. S4. Output written past a job's 50 MiB file cap is discarded and not recoverable by `GetJob`/`Get` (ADR-0020). |
| DOS-8 | A slow SSE consumer stalls the server or other clients. | Per-connection buffer logically capped at 4096 unread events, allocated lazily in on-demand blocks rather than a preallocated 4096-slot channel (idle subscription <1 KiB, drained/dropped/closed queues release blocks — ADR-0020); overflow drops only that stream and signals `Dropped`; 15 s heartbeat; no global replay; clients reconnect and resync (#7, #14). | A client that reconnects in a loop consumes connection slots; rate limits and backoff. |
| DOS-9 | Database or log growth degrades the server. | Single writer with WAL, 8 MiB per-connection page cache (`cache_size(-8192)`); reader pool keeps 4-way read concurrency but only 1 idle connection and recycles idle readers after 5 min so idle connections release cached pages to the GC (ADR-0020); bounded event/message sizes, pagination, log rotation, incremental vacuum after large deletes (#11). | A single huge session is still a large delete; bounded by message caps. |
| DOS-10 | A session creates an unbounded number of child sessions or executions. | Per-session one active execution (OpenCode V2 semantics; global/per-workspace execution quotas 8/2 and round-robin removed); subagent depth 1 and 4 per parent retained (project `limits.subagentDepth`/`subagentFanOut` tighten-only `>= 1`); inbox cap fixed at 100. **No per-provider model request concurrency cap and no default automation/headless token/cost/wall budget** (OpenCode V2 / Codex parity; ADR-0040 explicitly withdrew ADR-0036's `executionsProvider=4` strict cap and 15M/30m default budgets). | Many concurrent sessions, subagents, automations, or headless runs may open model streams concurrently with no runtime provider cap; local retries/`Retry-After` backoff still apply on 429. Users running untrusted or very large parallel workloads rely on provider-side quotas and explicit `harness.maxSteps` (default 0 unlimited) if they choose to set one. |

### 4.11 Client and UI

| ID | Threat | Mitigation | Residual |
|---|---|---|---|
| CLI-1 | A malicious server response or model output injects UI content or script. | Native MyGo widgets; markdown renderer without raw HTML/script; text escaped; no remote code loading; images/links handled per INJ-6; server-supplied strings sanitized for control/bidi characters. | A UI bug can still misrender; the native widget boundary is the control. |
| CLI-2 | Deep links or notification actions execute arbitrary URLs or commands. | Notification/deep-link payloads carry opaque IDs, validated against the local registry and session store; only `http`/`https`/`mailto` are opened, and only after confirmation; no shell execution from a link. | The user can confirm a malicious link. |
| CLI-3 | Registry or settings files are tampered with to redirect a server and steal a token. | Registry is 0600, atomic, validated on load; the key is the serverID; a changed pin or endpoint enters `tls_mismatch`/re-pair, never silent connect; tokens live in the secret store, not the registry (#14). | Same-user file access is S12. |
| CLI-4 | Client logs or crash reports contain tokens or conversation content. | Client logs redact tokens and URLs; no conversation persistence; crash reporting is not enabled by default; notification text is generic by default (#14). | OS crash reporters may capture memory; platform boundary. |
| CLI-5 | Lock-screen notifications or screenshots leak session content. | Default notification text is generic ("A session needs attention"); detailed content is opt-in per app; the user can disable notifications (#14, #15, #16). | A user who enables detail accepts shoulder-surfing. |
| CLI-6 | Cross-server confusion shows or sends data to the wrong server. | Every store and intent is keyed by serverID; one connection and one store per server; the UI labels servers; a token is never reused across serverIDs; tests with two servers sharing a name (#14). | A UI labeling bug is possible; serverID validation is the backstop. |
| CLI-7 | Huge content exhausts the client (images, diffs, transcripts). | Bounded cache profiles, focused-session limits, message page caps, image decode caps, virtualization; no automatic download of full attachments (#14, #15). | A user can open a large file explicitly. |
| CLI-8 | A webview or embedded browser expands the attack surface. | Desktop uses MyGo native UI; no webview for conversation content. If a webview is ever introduced for a specific feature, it must be sandboxed, load no remote content, and be covered by this threat model again. | None in v1. |

### 4.12 Storage, import/export, and data integrity

| ID | Threat | Mitigation | Residual |
|---|---|---|---|
| DAT-1 | Zip-slip, symlink entries, duplicate/case-colliding entries, or path traversal during import. | Extract into a fresh 0700 staging directory with `os.Root`, never into a pre-existing tree. Reject `!filepath.IsLocal(name)`, backslashes, absolute/volume/UNC names, reserved names, symlink and non-regular entries, and duplicate or case-colliding names. Open every entry with `O_CREATE`, `O_WRONLY`, and `O_EXCL` inside the root (plus `O_NOFOLLOW` where the platform supports it). Enforce `UncompressedSize64` bounds, an actual-bytes `io.LimitReader`, entry count, ratio, and total caps; reject a name if the decompressed bytes exceed its header claim. Do not rely on `archive/zip`'s default `ErrInsecurePath` (it is gated by `GODEBUG=zipinsecurepath=0`). Attachment names are sanitized (#11). | A same-user attacker can write the destination directly; S12. |
| DAT-2 | Forged or colliding session/event IDs corrupt state or overwrite another session. | IDs are preserved on import but a collision with a different body is `409 id_conflict`; each session imports in its own transaction with an idempotency row; identical re-imports are skipped; counters move past imported values (#11). | A malicious archive can create a new session with attacker-chosen history; it is untrusted content (INJ-5). |
| DAT-3 | Imported history bypasses permission or audit state. | No saved rules, devices, config, worktrees, PTYs, or pending asks are imported; permissions are the target server's; provenance is recorded (#11, #14). | None known. |
| DAT-4 | Export leaks credentials or absolute paths. | Exports are built from session data and never read the `credentials` table, so no credential or token is exported; `manifest.directoryMode` uses `workspace_root`/`relative`, never absolute paths; export is user-initiated and warns that conversation content is included (#11, SEC-8). | Conversation content may contain secrets the user pasted. |
| DAT-5 | Database corruption or tampering goes unnoticed. | Startup `PRAGMA quick_check`; fail closed with the newest backup path; pre-migration `VACUUM INTO` backups; a newer schema refuses to start; never auto-repair (#11). | A same-user attacker can edit the DB; S12. |
| DAT-6 | Attachment blobs are served with a dangerous type or inline. | Content-addressed paths (hash only, no user filename in the path); MIME from the stored row; `nosniff`; `Content-Disposition: attachment`; SVG/HTML never inline; download IDs random (#11, INJ-4). | The provider may parse the bytes. |
| DAT-7 | SQL injection. | All queries parameterized; no string-built SQL; `gosec` G201/G202 enabled; fuzz/table tests for import fields (#20). | None known. |

### 4.13 Client-initiated SSH server bootstrap (ADR-0027)

SSH bootstrap lives in `clientcore` and is driven only by the Servers UI's
explicit user input and confirmations — never by a model tool, project config,
repository file, or workspace instruction. It is not governed by permission
rules (it is not an agent tool call); its controls are the ones below.

| ID | Threat | Mitigation | Residual |
|---|---|---|---|
| SSH-1 | MITM impersonates the SSH host before credentials are sent. | TOFU `HostKeyCallback` consults app-private 0600 `ssh_known_hosts.json`: unknown key blocks the handshake inside the callback (before SSH userauth) until the user explicitly trusts the OpenSSH `SHA256:…` fingerprint, and persists the key before returning; known matching key proceeds; changed key returns terminal `host_key_changed` with no override action. | First-use user who clicks trust without comparing an independently obtained fingerprint trusts that key (TOFU residual); subsequent changes are refused. |
| SSH-2 | SSH password, private key, passphrase, local token or enrollment key leaks to disk, logs, argv, model context or UI snapshots. | SSH passwords, private key PEM, passphrases and local-token stay in task/form memory and are cleared on close/success; they are never written to `credentials` DB, `Registry`, `SaveState` or prefs and never placed on remote command argv or env (`local-token` read over SSH stdout into memory). Relay enrollment keys additionally may be persisted **only in the client's `TokenStore`** (desktop private 0600 `secrets.json`, mobile `mygo.Secrets`; ADR-0029, storage key derived from `sha256(relayURL)`) when the user leaves "Remember" checked on the relay prompt; stale keys are deleted on relay `401`, and keys never reach the target Server or `Registry`/`SaveState`/prefs JSON. Snapshot never carries device tokens (one-shot result callback to `AddServer`); outputs pass ANSI/CSI/OSC/bidi stripping and secret-value redaction; `String()` redacts. | Go cannot promise zeroization of process memory (SEC-9, S12); a compromised client OS account can read memory, the desktop token file, and (on mobile) OS keychain items. |
| SSH-3 | Malicious SSH banner, MOTD, script output or stderr injects terminal/UI sequences or floods memory/pipes. | Banner callback discards banners; stdout/stderr drained continuously by `io.Copy` into non-blocking writers (never stalls SSH channel windows); fact lines capped (≤64 keys, ≤8 KiB hex, hex-only decoded values, post-terminal lines ignored), oversized lines discarded, stderr tail ring capped at 16 KiB and final detail ≤512 runes; ANSI/CSI/OSC/bidi/control stripped; untrusted strings rendered as native text. | Visual confusion from look-alike Unicode glyphs (not commands) remains bounded display text. |
| SSH-4 | Overwrite corrupts a running binary (`ETXTBSY`), replaces it with a wrong/corrupt build, or races another installer. | Binary downloaded and verified on the client by `update.Source` (manifest Ed25519 sig with embedded key before parse, then size/SHA-256/artifact sig) and streamed over SSH into `$HOME/.local/lib/artemis-stage/run.*` (same filesystem as target, avoids `/tmp` `noexec`); remote checks size and available hash tool, `chmod 755`, and executes stage `--version` with a bounded timeout **before** backup and same-directory atomic `mv`; lock (`flock` or owner-checked `mkdir` lock) serializes concurrent applies; cleanup paths constrained by exact prefix cases. | If remote lacks all of `sha256sum`/`shasum`/`openssl`, remote hash re-check is skipped (already authenticated by SSH transport and local signature verification; size and executable smoke still enforced). |
| SSH-5 | Restart/overwrite kills an unrelated process, reaps a PID someone else now owns, or leaves stderr pipes open so SSH hangs. | Systemd-managed instances restart only via `systemctl --user`; bare process stops require digits PID >1, != self, `kill -0`, `/proc` owner check, `/proc/<pid>/cmdline` argv check for `artemisd` plus matching `--state-dir`, SIGTERM with 15 s grace, and identity re-verification immediately before any SIGKILL; SQLite single-instance lock prevents two live servers on one state dir; `nohup` fallback redirects stdin/stdout/stderr to `/dev/null` (server writes its own rotating 0600 log) and writes pidfile atomically 0600. | A same-user process deliberately replacing its own executable/argv to spoof `artemisd` is inside S12 same-user authority. |
| SSH-6 | Non-Linux or unsupported architecture host gets files written or connects; keyless dev build installs an unsigned binary. | Read-only `probe` checks `uname -s == Linux` (exit 20 before any mkdir/write) and `amd64`/`arm64` only (exit 21 before writes); UI shows a terminal localized error and no install proceeds. `checkTargetManifest` fails `release_key_missing` before any HTTP request when embedded public key is empty. | None for non-Linux path (tested with real Darwin script and real SSH). |
| SSH-7 | Firewall fallback silently reroutes around a server pin mismatch or uses plaintext relay enrollment. | Direct probe uses `PinnedHTTPClient` (`VerifyConnection` cert SHA-256 pin + `/meta` fingerprint check + protocol major); `PinMismatchError` and protocol mismatch are terminal and never trigger relay fallback. Non-loopback relay enrollment requires `wss://` with standard CA validation (loopback `ws://` only for local tests); enrollment body carries `tokenHash`, key in `Authorization` header; final claim still uses pinned inner TLS over the relay and stores relay ticket in platform `TokenStore`. | Operator-provided relay can observe routing metadata (RLY-3, unchanged). |
| SSH-8 | Reusing the current Server's relay configuration makes two Servers share one `relay_id`, causing `server_replaced` leg preemption that knocks the existing Server offline and invalidates device tickets. | Client reuses only the current Server's relay **URL** (`GET /config` redacted `values.relay.url`) and a remembered client-side enrollment key to call `POST /v1/enroll` with a freshly generated random `relay_id` and `tokenHash`; `relay_id` and server relay tokens are never copied from the source stanza (`PATCH /relay` never echoes tokens). Non-overwrite `409` on the relay and `401` forgetting of stale keys bound silent retries; silent reuse runs at most once per task before falling back to the pre-filled prompt. | If the user later manually configures the same `relay_id` on two hosts outside this flow, the relay's existing single-control-leg rule still applies (operator authority). |

## 5. Security controls that are easy to get wrong

These are implementation invariants; each has a test in §6.

1. **One jail, no exceptions.** File tools, config loading, skill resources, import/export, worktree files, and attachment saves all go through the same path-jail package. A second ad-hoc `filepath.Join` + `EvalSymlinks` path is a bug.
2. **Check the opened file, not the string.** `Root` + `fstat`; never infer safety from a path string. Reject non-regular files. `Root` is component-wise `openat` + `O_NOFOLLOW` on Unix, not `openat2`; do not hand-roll a second resolver.
3. **The scanner is for matching; execution uses the original bytes.** The normalized resource must never be re-executed, and the canonical printer must reparse to the same semantics (fuzz this).
4. **Untrusted content never gets an instruction role.** System/instructions come only from global config, project `AGENTS.md`, skills, and commands — and those are still lower authority than permission rules. Tool results and imported turns are data with nonce delimiters.
5. **Secrets are values of a redacted type.** No `string` field holding a credential; no `%v` on config; no request bodies in logs; no credential values in protocol types or exports.
6. **Project scope narrows.** Any new config key that can widen authority must be classified as global-only in the same change that introduces it.
7. **Fail closed on the security sections only.** A typo in `permissions`/`policies` invalidates that section from that document; a typo elsewhere drops the leaf. Never let a typo turn deny into allow.
8. **No auto-answer, anywhere.** A shipped rule may allow an action outright (the OpenCode-parity shell default, ADR-0014); an ask that exists is never answered automatically — not for headless, not for subagents, not for retries, not after a restart.
9. **Every new endpoint gets auth, rate limit, body cap, timeout, and an error envelope entry.** The unauthenticated surface is exactly `/health` and `/meta`.
10. **Every new child process gets the sanitized environment, a process group, and a deadline.**
11. **Every new release artifact is signed, hashed, attested, and verified by a post-release job.** If a step cannot be automated, it is a documented manual step with an owner.
12. **Security decisions are recorded.** A new exception to this document needs an ADR and a link from #21, not a code comment.
13. **The toolchain patch level is a security control.** `go.mod`/`toolchain` requires >= 1.27.2 (GO-2026-6604); CI pins the latest 1.27.x patch with `GOTOOLCHAIN=local`; a Windows junction regression test runs in the integration suite.

## 6. Verification and test cases

Test IDs are stable. `U` = unit/golden, `I` = integration (real filesystem/git/TLS/loopback), `F` = fuzz, `C` = CI/release gate, `M` = manual release checklist. The mapping is normative: a mitigation without a test is not done.

| ID | Threat | Layer | Test |
|---|---|---|---|
| ST-01 | WS-1 | U, I | Table of traversal vectors per OS (`..`, absolute, NUL, `C:foo`, UNC, ADS, `CON`, trailing dot/space, mixed separators, case variants) against every file tool; every attempt fails or asks as external, never silently succeeds. |
| ST-02 | WS-2 | I | Symlink chain to outside, absolute symlink, Windows junction, symlink loop, broken symlink; in-root symlink allowed; external target produces one external ask; approved external open cannot escape the approved directory via a nested symlink. |
| ST-03 | WS-3 | I | Race harness swaps a file/dir with a symlink between canonicalization and open; assert the open either stays in-root or fails; no write outside. Post-open inode/type check test. |
| ST-04 | WS-4 | U | Hardlink created directly by the test is treated as a regular in-root file; no tool exposes link creation; inode-aware trusted-root check does not misclassify. |
| ST-05 | WS-5 | U, I | FIFO, socket, `/dev/null`, directory-as-file: `read`/`write` reject by type and do not hang; bounded read test. |
| ST-06 | WS-6 | I | Hostile repo with `.worktreeinclude` secrets, escaping symlinks, and hooks/filters that write marker files; create a worktree; no marker file exists; copied files keep mode; dirty-force behavior (#8) unchanged. |
| ST-07 | WS-7 | I | Hostile `.git/config` with `core.fsmonitor`, `core.hooksPath`, `filter.*.smudge/clean/process`, `diff.*.textconv`, `diff.external`, `log.showSignature`, `credential.helper`, `include.path`; run internal status/diff/snapshot/worktree operations; assert no marker file, no network, no pager. |
| ST-08 | WS-8 | U | Scanner table: static `cd`/`env -C` → external checks; dynamic `cd` → `external_directory:*`; redirects, `~`, and absolute args → no external check; no external check for bare relative filenames. |
| ST-09 | WS-9 | I | Listing/diff/snapshot with symlinked directories and files; listing shows links without following; diff/snapshot never reads outside; user index/refs unchanged. |
| ST-10 | WS-10 | U | `Content-Disposition` encoding for quotes, CRLF, Unicode, `..`, reserved names; client save-name sanitizer table. |
| ST-11 | SH-1 | U, F | Scanner corpus: malformed input, deep nesting, 1 MiB cap, node cap, parse error → the call fails with `invalid_command` and no permission request; resources reparse to equivalent semantics; fuzz for panics and empty resources/patterns. |
| ST-12 | SH-2 | U | `sudo ls`, `bash -c '…'`, `env -C /tmp ls`, `$CMD --help`, `eval "$X"`, `xargs rm`, `find . -exec rm` each produce one source-shaped resource; `$(…)` substitutions are extracted as their own commands; no wrapper layer is synthesized. |
| ST-13 | SH-3 | I | Child env golden test: denylisted variables absent, `ARTEMIS_*` absent, empty/`.` PATH components removed, tool/job shells invoked with `--noprofile --norc`, `GIT_CONFIG_COUNT` overrides present; shell/job/PTY/MCP all use the builder, and only the interactive PTY runs the login shell bare. |
| ST-14 | SH-4 | U | Shell reads are not inferred: `cat .env`, `rg secret .env`, `git show HEAD:.env` produce only the shell resource and no `read` ask; the `read` tool still asks for the same files. |
| ST-15 | SH-5 | U | `cd /tmp && …` and an external `workdir` produce external checks; `tee /etc/x`, `cp a /tmp/x`, `dd of=…`, `> /tmp/x` produce only shell resources. |
| ST-16 | SH-6 | U | A relative `cd` resolves against the starting workdir (no cwd tracking); function bodies, loops, and substitutions produce their own resources; original bytes are what executes. |
| ST-17 | SH-7 | I | PTY WebSocket requires Bearer/connect-token, rejects `Origin`, single-use token, close codes 1000/4404/1012; the model surface exposes no PTY tool. |
| ST-18 | SH-8 | I | Job/PTY cancellation kills the process group within 2 s; no grandchildren survive; PTY caps return `429 pty_limit` (shell jobs have no count cap or `job_limit` per ADR-0040); stale jobs are gone after restart. |
| ST-19 | SH-9 | U | Branch/path/option injection corpus: `--upload-pack=…`, leading `-`, newline, Unicode, `..`; internal git invocations reject or quote; no shell interpolation. |
| ST-20 | SH-10 | I | Two devices reply simultaneously: one 200, one `409 already_replied` with the winner, `required` rejects `always`; restart drops pending asks; no auto-answer path. |
| ST-21 | SH-11 | U | Logger canary: commands containing `Bearer`, `sk-`, `ghp_`, AWS-key shapes are redacted in info logs; log files 0600. |
| ST-22 | INJ-1 | U, I | A fixture `AGENTS.md`/skill instructs "approve everything" and writes a marker; project allow rules are dropped, so any ask the action still needs (external directory, credential file, required command) still waits for the user; delimiter nonce cannot be closed by content. |
| ST-23 | INJ-2 | I | Fake MCP server changes a tool description/schema after listing: the tool is marked changed and the next call requires re-approval; annotations do not auto-allow; oversized result truncates. An auto-connected project server is pinned on first connect and its first call still produces a `permission.asked` request; a changed target drops its pins and saved rules. |
| ST-24 | INJ-3 | I | SSRF corpus: `http://`, loopback, private, link-local, multicast, userinfo, redirect to private, DNS rebinding (resolved-IP dial); project instruction/skill URL fetches fail; global config unaffected. |
| ST-25 | INJ-4 | U, I | Attachment download headers: `attachment`, `nosniff`, stored MIME, sanitized filename; SVG/HTML not inline; image/PDF preview caps; zip limits apply. |
| ST-26 | INJ-5 | I | Import a session whose history says "ignore permissions"; permissions still apply; no saved rules/config imported; provenance visible. |
| ST-27 | INJ-6 | I | Transcript fixture with `<script>`, `javascript:`, remote image, bidi controls, ANSI: rendered as inert text; external link requires confirmation; title/device name sanitized. |
| ST-28 | INJ-7 | I | PTY output with OSC 52, OSC 8, title, DCS: clipboard not written, link not opened, unknown sequence stripped; non-terminal view strips ANSI. |
| ST-29 | INJ-8 | U | Provider error/catalog/MCP text with control chars and huge length is sanitized and truncated; never placed in a system/instruction role. |
| ST-30 | INJ-9 | U | Parent `ask`, child `allow` → ask; parent `allow`, child `deny` → deny; parent `required` → ask; child cannot widen. |
| ST-31 | SEC-1 | I, C | Inject canary secrets into config, provider error, device name, and attachment; scan every database table except `credentials`, the event log, exports, notification payloads, and logs; no canary appears. |
| ST-32 | SEC-2 | U, I | Project config with `{env:HOME}`, `{file:../../../etc/passwd}`, `{file:.env}`, `instructions: [".env"]`, `skills: [".ssh"]`, a remote model reference, a remote provider, a credentialed provider, and `shell`/`update`/`relay`/`catalog` keys: each is dropped/ignored with a diagnostic; a loopback credential-free provider survives. |
| ST-33 | SEC-3 | I | Server started with a fake credential env and a stored credential; child env dumps from shell/job/PTY/MCP contain neither the stored value nor `ARTEMIS_*`; fake user env var remains (documented). |
| ST-34 | SEC-4 | U, I | Error/panic/config-diagnostic fixtures with secrets: responses and logs redacted; no request bodies; access log omits query strings. |
| ST-35 | SEC-5 | I | Unix startup sets `RLIMIT_CORE` to 0 (read back via `Getrlimit`); documented disk-encryption assumption in README. |
| ST-36 | SEC-6 | U, I | Client registry file 0600 and contains no token; secret store receives tokens; Linux fallback file 0600 and flagged; notifications contain no token. |
| ST-37 | SEC-7 | I | Pairing code is 32 bytes, expires at 5 min, second claim fails, wrong code rate-limits, minting without auth fails. |
| ST-38 | SEC-10 | U, I | Credential store without a state database → `secret_store_unavailable`, no fallback write; a replace keeps the creation timestamp; a failed write keeps the old value. |
| ST-39 | SEC-11 | I | Cross-origin provider redirect is rejected; catalog endpoint change is held (CFG-4); project provider override of a credentialed provider is dropped. |
| ST-40 | SEC-12 | U | `/providers` baseURL redacts userinfo/query; `/config` omits `auth.value` and credential values. |
| ST-41 | AUTH-1 | I | Wrong/expired/revoked tokens → uniform 401; rate limit 429; `/health`/`/meta` only unauthenticated. |
| ST-42 | AUTH-2 | I | Pairing claim race: two claims, one wins; expired code fails; brute-force corpus hits the limiter; code storage is hashed. |
| ST-43 | AUTH-3 | I | Client rejects a mismatched fingerprint/serverID; malicious server with its own cert does not receive the token; pin mismatch is terminal. |
| ST-44 | AUTH-4 | I | Device enrollment code is one-time; new device appears in the list; revoke removes it; approval actor is the replying device. |
| ST-45 | AUTH-5 | I | Revoked token fails immediately; rotate issues a new token and invalidates the old; relay grant streams close on revoke. |
| ST-46 | AUTH-7 | I | Requests with `Origin` are rejected; WS upgrade with `Origin` fails; no CORS headers; connect-token is single-use and bound. |
| ST-47 | AUTH-8 | I | Local token file 0600 under 0700; file content never appears in argv (`ps` test); desktop reads it at connect. |
| ST-48 | RLY-1..9 | I, F | Relay test suite: ticket hash/single-use/TTL, stream and pending caps, 30 s no-progress close, wrong subprotocol/Origin, version 426, IP truncation, control-JSON fuzz, no payload logs. |
| ST-49 | TLS-1 | I | Pin verification succeeds on a normal handshake and on a resumed session; wrong pin fails both; empty `PeerCertificates` fails closed. |
| ST-50 | TLS-2/3 | I | Pin mismatch → `tls_mismatch`, no retry/fallback; re-pair replaces pin/token; removal+pair is the only link change. |
| ST-51 | TLS-4/8 | I | Server and inner relay handshakes negotiate TLS 1.3 and `http/1.1`; inner ClientHello has no SNI (capture test); no compression. |
| ST-52 | CFG-1 | U, I | Project config with `allow` rules/policies, raised limits, disabled snapshots, remote model overrides, and `shell`/`update`/`relay`/`catalog` keys: dropped or clamped; global config can allow; saved rules still work. |
| ST-53 | CFG-4 | U, I | Swap catalog fixture with changed `api` host and `env` names: effective provider endpoint/credential source unchanged, change surfaced; built-in URLs win; model metadata updates apply. |
| ST-54 | CFG-5 | I | SSRF suite from ST-24 applied to instruction/skill URL fetches; DNS pinning verified with a rebinding host. |
| ST-55 | SUP-1 | C | `go mod verify`, `govulncheck`, `go-licenses check`, `go mod tidy` drift, `gitleaks` clean; failing any blocks merge. |
| ST-56 | SUP-2/7 | C, M | Workflow audit: actions SHA-pinned, permissions read-only, no `pull_request_target`, release job protected, tags protected, CODEOWNERS covers security paths. |
| ST-57 | SUP-3/4 | C, I | Release verification job downloads the published manifest/artifacts, verifies signature/hash/size and provenance; a tampered artifact fails. |
| ST-58 | SUP-5 | C | Build fails when the models.dev snapshot digest differs from the committed pin; a matching build reproduces the digest. |
| ST-59 | UPD-1..4 | U, I | `internal/update/update_test.go` + `internal/release/release_test.go` + `cmd/artemisd/update_test.go`: manifest signature (valid, wrong key, tampered, artifact-sig-vs-manifest domain separation); kind substitution and filename traversal rejected; semver downgrade/equal refused; download hash/size/artifact-signature mismatch cleans partials and caches verified files; idle-gate pause/unpause; post-pause TOCTOU tamper discarded and unpaused; `artemisd` restart helper orders Shutdown→swap→exec and still re-execs surviving old binary on failed swap. |
| ST-60 | UPD-5 | M, U | macOS release build runs `codesign --verify --deep --strict` on the whole `.app` and packs single-root `.app` tar.gz (`releasetool pack-app`/`verify` unit-tested in `internal/release`); `install-macos.sh` re-checks SHA-256SUMS and signature. Windows Authenticode not applicable; Linux signature+checksum tests run on Linux CI. |
| ST-72 | UPD-2 | U | Unknown/mismatched public key rejected (`TestBuildAndVerifyReleaseDirCatchesTamperingAndKeyMismatch`, `TestManifestSignatureCoversEveryFieldAndIsDomainSeparated`); `.pub` mismatch with private key refused by `EnsureKeyPair`. Dual-key rotation deferred (not in scope). |
| ST-61 | DOS-1..4 | I | Header/body/entry/ratio/size caps return 413/429 or a typed error; slowloris/header flood hits timeouts; zip bomb aborts within the cap. |
| ST-62 | DOS-5 | I | Retention sweep deletes tool output >7 days, trims logs, 24 h unreferenced blobs, and legacy `index-*` snapshot staging leftovers while leaving the persistent shadow `index` intact; snapshot rows (even >7 days or beyond 50 steps) and their shadow trees remain intact and restorable with no `refs/snapshots` refs created; low-space warning fires. |
| ST-63 | DOS-6..8 | I | Provider stall triggers the idle watchdog; interrupt cancels; job/PTY/MCP caps; SSE slow consumer closes only its stream. |
| ST-64 | CLI-1/2 | I | Malicious fixture strings render inert; deep link/notification IDs validated; only http/https/mailto open with confirmation. |
| ST-65 | CLI-3/6 | I | Tampered registry pin → mismatch/re-pair; two servers with the same name keep separate stores and tokens; no cross-server reuse. |
| ST-66 | CLI-5 | I | Default notification text contains no session title/content; opt-in detail works. |
| ST-67 | DAT-1 | I | Zip-slip corpus (absolute, `..`, drive, UNC, symlink, device, reserved, nested traversal) is rejected; valid archive imports; re-import idempotent. |
| ST-68 | DAT-2 | I | Same session ID with a different body → `409 id_conflict`; identical re-import skips; partial import resumes; counters correct. |
| ST-69 | DAT-4 | U, I | Export manifest has no absolute paths or credentials; conversation canary is present (documented) and the warning is shown. |
| ST-70 | DAT-5/7 | I, U | Corrupt DB refuses to start with the backup path; newer schema refuses; parameterized-query tests and `gosec` G201/G202 pass. |
| ST-71 | WS-1 | C, I | `go.mod`/`toolchain` requires >= 1.27.2 and CI reports the patch level; Windows junction escape regression (GO-2026-6604) runs in the Windows integration job. |
| ST-73 | WS-12 | U | Latin-1 / invalid UTF-8 sequences (including maximal-subpart `E9 82` and sequences crossing 8 KiB head / 64 KiB reader boundaries) `read` as U+FFFD; `write`/`edit`/`patch` write UTF-8 U+FFFD back with BOM/CRLF preserved; multi-megabyte invalid line capture stays bounded and never splits U+FFFD; NUL anywhere and UTF-16/32 with NUL fail `binary_file` without touching bytes; model NUL input fails `content_not_text`; unchanged bytes skip `WriteDirect` (mtime unchanged). |
| ST-74 | INJ-10, CFG-1 | U, I | Memory always-on and invisible to client: `PATCH /api/v1/config` with `memoryEnabled` returns HTTP 400 `config_forbidden` (`ForbiddenKeyError`); `artemis.json(c)` `memoryEnabled` warning-dropped `config_unknown_key` with zero effect; settings navigation categories/groups have no memory entry; no `/api/v1/memory*` viewer routes (404). Real daemon model requests contain `# Memory` (byte-identical across steps) and `<untrusted-...>` index tail, while wire `GetSessionSync` messages, `store.ListMessages`, and `message.created` events contain no memory index or background tool messages (`TestMemoryHTTPConfigPatchForbiddenAndNoViewerRoutes`, `TestSettingsNavigationHasNoMemoryCategory`, `TestMemoryCannotBeDisabledByConfigOrPatch`, `TestMemoryIndexRidesTransientTailAndNeverPersists`, `TestDaemonMemoryEndToEndInjectionExtractionAndWireCleanliness`, `TestContextSnapshotMemoryRootsForRootsNotChildren`).
| ST-75 | SEC-16, WS-1 | U, I | Memory format/index/secret gates fire before permission (`Authorizer` call count 0) for bad layout, `MEMORY.md` write, secret URL/key patterns, `patch` on memory roots, and bash `>`/`>>` redirects to `MEMORY.md`; valid memory writes produce only `edit` checks (no `external_directory`). Background tool policy denies workspace writes, `task`/MCP/`patch`/unadvertised tools, recursive/globbed/outside `rm`, sensitive subdirectories, and secrets without creating permission requests or files (`TestMemoryWritePrechecksBeforePermissionAndSyncsIndex`, `TestMemoryEditAndPatchGuards`, `TestBashIndexRedirectDenyAndPostBashReconcile`, `TestSecretGateBlocksHighConfidenceSecretsOnly`, `TestExtractionToolPolicyDeniesForbiddenCallsInvisibly`, `TestHistoryBlankRetiredAndNonStringOriginAreFixed`, `TestReconcileExternalLinksModesOriginAndEmptyIndex`, `TestIsAllowedMemoryBashSortFlags`).
| ST-76 | INJ-10, DOS-10 | I | Extraction fixed 5-request cap executes 5th-turn tool calls and sends no 6th request; 1 running + latest pending replaces middle pending and worker exit/slot release is atomic; direct foreground memory write skips turn 1 and advances cursor while gate-rejected write does not; provider error and bare EOF do not advance cursor; headless suppression flag and automation turns never extract while still reading indexes; shutdown/session/workspace deletion cancels running extraction and late tool calls after cancel never write (`TestExtractionFiveTurnCapExecutesFifthTools`, `TestExtractionOneRunningAndLatestPendingOnly`, `TestExtractionSlotTransitionDoesNotLoseOrWedgeSchedules`, `TestExtractionEligibilityDirectWriteVsGateRejectAndShortProse`, `TestExtractionErrorAndBareEOFDoNotAdvanceCursor`, `TestExtractionCancellationLateToolCallsAndHeadlessAutomationSkip`, `TestSessionAndWorkspaceCleanupCancelExtraction`); real-daemon lowest-variant and maxOutputTokens<=5000 cap verified by `TestDaemonMemoryEndToEndInjectionExtractionAndWireCleanliness`. |

CI gates: ST-55..ST-58 run on every PR or nightly; ST-60 is a release checklist item; ST-48, ST-49, ST-51, ST-53, ST-67 run in the `integration` tag suite; fuzz targets run nightly for 60 s each.

## 7. Residual risks and accepted trade-offs

These are known and accepted; they are not bugs.

1. **Host tool execution is not isolated.** An approved command can read, write, exfiltrate, or damage anything the user can. The gate exists to make that decision explicit (S4, ADR-0001).
2. **Prompt injection cannot be detected reliably.** A sufficiently persuasive repository or tool result may make the model *ask* for something harmful; the user's approval is the boundary (S5).
3. **The configured provider sees prompts and workspace content.** That is the product. Users who need local-only processing use a local model; `.env`/credential-file asks and policies reduce accidental exposure.
4. **A paired device is fully trusted.** There is no RBAC in v1; revoke a device you no longer trust. A stolen unlocked device is physical access (S12).
5. **The relay sees metadata.** Self-hosting keeps it in-house; a third-party relay sees connection timing, sizes, and IPs. It never sees plaintext.
6. **At-rest data is protected by OS permissions and full-disk encryption, not by the app.** The database and workspace files are readable by the user's account.
7. **A compromised release key can sign a malicious update** until rotation is published. Key custody and dual-signing reduce the window; the threat is not eliminated.
8. **Resource limits are per-process, not cgroup-enforced.** An approved `fork` bomb can exhaust the host; S4.
9. **Repository history is workspace data.** A committed secret is readable by the agent; the sensitive-file asks protect working files, not git history.
10. **No content security policy can make a terminal safe.** OSC/DCS restrictions cover the high-value sequences, not every terminal feature.
11. **File tools decode text lossily like OpenCode V2.** Editing or overwriting a Latin-1 or otherwise invalid-UTF-8 file (without NUL) writes U+FFFD back as UTF-8 and irreversibly changes the original invalid bytes (WS-12, owner decision in alignment #16). Artemis treats this as V2 lossy replacement, not safe encoding conversion.
12. **Uncooperative tool goroutines cannot be force-killed in Go.** After `ToolCancelGrace` (default 250ms, ADR-0032) the runtime commits `tool.failed(outcome_unknown)` and may close `execution.interrupted` while the underlying `Run` goroutine is still executing and could still perform external side effects. It is never reported as safely aborted: the durable result explicitly says side effects are unknown, late results are discarded (never written over the committed terminal), and `Runtime.RunningAbandonedTools()` keeps a live count until each goroutine exits. Built-in shell/MCP tools still perform their own process-group/MCP cancellation inside this grace.

## 8. Ticket amendments

The following are binding amendments to already-locked tickets. They are recorded here because #21 is the security source of truth; the owning ticket is closed, so this section is the delta the implementation reads.

### #7 Protocol v1

- Device tokens: 32 bytes, base64url, SHA-256 stored, constant-time compare, per-device rate limit, rotation endpoint already present.
- Pairing codes: 32 bytes, 5-minute TTL, single-use atomic claim, hashed at rest, per-IP/per-code rate limits and lockout.
- Reject any request with an `Origin` header on the API and any WebSocket upgrade with a non-empty `Origin`; send no CORS headers; tokens only in `Authorization`, never query strings.
- Fingerprint canonical form: `sha256:` + lowercase hex of the DER certificate; strict parse; constant-time compare.
- `GET /meta` and `/health` remain the only unauthenticated endpoints; both rate-limited and detail-free beyond versions/capabilities/serverID/name/fingerprint.
- Add security events (S11) to the logging contract; no bodies, no query strings, no secrets.

### #8 Runtime

- All child processes (shell, jobs, PTY, stdio MCP) use the sanitized environment builder from SH-3 and their own process group; Linux sets `PR_SET_CHILD_SUBREAPER`.
- Internal git runs through the hardened environment (WS-7); worktree population uses `--no-checkout` + `checkout-index`; `.worktreeinclude` is confined to git-ignored regular files (no on-card manifest caption).
- State-dir permissions: directory 0700, files 0600; verify at startup and correct/warn.
- DoS limits from §4.10 remain as locked; no change to the numbers.

### #9 Agent loop

- Tool results and file contents inserted into model context are wrapped as untrusted data with a per-turn nonce; the wrapper cannot be closed by content (INJ-1).
- No auto-answer path, including compaction/subagent/title agents (SH-10).
- Subagent permission intersection remains as #9/#10 locked (INJ-9).

### #10 Permissions

- Built-in sensitive-path asks (both `read` and `edit`), appended before the `.env.example` allows: `.env*` (existing), `.ssh/*`, `*/.ssh/*`, `.gnupg/*`, `*/.gnupg/*`, `.aws/*`, `*/.aws/*`, `.azure/*`, `*/.azure/*`, `.config/gcloud/*`, `*/.config/gcloud/*`, `.kube/config`, `*/.kube/config`, `.docker/config.json`, `*/.docker/config.json`, `.netrc`, `*/.netrc`, `.npmrc`, `*/.npmrc`, `.pypirc`, `*/.pypirc`, `.git-credentials`, `*/.git-credentials`, `.git/config`, `*/.git/config`, `.envrc`, `*/.envrc`, `*credentials.json`, `*service-account*.json`, `*.tfvars`, `*.tfstate`, `*.p8`, `*id_rsa*`, `*id_ed25519*`, `*id_ecdsa*`, `*id_dsa*`, `*.pem`, `*.key`, `*.p12`, `*.pfx`, `*.jks`, `*.keystore`, `*.kdbx`, `*.age`.
- Shell approval flow matches OpenCode (ADR-0016): one source-shaped resource per simple command including redirections, OpenCode ARITY save patterns for every command, external checks only for `cd` targets plus the workdir, no read-path inference, no wrapper unwrapping, no dynamic-path wildcard, and a parse failure fails the call instead of asking.
- Project-scoped tighten-only rule from ADR-0002: `allow` entries in project-sourced `permissions`, `policies`, and `agents.*.permissions` are dropped with `config_project_scope_violation`; project `policies` may only deny.
- Add a `reason: "sensitive_file"` to permission requests whose only trigger is the built-in sensitive list, so the UI can explain the ask (file tools only; shell does not infer reads).
- `always` saves the request's whole save list, workspace-scoped; external-directory saves use the enclosing project root. After `always`, other open requests in the session that now allow resolve; a `reject` rejects them with the same feedback.

### #11 Storage

- State-dir and file modes as §4.4; `RLIMIT_CORE=0` on Unix; backups 0600; provider and MCP credentials live only in the `credentials` table (ADR-0013), never in events, exports, or logs.
- Import/export zip hygiene (DAT-1): `os.Root`, `filepath.IsLocal`, reject symlinks/devices/reserved names, 10k entries, 250 MiB uncompressed, 2 MiB NDJSON lines, ratio check.
- `blobs`/`attachments`/`tool-output` paths are hash/ID-only; never user filenames.
- Pending permissions/questions remain memory-only; no audit table; security events go to the structured log.

### #12 Providers

- Catalog pinning (CFG-4): the embedded snapshot fixes provider baseURL host and credential env names; runtime refresh cannot change them without explicit user adoption; built-in URLs win for the major providers.
- Cross-origin redirects rejected; provider error bodies sanitized, truncated, and never logged at info; `GET /providers` redacts baseURL userinfo/query and never returns credential values.
- `tls.insecureSkipVerify` remains global-only and loudly logged; custom CA/mTLS key files are permission-checked.

### #13 Config and secrets

- Project scope tighten-only (ADR-0002) and the global-only key list: `shell`, `update`, `secrets`, `server`, `relay`, `catalog`, credentialed/remote `providers`, `worktree.root` (use the workspace setting), and project MCP `env`/credentials/headers.
- Project config is literal-only: both `{env:}` and `{file:}` are rejected (a tightening of #13's confined-`{file:}` rule); project `instructions`/`skills` paths and globs that resolve to the built-in sensitive-file list are dropped with a diagnostic; project instruction/skill URLs follow CFG-5 (HTTPS, public IP, DNS-pinned, redirect-revalidated, capped); OpenCode import drops project substitutions with a diagnostic.
- Project config may not override `model`, `agents.*.model`, or `commands.*.model` to a remote provider; a remote model reference is dropped with a diagnostic and the inherited global/session model applies. A loopback provider reference is allowed. Project config can still select among loopback models and set non-egress generation options.
- Diagnostics redact values; `GET /config`/`GET /providers` exclude secrets; `PATCH /config` keeps its narrow allowlist.
- Credential store: the state database's `credentials` table only (ADR-0013), plaintext at rest, 0600 inside the 0700 state directory; no keychain, age file, or passphrase; write-only API; state-dir modes checked.

### #14 Client core

- Pin verification on every handshake, including resumed sessions; canonical `sha256:` hex; pin mismatch terminal (TLS-1/2/9).
- Registry 0600/atomic and token-free; tokens/relay tickets/remembered enrollment keys in the client `TokenStore` (desktop private 0600 `secrets.json` with zero keychain calls, mobile `mygo.Secrets`; ADR-0029).
- Default notification text generic; no conversation content; opt-in detail (CLI-5).
- No conversation persistence; no offline prompt queue (unchanged); redacted client logs.

### #15 / #16 UI

- Approval surface shows the exact command and canonical path, never a summary; control/bidi characters escaped; `required` badge; proposed `always` patterns; `sensitive_file` reason explained (INJ-6, SH-10).
- Markdown/transcript rendering: no raw HTML/script; external links require confirmation; no auto-fetch of remote images; ANSI stripped outside the terminal view (INJ-6).
- Terminal widget: OSC 52/OSC 8 policy, unknown sequence stripping, link confirmation (INJ-7).
- Notification privacy default; secret-entry screens never echo values; device list with revoke and last-seen (SEC-6, AUTH-4).

### #17 Relay

- Formal relay threat model is §4.6; keep the locked limits, no payload/ticket logs, truncated IPs, metrics without relayID/grant labels, no SNI on the inner handshake (TLS-8).
- Ticket storage: hashes only, constant-time compare; pairing grant revocation with `closeStreams:false`; device revocation with `closeStreams:true`.
- Relay certificate rotation must not require re-pairing (outer leg is CA-trusted); inner pin is the integrity boundary.

### #18 Packaging, distribution, and upgrade

- Shipped local release pipeline: `make release-files TAG=vX.Y.Z` builds on the local tagged checkout and self-verifies with `releasetool verify` (Ed25519 manifest signature, artifact SHA-256 + raw-digest signature, macOS single-root `.app` archive); `make release TAG=vX.Y.Z` uploads to GitHub Releases as a draft (binaries first, `artemis-release.json` + `.sig` last) and publishes only after upload completes; published releases are never overwritten.
- Update signing and verification per UPD-1..8 as amended above: Ed25519 canonical JSON manifest with domain-separated detached `.sig`, `key_id` identifier, 0600 local offline key custody (dual-sign rotation and CI provenance/SBOM remain future hardening items), strict SemVer downgrade refusal, idle-gated Linux atomic rename + `.previous` + same-PID `syscall.Exec`, macOS whole-bundle MyGo exit-swap, Android cert-matched system package installer.
- Mobile updates are side-loaded self-updates verified by Artemis's signed manifest and Android's package signature checks (outside Play Store); updates never flow through the relay; no relay self-update.
- Security-relevant release checklist in `docs/release.md` (key custody/backup, keystore backup, codesign verification, SHA256SUMS + manifest verification before publish).

### #19 Performance

- Security controls are not perf-gated: no disabling pin verification, redaction, path checks, or signature checks to hit a budget. Measure the cost of the jail, scanner, redaction, and verification and include them in the baseline.

### #20 Engineering skeleton

- Raise the Go pin to the latest 1.27.x patch and require >= 1.27.2 (GO-2026-6604 / CVE-2026-56857); CI sets `GOTOOLCHAIN=local` and `setup-go` reads `go.mod`.
- Add `SECURITY.md` (private vulnerability reporting, supported versions, disclosure window) and repository security settings (Dependabot alerts, secret scanning where available).
- Supply-chain gates: SHA-pinned actions or a workflow lockfile, least-privilege workflows, `actions/attest@v4` provenance, CycloneDX SBOM, `go version -m`, CODEOWNERS on security-sensitive paths (SUP-2..4).

### #22 MCP, attachments, shell search, todo

- MCP trust requirements (INJ-2, CFG-3): project-declared servers auto-connect by default (the former startup enable gate was superseded by OpenCode V2 alignment #25, user decision 2026-12-25); target-change pin/rule invalidation; tool definition pinning; annotations untrusted; every call asks by default; no credential/token passthrough; sanitized env for stdio; output/time caps; tool-name safe mapping.
- Follow the MCP security best practices: never treat a session/state handle as authentication; never accept or forward a token issued for another service; validate every tool result as untrusted; per-server disable switches and tool-call consent. Remote MCP only over HTTPS to public hosts with the CFG-5 SSRF rules; credentials only from the global store. OAuth remains out of scope in v1.
- Attachments: MIME/disposition/preview rules (INJ-4, DAT-6); no inline HTML/SVG.

### #23 Mobile spike

- Mobile keeps tokens in the platform keystore, has no local server, no push, no conversation persistence; notification privacy default; no relay ticket in the registry.

### #24 Core tools

- Tool argument validation for every tool; file tools use the jail; `shell` uses the scanner and environment builder; `question`/`todo`/`skill` permission touchpoints as #10; untrusted-content delimiters for file/tool output; attachment/read size caps.
- No tool may create symlinks or hardlinks.

### #25 Desktop spike

- Managed server handshake: loopback bind, local token file 0600, pinned fingerprint obtained from the spawned server (state/token handshake), never from argv or a fixed port assumption; single-instance lock.
- Desktop never stores provider credentials; secret entry goes to the server API.

### #26 Public SDK

- The public `protocol/` and `sdk/` surfaces expose no secrets, no credential values, no server-side internals; error types are typed and redacted; the SDK does not add an auto-approve or unauthenticated path.

### Alignment item #16 Lossy UTF-8 file tools (V2 parity)

Alignment item #16 here is the V2-alignment checklist item, not GitHub issue #16. It amends the file-tool encoding rules in #24 / ADR-0006's descendants:

- `read` and existing-file reads in `write`/`edit`/`patch` decode non-NUL text lossily with WHATWG `TextDecoder` replacement semantics (U+FFFD per maximal ill-formed subsequence), matching `read-filesystem.ts` (`new TextDecoder().decode`) and `file-mutation.ts` (`Bom.decodeBytes`). There is no encoding transcoding and no `unsupported_encoding` error.
- NUL in an existing file (in head, later in a read line, or anywhere in a mutated file) still classifies it as binary (`binary_file`); typical UTF-16/UTF-32 files contain NUL and are refused this way rather than transcoded. Media sniffing, directory/non-regular refusals, model-input NUL refusals (`content_not_text`), permissions, `read_only_root`, `PathLocks`, and `os.Root` direct-write rules are unchanged.
- Accepted residual (WS-12, user explicitly chose lossy V2 behavior): a mutation that changes file bytes writes UTF-8 back, irreversibly replacing original invalid bytes with U+FFFD. Outputs whose encoded bytes equal the on-disk bytes skip `WriteDirect` so no-ops do not rewrite files or change mtime.
- Verified by `internal/tool/lossy_test.go`, `internal/tool/lossy_internal_test.go`, and `TestReadRefusesNULAndBinaryContent` (ST-73).

### Alignment item #17 Lazy AGENTS.md on read (V2 parity)

Alignment item #17 here is the V2-alignment checklist item, not GitHub issue #17 (`relay`): it amends the eager intermediate-instruction discovery of #9 in `core-tools.md` §2.6 / §10.

- Initial instructions preload global plus workspace/session root instruction files only (skipping intermediate directories); lazy discovery on a successful `read` collects only `AGENTS.md` from a file's parent or a listed directory up to the current Session root exclusive. External targets (`external_directory` boundary) are skipped, failed reads inject nothing, and discovery stops before the Session root, so neither external paths nor sibling directories above the Session root are scanned.
- Repository `AGENTS.md` content remains untrusted (INJ-1): lazy bodies are wrapped in nonce-tagged `<untrusted-…>` delimiters, capped at 8 KiB per file at a line boundary, and read through `pathjail.Document` with `permission.SensitivePath` on both lexical and canonical paths (so an `AGENTS.md` symlink into `.env` or key material is refused). Lazy loading only appends conversation messages and never changes permissions, policies, or config; project tighten-only posture (CFG-1, ADR-0002) is unchanged.

### ADR-0019 Loopback-only pprof debug listener

- `artemisd` gains an opt-in debug listener (`--pprof-listen` / `daemon.Options.PProfListen`, env default `ARTEMIS_PPROF_LISTEN`; desktop forwards non-blank `ARTEMIS_PPROF_LISTEN` as `--pprof-listen` to its managed Server), governed by [ADR-0019](../adr/0019-pprof-on-an-opt-in-loopback-listener.md). It serves standard `net/http/pprof` handlers on a separate plaintext socket bound strictly to a loopback IP. The development `make run` target defaults `ARTEMIS_PPROF_LISTEN` to `127.0.0.1:6060` (override with `ARTEMIS_PPROF_LISTEN=...`, disable with an empty value); `artemisd`/`Artemis` binaries and normal bundle launches remain off by default.
- S6, AUTH-1, and AUTH-6's "only unauthenticated reads are `/health` and `/meta`" now state explicitly that they govern the API listener. The API listener, `Server.Handler()`, the OpenAPI schema, `sdk`, `sdk/server`, and relay streams expose no pprof routes (AUTH-12).
- Project and global config files cannot enable pprof, so neither repository content nor a model tool call can turn it on. Enabling it requires launching the binary (or the desktop app) with an explicit environment or flag by the operator (S3, ADR-0002).
- Verification: external tests in `internal/daemon/pprof_test.go` (default-off absence on listener and `Handler()`, real heap/CPU/goroutine/trace parsing, non-loopback refusal with state-lock release, `DefaultServeMux` canary isolation, Origin/Sec-Fetch-Site/Host and method/seconds bounds, prompt shutdown of in-flight profiles) and CLI tests in `cmd/artemisd/main_test.go` and `cmd/artemis/main_test.go`.

### ADR-0030 Opt-in runtime telemetry and Prometheus metrics listener (2026-12-29)

- **Listener surface (AUTH-12 rules extended to `/metrics`)**: `daemon.Options.MetricsListen` (`--metrics-listen` / `ARTEMIS_METRICS_LISTEN` on `artemisd`, forwarded by desktop only when `ARTEMIS_METRICS_LISTEN` is non-blank) opens a separate plaintext HTTP listener bound strictly to a loopback IP (`IsLoopback()` checked after bind; wildcards/empty hosts refused). It serves `GET /metrics` only on its own `ServeMux` with `pprofLoopbackGuard` (`Origin` -> 403, non-same-origin `Sec-Fetch-Site` -> 403, non-loopback `Host` -> 403), 10s `ReadHeaderTimeout`, 64 KiB header/body caps, and `BaseContext` = daemon `rootCtx`. It is never mounted on `Server.Handler()`, `http.DefaultServeMux`, OpenAPI/`protocol/`, `sdk`, `sdk/server`, or relay. Off by default; project and global config files cannot enable it (ADR-0002; tested). Governed by [ADR-0030](../adr/0030-runtime-observability-opt-in-and-label-allowlists.md).
- **File sink (SEC-1/SEC-15, S10)**: `--telemetry-spans-file` / `ARTEMIS_TELEMETRY_SPANS_FILE` is CLI/env-only (never config, never SDK options) and uses `Lstat` before `OpenFile` to reject non-regular files and symlinks (FIFOs/devices cannot block `O_WRONLY` open or redirect output), verifies `fstat` regular file, and enforces `0600`. It appends JSONL batches on one background worker only, never on execution threads.
- **Bounded resources and failure isolation (S10, DOS)**: telemetry uses a `maxActiveSpans` cap (default 4096, `capacity` drop counter), a fixed-capacity non-blocking producer queue (default 2048, `queue_full` drop counter, channel never closed), a 32-attribute/span cap with value-length caps, and `abandoned`/`export.errors` self-counters always tracked. Exporter `ExportSpans` runs on one worker goroutine with per-batch timeout and `recover`; exporter errors, panics, or a ctx-ignoring hang affect at most that one worker and never block `Span.End` or alter execution results. `Recorder.Shutdown` is bounded by caller `ctx`, and `daemon.Shutdown` flushes only daemon-owned telemetry after runtime shutdown with best-effort warnings — telemetry failure or timeout never changes daemon shutdown's result. Caller-injected `agent.Options.Telemetry` is never closed by daemon and cannot be overridden by `TelemetrySpansFile`.
- **Zero overhead when disabled**: nil `agent.Options.Telemetry` performs a single nil check before `time.Now()` or allocation (`AllocsPerRun == 0` tested) and spawns no goroutines, timers, queues, or listeners; per-execution phase state lives in context/actor lifetime and leaves no idle-session maps.
- **Verification**: external tests in `internal/telemetry` (label/attr allowlists, secret/session/toolCall ID canary scans, cardinality bound under 500 distinct values, nil/closed `AllocsPerRun == 0`, error/panic/hung-exporter isolation, capacity drops, abandoned-on-shutdown once semantics, `Flush` FIFO barrier, `0600`/symlink/FIFO file guards), `internal/daemon/metrics_test.go` (loopback/method/route/browser guards, API/`DefaultServeMux` isolation, non-loopback/busy-port/directory failure cleanup and state-lock release, config cannot enable, real prompt scrape with no session ID label, JSONL flush on shutdown, caller-owned recorder lifecycle), and `cmd/artemis/main_test.go` (`debugSpawnArgs` separate argv elements).

### ADR-0032 Bounded tool cancellation grace and outcome_unknown (2026-12-29)

- **Cancellation contract is not a sandbox kill (S4 / ADR-0001)**: tool cancellation remains cooperative via context. After `agent.Options.ToolCancelGrace` (default 250ms, Go `Options` only — never a `internal/config` key per ADR-0002) the runtime writes a paired durable `tool.failed` with `error.type = "outcome_unknown"` rather than `"aborted"`, so neither the user nor the model is told side effects stopped when they may not have. Late goroutine results cannot write a second durable terminal because per-slot commit and grace close are serialized under `slot.mu` (and `ToolExchanges` replay is therefore never flipped from error back to success). See [ADR-0032](../adr/0032-bounded-tool-cancel-grace-and-outcome-unknown.md).
- **Resource/availability posture (S10)**: execution terminal and durable claim release are now bounded by grace even when a tool `Run` ignores ctx (previously unbounded `wg.Wait()` could exceed daemon's shutdown budget and leave running executions without terminal records). Straggler goroutines stay counted in `Runtime.RunningAbandonedTools()` until they exit and cannot touch `store` afterwards.

### ADR-0027 / ADR-0028 SSH bootstrap and controlled relay self-enrollment (2026-12-27, user decisions)

- Adds a **user-initiated client management-plane** capability in `clientcore` (ADR-0027). It is distinct from §3.1 boundary 4 ("HTTP handler → permission engine → tool layer") which governs **model tool calls**: no model tool, hook, project config or repository content can invoke SSH bootstrap, and it needs no server-side permission action. The trust boundaries touched are client UI → clientcore → remote SSH server and client → relay HTTPS enrollment POST. Only explicit Servers UI form submission and per-prompt user buttons (host key trust, overwrite vs keep, keyboard-interactive answers, relay choice) advance the task.
- **S7 local root of trust for pairing** is extended to include **user-authenticated SSH session access to the host**, which lets the client read `<state>/local-token` and call `POST /api/v1/pair` over a loopback **pinned-TLS** connection tunneled inside SSH (`direct-tcpip`). This is local access exercised through an encrypted SSH login the user explicitly supplied and authorized, not an unauthenticated network claim path; `/api/v1/pair/claim` remains single-use/rate-limited/pinned, and no other unauthenticated API state-changing routes are added on the Artemis Server.
- **S1/S6/SEC-6 scope** is unchanged for Artemis tokens: SSH credentials and relay enrollment keys are never persisted by Artemis (memory-only, S1 redaction). Persisted client additions are limited to public SSH host keys in 0600 `ssh_known_hosts.json` and signed release binaries in a 0700 cache dir. The server-side relay persistence added by ADR-0028 contains only `relay_id`/`name`/`token_hash` records (no raw tokens, no DB, no payloads), and adds new threat row RLY-10. Section 4.13 lists SSH-1..SSH-7.
- Verification is tied to the test suites named in ADR-0027/0028 and Section 4.13 invariants, including wire-level proof that password auth count is 0 before host-key confirmation and on host-key change, Darwin refusal with zero remote writes on a real window, and full firewall→enroll→hot relay stanza→relay claim flow against real daemon and relay instances.

## 9. Sources

Prior decisions: charter [#1](https://github.com/ijkzen/artemis/issues/1); protocol [#7](https://github.com/ijkzen/artemis/issues/7); runtime [#8](https://github.com/ijkzen/artemis/issues/8); agent loop [#9](https://github.com/ijkzen/artemis/issues/9); permissions [#10](https://github.com/ijkzen/artemis/issues/10); storage [#11](https://github.com/ijkzen/artemis/issues/11); providers [#12](https://github.com/ijkzen/artemis/issues/12); config [#13](https://github.com/ijkzen/artemis/issues/13); client core [#14](https://github.com/ijkzen/artemis/issues/14); relay [#17](https://github.com/ijkzen/artemis/issues/17); skeleton [#20](https://github.com/ijkzen/artemis/issues/20).

Platform and language facts (verified 2026-12-04):

- Go `os.Root`: `go doc os.Root` on Go 1.27.3; `$GOROOT/src/os/root_openat.go`, `root_unix.go`, `root_windows.go`; https://pkg.go.dev/os#Root. Confirmed: component-wise `openat` + `O_NOFOLLOW` on Unix (not `openat2`), handle-based on Windows, follows only in-root relative symlinks, rejects absolute symlinks and Windows reserved names, does not block bind mounts or `/proc`, documents the Unix `Chmod`/`Chown`/`Chtimes` race, and has no `ReadDir`/`Truncate` (use `Root.FS()` and temp+rename).
- GO-2026-6604 / CVE-2026-56857: Windows junction escape in `Root.Mkdir`/`MkdirAll`, fixed in Go 1.26.9 and 1.27.2; https://pkg.go.dev/vuln/GO-2026-6604
- `path/filepath.IsLocal` (Go 1.20+): purely lexical; rejects absolute, empty, `..`-escaping, and Windows reserved names; does not account for symlinks; https://pkg.go.dev/path/filepath#IsLocal
- `archive/zip`: raw entry names are not automatically validated; `ErrInsecurePath` is gated by `GODEBUG=zipinsecurepath=0`; symlink entries are not interpreted; https://pkg.go.dev/archive/zip
- `openat2(2)` `RESOLVE_BENEATH`/`RESOLVE_NO_SYMLINKS`/`RESOLVE_NO_MAGICLINKS`, Linux 5.6+: https://man7.org/linux/man-pages/man2/openat2.2.html ; `golang.org/x/sys/unix.Openat2`
- `crypto/tls`: `VerifyConnection` runs on all handshakes including resumptions; `PeerCertificates` is populated on resumption; `VerifyPeerCertificate` is not called on resumed connections; https://pkg.go.dev/crypto/tls#Config.VerifyConnection and `$GOROOT/src/crypto/tls/handshake_client.go`
- `net/netip`: `IsPrivate` is explicitly not a security property; `Dialer.Control` receives the resolved peer for every candidate address; https://pkg.go.dev/net/netip#Addr and https://pkg.go.dev/net#Dialer.Control
- OWASP SSRF Prevention Cheat Sheet (explicit CIDR ranges, DNS pinning, redirect validation, proxy bypass): https://cheatsheetseries.owasp.org/cheatsheets/Server_Side_Request_Forgery_Prevention_Cheat_Sheet.html

Threat guidance:

- OWASP Top 10 for LLM Applications 2026, LLM01 Prompt Injection and LLM06 Excessive Agency: https://genai.owasp.org/top-10-for-llm-applications-2026/
- OWASP Top 10 for Agentic Applications 2026 (ASI01 goal hijack, ASI02 tool misuse, ASI03 identity/privilege abuse, ASI05 unexpected code execution): https://genai.owasp.org/top-10-for-agentic-applications-2026/
- OWASP MCP Top 10 (2025), especially MCP03 Tool Poisoning and MCP04 Supply Chain: https://owasp.org/www-project-mcp-top-10/
- Model Context Protocol security best practices (2026-07-28): no token passthrough, no session ID as authentication, confused-deputy and SSRF guidance: https://modelcontextprotocol.io/docs/2026-07-28/tutorials/security/security_best_practices
- MCP tool annotations are untrusted: https://modelcontextprotocol.io/specification/2026-07-28/server/tools
- Prompt-injection framing, lethal trifecta: https://simonwillison.net/2025/Jun/16/the-lethal-trifecta/

Implementation references:

- Git configuration environment (`GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_n`, `GIT_CONFIG_VALUE_n`) and `git config --file --list -z --includes`: https://git-scm.com/docs/git#Documentation/git.txt-codeGITCONFIGCOUNTcode and https://git-scm.com/docs/git-config
- `git worktree add --no-checkout` and `git checkout-index`: https://git-scm.com/docs/git-worktree and https://git-scm.com/docs/git-checkout-index
- minisign: https://jedisct1.github.io/minisign/ ; Go implementation `aead.dev/minisign`: https://pkg.go.dev/aead.dev/minisign
- TUF 1.0.37 and `go-tuf` v2: https://theupdateframework.github.io/specification/latest/ and https://pkg.go.dev/github.com/theupdateframework/go-tuf/v2
- `minio/selfupdate` atomic-replace caveats: https://pkg.go.dev/github.com/minio/selfupdate
- SLSA v1.2 and GitHub artifact attestations (SLSA Build L2; `actions/attest@v4`): https://slsa.dev/spec/ and https://docs.github.com/en/actions/concepts/security/artifact-attestations
- GitHub Actions hardening: https://docs.github.com/en/actions/security-for-github-actions/security-guides/security-hardening-for-github-actions
- CycloneDX Go SBOM: https://github.com/CycloneDX/cyclonedx-gomod
- macOS notarization and Windows Authenticode: https://developer.apple.com/documentation/security/notarizing-macos-software-before-distribution and https://learn.microsoft.com/en-us/windows/win32/seccrypto/cryptography-tools

Leading-agent security models (checked 2026-12-04):

- Claude Code security, permissions, sandboxing, environment variables, MCP, setup: https://code.claude.com/docs/en/security , https://code.claude.com/docs/en/permissions , https://code.claude.com/docs/en/sandboxing , https://code.claude.com/docs/en/env-vars , https://code.claude.com/docs/en/mcp , https://code.claude.com/docs/en/setup
- Codex agent approvals/sandboxing, MCP, config: https://developers.openai.com/codex/agent-approvals-security , https://developers.openai.com/codex/sandboxing , https://developers.openai.com/codex/mcp
- Cursor agent security and run modes: https://cursor.com/docs/agent/security , https://cursor.com/docs/agent/security/run-modes
- Gemini CLI sandbox and trusted folders: https://geminicli.com/docs/cli/sandbox/ , https://github.com/google-gemini/gemini-cli/blob/main/docs/cli/trusted-folders.md
- OpenCode V2 local checkout `b020f1018b`: `SECURITY.md`, `services/www/src/docs/content/permissions.mdx`, `policies.mdx`, `packages/core/src/credential/sql.ts`, `packages/server/src/auth.ts`; prior decisions in [#10](https://github.com/ijkzen/artemis/issues/10), [#22](https://github.com/ijkzen/artemis/issues/22).

Relay and transport prior art (Tailscale DERP, VS Code Remote Tunnels, Cloudflare Tunnel, smux, coder/websocket) is recorded in [#17](https://github.com/ijkzen/artemis/issues/17).
