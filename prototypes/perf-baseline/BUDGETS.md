# Proposed performance budgets (v1)

**Locked 2026-12-04: balanced posture (user decision).** Prototype branch only;
the validated numbers are recorded on
[#19](https://github.com/ijkzen/artemis/issues/19).

Source: `results/latest.json` / `latest.md`, measured on 2026-12-04 on
Apple M4 Pro (12 cores), macOS 15.8.4, Go 1.27.3, MyGo v0.10.0 native UI.
RSS is `ps` RSS (an upper bound: it counts shared pages; MyGo's published
footprints use `phys_footprint` and read lower).

"Measured" is the median of the run. Budgets round up with headroom for the
real server (SQLite, TLS, auth) and the real client (Onevra wrappers,
clientcore, tool cards, syntax highlighting).

## Desktop server (`artemisd`, one machine)

| Metric | Budget | Measured |
|---|---:|---:|
| Startup to listening, warm | ≤ 50 ms | 7.6 ms |
| Startup to listening, cold | ≤ 300 ms | 284 ms (worst of 5) |
| Idle RSS | ≤ 25 MiB | 8.2 MiB |
| Idle CPU | ≤ 0.2% of a core | 0.00% |
| Empty session RAM | ≤ 1 KiB | 184 B |
| Active session RAM, 100 events × 200 B | ≤ 40 KiB | 27.3 KiB |
| Idle SSE connection, server side | ≤ 48 KiB | 34.1 KiB |
| Streaming CPU, 50 tokens/s, one stream | ≤ 1.5% of a core | 0.75% |
| Streaming CPU, 1000 events/s aggregate | ≤ 5% of a core | 2.62% |
| Streaming cost per event, at scale | ≤ 50 µs | 26 µs |
| PTY output throughput | ≥ 50 MB/s | 103 MB/s |
| PTY spawn | ≤ 10 ms | 0.9 ms |
| Binary size, stripped | ≤ 10 MiB | 6.0 MiB |

SQLite page cache is extra; the session budget covers the in-memory
projection/actor, not the on-disk log.

## Desktop client (`artemis`, one window, one server)

| Metric | Budget | Measured |
|---|---:|---:|
| First frame after exec | ≤ 400 ms | 121 ms |
| Idle RSS (window + global SSE) | ≤ 110 MiB | 80.3 MiB |
| Idle CPU | ≤ 0.5% of a core | 0.12% |
| Streaming RSS, 50 tokens/s | ≤ 120 MiB | 96.9 MiB |
| Streaming CPU, 50 tokens/s | ≤ 20% of a core | 22.0% (default fade) · 10.1% (AtOnce) |
| Settled CPU after a stream completes | ≤ 1% of a core | 0.5% |
| 1000-turn transcript RSS | ≤ 140 MiB | 108.8 MiB |
| Retained per settled turn | ≤ 40 KiB | 29 KiB |
| Binary size, stripped, without Onevra | ≤ 20 MiB | 12.6 MiB |

### Design rule the numbers force

At 50 tokens/s, per-token `Invalidate` plus Markdown fade/reveal burns 22%
of a core; it burns **100%** if the stream is one long unbreakable word
(pathological layout), and **22.1%** even when tokens are coalesced to
60 Hz while fade is on. Disabling reveal/fade (`markdown.Reveal` with
`AtOnce`, negative `Fade`) cuts it to **10.1%**.

So: above ~20 tokens/s, the transcript must show the streaming turn with
reveal/fade off, and token appends must be coalesced into frame updates.
Coalescing alone does not help; the animation drives the frames.

## Mobile client (provisional; validate in [#23](https://github.com/ijkzen/artemis/issues/23))

| Metric | Provisional budget |
|---|---:|
| Foreground RSS, 1000-turn session | ≤ 250 MiB (target 150 MiB) |
| Idle CPU | ≤ 1% of a core |
| Streaming CPU, 30 tokens/s | ≤ 30% of a core |
| Cold start, mid-range 2023 device | ≤ 1.5 s |
| Install size per architecture | ≤ 40 MiB |

These are placeholders until the mobile spike measures a real device. The
client core is memory-only ([#14](https://github.com/ijkzen/artemis/issues/14)),
so the transcript budget is a rendering budget, not a cache budget.

## How to re-run / enforce

```sh
cd prototypes/perf-baseline
go run ./cmd/harness
```

`results/latest.json` carries every sample, so a CI job can assert the
medians against this table once the harness graduates out of the prototype
branch.
