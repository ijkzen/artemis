#!/usr/bin/env python3
"""Build a paired same-job A/B JobConfig comparing two Artemis binaries.

Both variants run inside the SAME Harbor job on the same tasks, attempts and
loopback proxy settings. Harbor's JobPlan (`attempt -> task -> agent`) interleaves
both variants per task, keeping paired attempts close in time and against the
same upstream quota window.
"""

from __future__ import annotations

import argparse
import json
from pathlib import Path

import build_job


def build_ab_job_config(
    *,
    job_name: str,
    jobs_dir: str,
    dataset_path: str,
    base_binary: str,
    candidate_binary: str,
    ripgrep_binary: str,
    upstream_model: str,
    upstream_base_url: str,
    base_label: str = "artemis-base",
    candidate_label: str = "artemis-candidate",
    variant: str = "max",
    reasoning_effort: str = "max",
    attempts: int = 2,
    concurrency: int = 2,
    tasks: list[str] | None = None,
    proxy_cache_dir: str | None = None,
    base_harness_config: dict | None = None,
    candidate_harness_config: dict | None = None,
) -> dict:
    env_cfg: dict = {
        "type": "docker",
        "import_path": "proxy_env:ProxyDockerEnvironment",
        "force_build": True,
        "kwargs": {
            "upstream_model": upstream_model,
            "upstream_base_url": upstream_base_url,
            "native_build": True,
        },
    }
    if proxy_cache_dir:
        env_cfg["mounts"] = [
            {
                "type": "bind",
                "source": str(Path(proxy_cache_dir).resolve()),
                "target": "/opt/artemis-fhe-proxy",
                "read_only": True,
            }
        ]

    dataset: dict = {"path": str(Path(dataset_path).resolve())}
    if tasks:
        dataset["task_names"] = list(tasks)

    def variant_agent(binary: str, label: str, harness_config: dict | None) -> dict:
        kwargs = dict(
            binary_path=binary,
            ripgrep_path=ripgrep_binary,
            model_id=upstream_model.rsplit("/", 1)[-1],
            variant=variant,
            reasoning_effort=reasoning_effort,
            label=label,
        )
        if harness_config is not None:
            kwargs["harness_config"] = harness_config
        return {
            "import_path": "artemis_agent:ArtemisAgent",
            "model_name": f"bench/{kwargs['model_id']}",
            "kwargs": kwargs,
            "override_setup_timeout_sec": 1800,
        }

    return {
        "job_name": job_name,
        "jobs_dir": str(Path(jobs_dir).resolve()),
        "n_attempts": attempts,
        "n_concurrent_trials": concurrency,
        "environment_build_timeout_multiplier": 3.0,
        "quiet": True,
        "retry": {"max_retries": 0},
        "environment": env_cfg,
        "datasets": [dataset],
        "agents": [
            variant_agent(base_binary, base_label, base_harness_config),
            variant_agent(candidate_binary, candidate_label, candidate_harness_config),
        ],
    }


def main() -> None:
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--job-name", required=True)
    p.add_argument("--jobs-dir", required=True)
    p.add_argument("--dataset-path", required=True)
    p.add_argument("--base-binary", required=True)
    p.add_argument("--candidate-binary", required=True)
    p.add_argument("--ripgrep-binary", required=True)
    p.add_argument("--upstream-model", required=True)
    p.add_argument("--upstream-base-url", required=True)
    p.add_argument("--base-label", default="artemis-base")
    p.add_argument("--candidate-label", default="artemis-candidate")
    p.add_argument("--variant", default="max")
    p.add_argument("--reasoning-effort", default="max")
    p.add_argument("--attempts", type=int, default=2)
    p.add_argument("--concurrency", type=int, default=2)
    p.add_argument("--tasks", nargs="*", default=None)
    p.add_argument("--proxy-cache-dir", default=None)
    p.add_argument("--base-harness-json", default=None, help="JSON object of harness config for base variant")
    p.add_argument("--candidate-harness-json", default=None, help="JSON object of harness config for candidate variant")
    p.add_argument("--output", required=True)
    args = p.parse_args()

    cfg = build_ab_job_config(
        job_name=args.job_name,
        jobs_dir=args.jobs_dir,
        dataset_path=args.dataset_path,
        base_binary=args.base_binary,
        candidate_binary=args.candidate_binary,
        ripgrep_binary=args.ripgrep_binary,
        upstream_model=args.upstream_model,
        upstream_base_url=args.upstream_base_url,
        base_label=args.base_label,
        candidate_label=args.candidate_label,
        variant=args.variant,
        reasoning_effort=args.reasoning_effort,
        attempts=args.attempts,
        concurrency=args.concurrency,
        tasks=args.tasks,
        proxy_cache_dir=args.proxy_cache_dir,
        base_harness_config=json.loads(args.base_harness_json) if args.base_harness_json else None,
        candidate_harness_config=json.loads(args.candidate_harness_json) if args.candidate_harness_json else None,
    )
    out = Path(args.output)
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps(cfg, indent=2) + "\n", encoding="utf-8")
    print(f"wrote A/B job config to {out}")


if __name__ == "__main__":
    main()
