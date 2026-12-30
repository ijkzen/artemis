"""Deterministic OpenCode adapter for FrontierHarness local Docker runs.

Subclasses Harbor 0.24.0's built-in `OpenCode` and inherits its `run()` command,
`opencode.json` rendering, web-search disabling and trajectory/token parsing
unchanged. Only `install()` is overridden:

Harbor's stock `install` pipes `raw.githubusercontent.com/.../nvm/.../install.sh`
into bash. Through this runner's proxy, `raw.githubusercontent.com` (Fastly)
intermittently returns `503 Backend.max_conn reached` XML bodies, which fail bash
parsing. Installing a pinned Node 22 tarball straight into `/usr/local` and then
installing the official per-platform opencode tarball avoids nvm and raw.githubusercontent.com
entirely while producing the same `opencode` CLI on PATH.
"""

from __future__ import annotations

import shlex
from typing import override

from harbor.agents.installed.opencode import OpenCode
from harbor.environments.base import BaseEnvironment

NODE_VERSION = "22.22.0"


def build_opencode_install_script(version: str) -> str:
    if not version:
        raise ValueError("BenchOpenCode requires a pinned version kwarg (e.g. '1.19.4')")
    qversion = shlex.quote(version)
    qnode = shlex.quote(NODE_VERSION)
    return f"""set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
arch="$(uname -m)"
case "$arch" in
  aarch64|arm64) narch="arm64" ;;
  x86_64|amd64) narch="x64" ;;
  *) echo "unsupported arch $arch" >&2; exit 1 ;;
esac
if [ ! -x /usr/local/bin/node ] || ! /usr/local/bin/node --version 2>/dev/null | grep -q '^v22\\.'; then
  tmp="$(mktemp -d)"
  if ! curl -fsSL --connect-timeout 20 --max-time 300 --retry 3 -o "$tmp/node.tar.xz" "https://nodejs.org/dist/v{qnode}/node-v{qnode}-linux-$narch.tar.xz"; then
    curl -fsSL --connect-timeout 20 --max-time 300 --retry 3 -o "$tmp/node.tar.xz" "https://registry.npmmirror.com/-/binary/node/v{qnode}/node-v{qnode}-linux-$narch.tar.xz"
  fi
  tar -xJf "$tmp/node.tar.xz" -C /usr/local --strip-components=1
  rm -rf "$tmp"
fi
export PATH="/usr/local/bin:$PATH"
# Install the platform binary directly from the official per-platform npm tarball
# instead of the opencode-ai npm wrapper, whose postinstall spawns a nested `npm install`
# into /tmp and intermittently fails with "Binary not found". Upstream postinstall
# only hardlinks this exact binary, so installing it directly is byte-identical.
pkg="opencode-linux-$narch"
tmp="$(mktemp -d)"
ok=0
for url in \
  "https://registry.npmmirror.com/$pkg/-/$pkg-{qversion}.tgz" \
  "https://registry.npmjs.org/$pkg/-/$pkg-{qversion}.tgz" \
  "https://registry.npmmirror.com/$pkg/-/$pkg-{qversion}.tgz" \
  "https://registry.npmjs.org/$pkg/-/$pkg-{qversion}.tgz"; do
  if curl -fsSL --connect-timeout 15 --max-time 300 --retry 3 --retry-all-errors -o "$tmp/oc.tgz" "$url"; then
    ok=1
    break
  fi
done
if [ "$ok" != "1" ]; then
  echo "failed to download $pkg tarball for version {qversion}" >&2
  exit 1
fi
tar -xzf "$tmp/oc.tgz" -C "$tmp" package/bin/opencode package/package.json
node -e 'const p = require(process.argv[1]); if (p.version !== process.argv[2]) {{ process.exit(1); }}' "$tmp/package/package.json" "{qversion}"
install -m 0755 "$tmp/package/bin/opencode" /usr/local/lib/opencode-bin
ln -sf /usr/local/lib/opencode-bin /usr/local/bin/opencode
rm -rf "$tmp"
opencode --version
"""


class BenchOpenCode(OpenCode):
    """Harbor OpenCode with deterministic Node 22 + platform tarball install."""

    @override
    async def install(self, environment: BaseEnvironment) -> None:
        version = self._version
        if not version:
            raise ValueError("BenchOpenCode requires a pinned version kwarg (e.g. '1.19.4')")
        await self.ensure_system_dependencies(
            environment, ("curl", "bash", "xz", "tar", "ca_certificates", "coreutils")
        )
        await self.exec_as_root(environment, build_opencode_install_script(version))
        await self.exec_as_agent(
            environment, "export PATH=/usr/local/bin:$PATH; opencode --version"
        )
