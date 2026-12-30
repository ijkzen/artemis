#!/usr/bin/env python3
"""Generate a Harbor 0.24.0 JobConfig for the fixed-model FrontierHarness run.

Default suite (matching FrontierHarness v1.1):
- Dataset: FrontierHarness Eval v1.1.0 (62 tasks, local exported task dirs).
- Agents: Artemis (`artemisd run`) and OpenCode v1 `1.19.4` (Harbor built-in).
- Attempts: 4 per (task, harness) = 248 trials per harness, 496 total.
- Model boundary: both harnesses point at the trial's loopback LiteLLM proxy
  (`127.0.0.1:4011`), which forces `--model`'s upstream model and reasoning max.
"""

from __future__ import annotations

import argparse
import json
from pathlib import Path

OPENCODE_V1_VERSION = "1.19.4"
DEFAULT_CONTEXT_WINDOW = 1048576
DEFAULT_MAX_OUTPUT_TOKENS = 131072
LOCAL_PROXY_BASE_URL = "http://127.0.0.1:4011/v1"


def build_opencode_agent(
    *,
    model_id: str,
    proxy_port: int = 4011,
    opencode_version: str = OPENCODE_V1_VERSION,
) -> dict:
    provider_id = "bench"
    base_url = f"http://127.0.0.1:{proxy_port}/v1"
    return {
        "import_path": "opencode_agent:BenchOpenCode",
        "model_name": f"{provider_id}/{model_id}",
        "kwargs": {
            "version": opencode_version,
            "disable_web_search": True,
            "opencode_config": {
                "provider": {
                    provider_id: {
                        "npm": "@ai-sdk/openai-compatible",
                        "name": "FrontierHarness local model proxy",
                        "options": {
                            "baseURL": base_url,
                            # Placeholder only: loopback proxy has no master key.
                            "apiKey": "local-model-proxy",
                        },
                        "models": {model_id: {}},
                    }
                }
            },
        },
        "override_setup_timeout_sec": 1800,
    }


def build_artemis_agent(
    *,
    binary_path: str,
    ripgrep_path: str | None,
    model_id: str,
    variant: str = "max",
    reasoning_effort: str = "max",
    context_window: int = DEFAULT_CONTEXT_WINDOW,
    max_output_tokens: int = DEFAULT_MAX_OUTPUT_TOKENS,
    proxy_port: int = 4011,
) -> dict:
    kwargs: dict = {
        "binary_path": binary_path,
        "model_id": model_id,
        "variant": variant,
        "reasoning_effort": reasoning_effort,
        "context_window": context_window,
        "max_output_tokens": max_output_tokens,
        "proxy_port": proxy_port,
    }
    if ripgrep_path:
        kwargs["ripgrep_path"] = ripgrep_path
    return {
        "import_path": "artemis_agent:ArtemisAgent",
        "model_name": f"bench/{model_id}",
        "kwargs": kwargs,
        "override_setup_timeout_sec": 1800,
    }


def build_job_config(
    *,
    job_name: str,
    jobs_dir: str,
    dataset_path: str,
    upstream_model: str,
    upstream_base_url: str,
    artemis_binary: str,
    ripgrep_binary: str | None = None,
    harnesses: tuple[str, ...] = ("artemis", "opencode"),
    model_label: str | None = None,
    attempts: int = 4,
    concurrency: int = 2,
    tasks: list[str] | None = None,
    override_memory_mb: int | None = None,
    force_build: bool = True,
    proxy_cache_dir: str | None = None,
    local_uv_url: str | None = None,
    uv_python_cache_dir: str | None = None,
    environment_build_timeout_multiplier: float = 3.0,
    max_retries: int = 0,
) -> dict:
    label = model_id_from_upstream(upstream_model, model_label)
    agents = []
    if "artemis" in harnesses:
        agents.append(
            build_artemis_agent(
                binary_path=artemis_binary,
                ripgrep_path=ripgrep_binary,
                model_id=label,
            )
        )
    if "opencode" in harnesses:
        agents.append(
            build_opencode_agent(model_id=label)
        )
    if not agents:
        raise ValueError("at least one harness ('artemis' or 'opencode') must be selected")

    env_cfg: dict = {
        "type": "docker",
        "import_path": "proxy_env:ProxyDockerEnvironment",
        "force_build": force_build,
        "kwargs": {
            "upstream_model": upstream_model,
            "upstream_base_url": upstream_base_url,
            "native_build": force_build,
        },
    }
    if local_uv_url:
        env_cfg["kwargs"]["local_uv_url"] = local_uv_url
    if override_memory_mb is not None:
        env_cfg["override_memory_mb"] = override_memory_mb
    mounts: list[dict] = []
    if proxy_cache_dir:
        mounts.append(
            {
                "type": "bind",
                "source": str(Path(proxy_cache_dir).resolve()),
                "target": "/opt/artemis-fhe-proxy",
                "read_only": True,
            }
        )
    if uv_python_cache_dir:
        mounts.append(
            {
                "type": "bind",
                "source": str(Path(uv_python_cache_dir).resolve()),
                "target": "/opt/artemis-uv-python",
                "read_only": True,
            }
        )
    if mounts:
        env_cfg["mounts"] = mounts

    dataset: dict = {"path": str(Path(dataset_path).resolve())}
    if tasks:
        dataset["task_names"] = list(tasks)

    return {
        "job_name": job_name,
        "jobs_dir": str(Path(jobs_dir).resolve()),
        "n_attempts": attempts,
        "n_concurrent_trials": concurrency,
        "environment_build_timeout_multiplier": environment_build_timeout_multiplier,
        "quiet": True,
        "retry": {"max_retries": max_retries},
        "environment": env_cfg,
        "datasets": [dataset],
        "agents": agents,
    }


def model_id_from_upstream(upstream_model: str, explicit: str | None) -> str:
    if explicit:
        return explicit
    # Slash-free alias for proxy-facing model names (e.g. deepseek-ai/X -> X),
    # matching FrontierHarness's `{alias}` convention.
    return upstream_model.rsplit("/", 1)[-1]


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--job-name", required=True)
    parser.add_argument("--jobs-dir", required=True)
    parser.add_argument("--dataset-path", required=True, help="local directory containing the 62 exported task directories")
    parser.add_argument("--upstream-model", required=True, help="upstream model ID sent to the model provider")
    parser.add_argument("--upstream-base-url", required=True, help="upstream OpenAI-compatible base URL including /v1")
    parser.add_argument("--model-label", default=None, help="model alias shown in job metadata and sent by harnesses")
    parser.add_argument("--artemis-binary", required=True)
    parser.add_argument("--ripgrep-binary", default=None)
    parser.add_argument("--harnesses", nargs="+", choices=("artemis", "opencode"), default=["artemis", "opencode"])
    parser.add_argument("--attempts", type=int, default=4)
    parser.add_argument("--concurrency", type=int, default=2)
    parser.add_argument("--tasks", nargs="*", default=None, help="task name glob patterns (for smoke runs)")
    parser.add_argument("--override-memory-mb", type=int, default=None)
    parser.add_argument(
        "--proxy-cache-dir",
        default=None,
        help="prewarmed host directory with proxy runtime to mount read-only (run prewarm_proxy.py first)",
    )
    parser.add_argument(
        "--no-force-build",
        action="store_true",
        help="allow prebuilt docker_image cache when present (use only on x86_64 hosts matching prebuilt arch)",
    )
    parser.add_argument("--max-retries", type=int, default=0)
    parser.add_argument("--local-uv-url", default=None)
    parser.add_argument("--uv-python-cache-dir", default=None)
    parser.add_argument("--output", required=True)
    args = parser.parse_args()

    config = build_job_config(
        job_name=args.job_name,
        jobs_dir=args.jobs_dir,
        dataset_path=args.dataset_path,
        upstream_model=args.upstream_model,
        upstream_base_url=args.upstream_base_url,
        artemis_binary=args.artemis_binary,
        ripgrep_binary=args.ripgrep_binary,
        harnesses=tuple(args.harnesses),
        model_label=args.model_label,
        attempts=args.attempts,
        concurrency=args.concurrency,
        tasks=args.tasks,
        override_memory_mb=args.override_memory_mb,
        force_build=not args.no_force_build,
        proxy_cache_dir=args.proxy_cache_dir,
        local_uv_url=args.local_uv_url,
        uv_python_cache_dir=args.uv_python_cache_dir,
        max_retries=args.max_retries,
    )
    out = Path(args.output)
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps(config, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    print(f"wrote job config to {out}")


if __name__ == "__main__":
    main()
