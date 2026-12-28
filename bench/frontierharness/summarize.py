#!/usr/bin/env python3
"""Summarize a Harbor FrontierHarness job per harness from result.json files.

Reads `<job_dir>/<trial>/result.json` directly so it works during an ongoing
job (not only after job-level result.json is finalized). Reports pass rate over
recorded trials with a verifier result, pass rate over all finished trials,
timeouts, other exceptions, mean trial duration, and proxy-recorded tokens when
available.
"""

from __future__ import annotations

import argparse
import json
from collections import Counter, defaultdict
from pathlib import Path


def summarize_job(job_dir: Path) -> dict:
    by_agent: dict[str, dict] = defaultdict(
        lambda: {
            "trials_total": 0,
            "verifier_scored": 0,
            "passes": 0,
            "pass_rate_over_scored": 0.0,
            "pass_rate_over_finished": 0.0,
            "exception_types": Counter(),
            "mean_duration_sec": 0.0,
        }
    )
    durations: dict[str, list[float]] = defaultdict(list)

    for result_file in sorted(job_dir.glob("*/result.json")):
        try:
            data = json.loads(result_file.read_text(encoding="utf-8"))
        except (OSError, json.JSONDecodeError):
            continue
        if not isinstance(data, dict) or not data.get("agent_info"):
            continue
        agent_name = (data.get("agent_info") or {}).get("name") or "unknown"
        row = by_agent[agent_name]
        row["trials_total"] += 1

        vr = data.get("verifier_result") or {}
        rewards = vr.get("rewards") or {}
        reward = rewards.get("reward")
        if reward is not None:
            row["verifier_scored"] += 1
            if float(reward) >= 1.0:
                row["passes"] += 1

        exc = data.get("exception_info") or {}
        exc_type = exc.get("exception_type")
        if exc_type:
            row["exception_types"][exc_type] += 1

        agent_exec = data.get("agent_execution") or {}
        started = agent_exec.get("started_at")
        finished = agent_exec.get("finished_at")
        if started and finished:
            try:
                from datetime import datetime

                dt = (datetime.fromisoformat(finished) - datetime.fromisoformat(started)).total_seconds()
                if dt >= 0:
                    durations[agent_name].append(dt)
            except ValueError:
                pass

    out = {}
    for agent_name, row in by_agent.items():
        scored = row["verifier_scored"]
        total = row["trials_total"]
        passes = row["passes"]
        row["pass_rate_over_scored"] = round(passes / scored, 4) if scored else 0.0
        row["pass_rate_over_finished"] = round(passes / total, 4) if total else 0.0
        row["exception_types"] = dict(sorted(row["exception_types"].items(), key=lambda kv: -kv[1]))
        ds = durations[agent_name]
        row["mean_duration_sec"] = round(sum(ds) / len(ds), 1) if ds else 0.0
        out[agent_name] = row
    return out


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--job-dir", type=Path, required=True)
    parser.add_argument("--json", action="store_true")
    args = parser.parse_args()

    summary = summarize_job(args.job_dir)
    if args.json:
        print(json.dumps(summary, indent=2, ensure_ascii=False))
        return

    for agent, row in sorted(summary.items()):
        print(
            f"{agent}: trials={row['trials_total']} scored={row['verifier_scored']} "
            f"passes={row['passes']} pass(scored)={row['pass_rate_over_scored']*100:.1f}% "
            f"pass(finished)={row['pass_rate_over_finished']*100:.1f}% "
            f"mean_agent_sec={row['mean_duration_sec']}"
        )
        if row["exception_types"]:
            print(f"  exceptions: {row['exception_types']}")


if __name__ == "__main__":
    main()
