#!/usr/bin/env python3
"""Compare two Artemis variants in a paired A/B Harbor job on mechanism metrics."""

from __future__ import annotations

import argparse
import json
from collections import Counter, defaultdict
from datetime import datetime
from pathlib import Path


def _floats_mean(xs: list[float]) -> float:
    return sum(xs) / len(xs) if xs else 0.0


def analyze_job(job_dir: Path) -> dict:
    variants: dict[str, dict] = defaultdict(
        lambda: {
            "trials": 0,
            "scored": 0,
            "passes": 0,
            "outcomes": Counter(),
            "codes": Counter(),
            "exceptions": Counter(),
            "empty_succeeded": 0,
            "durs_sec": [],
            "out_tokens": [],
            "reason_ratios": [],
        }
    )
    task_rewards: dict[str, dict[str, list[float]]] = defaultdict(lambda: defaultdict(list))

    for rp in sorted(job_dir.glob("*/result.json")):
        try:
            r = json.loads(rp.read_text())
        except (OSError, json.JSONDecodeError):
            continue
        if not isinstance(r, dict) or not r.get("agent_info"):
            continue
        label = r["agent_info"].get("name") or "unknown"
        v = variants[label]
        v["trials"] += 1

        tdir = rp.parent
        cfg_file = tdir / "config.json"
        tname = tdir.name.split("__")[0]
        if cfg_file.exists():
            try:
                cj = json.loads(cfg_file.read_text())
                tname = Path((cj.get("task") or {}).get("path") or tname).name
            except (OSError, json.JSONDecodeError):
                pass

        vr = r.get("verifier_result") or {}
        reward = (vr.get("rewards") or {}).get("reward")
        if reward is not None:
            v["scored"] += 1
            if float(reward) >= 1.0:
                v["passes"] += 1
            task_rewards[tname][label].append(float(reward))

        ei = r.get("exception_info") or {}
        if ei.get("exception_type"):
            v["exceptions"][ei["exception_type"]] += 1

        ax = r.get("agent_execution") or {}
        if ax.get("started_at") and ax.get("finished_at"):
            try:
                dt = (datetime.fromisoformat(ax["finished_at"]) - datetime.fromisoformat(ax["started_at"])).total_seconds()
                v["durs_sec"].append(dt)
            except ValueError:
                pass

        # Artemis CLI report JSON
        ar = tdir / "agent" / "artemis-result.json"
        if ar.exists():
            raw = ar.read_text().strip()
            if raw:
                try:
                    rep = json.loads(raw)
                    out_txt = rep.get("text") or ""
                    outcome = rep.get("outcome") or "unknown"
                    v["outcomes"][outcome] += 1
                    if rep.get("code"):
                        v["codes"][rep["code"]] += 1
                    if outcome == "succeeded" and out_txt.strip() == "":
                        v["empty_succeeded"] += 1
                except json.JSONDecodeError:
                    v["outcomes"]["unparseable_report"] += 1

        # Proxy usage: sum output tokens and measure main-turn input deltas / prev output
        ufile = tdir / "agent" / "proxy-usage.jsonl"
        if ufile.exists():
            lines = []
            for line in ufile.read_text().splitlines():
                if line.strip():
                    try:
                        lines.append(json.loads(line))
                    except json.JSONDecodeError:
                        pass
            # Sort by start time? proxy-usage records completion ts; approximate call order for sequential loop
            # by order in file (main loop calls are sequential; side calls have small input).
            main_calls = []
            tot_out = 0
            for x in lines:
                u = x.get("usage") or {}
                pout = u.get("completion_tokens", 0) or 0
                pin = u.get("prompt_tokens", 0) or 0
                tot_out += pout
                if pin >= 4000:  # main agent system prompt + tools > 4k tokens; excludes tiny title calls
                    main_calls.append((pin, pout))
            v["out_tokens"].append(tot_out)
            for i in range(1, len(main_calls)):
                prev_pin, prev_pout = main_calls[i - 1]
                pin, _ = main_calls[i]
                # Only count consecutive deltas without auxiliary calls in between
                if prev_pout > 0 and pin >= prev_pin:  # guard against ordering skew
                    v["reason_ratios"].append((pin - prev_pin) / prev_pout)

    out_variants = {}
    for name, v in variants.items():
        s, t, p = v["scored"], v["trials"], v["passes"]
        out_variants[name] = {
            "trials": t,
            "scored": s,
            "passes": p,
            "pass_rate_scored": round(p / s, 4) if s else 0.0,
            "empty_succeeded": v["empty_succeeded"],
            "outcomes": dict(v["outcomes"]),
            "codes": dict(v["codes"]),
            "exceptions": dict(v["exceptions"]),
            "mean_agent_min": round(_floats_mean(v["durs_sec"]) / 60, 2),
            "mean_out_tokens": round(_floats_mean(v["out_tokens"]), 0),
            "mean_din_over_prevout": round(_floats_mean(v["reason_ratios"]), 3),
        }
    return {"variants": out_variants, "tasks": {t: dict(m) for t, m in sorted(task_rewards.items())}}


def main() -> None:
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--job-dir", type=Path, required=True)
    p.add_argument("--json", action="store_true")
    args = p.parse_args()

    summary = analyze_job(args.job_dir)
    if args.json:
        print(json.dumps(summary, indent=2))
        return
    for name, v in sorted(summary["variants"].items()):
        print(
            f"{name}: trials={v['trials']} scored={v['scored']} pass={v['passes']} ({v['pass_rate_scored']*100:.1f}%) "
            f"empty_succeeded={v['empty_succeeded']} mean_agent={v['mean_agent_min']}m "
            f"mean_out_tok={v['mean_out_tokens']:.0f} din/prev_out={v['mean_din_over_prevout']}"
        )
        print(f"  outcomes={v['outcomes']} codes={v['codes']} exc={v['exceptions']}")
    for task, m in summary["tasks"].items():
        parts = "  ".join(f"{k}={v}" for k, v in sorted(m.items()))
        print(f"  task {task}: {parts}")


if __name__ == "__main__":
    main()
