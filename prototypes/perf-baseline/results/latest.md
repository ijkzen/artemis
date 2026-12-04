# perf-baseline run

Generated: 2026-12-04T16:57:04+08:00

Machine: darwin arm64, Apple M4 Pro, 12 CPUs, Darwin 24.6.0

Go: go1.27.3 · OS: 15.8.4 · memory: 51539607552 bytes

## Binaries

| binary | bytes | MiB |
|---|---:|---:|
| loadgen | 6337122 | 6.0 |
| ptytest | 2701698 | 2.6 |
| simclient | 13186450 | 12.6 |
| simserver | 6302770 | 6.0 |
| unstripped-simclient | 19181730 | 18.3 |
| unstripped-simserver | 9350018 | 8.9 |

## Measurements

| measurement | median | min | max | unit | note |
|---|---:|---:|---:|---|---|
| server.startup_ms | 7.56 | 5.52 | 283.76 | ms | process start to LISTENING |
| server.idle_rss_mib | 8.19 | 8.19 | 8.19 | MiB | 5 samples, median |
| server.idle_cpu_pct | 0.00 | 0.00 | 0.00 | % | 8s cputime delta; ps resolution 10ms |
| server.session_bytes | 27910.14 | 27910.14 | 27910.14 | B | per session, 100 events x 200 B |
| server.empty_session_bytes | 183.50 | 183.50 | 183.50 | B | per session, no events |
| server.sse_conn_bytes | 34111.49 | 34111.49 | 34111.49 | B | 500 idle SSE connections |
| loadgen.sse_conn_bytes | 74598.09 | 74598.09 | 74598.09 | B | headless client, 500 idle SSE connections |
| server.stream_cpu_pct_1conn | 0.75 | 0.75 | 0.75 | % | 50 events/s, 48 B events |
| server.stream_us_per_event_1conn | 149.92 | 149.92 | 149.92 | us | 50 events/s |
| server.stream_cpu_pct_20conn | 2.62 | 2.62 | 2.62 | % | 1000 events/s aggregate |
| server.stream_us_per_event_20conn | 26.23 | 26.23 | 26.23 | us | 1000 events/s aggregate |
| client.startup_ms | 120.58 | 116.33 | 242.00 | ms | exec to first native frame |
| client.blank_rss_mib | 79.53 | 79.53 | 79.53 | MiB | window only, no network |
| client.blank_cpu_pct | 0.00 | 0.00 | 0.00 | % | idle window, 8s |
| client.idle_rss_mib | 80.27 | 80.27 | 80.27 | MiB | window + global SSE heartbeat |
| client.idle_cpu_pct | 0.12 | 0.12 | 0.12 | % | idle window, 8s |
| client.stream_rss_mib | 96.91 | 96.91 | 96.91 | MiB | 50 tokens/s markdown stream |
| client.stream_cpu_pct | 21.98 | 21.98 | 21.98 | % | 50 tokens/s markdown stream, 8s |
| client.stream_plain_rss_mib | 99.22 | 99.22 | 99.22 | MiB | 50 tokens/s markdown stream |
| client.stream_plain_cpu_pct | 16.24 | 16.24 | 16.24 | % | 8s sample after settle |
| client.stream_atonce_rss_mib | 91.61 | 91.61 | 91.61 | MiB | 50 tokens/s markdown stream |
| client.stream_atonce_cpu_pct | 10.12 | 10.12 | 10.12 | % | 8s sample after settle |
| client.stream_coalesced_rss_mib | 97.11 | 97.11 | 97.11 | MiB | 50 tokens/s markdown stream |
| client.stream_coalesced_cpu_pct | 22.11 | 22.11 | 22.11 | % | 8s sample after settle |
| client.stream_done_rss_mib | 97.25 | 97.25 | 97.25 | MiB | 50 tokens/s markdown stream |
| client.stream_done_cpu_pct | 0.50 | 0.50 | 0.50 | % | 8s sample after settle |
| client.transcript1000_rss_mib | 108.78 | 108.78 | 108.78 | MiB | 1000 done turns x 1 KiB markdown |
| client.transcript1000_cpu_pct | 0.00 | 0.00 | 0.00 | % | settled, 8s |
| pty.read_mbps | 102.96 | 97.58 | 103.27 | MB/s | 8 MiB drained from a PTY, 3 reps |
| pty.spawn_ms | 0.93 | 0.91 | 1.07 | ms | PTY + child process spawn |

## Notes

- Throwaway prototype: in-memory sessions, no SQLite, no TLS, no auth.
- RSS from ps, so it covers resident memory, not GPU resources or compressed memory.
- Server session overhead excludes SQLite page cache; add a storage allowance in budgets.
- Client numbers exclude Onevra wrappers and the real transcript/markdown pipeline.
- Single macOS/arm64 machine; treat as an indicative baseline, not a guarantee.
