# Artemis

Server–Client 模式的代码 Agent：常驻 Server（agent-runtime、工作区、会话）+ MyGo 桌面/移动客户端 + 中继。

## Overview

- One Go module (Go 1.27.x, `GOTOOLCHAIN=auto`), built with `CGO_ENABLED=0` for macOS, Linux, and Windows.
- Binaries: `cmd/artemisd` (server), `cmd/artemis` (desktop client), `cmd/artemis-relay` (relay).
- The server exposes an HTTP/SSE API over a durable event log; both client shells sit on shared client state.
- `make check` is the local gate: snapshot digest, generated-code drift, gofmt, lint, the copy/layout guards, build, and every test under `-race`. The test gate shards the wall-clock-bound shell suite and leaves the Go test cache on, so an unchanged package is skipped; `make test` (and CI) run the same tests fresh with `-shuffle=on -count=1`. CI additionally runs the license allowlist and vulnerability scan.

## Code map

| Path | Owns |
| --- | --- |
| `internal/daemon` | Server composition root and HTTP/SSE API; `cmd/artemisd` and `sdk/server` start this same path |
| `internal/agent` | Session runtime: admission scheduling, agent loop, crash recovery; one execution per session, event-driven (no polling) |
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
make test         # fresh full suite: i18n guard + go test -race -shuffle=on -count=1
make test-fast    # the gate check runs: same tests, sharded + test cache
make test-i18n    # UI text catalog guard + MyGo catalog checker
make test-e2e     # real-window desktop smoke via MyGo Automation (needs a desktop session)
make test-ui-layout # client UI spacing + provider page geometry guard
make ui-review    # render desktop + mobile review PNGs to dist/ui-review/
make ui-shot TEST=TestSnapshotModelPicker  # one snapshot test's PNGs (tight loop)
make lint         # vet + golangci-lint (includes depguard)
make gen          # regenerate protocol/oas_*.go after editing api/openapi.yaml
make build        # bin/artemisd, bin/artemis, bin/artemis-relay
make app          # assemble the macOS bundle under dist/<goos>-<goarch>
make run          # rebuild and open the bundle (quits a running copy first)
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
- Read-before-write (ADR-0006): `write`/`edit` require a successful prior `read` in the session, and fail with `file_changed` if the file changed underneath.
- Config resolution is low-to-high with no ancestor walk or worktree config; JSONC is accepted; arrays replace, objects merge, definitions merge by ID.
- Every user-visible client string goes through `msg()` from `internal/clienttext`, with matching keys in `locales/en.json` and `locales/zh-Hans.json`.
- All client UI (`internal/ui`, `internal/mobileui`, `internal/clientui`) keeps spacing literals (`Padding`, `Gap`, `Margin`, and their directional variants) on the 4/8 scale; the shrink-only ratchet in `internal/ui/testdata/layout_spacing_baseline.txt` is empty, so any new literal fails. Settings pages use `internal/clientui`'s `SettingsSplit` / `SettingsField` / `SettingsSection` and the measured constants in `layout.go`, and a new or redesigned settings page ships with a geometry test and reviewed `make ui-review` screenshots.
- Tests prefer external `_test` packages, use `t.Parallel()`, and carry descriptive names plus a comment naming the invariant they protect; use an `_internal_test.go` file only when the test needs unexported state.
- A test that starts `daemon.Start` or `server.Start` must point `ConfigHome` (and `Home` when compat discovery matters) at `t.TempDir()`. Empty means the real `~/Library/Application Support/artemis` config, so the gate would change with the developer's local model/provider settings.
- Server logging is `slog`; wrap errors with context (`fmt.Errorf("...: %w", err)`).
- `make licenses` checks every linked module version against `scripts/license-allowlist.txt`; when adding or bumping a dependency, review its license and add the exact module version to that file.
- Generated-code and snapshot gotchas:
  - Never edit `protocol/oas_*.go` by hand; hand-written files in `protocol/` are fine. Run `make gen` after schema changes.
  - After refreshing `internal/catalog/models.dev.json.gz`, recompute `models.dev.json.gz.sha256`; `make snapshot-check` and every build verify it.

## Agent skills

### Issue tracker

GitHub Issues in `ijkzen/artemis` (private), managed with the `gh` CLI. See `docs/agents/issue-tracker.md`.

### Triage labels

Default five roles: `needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, `wontfix`. See `docs/agents/triage-labels.md`.

### Domain docs

Single-context: `GLOSSARY.md` + `docs/adr/` at the repo root. See `docs/agents/domain.md`.

### UI/UX

Any client UI change must follow the repository's only design guidance source, `DESIGN.md`: read it before editing `internal/clientui`, `internal/ui`, or `internal/mobileui`, reuse the shared widgets in `internal/clientui` instead of duplicating them per shell, and run its review checklist (with screenshots at the required widths and themes) before submitting. Open P0 findings block completion. When replicating a reference interface, invoke the `ui-fidelity` skill and run its five-step loop with exit criteria; `docs/ui-fidelity.md` carries the failure modes 1–12 and the pre-submit checklist — review checklist items, not afterthoughts.

The tight loop for a component — do not run the whole gate after every tweak:

1. Extract the reference **per visible element** into the traceability table (element | reference value | reference source line | my constant | my assertion test) before coding: read the source constants, enumerate every conditional branch as a state, and check each SVG/CSS property's actual semantics. No table, no work. States include the degenerate ones — 0, empty, 100%, no selection, longest text.
2. Write the component and its snapshot test together; one test should render every state under review (light, dark, open, selected level, draft/other surface) so one `make ui-shot TEST=...` pass covers the visual inspection.
3. Measure **your own render** against the table, not the code: `ui.Tester` geometry (`Find`/`AccessByRole(...).Bounds`) and pixel sampling (`Image().At()`) assert the painted numbers equal the reference's. Numbers wrong → change the numbers, not vibes.
4. Assert behavior in focused tests — placement, search filtering, selection persistence, close paths — instead of eyeballing it. Clip the touching suite to the relevant tests while iterating.
5. Click picker controls by accessible-label prefix, never by a value that changes: `clickLabelled(t, tt, "Model: ")` in `internal/ui`, and the same prefix pattern in `internal/mobileui`. A test pinned to `Model: default` breaks on every model change and costs more than it proves.
6. Run `make check` once at the end. It prints `== target ==` before each parallel job, so a stalled gate names the job to investigate instead of hanging silently.
