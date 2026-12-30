"""Harbor installed-agent adapter for Artemis's headless `artemisd run` CLI.

`artemisd` and its pinned ripgrep sidecar (`rg-16.0.0`, placed in the same
directory so `searchbin` verifies and installs it) are cross-compiled once on a
build host and uploaded into each trial container. The agent runs one
non-interactive turn with provider config pointed at the container's loopback
model proxy (`auth.type: none` — Artemis never holds the upstream credential).
"""

from __future__ import annotations

import base64
import json
import shlex
from pathlib import Path
from typing import override

from harbor.agents.installed.base import BaseInstalledAgent, with_prompt_template
from harbor.agents.options import InstalledAgentOptions
from harbor.environments.base import BaseEnvironment
from harbor.models.agent.context import AgentContext
from pydantic import Field

REMOTE_INSTALL_DIR = "/opt/artemis-harness"
REMOTE_BIN = f"{REMOTE_INSTALL_DIR}/artemisd"
REMOTE_RG = f"{REMOTE_INSTALL_DIR}/rg-16.0.0"
REMOTE_WORK_DIR = "/tmp/artemis-harness-run"


class ArtemisOptions(InstalledAgentOptions):
    binary_path: str = Field(description="Host path to prebuilt artemisd binary (matching container arch).")
    ripgrep_path: str | None = Field(default=None, description="Host path to pinned rg-16.0.0 for container arch.")
    model_id: str = Field(default="deepseek-v4.1-flash", description="Model id sent to the local proxy.")
    variant: str = Field(default="max", description="Model variant id declared in Artemis config.")
    reasoning_effort: str = Field(default="max", description="Variant reasoningEffort value.")
    protocol: str = Field(default="openai-chat", description="Artemis provider protocol.")
    provider_id: str = Field(default="bench", description="Artemis provider id in generated config.")
    proxy_port: int = Field(default=4011, description="Loopback model proxy port.")
    context_window: int = Field(default=1048576, description="Model context window limit.")
    max_output_tokens: int = Field(default=131072, description="Model output token limit.")
    log_level: str = Field(default="warn", description="artemisd run --log-level.")
    label: str = Field(default="artemis", description="Reported agent_info.name label (useful for same-job A/B variants).")
    harness_config: dict | None = Field(
        default=None,
        description="Optional Artemis global `harness` settings dict written into artemis.json for ablation runs.",
    )


def build_agent_config(
    *,
    model_id: str,
    variant: str = "max",
    reasoning_effort: str = "max",
    protocol: str = "openai-chat",
    provider_id: str = "bench",
    proxy_port: int = 4011,
    context_window: int = 1048576,
    max_output_tokens: int = 131072,
    harness_config: dict | None = None,
) -> tuple[dict, str]:
    """Return (config dict, model reference) for `artemisd run`."""
    ref = f"{provider_id}/{model_id}#{variant}" if variant else f"{provider_id}/{model_id}"
    model_entry: dict = {
        "modelID": model_id,
        "tools": True,
        "limit": {"context": context_window, "output": max_output_tokens},
    }
    if variant:
        model_entry["variants"] = [{"id": variant, "settings": {"reasoningEffort": reasoning_effort}}]
    config = {
        "model": ref,
        "providers": {
            provider_id: {
                "name": "FrontierHarness local model proxy",
                "protocol": protocol,
                "baseURL": f"http://127.0.0.1:{proxy_port}/v1",
                # Loopback proxy has master key disabled; Artemis holds no API key.
                "auth": {"type": "none"},
                "models": {model_id: model_entry},
            }
        },
        # Hides the interactive `question` tool from the model (artemisd run also
        # enforces a hard-deny permission policy at the runtime gate).
        "permissions": {
            "rules": [{"action": "question", "resource": "*", "effect": "deny"}],
        },
    }
    if harness_config is not None:
        config["harness"] = harness_config
    return config, ref


def _base64_write_command(content: str, target: str) -> str:
    """Shell command that writes exact UTF-8 text as the executing user.

    Base64 avoids heredoc delimiter collisions and shell quoting issues for
    arbitrary multi-line prompts containing quotes, backticks, or `$`.
    """
    b64 = base64.b64encode(content.encode("utf-8")).decode("ascii")
    quoted_target = shlex.quote(target)
    return f"printf '%s' {shlex.quote(b64)} | base64 -d > {quoted_target} && chmod 600 {quoted_target}"


class ArtemisAgent(BaseInstalledAgent):
    """Run Artemis non-interactively in a Harbor trial container."""

    options_model = ArtemisOptions
    options: ArtemisOptions

    @staticmethod
    @override
    def name() -> str:
        return "artemis"

    @override
    def to_agent_info(self):
        info = super().to_agent_info()
        if self.options.label:
            info = info.model_copy(update={"name": self.options.label})
        return info

    @override
    def get_version_command(self) -> str:
        return f"{REMOTE_BIN} --version"

    @override
    async def install(self, environment: BaseEnvironment) -> None:
        opts = self.options
        local_bin = Path(opts.binary_path)
        if not local_bin.is_file():
            raise FileNotFoundError(f"artemisd binary not found on runner host: {local_bin}")
        local_rg = Path(opts.ripgrep_path) if opts.ripgrep_path else None
        if local_rg is not None and not local_rg.is_file():
            raise FileNotFoundError(f"ripgrep sidecar not found on runner host: {local_rg}")

        await self.exec_as_root(environment, f"mkdir -p {REMOTE_INSTALL_DIR} /usr/local/bin")
        await environment.upload_file(local_bin, "/tmp/.artemis-harness-artemisd")
        moves = [f"install -m 0755 /tmp/.artemis-harness-artemisd {REMOTE_BIN}"]
        if local_rg is not None:
            await environment.upload_file(local_rg, "/tmp/.artemis-harness-rg")
            moves.append(f"install -m 0755 /tmp/.artemis-harness-rg {REMOTE_RG}")
        moves.append(f"ln -sf {REMOTE_BIN} /usr/local/bin/artemisd")
        await self.exec_as_root(environment, " && ".join(moves))

        result = await self.exec_as_agent(environment, f"{REMOTE_BIN} --version")
        reported = (result.stdout or "").strip().splitlines()
        if reported and reported[0].strip():
            # Harbor calls to_agent_info() after install(), so recording the
            # real binary version here lands it in result.agent_info.version.
            self._version = reported[0].strip()
        self.logger.debug("installed artemisd version: %s", (result.stdout or "").strip())

    @override
    @with_prompt_template
    async def run(
        self,
        instruction: str,
        environment: BaseEnvironment,
        context: AgentContext,
    ) -> None:
        opts = self.options
        config, model_ref = build_agent_config(
            model_id=opts.model_id,
            variant=opts.variant,
            reasoning_effort=opts.reasoning_effort,
            protocol=opts.protocol,
            provider_id=opts.provider_id,
            proxy_port=opts.proxy_port,
            context_window=opts.context_window,
            max_output_tokens=opts.max_output_tokens,
            harness_config=opts.harness_config,
        )
        config_json = json.dumps(config, indent=2, ensure_ascii=False)
        logs_dir = self.environment_logs_dir.as_posix()
        cfg_path = f"{REMOTE_WORK_DIR}/artemis.json"
        prompt_path = f"{REMOTE_WORK_DIR}/instruction.txt"
        state_dir = f"{REMOTE_WORK_DIR}/state"
        result_path = f"{logs_dir}/artemis-result.json"
        stderr_path = f"{logs_dir}/artemisd-stderr.log"

        # Written as the agent user so files are always readable by it even in
        # non-root task images (default_user=None).
        await self.exec_as_agent(
            environment,
            "\n".join(
                [
                    "set -eu",
                    f"mkdir -p {shlex.quote(REMOTE_WORK_DIR)} {shlex.quote(state_dir)} {shlex.quote(logs_dir)}",
                    _base64_write_command(config_json, cfg_path),
                    _base64_write_command(instruction, prompt_path),
                ]
            ),
        )

        # `exec_as_agent` runs with cwd = task workdir; `artemisd run` defaults
        # its workspace root to its current working directory.
        run_cmd = "\n".join(
            [
                f"{REMOTE_BIN} run \\",
                f"  --prompt-file {shlex.quote(prompt_path)} \\",
                f"  --config {shlex.quote(cfg_path)} \\",
                f"  --model {shlex.quote(model_ref)} \\",
                f"  --state-dir {shlex.quote(state_dir)} \\",
                f"  --log-level {shlex.quote(opts.log_level)} \\",
                "  --json",
            ]
        )
        script = "\n".join(
            [
                run_cmd + f" > {shlex.quote(result_path)} 2> {shlex.quote(stderr_path)}",
                "rc=$?",
                f"tail -c 8000 {shlex.quote(stderr_path)} >&2 || true",
                f"cat {shlex.quote(result_path)} || true",
                "exit $rc",
            ]
        )
        try:
            await self.exec_as_agent(
                environment,
                script,
                env={
                    "ARTEMIS_DISABLE_AUTO_UPDATE": "1",
                    "NO_PROXY": "127.0.0.1,localhost",
                    "no_proxy": "127.0.0.1,localhost",
                },
            )
        finally:
            # Best-effort post-run copy of the SQLite event log (plus WAL/SHM)
            # to /logs/agent for offline failure attribution on every outcome,
            # including timeouts and non-zero exits. Runs only after the agent
            # exec call has returned or raised, so it never alters the harness run.
            try:
                copy_cmd = (
                    f"mkdir -p {shlex.quote(logs_dir + '/artemis-state')} && "
                    f"cp -a {shlex.quote(state_dir + '/artemisd.db')}* "
                    f"{shlex.quote(logs_dir + '/artemis-state/')} 2>/dev/null; "
                    f"chmod -R a+r {shlex.quote(logs_dir + '/artemis-state')} 2>/dev/null; true"
                )
                await self.exec_as_root(environment, copy_cmd, timeout_sec=60)
            except Exception:
                pass
