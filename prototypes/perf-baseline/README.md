# perf-baseline (throwaway prototype)

**This directory is a prototype.** It exists to answer one question: *what
does the Artemis server and MyGo client actually cost at idle, per session,
per SSE connection, during streaming, and in the PTY — and what budgets
should v1 carry?* It is not production code, it is not imported by any real
package, and it should not be built into the product.

## What it measures

- Server binary size and startup (process start → `LISTENING`).
- Server idle RSS and CPU.
- Per-session memory (empty sessions and sessions with 100 events × 200 B).
- Server-side and headless-client-side RSS per idle SSE connection.
- Server CPU during 1 and 20 token streams at 50 events/s.
- MyGo client startup, blank-window RSS/CPU, idle-SSE RSS/CPU, streaming
  RSS/CPU, and RSS for a 1000-turn transcript.
- PTY output throughput and PTY spawn latency.

## Run it

```sh
cd prototypes/perf-baseline
go mod tidy
go run ./cmd/harness
```

The harness builds `bin/`, runs every measurement (about 2–4 minutes, and it
opens a few MyGo windows), and writes:

- `results/run-<timestamp>.json` — full samples and machine info
- `results/latest.json`
- `results/latest.md`

## Layout

| Path | Purpose |
|---|---|
| `cmd/simserver` | In-memory stand-in for `artemisd`: sessions, SSE token streams, idle streams, bulk-session admin |
| `cmd/loadgen` | Headless SSE load generator (N connections) |
| `cmd/ptytest` | PTY throughput probe (`dd` → pty → drain) |
| `cmd/simclient` | MyGo native-UI client: blank / idle / stream / prefilled transcript |
| `cmd/harness` | Orchestrator and report writer |
| `internal/measure` | `ps`-based RSS/CPU sampling |

## Deliberate limitations

- Sessions live in memory; there is no SQLite, so per-session numbers exclude
  database page cache and WAL. Budgets add a storage allowance on top.
- No TLS, auth, compression, or real protocol envelopes. SSE framing is
  representative, not byte-for-byte protocol v1.
- The MyGo client uses plain `ui.List` + `ui/markdown`; it does not include
  Onevra wrappers, syntax highlighting, tool cards, or the real clientcore.
- RSS comes from `ps`; GPU buffers and compressed memory are not included.
- All numbers come from one macOS/arm64 machine.
