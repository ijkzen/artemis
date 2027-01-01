# Artemis

Server–Client 模式的代码 Agent：常驻 Server（agent-runtime、工作区、会话）+ MyGo 桌面/移动客户端 + 中继。

## Overview

- One Go module (Go 1.27.x, `GOTOOLCHAIN=auto`), built with `CGO_ENABLED=0` for macOS, Linux, and Windows.
- Binaries: `cmd/artemisd` (server), `cmd/artemis` (desktop client), `cmd/artemis-relay` (relay).
- The server exposes an HTTP/SSE API over a durable event log; both client shells sit on shared client state.
- `make check` is the local gate: snapshot digest, generated-code drift, gofmt, lint, the copy/layout guards, build, and every test under `-race`. The test gate shards every suite whose fresh run exceeds ~15s (ui, mobileui, daemon, state, `sdk/server`, agent — counts in the Makefile's `TEST_SHARDED`) through a bounded pool of `SHARD_JOBS` `go test` processes and leaves the Go test cache on, so an unchanged package is skipped; `make test` runs unsharded fresh `go test` with `-shuffle=on -count=1`, and `make test-fresh` runs that same fresh shuffled `-race` command through the sharded runner. CI uses the same `scripts/test-fast.sh` runner for both tiers (identical package/test set, never drops tests): ordinary branch pushes and PRs run a fast single-Ubuntu gate (lint/vet/fmt/gen/i18n/designlint/licenses/vulncheck + cross-build + sharded non-`-race` `-count=1` tests with `SHARD_JOBS=4`); tag pushes (`v*`) and manual `workflow_dispatch` runs with `full=true` run the full three-OS `-race -shuffle=on -count=1` matrix through `scripts/test-fast.sh` with `SHARD_JOBS=4`, fanning out across parallel GitHub-hosted runners (`matrix.include` `JOB_SHARD` slices: 4 Ubuntu, 4 Windows, 4 macOS on `macos-15` to avoid `macos-26` runner queues), with heavy shards split evenly and remaining packages label-hashed across `JOB_SHARD` in `scripts/test-fast.sh`, and dynamic `mkdir`-claim work stealing inside each runner; `Cross-build` also runs as a 6-target parallel matrix. `make check-ci` runs those static gates plus cross-OS vet/test compilation (`make check-cross`) and `make test-fresh` locally before pushing.
- The Makefile exports `GODEBUG=goindex=0`: on go1.27.x the module index intermittently serves stale file identities, so the test cache can report a dirty package as `(cached)` (upstream golang/go#83477). Bare `go test` outside make does not get this and can lie; if a green run looks too fast, suspect it or run `GODEBUG=goindex=0 go test -count=1 ./<pkg>`.

## Code map

| Path | Owns |
| --- | --- |
| `internal/daemon` | Server composition root and HTTP/SSE API; `cmd/artemisd` and `sdk/server` start this same path |
| `internal/agent` | Session runtime: admission scheduling, agent loop, crash recovery; one execution per session, event-driven (no polling) |
| `internal/telemetry` | Opt-in runtime span/metric recorder: label/attribute allowlists, bounded non-blocking queue, best-effort JSONL exporter; nil recorder is zero-alloc |
| `internal/state` | State directory: SQLite event log, blobs, single-instance lock (0700 dirs / 0600 files) |
| `internal/clientkit` | Shared client transport, handshake, reconnect/backoff, SSE fan-out |
| `internal/clientcore` | Server registry, token store, projections, revisions above `clientkit` |
| `internal/clientui` | Artemis design system shared by both shells |
| `internal/ui`, `internal/mobileui` | Desktop and mobile shells |
| `internal/tool`, `internal/permission`, `internal/config` | Core tools plus subagents/todo, permission gate, layered config |
| `protocol/` | ogen output from `api/openapi.yaml`, plus the hand-written event decoder, version constants, and `protocol/relay` |
| `sdk/` | Public Go facade (`sdk` client, `sdk/server` embed) |

## Commands

```sh
make check        # local gate (also builds); parallel, sharded, cache-aware
make check-ci     # pre-push gate: static gates + check-cross + test-fresh
make check-cross  # cross vet + compile test binaries for darwin/linux/windows
make test-fresh   # sharded fresh go test -race -shuffle=on -count=1
make test         # fresh full suite: i18n guard + unsharded go test -race -shuffle=on -count=1
make test-fast    # the gate check runs: same tests, sharded + test cache
make bench        # runtime microbenchmarks without -race (BENCH/BENCHTIME/BENCH_COUNT/BENCH_PKG overridable; not in make check)
make test-i18n    # UI text catalog guard + MyGo catalog checker
make test-e2e     # macOS real-window desktop and mobile e2e via MyGo Automation (manual, macOS desktop session; E2E_PARALLEL caps concurrency)
make designlint    # static design-spec check: spacing/colors/type scale/shared insets
make lint         # vet + golangci-lint (includes depguard)
make gen          # regenerate protocol/oas_*.go after editing api/openapi.yaml
make build        # bin/artemisd, bin/artemis, bin/artemis-relay
make app          # assemble the macOS bundle under dist/<goos>-<goarch>
make run          # rebuild and open the bundle (quits a running copy first; managed Server pprof at 127.0.0.1:6060 by default — override or pass ARTEMIS_PPROF_LISTEN= to disable)
make vulncheck
make licenses    # linked-module license allowlist
```

Focused test: `go test -race -count=1 ./internal/daemon/ -run 'TestName'`.

## Architecture rules

Enforced by `depguard` in `make lint`:

- Dependency direction is UI → clientcore → protocol. `internal/ui` and `internal/mobileui` must not import `protocol` directly.
- `clientcore` must not import MyGo or either shell; `clientkit` is the lower layer and must not import `clientcore`, `daemon`, `ui`, `sdk`, or MyGo.
- `protocol/` must not import `internal/...`; `internal/...` must not import `sdk`; `sdk` must not import UI, MyGo, or `daemon`.
- Both shells use MyGo v0.11.1 standard `ui`/`ui/mobile` only — no third-party UI library (ADR-0007). Shared widgets belong in `internal/clientui`; shells own navigation, platform adapters, and app state.
- `sdk` is the stability-promised facade; the ogen-generated `protocol.Client`/`Handler`, reachable through `Client.API()`, is a low-level escape hatch with no stability promise (ADR-0008).
- Wire/schema changes start in `api/openapi.yaml` and `docs/spec/`; regenerate rather than hand-editing generated files.

## Conventions

- Use `GLOSSARY.md` vocabulary. Read `docs/adr/` and `docs/security/threat-model.md` before touching permissions, config, filesystem paths, providers, or updates.
- Security posture: the permission gate is not a sandbox (ADR-0001). Project config may only tighten security and never turns `ask`/`deny` into `allow` (ADR-0002). Credentials must not reach model context or child environments; provider and MCP credentials live in the state database's `credentials` table in plaintext (ADR-0013), so never log, export, or copy a value.
- Persistent memory is an always-on, server-only feature (ADR-0042, `docs/spec/memory.md`): **never add a config/env/API/UI off-switch or `memoryEnabled` key, never add a memory viewer/settings UI or viewer API, and never persist indexes as `message.created` messages** (clients render user messages as bubbles). It uses three plain-Markdown roots under `<state.Dir>/memories/{user,host,projects/...}/memory/`, system-generated `MEMORY.md` per root (write/edit rejection, patch refusal, bash redirect deny, per-root mutex before `PathLocks`), high-confidence secret rejection, transient tail `<untrusted-<nonce>>` index reminders on requests, and a 5-model-request background extraction loop on successful interactive root turns only (headless `artemisd run` and Automation read indexes but never auto-extract).
- Blind file writes follow OpenCode V2 (ADR-0006 superseded 2026-12-25, #15): `write`/`edit`/`patch` never require a prior `read` and never emit `read_before_write` or `file_changed`. `write` overwrites directly; `edit`/`patch` read only to match/derive and re-match the latest file under `PathLocks` after approval waits, failing with `old_string_not_found`/`old_string_not_unique` or `patch_verification_failed`. `PathLocks`, `os.Root`, permission checks, `read_only_root`, non-regular refusals, direct `WriteDirect` handle fstat/Chmod/Truncate, and BOM/CRLF rules still apply. File text tools also follow V2's lossy UTF-8 decode (#16, 2026-12-25): non-NUL invalid UTF-8 becomes U+FFFD (WHATWG `TextDecoder` maximal-subpart replacement, not transcoding; `unsupported_encoding` removed), mutations write UTF-8 back (irreversibly replacing invalid bytes when bytes change — accepted lossy tradeoff, not safe encoding conversion), NUL-containing files (incl. typical UTF-16/32) stay `binary_file`, and byte-identical outputs skip `WriteDirect`. Snapshots are read-only change records and do not revert files (#11 removed revert).
- Server memory discipline (ADR-0020): `write`/`edit` write directly in place through `os.Root` + handle `fstat`/`Chmod`/`Truncate(0)` (no temp+rename atomic write, no startup `.artemis-tmp-*` sweep); the model catalog is never kept as a resident decoded `Snapshot` tree in `Service`/`catalogStore` (byte-span index over on-disk source + `ReadAt` of only needed provider spans; embedded pins kept as a small `BaseURL`/`Env` map); background job output is file-backed (`job_*.log` tail `ReadAt`, no in-memory job ring); config watching is `fsnotify`-driven, not timer-poll scans; SSE subscription queues are on-demand blocks (`Recv(ctx)`), never a preallocated `chan Event` of `SubscriberQueue`.
- Config resolution is low-to-high with no ancestor walk or worktree config; JSONC is accepted; arrays replace, objects merge, definitions merge by ID.
- Provider scope (user decision, OpenCode V2 alignment #22, 2026-12-25 — distinct from GitHub issue #22): providers speak only OpenAI Chat (`openai-chat`), OpenAI Responses (`openai-responses`), and Anthropic Messages (`anthropic-messages`) over HTTP/SSE. Do not add V2 `packages/ai` Provider packages, a provider WebSocket transport, or provider-hosted/provider-executed tools; advertised tools are Artemis-executed built-in or MCP function tools. This boundary is independent of V2 alignment #20 (no native Provider compaction), and #21's text-summary compaction alignment does not widen it. WebSockets for PTY attach and the relay are unrelated client/server transports.
- Every user-visible client string goes through `msg()` from `internal/clienttext`, with matching keys in `locales/en.json` and `locales/zh-Hans.json`.
- Terse UI copy (DESIGN.md CPY-04 / CPY-07): controls and capsules show their own label only. Never add always-on explanatory captions, helper paragraphs, or footnotes under composer rows, buttons, or cards (e.g. explaining what toggling `worktree` copies or which branch it uses) — optional one-line hints belong in hover Tooltips only, error strings are short phrases without retry instructions, and removed note captions must not be reintroduced unless the user explicitly asks. Also update `DESIGN.md`/security specs instead of re-adding copy a user removed.
- Server-backed settings lists/cards (and Automations) never rely on a fetch-once `Tried` mark alone: compare `clientcore` domain stamps (`DevicesStamp`, `ConfigStamp`, `CredentialsStamp`, `MCPStamp`, `AutomationsStamp`, `WorkspaceStamp`, which also bump on feed reconnect) through `clientcore.FetchGate` single-flight gates and refetch silently without overwriting unsaved form drafts (ADR-0026).
- All client UI (`internal/ui`, `internal/mobileui`, `internal/clientui`) passes `make designlint`, whose rule set is fixed and does not grow with pages: spacing literals (`Padding`, `Gap`, `Margin`, and their directional variants) stay on the 4/8 scale, raw colors (`ui.Hex`/`RGB`/`RGBA`) only appear in the token-definition files, font-size literals stay in DESIGN.md §3.1's type scale (icon glyphs exempt), and the pinned construction sites — the shared containers and the shared builders whose constants carry the measured spec — keep their exact expressions. A reviewed exception carries an allow directive in the offending function's doc comment — `// designlint:allow <rule>: <reason>` — which waives that rule inside that function only; a directive whose rule no longer fires fails the run, so allows may only shrink and travel with the code they forgive. The former per-page geometry tests and the snapshot review tests were absorbed into this gate and removed; rendered-frame invariants (overlap, clipping, hit regions, modal exclusivity, contrast) stay with the audit fixtures under `go test`. Settings pages use `internal/clientui`'s `SettingsSplit` / `SettingsField` / `SettingsSection` and the measured constants in `layout.go`.
- Tests prefer external `_test` packages, use `t.Parallel()`, and carry descriptive names plus a comment naming the invariant they protect; use an `_internal_test.go` file only when the test needs unexported state.
- A test that starts `daemon.Start` or `server.Start` must point `ConfigHome` (and `Home` when compat discovery matters) at `t.TempDir()`. Empty means the real `~/Library/Application Support/artemis` config, so the gate would change with the developer's local model/provider settings.
- Server logging is `slog`; wrap errors with context (`fmt.Errorf("...: %w", err)`).
- `make licenses` checks every linked module version against `scripts/license-allowlist.txt`; when adding or bumping a dependency, review its license and add the exact module version to that file.
- Generated-code and snapshot gotchas:
  - Never edit `protocol/oas_*.go` by hand; hand-written files in `protocol/` are fine. Run `make gen` after schema changes.
  - After refreshing `internal/catalog/models.dev.json.gz`, run `python3 scripts/repack_models_dev.py` (or otherwise strip to parsed fields and recompute `models.dev.json.gz.sha256`); `make snapshot-check` and every build verify it.

## Agent skills

### Issue tracker

GitHub Issues in `ijkzen/artemis` (private), managed with the `gh` CLI. See `docs/agents/issue-tracker.md`.

### Triage labels

Default five roles: `needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, `wontfix`. See `docs/agents/triage-labels.md`.

### Domain docs

Single-context: `GLOSSARY.md` + `docs/adr/` at the repo root. See `docs/agents/domain.md`.

### Releases

发布、续传或排障 GitHub 正式/预发布包时使用 `.agents/skills/release-artemis/SKILL.md`（含门禁、并行会话隔离 worktree、keystore/签名核对、线上匿名核验脚本 `.agents/skills/release-artemis/scripts/verify-published.sh`）。

### UI/UX

Any client UI change must follow the repository's only design guidance source, `DESIGN.md`: read it before editing `internal/clientui`, `internal/ui`, or `internal/mobileui`, and reuse the shared widgets in `internal/clientui` instead of duplicating them per shell. When replicating a reference interface, invoke the `ui-fidelity` skill and run its five-step loop with exit criteria; `docs/ui-fidelity.md` carries the failure modes 1–12 — note its screenshot-review steps predate the static gate and are advisory, not the gate.

Design conformance is enforced by `make designlint` (see Conventions) and the rendered-frame audit fixtures, not by screenshots: screenshots are evidence for a human to inspect after a failure, never the pass criterion. New or redesigned pages need no per-page geometry test — the fixed rules and the pinned construction sites cover them; pin a new construction site in `internal/designlint` only when a measured spec must hold exactly.

The tight loop for a component — do not run the whole gate after every tweak:

1. Extract the reference **per visible element** into the traceability table (element | reference value | reference source line | my constant) before coding: read the source constants, enumerate every conditional branch as a state, and check each SVG/CSS property's actual semantics. No table, no work. States include the degenerate ones — 0, empty, 100%, no selection, longest text.
2. Write the component so its measurements come from the shared constants; the designlint anchors and the audit fixtures verify them mechanically — render a fixture with `ui.NewTester` in a focused test only when the component needs its own behavioral assertions.
3. Measure **your own render** against the table, not the code: `ui.Tester` geometry (`Find`/`AccessByRole(...).Bounds`) and pixel sampling (`Image().At()`) assert the painted numbers equal the reference's. Numbers wrong → change the numbers, not vibes.
4. Assert behavior in focused tests — placement, search filtering, selection persistence, close paths — instead of eyeballing it. Clip the touching suite to the relevant tests while iterating.
5. Click picker controls by accessible-label prefix, never by a value that changes: `clickLabelled(t, tt, "Model: ")` in `internal/ui`, and the same prefix pattern in `internal/mobileui`. A test pinned to `Model: default` breaks on every model change and costs more than it proves.
6. Run `make check` once at the end. It prints `== target ==` before each parallel job, so a stalled gate names the job to investigate instead of hanging silently.
