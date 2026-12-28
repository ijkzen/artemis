# FrontierHarness Eval adapter for Artemis (fixed model, varying harness)

This directory integrates Artemis into [FrontierHarness Eval](https://frontierharness.org/)
v1.1 on Harbor's **local Docker** environment, with a fixed model served through
a per-trial loopback proxy. It is designed for two things at once:

1. Run Artemis against the 62 FrontierHarness v1.1 tasks (4 attempts per task =
   248 trials) to get pass rate, latency and token usage.
2. Optionally run OpenCode in the **same job** (`n_attempts: 4`, `n_concurrent_trials`)
   as a strictly matched reference harness.

Code here uses only Harbor's Apache-2.0 Python APIs (`harbor==0.24.0`, the exact
version pinned in FrontierHarness's `uv.lock`) and `artemisd run` in this
repository. It does not copy or vendor code from `frontier-harness-eval/eval`
(which publishes no license file).

## Files

| Path | Role |
| --- | --- |
| `proxy_env.py` | `ProxyDockerEnvironment(DockerEnvironment)` — starts a root-owned LiteLLM proxy (`litellm[proxy]==1.106.2`, uv `0.13.5`) on `127.0.0.1:4011` inside each agent trial container |
| `artemis_agent.py` | `ArtemisAgent(BaseInstalledAgent)` — uploads prebuilt `artemisd` and verified `rg-16.0.0` sidecar, writes loopback-only provider config, runs `artemisd run --json` |
| `opencode_agent.py` | `BenchOpenCode(OpenCode)` — inherits Harbor's `OpenCode.run()` and trajectory parsing unchanged; overrides only `install()` to use a pinned Node 22 tarball instead of nvm/`raw.githubusercontent.com` |
| `prewarm_proxy.py` | Populates a host directory once with the proxy runtime so trials can mount it read-only and skip per-trial package installation |
| `build_job.py` | Generates Harbor 0.24.0 `JobConfig` JSON (local dataset path + both harnesses by default) |
| `run_job.py` | Supervised runner: first `harbor run -c ... -y`, then idempotent `harbor job resume -p ...` on non-zero exits; safe to run under `systemd` |
| `summarize.py` | Live per-harness summary from trial `result.json` files (pass/scored, pass/finished, exception counts, mean agent duration) |
| `artemis-fh-eval.service` | Example `systemd` unit template |
| `build_ab_job.py` | Builds a paired same-job A/B JobConfig comparing two Artemis binaries (`--base-binary` vs `--candidate-binary` with distinct labels) so both variants run interleaved on identical tasks/attempts |
| `compare_ab.py` | Reports per-variant pass/scored, `empty_succeeded` count, outcome/code/exception histograms, mean durations/tokens and per-task paired rewards from a paired A/B job |
| `test_frontierharness.py` | Offline unit tests (`unittest`, no Docker needed) |

## Fixed-model contract (same mechanism as FrontierHarness)

Each trial gets its own container and its own LiteLLM proxy process:

- `model_list` maps `"*"` to `openai/<upstream_model>` with
  `api_base = <upstream_base_url>` and `use_chat_completions_api: True`. Whatever
  model string a harness sends, the upstream request goes to the single fixed
  upstream model over Chat Completions.
- A `CustomLogger` pre-call hook rewrites every main completion call to
  `reasoning_effort="max"` and `max_tokens=131072`. Calls asking for fewer than
  `1024` output tokens are treated as side calls (session titles etc.) and keep
  their requested budget, matching FrontierHarness.
- **No proxy-level retry layer is added**: harness-level retry and recovery on
  `429`/`5xx` is part of what a harness benchmark measures. Job `retry.max_retries`
  defaults to `0` (same as FrontierHarness's `baseten-eval.json`).

### Credentials never reach the harness or its shell children

- The upstream key comes from host env `UPSTREAM_API_KEY` and is uploaded into the
  trial container via `docker cp` (`upload_file`) as a root-only `0600` file
  `upstream.key` — never placed in `docker compose exec -e` command-line args
  (which would expose it in `ps`/`systemctl status` output on the host). A small
  `bootstrap.py` reads the file, deletes it from disk immediately, sets
  `os.environ['UPSTREAM_API_KEY']` in its own process environment, and
  `os.execv`s LiteLLM. No process `argv` on the host or in the container contains
  the key.
- It is never written to the compose project config or task workspace, and never
  added to the harness agent's exec environment.
- Artemis is configured with `"auth": {"type": "none"}` pointing at
  `http://127.0.0.1:4011/v1` — the Artemis server process and its bash tool
  children hold no upstream API key at all.
- Separate verifier containers (`session_id` containing `__verifier`) never start
  the proxy and never receive `UPSTREAM_API_KEY`.

### Non-interactive permissions (`artemisd run`)

`cmd/artemisd/run.go` (`artemisd run`) embeds the production `internal/daemon`
composition root with `Listen: ""` and connects `sdk.Client` over an in-memory
transport:

- Runtime permission gate gets a Global `* allow` rule and a hard-deny policy for
  `question`, and config also hides `question` from tool visibility.
- A watchdog goroutine auto-replies `Once` to any residual permission requests and
  replies to dismissed questions with a message so a turn is never treated as a
  user decline.
- Exit codes: `0` turn succeeded; `1` turn ran but ended failed/interrupted or run
  transport failed (Harbor classifies non-zero exit as
  `NonZeroAgentExitCodeError` / `AgentTimeoutError` and still runs the verifier);
  `2` flag or model-reference validation error.

### `artemisd run --json` output compatibility (Phase 1 runtime observability)

As of ADR-0030, `run --json` additively includes runtime execution fields:
`executionID`, `resolvedModel`, `steps`, `modelCalls` (logical primary calls),
`modelAttempts` (physical primary `Provider.Stream` calls), `compactions`,
`compactionModelAttempts`, `toolCalls`, `toolFailures`, `retries`, `continuations`,
`repetitionResends`, `overflowCompactions`, `traceFound`, `usage` (summed token counts plus
advisory `costUSD`), `costUSD`, and `timing` (`totalMs`, `queueMs`,
`contextBuildMs`, `compactionMs`, `modelMs`, `toolMs`, `retryBackoffMs`,
`unaccountedMs`, whose non-total sum equals `totalMs`). `traceFound` is `true`
on normal runs; if `false` (root span not observed within post-run deadline),
the span-derived model-call/attempt/retry counters are 0 and must not be read as
"zero model activity" (`steps`/`toolCalls`/`usage` from the durable log remain
valid). Definitions, label
allowlists, and scope exclusions (title/subagent usage not rolled into parent
execution) are specified in
[`docs/adr/0030-runtime-observability-opt-in-and-label-allowlists.md`](../../docs/adr/0030-runtime-observability-opt-in-and-label-allowlists.md).

Legacy fields are byte-compatible in meaning: `outcome` and `text` (the only
report keys `compare_ab.py` reads) are unchanged; `model` remains the raw
`--model` flag (`resolvedModel` is the resolved turn model); `durationMs` remains
total wall time including daemon startup (use `timing.totalMs` for execution
actor time). Extra JSON keys are ignored by `artemis_agent.py` and
`compare_ab.py`. `artemisd run` collects these via an in-process synchronous span
recorder (no extra listener, goroutine, or network connection), and
`runHeadless` injects `Agent.Telemetry` only into its own embedded daemon.

## Intentional differences vs official FrontierHarness leaderboard runs

Do **not** merge absolute scores from this setup directly with the official
Runta leaderboard without noting these differences:

1. **Model provider**: you supply `--upstream-base-url` / `--upstream-model` (e.g.
   `https://gateway.ijkzen.cn/v1` and `deepseek-v4.1-flash`). Official v1.1 numbers
   came from Baseten with its own serving speed and context/caching behavior.
2. **Container arch**: on an arm64 runner `build_job.py` defaults to
   `force_build: true` and `environment.kwargs.native_build: true`. `ProxyDockerEnvironment`
   passes `native_build` to `super().start(force_build=...)` **regardless of the
   `start(force_build)` argument Harbor calls with** — important because Harbor's
   `Trial._separate_verifier_env` hardcodes `env.start(force_build=False)`, which
   otherwise pulls `verifier.environment.docker_image` (17 of 62 tasks have separate
   verifier environments, and those prebuilt images are amd64-only and exit(1) on
   arm64). Building from `environment/Dockerfile` (agent) and `tests/Dockerfile`
   (separate verifier) natively keeps all 62 tasks gradable on arm64.
   On an x86_64 runner you can pass `--no-force-build` to allow prebuilt images.
   Also avoid macOS `tar` AppleDouble `._*` files in exported task dirs (pass
   `COPYFILE_DISABLE=1` when archiving on macOS; they otherwise end up inside
   `COPY . /tests/` in verifier images).
3. **Web search disabled for OpenCode**: OpenCode is configured with
   `disable_web_search: true` so both compared harnesses solve from the local
   container without web lookup (Artemis has no built-in `websearch`/`webfetch`
   tools). FrontierHarness also counts online solution lookup as reward hacking.
4. **OpenCode version**: pinned to `1.19.4` (OpenCode v1 entry in official
   `baseten-eval.json`) via `BenchOpenCode` (`opencode_agent.py`), which subclasses
   Harbor's built-in `opencode` agent unchanged for `run()` and config (`@ai-sdk/openai-compatible`
   pointed at the loopback proxy) and replaces only nvm-based install with a
   direct Node 22 tarball install (avoids Fastly `503 Backend.max_conn` XML pages
   from `raw.githubusercontent.com`).
5. **Local dataset `task_names`**: when using `DatasetConfig.path` (local exported
   task directories), Harbor matches bare task directory names such as
   `regex-log`, not `*/regex-log`.

## Usage

### 1. Tests

```sh
# Go headless entry tests (uses daemon.Start + a fake OpenAI SSE server)
GODEBUG=goindex=0 go test -race -count=1 ./cmd/artemisd/ -run 'TestHeadlessRun'

# Python adapter tests (needs Python >=3.12 and harbor==0.24.0 installed)
python3 -m unittest discover -s bench/frontierharness -p 'test_*.py'
```

### 2. Build binaries for the runner arch

On the runner (or cross-compiled from another host for `linux-arm64`):

```sh
mkdir -p /tmp/fh-bin
VERSION=$(sed -n 's/^var Version = "\(.*\)"/\1/p' internal/version/version.go)
VERSION="${VERSION%-dev}+fh.$(git rev-parse --short HEAD)"
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath \
  -ldflags="-s -w -X github.com/ijkzen/artemis/internal/version.Version=$VERSION" \
  -o /tmp/fh-bin/artemisd ./cmd/artemisd

# Stages pinned rg-16.0.0 next to artemisd (digest-verified against internal/searchbin/dev-pins.json).
# Artemis resolves <exe dir>/rg-16.0.0 relative to the real executable path.
HTTPS_PROXY=http://127.0.0.1:7897 python3 scripts/ripgrep_dev.py \
  --platform linux-arm64 --out-dir /tmp/fh-bin
```

Both files must stay in the **same directory** (`/opt/artemis-harness/` inside the
container) so `searchbin` finds and SHA-256-verifies `rg-16.0.0` for `grep`/`glob`.

### 3. Build and run a job on a Docker Linux host

Prereqs on the host: Docker with `docker compose` plugin, Python 3.12+ venv with
`harbor==0.24.0`, network access to the upstream model endpoint, and the 62 task
directories exported locally (`harbor download frontier-harness-eval/frontier-harness-eval@v1.1.0 -o ./tasks`).

If pulling images or npm/pip inside containers needs a local HTTP proxy, set
`~/.docker/config.json` `proxies.default` for the runner user (`httpProxy`,
`httpsProxy`, `noProxy` including `localhost,127.0.0.1` and your model domain) —
that injects proxy settings into Docker builds and container processes without
putting any secret in it.

```sh
export UPSTREAM_API_KEY='...'          # keep in a 0600 env file on the host
export PYTHONPATH="$PWD/bench/frontierharness"

# One-time prewarm of the proxy runtime (saves ~4 min of uv/PyPI downloads per trial
# across 496 trials). Skippable if you prefer per-container installs.
python3 bench/frontierharness/prewarm_proxy.py \
  --dir /srv/fh/proxy-home --image python:3.13-slim-bookworm \
  --http-proxy http://127.0.0.1:7897

python3 bench/frontierharness/build_job.py \
  --job-name fh-full-62x4 \
  --jobs-dir /srv/fh/jobs \
  --dataset-path /srv/fh/tasks/frontier-harness-eval \
  --upstream-model deepseek-v4.1-flash \
  --upstream-base-url https://gateway.ijkzen.cn/v1 \
  --artemis-binary /srv/fh/bin/artemisd \
  --ripgrep-binary /srv/fh/bin/rg-16.0.0 \
  --proxy-cache-dir /srv/fh/proxy-home \
  --attempts 4 --concurrency 2 \
  --output /srv/fh/config/full-job.json

python3 bench/frontierharness/run_job.py \
  --job-json /srv/fh/config/full-job.json \
  --job-dir /srv/fh/jobs/fh-full-62x4 \
  --harbor-bin /srv/fh/venv/bin/harbor \
  --pythonpath "$PWD/bench/frontierharness"
```

Harbor schedules trials `for attempt -> for task -> for agent`, so with both
harnesses in one job every attempt round runs Artemis and OpenCode interleaved
per task, and round 1 gives you a complete paired comparison first.

### 4. Long-running under systemd & monitoring

Install `artemis-fh-eval.service` into `/etc/systemd/system/`, adjust paths, then:

```sh
systemctl daemon-reload
systemctl enable --now artemis-fh-eval.service
systemctl status artemis-fh-eval.service
journalctl -u artemis-fh-eval.service -n 100 --no-pager

# Live summary while running:
python3 bench/frontierharness/summarize.py --job-dir /home/debian/fh-eval/jobs/fh-full-62x4
```

`harbor job resume` removes trials whose `exception_info` is `CancelledError` and
sweeps only missing trials, so restarts do not re-run completed work. `run_job.py`
also has a stalled-cycle guard (12 non-zero resumes with zero new finished trials
exits non-zero so systemd backoff can take over).

### Handling upstream plan rate-limit storms (429 quota)

`retry.max_retries` is `0` (official parity) and the proxy does not retry for the
harness, so if the upstream account exhausts a 5-hour/weekly quota mid-run, trials
that hit hard quota errors finish with a model failure and get graded `0.0` — a
normal `harbor job resume` will **not** re-run already-scored trials. Watch
`exception_types` in `summarize.py` (`ApiUsageLimitError`, `NonZeroAgentExitCodeError`
whose message mentions 429/quota, etc.). If a quota storm occurs, pause and sweep
only those failed trials using `resume`'s `-f` filter (note `-f` replaces the
default list, so include `CancelledError` too), then restart systemd:

```sh
systemctl stop artemis-fh-eval.service
PYTHONPATH=/home/debian/fh-eval/adapters /home/debian/fh-eval/venv/bin/harbor job resume \
  -p /home/debian/fh-eval/jobs/fh-full-62x4 \
  -f CancelledError -f ApiUsageLimitError
systemctl start artemis-fh-eval.service
```

(Inspect one affected trial's `result.json` `exception_info.exception_type` first so
you pass the exact exception type name recorded by Harbor.)

### Paired same-job A/B of two Artemis binaries

Compare an old and a new `artemisd` build on identical tasks with the same
fixed model in one Harbor job (`ArtemisAgent` accepts `label` so
`agent_info.name` distinguishes variants in job metrics):

```sh
python3 bench/frontierharness/build_ab_job.py \
  --job-name fh-ab --jobs-dir /srv/fh/jobs \
  --dataset-path /srv/fh/tasks/frontier-harness-eval \
  --base-binary /srv/fh/bin/artemisd-base \
  --candidate-binary /srv/fh/bin/artemisd-new \
  --ripgrep-binary /srv/fh/bin/rg-16.0.0 \
  --upstream-model deepseek-v4.1-flash \
  --upstream-base-url https://gateway.ijkzen.cn/v1 \
  --base-label artemis-base --candidate-label artemis-candidate \
  --proxy-cache-dir /srv/fh/proxy-home \
  --attempts 2 --concurrency 2 \
  --tasks adaptive-rejection-sampler cancel-async-tasks regex-log \
  --output /srv/fh/config/ab-job.json

# run via run_job.py / systemd, then inspect:
python3 bench/frontierharness/compare_ab.py --job-dir /srv/fh/jobs/fh-ab
```

`ArtemisAgent` also honors the provider's `reasoningField` (Artemis config
`providers.<id>.reasoningField` — default `"reasoning_content"` on compatible
`openai-chat` endpoints, disabled on official OpenAI) and `artemisd run` loop
`finish_reason` recovery (`length` up to 3 continuations with a durable user
notice, empty answer stop up to 2 nudges, `content_filter` explicit failure).

### Provider `reasoningField` configuration (`openai-chat`)

In `artemis.json` / JSONC:

```jsonc
{
  "providers": {
    "my-gateway": {
      "protocol": "openai-chat",
      "baseURL": "https://gateway.example.com/v1",
      "reasoningField": "reasoning_content"
    }
  }
}
```

Omit `reasoningField` to use defaults (`"reasoning_content"` for compatible
endpoints; `""` on `api.openai.com` / `*.openai.azure.com`). Set `""` explicitly
to disable history reasoning replay if a server rejects it.
