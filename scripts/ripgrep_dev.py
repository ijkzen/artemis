#!/usr/bin/env python3
"""Fetch and stage the pinned upstream ripgrep for development builds.

Release builds embed ripgrep through internal/searchbin assets and Pins.
Development `make app` builds have no embedded assets, so this script stages
the exact pinned upstream `rg` binary next to artemisd, verified twice:

1. the downloaded archive's SHA-256 equals upstream's published digest
   (pinned in internal/searchbin/dev-pins.json);
2. the extracted `rg` executable's SHA-256 equals the pinned binary digest
   (verified again in Go before it is ever installed or executed).

Verified binaries are cached under $XDG_CACHE_HOME/artemis/ripgrep (default
~/.cache/artemis/ripgrep) and reused without network access. `--cache-only`
never touches the network, so `make build` / `make check` stay offline.
"""

from __future__ import annotations

import argparse
import hashlib
import io
import json
import os
from pathlib import Path
import platform as host_platform
import sys
import tarfile
import time
import tempfile
import urllib.error
import urllib.request

REPO_ROOT = Path(__file__).resolve().parent.parent
MANIFEST_PATH = REPO_ROOT / "internal" / "searchbin" / "dev-pins.json"


def host_platform_key() -> str:
    goos = {"darwin": "darwin", "linux": "linux"}.get(sys.platform, "")
    if sys.platform.startswith(("win32", "cygwin", "msys")):
        goos = "windows"
    machine = host_platform.machine().lower()
    goarch = {"arm64": "arm64", "aarch64": "arm64", "x86_64": "amd64", "amd64": "amd64"}.get(machine, machine)
    return f"{goos}-{goarch}"


def binary_name(goos: str, version: str) -> str:
    name = f"rg-{version}"
    if goos == "windows":
        name += ".exe"
    return name


def sha256_hex(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def verified_cache_file(cache_dir: Path, name: str, want_sha: str) -> Path | None:
    candidate = cache_dir / name
    if candidate.is_file() and sha256_hex(candidate.read_bytes()) == want_sha:
        return candidate
    return None


def write_atomic(path: Path, data: bytes) -> None:
    path.parent.mkdir(parents=True, exist_ok=True, mode=0o755)
    fd, tmp_name = tempfile.mkstemp(prefix=".artemis-rg-", dir=str(path.parent))
    tmp = Path(tmp_name)
    try:
        with os.fdopen(fd, "wb") as fh:
            fh.write(data)
        tmp.chmod(0o755)
        os.replace(tmp, path)
    finally:
        if tmp.exists():
            tmp.unlink()


def default_cache_dir() -> Path:
    xdg = os.environ.get("XDG_CACHE_HOME", "").strip()
    base = Path(xdg) if xdg else Path.home() / ".cache"
    return base / "artemis" / "ripgrep"


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--out-dir", required=True, help="directory to place the staged rg binary in")
    parser.add_argument("--platform", default=host_platform_key(), help="goos-goarch target platform key")
    parser.add_argument("--cache-only", action="store_true", help="only use an already verified local cache; never download")
    parser.add_argument("--cache-dir", default="", help="override cache root directory")
    args = parser.parse_args()

    manifest = json.loads(MANIFEST_PATH.read_text(encoding="utf-8"))
    version = manifest["version"]
    entry = manifest["platforms"].get(args.platform)
    name = binary_name(args.platform.split("-", 1)[0], version)
    out_dir = Path(args.out_dir)
    dest = out_dir / name

    if entry is None:
        if args.cache_only:
            return 0
        print(f"ripgrep_dev: no pinned asset for platform {args.platform}; dev build runs without bundled rg", file=sys.stderr)
        return 0

    cache_root = Path(args.cache_dir) if args.cache_dir else default_cache_dir()
    cache_dir = cache_root / version / args.platform
    cached = verified_cache_file(cache_dir, name, entry["binarySha256"])

    if cached is not None:
        write_atomic(dest, cached.read_bytes())
        print(f"ripgrep {version} staged for {args.platform} (verified cache)")
        return 0

    if args.cache_only:
        return 0

    url = f"https://github.com/BurntSushi/ripgrep/releases/download/{version}/{entry['asset']}"
    max_bytes = 100 * 1024 * 1024
    deadline = time.monotonic() + 45.0
    try:
        chunks = []
        total = 0
        with urllib.request.urlopen(url, timeout=20) as resp:  # nosec B310 - fixed https release URL
            while True:
                if time.monotonic() > deadline:
                    raise TimeoutError("archive download exceeded 45s total budget")
                chunk = resp.read(65536)
                if not chunk:
                    break
                total += len(chunk)
                if total > max_bytes:
                    raise ValueError("archive exceeded 100 MiB cap")
                chunks.append(chunk)
        archive = b"".join(chunks)
    except (OSError, ValueError, TimeoutError, urllib.error.URLError) as exc:
        print(f"ripgrep_dev: download unavailable ({exc}); dev build runs without bundled rg until cached", file=sys.stderr, flush=True)
        return 0

    # Integrity mismatches are hard failures: never stage unverified bytes.
    if sha256_hex(archive) != entry["tarSha256"]:
        print(f"ripgrep_dev: archive SHA-256 mismatch for {entry['asset']}", file=sys.stderr)
        return 2

    member_name = entry["asset"][: -len(".tar.gz")] + "/rg"
    try:
        with tarfile.open(fileobj=io.BytesIO(archive), mode="r:gz") as tf:
            member = tf.getmember(member_name)
            if not member.isfile():
                print(f"ripgrep_dev: {member_name} is not a regular file", file=sys.stderr)
                return 2
            extracted = tf.extractfile(member)
            if extracted is None:
                print(f"ripgrep_dev: cannot read {member_name}", file=sys.stderr)
                return 2
            binary = extracted.read()
    except (tarfile.TarError, KeyError) as exc:
        print(f"ripgrep_dev: archive extract failed: {exc}", file=sys.stderr)
        return 2

    if sha256_hex(binary) != entry["binarySha256"]:
        print("ripgrep_dev: extracted rg binary SHA-256 mismatch against pinned digest", file=sys.stderr)
        return 2

    write_atomic(cache_dir / name, binary)
    write_atomic(dest, binary)
    print(f"ripgrep {version} staged for {args.platform} (downloaded and digest-verified)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
