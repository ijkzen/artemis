"""Harbor local-Docker environment with a fixed-model loopback LiteLLM proxy.

FrontierHarness Eval's official runs on Runta give every trial container a
loopback LiteLLM proxy on ``http://127.0.0.1:4011`` that forces one upstream
model, ``reasoning_effort="max"``, and a 131072 output token cap. Their
environment class is coupled to Runta's VM secret injection, so this module
provides the equivalent boundary on Harbor's standard local Docker environment
(``environment.import_path``).

Security boundary:
- LiteLLM runs as root inside the trial container and listens on loopback only.
- ``UPSTREAM_API_KEY`` (or the configured env name) is passed only to the root
  proxy process environment during startup; it is never written into the task
  workspace, never placed in Docker compose config, and never added to the
  harness agent's exec environment.
- Harness processes point their OpenAI-compatible base URL at the loopback
  proxy with a placeholder key (or no key) and never contact the upstream
  provider directly.

Startup speed:
- Proxy runtime (uv + Python 3.12 + pinned LiteLLM) lives under
  ``/opt/artemis-fhe-proxy`` and is installed only when absent.
- ``prewarm_proxy.py`` can pre-populate a host directory once and mount it
  read-only at that path via ``environment.mounts``, skipping ~2-3 minutes of
  package installation per trial. Per-trial config and hook files are written
  separately to a root-only ``/tmp`` directory, so the runtime directory is never
  modified by trials and concurrent trials never race on shared files.
"""

from __future__ import annotations

import json
import os
import shlex
import tempfile
from pathlib import Path
from typing import override
from urllib.parse import urlsplit

from harbor.environments.docker.docker import DockerEnvironment

PROXY_URL = "http://127.0.0.1:4011"
PROXY_HOME = "/opt/artemis-fhe-proxy"
PROXY_CONF_DIR = "/tmp/artemis-fhe-proxy-conf"
UV_VERSION = "0.13.5"
LITELLM_PIN = "litellm[proxy]==1.106.2"

# Runs inside LiteLLM after each request is translated to Chat Completions.
# Requests asking for fewer than 1,024 output tokens are side calls (e.g.
# session titles) and keep their own budget, matching FrontierHarness.
PROXY_HOOK_SOURCE = '''import json
import time

from litellm.integrations.custom_logger import CustomLogger

MAX_OUTPUT_TOKENS = 131072
SIDE_CALL_TOKENS = 1024
USAGE_LOG = "/logs/agent/proxy-usage.jsonl"


class StudySettings(CustomLogger):
    async def async_pre_call_deployment_hook(self, kwargs, call_type):
        if getattr(call_type, "value", call_type) != "acompletion":
            return None
        requested = kwargs.pop("max_completion_tokens", None) or kwargs.get("max_tokens")
        side_call = isinstance(requested, int) and requested < SIDE_CALL_TOKENS
        kwargs["max_tokens"] = requested if side_call else MAX_OUTPUT_TOKENS
        kwargs.pop("thinking", None)
        kwargs["reasoning_effort"] = "max"
        return kwargs

    async def async_log_success_event(self, kwargs, response_obj, start_time, end_time):
        # Append-only usage record at the model boundary, independent of what
        # each harness chooses to report in its own telemetry.
        _write_usage(response_obj, start_time, end_time, kwargs)

    async def async_log_stream_success_event(self, kwargs, response_obj, start_time, end_time):
        # Streaming completions deliver their final aggregated response here.
        _write_usage(response_obj, start_time, end_time, kwargs)

    async def async_log_failure_event(self, kwargs, response_obj, start_time, end_time):
        # Observational only: records failures without changing requests/retries.
        _write_failure(response_obj, start_time, end_time, kwargs)


def _write_usage(response_obj, start_time, end_time, kwargs):
    try:
        usage = getattr(response_obj, "usage", None)
        if usage is None and isinstance(response_obj, dict):
            usage = response_obj.get("usage")
        if usage is None:
            return
        data = usage.model_dump() if hasattr(usage, "model_dump") else dict(usage)
        record = {
            "ts": time.time(),
            "duration_ms": (
                (end_time - start_time).total_seconds() * 1000
                if start_time is not None and end_time is not None
                else None
            ),
            "model": kwargs.get("model"),
            "usage": data,
        }
        with open(USAGE_LOG, "a", encoding="utf-8") as fh:
            fh.write(json.dumps(record, default=str) + "\\n")
    except Exception:
        pass


def _write_failure(response_obj, start_time, end_time, kwargs):
    try:
        record = {
            "ts": time.time(),
            "failure": True,
            "error_type": type(response_obj).__name__ if response_obj is not None else "unknown",
            "duration_ms": (
                (end_time - start_time).total_seconds() * 1000
                if start_time is not None and end_time is not None
                else None
            ),
            "model": kwargs.get("model"),
            "usage": {},
        }
        with open(USAGE_LOG, "a", encoding="utf-8") as fh:
            fh.write(json.dumps(record, default=str) + "\\n")
    except Exception:
        pass


hook = StudySettings()
'''


def build_litellm_config(
    *,
    upstream_model: str,
    upstream_base_url: str,
    api_key_env: str = "UPSTREAM_API_KEY",
) -> dict:
    """Return the LiteLLM proxy config (JSON is valid YAML) for one trial."""
    return {
        "model_list": [
            {
                "model_name": "*",
                "litellm_params": {
                    "model": f"openai/{upstream_model}",
                    "api_base": upstream_base_url.rstrip("/"),
                    "api_key": f"os.environ/{api_key_env}",
                    "use_chat_completions_api": True,
                },
            }
        ],
        # No proxy-side retry layer on purpose: harness retry and recovery
        # behavior on 429/5xx is part of what this benchmark measures.
        "litellm_settings": {
            "drop_params": True,
            "callbacks": "study_settings.hook",
        },
        "general_settings": {
            "dangerously_permit_weak_or_unset_master_key": True,
        },
    }


def build_proxy_install_script(home: str = PROXY_HOME) -> str:
    """Idempotent shell commands installing the proxy runtime; zero writes when already present."""
    return f"""if [ ! -x {home}/venv/bin/litellm ] || [ ! -x {home}/venv/bin/model-proxy ]; then
  export UV_PYTHON_INSTALL_DIR={home}/python UV_PYTHON_PREFERENCE=only-managed
  if [ ! -x {home}/uv ]; then
    command -v curl >/dev/null 2>&1 || {{ apt-get update && apt-get install -y curl ca-certificates; }}
    curl -LsSf https://astral.sh/uv/{UV_VERSION}/install.sh | env UV_UNMANAGED_INSTALL={home} sh
  fi
  if [ ! -x {home}/venv/bin/litellm ]; then
    {home}/uv venv --clear --python 3.12 {home}/venv
    {home}/uv pip install --link-mode copy --python {home}/venv/bin/python {shlex.quote(LITELLM_PIN)}
  fi
  # Name argv[0] model-proxy so an agent running `pkill -f python` cannot kill its own model route.
  ln -sf python {home}/venv/bin/model-proxy
fi
"""


def build_proxy_launch_script(home: str = PROXY_HOME, conf_dir: str = PROXY_CONF_DIR, port: int = 4011) -> str:
    """Shell commands to start the proxy via bootstrap.py and health-check it.

    bootstrap.py reads upstream.key, removes the file from disk, loads it into
    this process's environment, and os.execv()s LiteLLM — so the key never
    appears in any OS process command line (`ps` / `systemctl status`).
    """
    return f"""cd {shlex.quote(conf_dir)}
export PYTHONPATH={shlex.quote(conf_dir)}
mkdir -p /logs/agent
nohup {home}/venv/bin/python {shlex.quote(conf_dir + '/bootstrap.py')} >/dev/null 2>&1 </dev/null &
# Probe health with the runtime's own Python (slim/ubuntu images lack curl).
for attempt in $(seq 90); do
  {home}/venv/bin/model-proxy -c "import urllib.request;op=urllib.request.build_opener(urllib.request.ProxyHandler({{}}));op.open('http://127.0.0.1:{port}/health/liveliness',timeout=2).read()" >/dev/null 2>&1 && exit 0
  sleep 2
done
rm -f {shlex.quote(conf_dir + '/upstream.key')} || true
echo "model proxy failed health check; last 80 log lines:" >&2
tail -n 80 /logs/agent/model-proxy.log >&2 || true
exit 1
"""


def build_proxy_bootstrap_source(port: int = 4011, api_key_env: str = "UPSTREAM_API_KEY") -> str:
    return f'''import os

HERE = os.path.dirname(os.path.abspath(__file__))
KEY_FILE = os.path.join(HERE, "upstream.key")
HOME = {PROXY_HOME!r}
PORT = {port}
ENV_NAME = {api_key_env!r}


def main():
    with open(KEY_FILE, "r", encoding="utf-8") as fh:
        key = fh.read().strip()
    try:
        os.remove(KEY_FILE)
    except OSError:
        pass
    os.environ[ENV_NAME] = key
    os.chdir(HERE)
    log = open("/logs/agent/model-proxy.log", "ab", buffering=0)
    devnull = os.open("/dev/null", os.O_RDONLY)
    os.dup2(devnull, 0)
    os.dup2(log.fileno(), 1)
    os.dup2(log.fileno(), 2)
    bin_path = os.path.join(HOME, "venv", "bin", "model-proxy")
    litellm_path = os.path.join(HOME, "venv", "bin", "litellm")
    os.execv(bin_path, [bin_path, litellm_path, "--config", os.path.join(HERE, "config.yaml"), "--host", "127.0.0.1", "--port", str(PORT)])


if __name__ == "__main__":
    main()
'''


INFRA_NO_PROXY_HOSTS = (
    "localhost,127.0.0.1,192.168.64.4,gateway.ijkzen.cn,"
    "deb.debian.org,.debian.org,security.debian.org,ports.ubuntu.com,.ubuntu.com,"
    "nodejs.org,.nodejs.org,registry.npmjs.org,astral.sh,.astral.sh,releases.astral.sh,"
    "mirrors.ustc.edu.cn,npmmirror.com,.npmmirror.com,registry.npmmirror.com"
)

# Pure POSIX sh builtin cleanup (slim images do NOT have pkill/procps installed):
# - kills package-manager and agent binaries by reading /proc/<pid>/comm via `read`;
# - kills every orphaned process whose PPID is 1 (reparented leftovers of the
#   agent exec session, including parent shells that would otherwise spawn new
#   apt-get processes after cleanup), never touching PID 1 or this script ($$);
# - finishes half-configured dpkg state and pins HTTP/1.1 for root curl calls so
#   HTTP/2 stream aborts through a proxy cannot truncate `curl | sh` pipelines.
VERIFIER_PREP_CMD = """for pass in 1 2; do
  for d in /proc/[0-9]*; do
    p=${d#/proc/}
    [ "$p" = "1" ] && continue
    [ "$p" = "$$" ] && continue
    comm=""
    IFS= read -r comm < "$d/comm" 2>/dev/null || continue
    case "$comm" in
      artemisd|opencode|apt-get|apt|dpkg|dpkg-deb|dpkg-query) kill -9 "$p" 2>/dev/null || true ;;
    esac
    line=""
    IFS= read -r line < "$d/stat" 2>/dev/null || continue
    rest=${line##*) }
    set -- $rest
    if [ "${2:-0}" = "1" ]; then
      kill -9 "$p" 2>/dev/null || true
    fi
  done
  sleep 1
done
DEBIAN_FRONTEND=noninteractive dpkg --configure -a >/dev/null 2>&1 || true
(grep -q '^http1.1' /root/.curlrc 2>/dev/null || echo http1.1 >> /root/.curlrc) || true
true
"""


def configure_apt_sources_command(mirror: str = "http://mirrors.ustc.edu.cn") -> str:
    """Rewrite Debian/Ubuntu apt URIs to a fast domestic mirror and set apt timeouts.

    Direct deb.debian.org resolves to overseas Fastly IPs throttled to ~180 KB/s
    here (900s verifier apt timeouts); proxy 502s affect plain-HTTP .deb fetches.
    Domestic mirrors serve 5-10 MB/s directly without proxy and identical signed
    package indexes. Uses `sed` (essential package, always present).
    """
    sed_args = [
        ("http://deb.debian.org/debian-security", f"{mirror}/debian-security"),
        ("https://deb.debian.org/debian-security", f"{mirror}/debian-security"),
        ("http://security.debian.org/debian-security", f"{mirror}/debian-security"),
        ("https://security.debian.org/debian-security", f"{mirror}/debian-security"),
        ("http://security.debian.org", f"{mirror}/debian-security"),
        ("http://deb.debian.org/debian", f"{mirror}/debian"),
        ("https://deb.debian.org/debian", f"{mirror}/debian"),
        ("http://ports.ubuntu.com/ubuntu-ports", f"{mirror}/ubuntu-ports"),
        ("https://ports.ubuntu.com/ubuntu-ports", f"{mirror}/ubuntu-ports"),
        ("http://archive.ubuntu.com/ubuntu", f"{mirror}/ubuntu"),
        ("https://archive.ubuntu.com/ubuntu", f"{mirror}/ubuntu"),
        ("http://security.ubuntu.com/ubuntu", f"{mirror}/ubuntu"),
    ]
    sed_lines = " \\\n    ".join(f"-e {shlex.quote(f's|{src}|{dst}|g')}" for src, dst in sed_args)
    return (
        "for f in /etc/apt/sources.list /etc/apt/sources.list.d/*.list /etc/apt/sources.list.d/*.sources; do\n"
        '  [ -f "$f" ] || continue\n'
        f"  sed -i {sed_lines} \"$f\"\n"
        "done\n"
        "mkdir -p /etc/apt/apt.conf.d\n"
        "printf '%s\\n' 'Acquire::Retries \"10\";' 'Acquire::http::Timeout \"30\";' "
        "'Acquire::https::Timeout \"30\";' 'Acquire::http::Proxy::mirrors.ustc.edu.cn \"DIRECT\";' "
        "> /etc/apt/apt.conf.d/99-artemis-bench-retries\n"
    )


def is_verifier_script_command(command: str) -> bool:
    """Match Harbor's build_execution_command wrapper (`... > .../test-stdout.txt 2>&1`)."""
    return "test.sh" in command and "test-stdout.txt" in command


class ProxyDockerEnvironment(DockerEnvironment):
    """Local Docker environment that starts the loopback proxy after container start."""

    def __init__(
        self,
        *args,
        upstream_model: str,
        upstream_base_url: str,
        api_key_env: str = "UPSTREAM_API_KEY",
        proxy_port: int = 4011,
        native_build: bool = True,
        local_uv_url: str | None = None,
        **kwargs,
    ) -> None:
        self._upstream_model = upstream_model
        self._upstream_base_url = upstream_base_url
        self._api_key_env = api_key_env
        self._proxy_port = proxy_port
        self._local_uv_url = local_uv_url
        self._verifier_prepped = False
        # Harbor's Trial._separate_verifier_env calls env.start(force_build=False)
        # hardcoded, which would otherwise pull amd64-only prebuilt verifier
        # images on arm64 hosts (and skip Dockerfile builds on x86 too). Keep an
        # explicit native_build switch independent of the start() argument.
        self._native_build = native_build
        super().__init__(*args, **kwargs)

    @property
    def is_separate_verifier(self) -> bool:
        # Harbor names separate-verifier sessions "<trial>__verifier__<key>".
        return "__verifier" in self.session_id

    def _infra_env(self, env: dict[str, str] | None) -> dict[str, str]:
        merged = dict(env or {})
        if getattr(self, "_local_uv_url", None):
            # Official cargo-dist installer override: fetches uv-<target>.tar.gz
            # from a local verified mirror instead of flaky GitHub TLS routes.
            merged["UV_DOWNLOAD_URL"] = self._local_uv_url
            merged["INSTALLER_DOWNLOAD_URL"] = self._local_uv_url
        existing_np = merged.get("NO_PROXY") or merged.get("no_proxy") or ""
        parts = [p for p in existing_np.split(",") if p]
        for host in INFRA_NO_PROXY_HOSTS.split(","):
            if host not in parts:
                parts.append(host)
        merged["NO_PROXY"] = ",".join(parts)
        merged["no_proxy"] = merged["NO_PROXY"]
        return merged

    @override
    async def exec(self, command: str, cwd=None, env=None, timeout_sec=None, user=None):
        if getattr(self, "_local_uv_url", None) and not self.is_separate_verifier:
            if not getattr(self, "_verifier_prepped", False) and is_verifier_script_command(command):
                self._verifier_prepped = True
                prep_env = self._infra_env({"DEBIAN_FRONTEND": "noninteractive"})
                try:
                    await super().exec(
                        VERIFIER_PREP_CMD,
                        cwd="/",
                        env=prep_env,
                        timeout_sec=180,
                        user="root",
                    )
                except Exception:
                    # Verifier prep is best-effort hygiene; never block the verifier on it.
                    pass
            return await super().exec(
                command,
                cwd=cwd,
                env=self._infra_env(env),
                timeout_sec=timeout_sec,
                user=user,
            )
        return await super().exec(command, cwd=cwd, env=env, timeout_sec=timeout_sec, user=user)

    @override
    async def start(self, force_build: bool) -> None:
        await super().start(self._native_build)
        await self._configure_apt_sources()
        if self.is_separate_verifier:
            # Verifier environments only run tests; they never get model credentials.
            return
        await self._start_proxy()

    async def _configure_apt_sources(self) -> None:
        await self.exec(
            configure_apt_sources_command(),
            cwd="/",
            user="root",
            timeout_sec=120,
            env={
                "NO_PROXY": "mirrors.ustc.edu.cn,localhost,127.0.0.1",
                "no_proxy": "mirrors.ustc.edu.cn,localhost,127.0.0.1",
            },
        )

    async def _start_proxy(self) -> None:
        if not os.environ.get(self._api_key_env):
            raise RuntimeError(
                f"host environment variable {self._api_key_env} is required to run the model proxy"
            )
        endpoint = urlsplit(self._upstream_base_url)
        if endpoint.scheme not in {"https", "http"} or not endpoint.hostname:
            raise ValueError(f"invalid upstream_base_url: {self._upstream_base_url!r}")
        if self._proxy_port != 4011:
            raise ValueError("proxy_port must be 4011 to match FrontierHarness's loopback convention")

        config = build_litellm_config(
            upstream_model=self._upstream_model,
            upstream_base_url=self._upstream_base_url,
            api_key_env=self._api_key_env,
        )
        # Per-trial root-only config dir in /tmp — never writes into PROXY_HOME,
        # so a read-only prewarmed runtime mount is safe with concurrent trials.
        await self.exec(
            f"mkdir -p {shlex.quote(PROXY_CONF_DIR)} /logs/agent && chmod 700 {shlex.quote(PROXY_CONF_DIR)}"
            # Seed uv's managed CPython into the container-private root cache so
            # verifier `uvx -p 3.13` never downloads 27 MB CPython from GitHub CDN.
            "; if [ -d /opt/artemis-uv-python ]; then "
            "mkdir -p /root/.local/share/uv/python && "
            "cp -a /opt/artemis-uv-python/cpython-* /root/.local/share/uv/python/ 2>/dev/null; "
            "chmod -R u+rwX /root/.local/share/uv/python 2>/dev/null; fi; true",
            user="root",
        )
        with tempfile.TemporaryDirectory(prefix="artemis-proxy-cfg-") as tmp:
            files = {
                "config.yaml": json.dumps(config, indent=2),
                "study_settings.py": PROXY_HOOK_SOURCE,
                "bootstrap.py": build_proxy_bootstrap_source(self._proxy_port, self._api_key_env),
                # Delivered via upload_file (docker cp), never via exec -e argv.
                "upstream.key": os.environ[self._api_key_env] + "\n",
            }
            for name, content in files.items():
                local = Path(tmp) / name
                local.write_text(content, encoding="utf-8")
                target = f"{PROXY_CONF_DIR}/{name}"
                await self.upload_file(local, target)
                await self.exec(f"chmod 600 {shlex.quote(target)}", user="root")

        script = (
            "set -eu\n"
            + build_proxy_install_script(PROXY_HOME)
            + "\n"
            + build_proxy_launch_script(PROXY_HOME, PROXY_CONF_DIR, self._proxy_port)
        )
        # No secrets in exec env (so none appear in `docker compose exec -e` argv).
        proxy_env = {
            "NO_PROXY": "127.0.0.1,localhost",
            "no_proxy": "127.0.0.1,localhost",
        }
        result = await self.exec(script, env=proxy_env, timeout_sec=1800, user="root")
        if result.return_code != 0:
            raise RuntimeError(
                "model proxy failed to start "
                f"(exit {result.return_code}): {(result.stderr or result.stdout or '')[-2000:]}"
            )
