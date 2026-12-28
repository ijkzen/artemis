#!/usr/bin/env python3
"""Supervise a Harbor job with automatic idempotent `harbor job resume`.

Designed to run under `systemd` on a long-lived runner host:
- If the job directory does not yet have Harbor's `config.json`, starts with
  `harbor run -c <job_json> -y`.
- On any non-zero exit (process crash, runner restart, transient CLI failure),
  sleeps with bounded exponential backoff and runs `harbor job resume -p <dir>`.
  Harbor's resume drops `CancelledError` trials and sweeps only missing trials,
  so finished trials are never re-run.
- On SIGTERM/SIGINT (e.g. `systemctl stop`), forwards SIGTERM to the running
  Harbor process group and exits 143 without resuming; subsequent
  `systemctl start` (or a fresh supervisor invocation) resumes the same job.

Usage:
  python3 run_job.py --job-json /path/job.json --job-dir /path/jobs/<job_name> \
      --pythonpath /path/to/adapters --harbor-bin /path/venv/bin/harbor
"""

from __future__ import annotations

import argparse
import json
import os
import signal
import subprocess
import sys
import time
from datetime import datetime, timezone
from pathlib import Path

STOP_REQUESTED = False


def _log(message: str) -> None:
    ts = datetime.now(timezone.utc).isoformat()
    print(f"{ts} [run_job] {message}", flush=True)


def count_finished_trials(job_dir: Path) -> tuple[int, int]:
    """Return (trial dirs with result.json, total trial dirs)."""
    if not job_dir.is_dir():
        return 0, 0
    total = 0
    finished = 0
    for child in job_dir.iterdir():
        if not child.is_dir():
            continue
        # Trial directories contain config.json / trial results; skip special dirs.
        if not (child / "config.json").exists() and not (child / "result.json").exists():
            continue
        total += 1
        result_file = child / "result.json"
        if result_file.exists():
            try:
                data = json.loads(result_file.read_text(encoding="utf-8"))
                if isinstance(data, dict) and data.get("trial_name"):
                    finished += 1
            except (OSError, json.JSONDecodeError):
                pass
    return finished, total


def _handle_signal(signum, _frame) -> None:
    global STOP_REQUESTED
    STOP_REQUESTED = True


def run_supervised(
    *,
    job_json: Path,
    job_dir: Path,
    harbor_bin: str,
    pythonpath: str,
    max_stalled_cycles: int = 12,
    backoff_base_sec: float = 30.0,
    backoff_max_sec: float = 600.0,
) -> int:
    signal.signal(signal.SIGTERM, _handle_signal)
    signal.signal(signal.SIGINT, _handle_signal)

    env = dict(os.environ)
    env["PYTHONPATH"] = pythonpath + (os.pathsep + env["PYTHONPATH"] if env.get("PYTHONPATH") else "")
    env.setdefault("ARTEMIS_DISABLE_AUTO_UPDATE", "1")

    child: subprocess.Popen | None = None

    def _forward_term(signum, _frame) -> None:
        global STOP_REQUESTED
        STOP_REQUESTED = True
        if child is not None and child.poll() is None:
            try:
                os.killpg(child.pid, signal.SIGTERM)
            except ProcessLookupError:
                pass

    signal.signal(signal.SIGTERM, _forward_term)
    signal.signal(signal.SIGINT, _forward_term)

    backoff = backoff_base_sec
    stalled_cycles = 0
    last_finished, _ = count_finished_trials(job_dir)
    attempt = 0

    while not STOP_REQUESTED:
        attempt += 1
        have_existing = (job_dir / "config.json").is_file()
        if have_existing:
            cmd = [harbor_bin, "job", "resume", "-p", str(job_dir)]
            _log(f"attempt {attempt}: resuming {job_dir}")
        else:
            cmd = [harbor_bin, "run", "-c", str(job_json), "-y"]
            _log(f"attempt {attempt}: starting new job from {job_json}")

        child = subprocess.Popen(cmd, env=env, start_new_session=True)
        returncode = child.wait()
        child = None

        finished, total = count_finished_trials(job_dir)
        _log(f"harbor exited rc={returncode}; finished_trials={finished}/{total}")

        if STOP_REQUESTED:
            _log("stop requested; exiting without resume")
            return 143
        if returncode == 0:
            _log("job completed cleanly (harbor exit 0)")
            return 0

        if finished > last_finished:
            stalled_cycles = 0
            backoff = backoff_base_sec
            last_finished = finished
        else:
            stalled_cycles += 1
            _log(f"no new completed trials since last run ({stalled_cycles}/{max_stalled_cycles})")
            if stalled_cycles >= max_stalled_cycles:
                _log("too many stalled resume cycles; giving up so systemd can decide")
                return returncode or 1

        wait_sec = min(backoff, backoff_max_sec)
        _log(f"sleeping {wait_sec:.0f}s before resume")
        slept = 0.0
        while slept < wait_sec and not STOP_REQUESTED:
            time.sleep(min(2.0, wait_sec - slept))
            slept += 2.0

    return 143


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--job-json", type=Path, required=True)
    parser.add_argument("--job-dir", type=Path, required=True)
    parser.add_argument("--harbor-bin", default="harbor")
    parser.add_argument("--pythonpath", required=True, help="directory containing proxy_env.py and artemis_agent.py")
    args = parser.parse_args()
    sys.exit(
        run_supervised(
            job_json=args.job_json.resolve(),
            job_dir=args.job_dir.resolve(),
            harbor_bin=args.harbor_bin,
            pythonpath=str(Path(args.pythonpath).resolve()),
        )
    )


if __name__ == "__main__":
    main()
