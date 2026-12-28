#!/usr/bin/env python3
"""Pre-populate a host directory with the pinned proxy runtime (uv + Python 3.12 + LiteLLM).

Run once per architecture on the Docker host before the benchmark. Job configs
then bind-mount the directory read-only at `/opt/artemis-fhe-proxy` via
`build_job.py --proxy-cache-dir <dir>`, skipping package installation in every
trial (saves minutes per trial across hundreds of trials).

The runtime is installed at its FINAL in-container path (`/opt/artemis-fhe-proxy`)
inside a throwaway container so venv symlinks and interpreter paths match the
trial containers exactly.

Example:
  python3 prewarm_proxy.py --dir /home/debian/fh-eval/proxy-home \
      --image python:3.13-slim-bookworm --http-proxy http://192.168.64.1:7897
"""

from __future__ import annotations

import argparse
import subprocess
from pathlib import Path

import proxy_env


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--dir", required=True, help="host directory to populate (created if missing)")
    parser.add_argument("--image", default="python:3.13-slim-bookworm", help="linux image used to build the runtime")
    parser.add_argument("--http-proxy", default=None, help="optional proxy URL passed to uv/curl during prewarm")
    args = parser.parse_args()

    target = Path(args.dir).resolve()
    target.mkdir(parents=True, exist_ok=True)
    script = (
        "set -eu\n"
        + proxy_env.build_proxy_install_script(proxy_env.PROXY_HOME)
        + '\necho "prewarm complete: $(/opt/artemis-fhe-proxy/venv/bin/litellm --version 2>&1 | head -1)"\n'
    )

    cmd = ["docker", "run", "--rm", "-v", f"{target}:{proxy_env.PROXY_HOME}", "--entrypoint", "sh"]
    if args.http_proxy:
        cmd += [
            "-e", f"HTTP_PROXY={args.http_proxy}",
            "-e", f"HTTPS_PROXY={args.http_proxy}",
            "-e", "NO_PROXY=localhost,127.0.0.1",
        ]
    cmd += [args.image, "-c", script]
    subprocess.run(cmd, check=True)


if __name__ == "__main__":
    main()
