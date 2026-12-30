"""Unit tests for the FrontierHarness Artemis adapters (no Docker required)."""

from __future__ import annotations

import asyncio
import base64
import json
import shlex
import tempfile
import unittest
import uuid
from pathlib import Path, PurePosixPath
from unittest import mock

from harbor.environments.base import ExecResult
from harbor.job_plan import JobPlan
from harbor.models.job.config import JobConfig
from harbor.models.trial.config import TaskConfig

import artemis_agent
import build_ab_job
import build_job
import opencode_agent
import proxy_env
import run_job
from harbor.agents.installed.opencode import OpenCode


class FakeEnvironment:
    """Records exec/upload calls and simulates a Harbor Linux container."""

    def __init__(self) -> None:
        self.default_user = None
        self.session_id = "trial-test-001"
        self.commands: list[dict] = []
        self.uploads: list[tuple[str, str]] = []
        self.files: dict[str, bytes] = {}

    async def upload_file(self, source_path, target_path: str) -> None:
        p = Path(source_path)
        self.uploads.append((str(p), target_path))
        self.files[target_path] = p.read_bytes()

    async def exec(self, command, cwd=None, env=None, timeout_sec=None, user=None) -> ExecResult:
        self.commands.append(
            {"command": command, "cwd": cwd, "env": env or {}, "timeout_sec": timeout_sec, "user": user}
        )
        return ExecResult(return_code=0, stdout="dev\n", stderr="")


class ProxyEnvTests(unittest.IsolatedAsyncioTestCase):
    async def test_local_uv_mirror_injected_and_verifier_prep_runs_once(self):
        # Invariant: local uv mirror env reaches agent and verifier execs without
        # overriding caller NO_PROXY values, and leftover agent/dpkg processes are
        # cleaned exactly once right before the verifier script, identically for
        # every harness.
        obj = proxy_env.ProxyDockerEnvironment.__new__(proxy_env.ProxyDockerEnvironment)
        obj._local_uv_url = "http://192.168.64.4:18080/0.9.5"
        obj._verifier_prepped = False
        obj.session_id = "trial-clean-1"

        with mock.patch(
            "harbor.environments.docker.docker.DockerEnvironment.exec",
            new=mock.AsyncMock(return_value=ExecResult(return_code=0, stdout="", stderr="")),
        ) as m_exec:
            await obj.exec("echo agent", env={"FOO": "1", "NO_PROXY": "custom.local"})
            self.assertEqual(m_exec.await_count, 1)
            agent_env = m_exec.await_args_list[-1].kwargs["env"]
            self.assertEqual(agent_env["FOO"], "1")
            # Non-verifier execs must NOT get UV_DOWNLOAD_URL (proxy bootstrap
            # installs uv 0.13.5 and must not receive 0.9.5 tarballs).
            self.assertNotIn("UV_DOWNLOAD_URL", agent_env)
            self.assertIn("custom.local", agent_env["NO_PROXY"])
            self.assertIn("192.168.64.4", agent_env["NO_PROXY"])
            self.assertIn("deb.debian.org", agent_env["NO_PROXY"])

            await obj.exec("(/tests/test.sh) > /logs/verifier/test-stdout.txt 2>&1")
            self.assertEqual(m_exec.await_count, 3)  # prep + verifier exec
            prep_call = m_exec.await_args_list[-2]
            self.assertIn("dpkg --configure -a", prep_call.args[0])
            self.assertIn("/proc/[0-9]*", prep_call.args[0])
            self.assertNotIn("pkill", prep_call.args[0])
            self.assertIn("http1.1", prep_call.args[0])
            self.assertEqual(prep_call.kwargs["user"], "root")
            ver_env = m_exec.await_args_list[-1].kwargs["env"]
            self.assertEqual(ver_env["UV_DOWNLOAD_URL"], "http://192.168.64.4:18080/0.9.5")

            # A second verifier command must not repeat prep.
            await obj.exec("(/tests/test.sh) > /logs/verifier/test-stdout.txt 2>&1")
            self.assertEqual(m_exec.await_count, 4)

    async def test_local_uv_disabled_leaves_exec_env_untouched(self):
        obj = proxy_env.ProxyDockerEnvironment.__new__(proxy_env.ProxyDockerEnvironment)
        obj._local_uv_url = None
        obj._verifier_prepped = False
        obj.session_id = "trial-clean-2"
        with mock.patch(
            "harbor.environments.docker.docker.DockerEnvironment.exec",
            new=mock.AsyncMock(return_value=ExecResult(return_code=0, stdout="", stderr="")),
        ) as m_exec:
            await obj.exec("(/tests/test.sh) > /logs/verifier/test-stdout.txt 2>&1")
            self.assertEqual(m_exec.await_count, 1)
            self.assertIsNone(m_exec.await_args_list[-1].kwargs["env"])

    def test_proxy_config_pins_upstream_and_keeps_retry_out_of_proxy(self):
        secret = "sk-test-secret-value"
        cfg = proxy_env.build_litellm_config(
            upstream_model="deepseek-v4.1-flash",
            upstream_base_url="https://gateway.ijkzen.cn/v1/",
            api_key_env="UPSTREAM_API_KEY",
        )
        entry = cfg["model_list"][0]
        self.assertEqual(entry["model_name"], "*")
        params = entry["litellm_params"]
        self.assertEqual(params["model"], "openai/deepseek-v4.1-flash")
        self.assertEqual(params["api_base"], "https://gateway.ijkzen.cn/v1")
        self.assertEqual(params["api_key"], "os.environ/UPSTREAM_API_KEY")
        self.assertTrue(params["use_chat_completions_api"])
        self.assertNotIn(secret, json.dumps(cfg))
        self.assertNotIn("num_retries", cfg["litellm_settings"])

    async def test_proxy_hook_forces_effort_and_cap_but_spares_side_calls(self):
        ns: dict = {}
        exec(proxy_env.PROXY_HOOK_SOURCE, ns)
        hook = ns["hook"]
        settings_cls = type(hook)
        self.assertTrue(issubclass(settings_cls, object))

        kwargs = {"max_tokens": 8192, "thinking": {"type": "enabled"}, "reasoning_effort": "low"}
        out = await hook.async_pre_call_deployment_hook(kwargs, "acompletion")
        self.assertIsNotNone(out)
        self.assertEqual(out["max_tokens"], 131072)
        self.assertEqual(out["reasoning_effort"], "max")
        self.assertNotIn("thinking", out)

        side = {"max_completion_tokens": 512}
        out_side = await hook.async_pre_call_deployment_hook(side, "acompletion")
        self.assertEqual(out_side["max_tokens"], 512)
        self.assertEqual(out_side["reasoning_effort"], "max")
        self.assertNotIn("max_completion_tokens", out_side)

        non_chat = {"max_tokens": 10, "reasoning_effort": "low"}
        self.assertIsNone(await hook.async_pre_call_deployment_hook(non_chat, "aembedding"))
        self.assertEqual(non_chat["reasoning_effort"], "low")

    async def test_proxy_hook_records_stream_and_nonstream_usage_to_file(self):
        import json as _json

        ns: dict = {}
        exec(proxy_env.PROXY_HOOK_SOURCE, ns)
        with tempfile.TemporaryDirectory() as td:
            log_path = Path(td) / "usage.jsonl"
            ns["USAGE_LOG"] = str(log_path)
            hook = ns["hook"]

            class FakeUsage:
                def model_dump(self):
                    return {"prompt_tokens": 100, "completion_tokens": 20, "total_tokens": 120}

            class FakeResp:
                usage = FakeUsage()

            from datetime import datetime, timedelta

            t0 = datetime.now()
            t1 = t0 + timedelta(milliseconds=250)
            await hook.async_log_success_event({"model": "m1"}, FakeResp(), t0, t1)
            await hook.async_log_stream_success_event({"model": "m1"}, FakeResp(), t0, t1)
            # Missing usage must be silently skipped, never raising into LiteLLM.
            await hook.async_log_stream_success_event({"model": "m1"}, object(), t0, t1)

            lines = log_path.read_text().strip().splitlines()
            self.assertEqual(len(lines), 2)
            rec = _json.loads(lines[0])
            self.assertEqual(rec["usage"]["total_tokens"], 120)
            self.assertAlmostEqual(rec["duration_ms"], 250.0, places=1)

    async def test_start_forces_native_build_even_for_separate_verifier_and_skips_proxy(self):
        obj = proxy_env.ProxyDockerEnvironment.__new__(proxy_env.ProxyDockerEnvironment)
        obj._native_build = True
        obj._proxy_port = 4011

        obj.session_id = "trial-x__verifier__trial"
        with mock.patch("harbor.environments.docker.docker.DockerEnvironment.start", new=mock.AsyncMock()) as m_start, \
            mock.patch.object(obj, "_start_proxy", new=mock.AsyncMock()) as m_proxy, \
            mock.patch.object(obj, "_configure_apt_sources", new=mock.AsyncMock()) as m_apt:
            # Harbor passes force_build=False for separate verifiers; must be overridden to True.
            await obj.start(force_build=False)
            m_start.assert_awaited_once_with(True)
            m_proxy.assert_not_called()
            m_apt.assert_awaited_once()

        obj.session_id = "trial-agent"
        with mock.patch("harbor.environments.docker.docker.DockerEnvironment.start", new=mock.AsyncMock()) as m_start, \
            mock.patch.object(obj, "_start_proxy", new=mock.AsyncMock()) as m_proxy, \
            mock.patch.object(obj, "_configure_apt_sources", new=mock.AsyncMock()) as m_apt:
            await obj.start(force_build=False)
            m_start.assert_awaited_once_with(True)
            m_proxy.assert_called_once()
            m_apt.assert_awaited_once()

    async def test_prep_and_apt_and_opencode_install_scripts_are_valid_shell(self):
        import subprocess

        for label, script in [
            ("verifier prep", proxy_env.VERIFIER_PREP_CMD),
            ("apt sources", proxy_env.configure_apt_sources_command()),
            ("opencode install", opencode_agent.build_opencode_install_script("1.19.4")),
        ]:
            r = subprocess.run(["bash", "-n"], input=script.encode(), capture_output=True)
            self.assertEqual(r.returncode, 0, f"{label} bash -n failed: {r.stderr.decode()}")

        apt_cmd = proxy_env.configure_apt_sources_command()
        self.assertIn("mirrors.ustc.edu.cn/debian-security", apt_cmd)
        self.assertIn("mirrors.ustc.edu.cn/ubuntu-ports", apt_cmd)
        self.assertIn('Acquire::Retries "10";', apt_cmd)
        self.assertIn('Acquire::http::Timeout "30";', apt_cmd)

        oc_script = opencode_agent.build_opencode_install_script("1.19.4")
        self.assertNotIn("npm i -g", oc_script)
        self.assertIn("registry.npmmirror.com/$pkg/-/$pkg-1.19.4.tgz", oc_script)
        self.assertIn("registry.npmjs.org/$pkg/-/$pkg-1.19.4.tgz", oc_script)

    async def test_proxy_environment_starts_proxy_for_agent_but_not_verifier(self):
        cfg = proxy_env.build_litellm_config(
            upstream_model="m", upstream_base_url="https://example.invalid/v1"
        )
        self.assertIn("model_list", cfg)

        with mock.patch.dict("os.environ", {"UPSTREAM_API_KEY": "sk-never-in-agent-env"}, clear=False):
            with tempfile.TemporaryDirectory() as td:
                env = FakeEnvironment()
                # Build a minimal object bypassing DockerEnvironment.__init__ I/O
                # while exercising real _start_proxy() exec/upload logic.
                obj = proxy_env.ProxyDockerEnvironment.__new__(proxy_env.ProxyDockerEnvironment)
                obj._upstream_model = "m"
                obj._upstream_base_url = "https://example.invalid/v1"
                obj._api_key_env = "UPSTREAM_API_KEY"
                obj._proxy_port = 4011
                obj.session_id = "trial-abc"
                obj.exec = env.exec
                obj.upload_file = env.upload_file

                await obj._start_proxy()
                proxy_scripts = [c for c in env.commands if "bootstrap.py" in c["command"] and "nohup" in c["command"]]
                self.assertTrue(proxy_scripts)
                start_call = proxy_scripts[-1]
                self.assertEqual(start_call["user"], "root")
                # Secret never travels in exec env or shell command text.
                self.assertNotIn("UPSTREAM_API_KEY", start_call["env"])
                self.assertNotIn("sk-never-in-agent-env", start_call["command"])
                for call in env.commands:
                    self.assertNotIn("sk-never-in-agent-env", call["command"])
                    self.assertNotIn("sk-never-in-agent-env", json.dumps(call["env"]))
                # Secret uploaded via upload_file as root-only key file, removed by bootstrap.
                key_uploads = [(src, dst) for src, dst in env.uploads if dst.endswith("/upstream.key")]
                self.assertEqual(len(key_uploads), 1)
                self.assertTrue(any("artemis-uv-python" in c["command"] for c in env.commands))
                self.assertIn("os.remove(KEY_FILE)", proxy_env.build_proxy_bootstrap_source())
                self.assertIn("os.execv(", proxy_env.build_proxy_bootstrap_source())


class ArtemisAgentTests(unittest.IsolatedAsyncioTestCase):
    async def test_agent_install_and_run_isolate_secrets_and_preserve_prompt(self):
        secret = "sk-live-super-secret"
        prompt = (
            "Fix the parser.\n"
            "Handle 'single quotes', \"double quotes\", `backticks`, $(touch /tmp/pwn), $HOME, and ${VAR}.\n"
            "EOF\n"
            "Trailing line without newline?"
        )
        with tempfile.TemporaryDirectory() as td:
            bin_path = Path(td) / "artemisd"
            rg_path = Path(td) / "rg-16.0.0"
            bin_path.write_bytes(b"fake-elf-binary")
            rg_path.write_bytes(b"fake-rg-binary")
            logs_dir = Path(td) / "logs"
            logs_dir.mkdir()

            agent = artemis_agent.ArtemisAgent(
                logs_dir=logs_dir,
                binary_path=str(bin_path),
                ripgrep_path=str(rg_path),
                model_id="deepseek-v4.1-flash",
                variant="max",
                reasoning_effort="max",
                environment_logs_dir=PurePosixPath("/logs/agent"),
            )
            env = FakeEnvironment()
            with mock.patch.dict("os.environ", {"UPSTREAM_API_KEY": secret}, clear=False):
                await agent.install(env)
                await agent.run(instruction=prompt, environment=env, context=object())

            self.assertEqual(len(env.uploads), 2)
            for call in env.commands:
                self.assertNotIn(secret, call["command"])
                for k, v in call["env"].items():
                    self.assertNotIn(secret, str(v), f"secret leaked via env {k}")
                    self.assertNotIn("UPSTREAM_API_KEY", k)

            # Decode base64 writes and verify exact prompt + config round-trip.
            decoded_files: dict[str, str] = {}
            for call in env.commands:
                cmd = call["command"]
                for segment in cmd.split("\n"):
                    if "base64 -d >" not in segment:
                        continue
                    tokens = shlex.split(segment)
                    # ['printf', '%s', '<b64>', '|', 'base64', '-d', '>', '<target>']
                    idx = tokens.index("base64")
                    b64_text = tokens[2]
                    target = tokens[idx + 3]
                    decoded_files[target] = base64.b64decode(b64_text).decode("utf-8")

            prompt_writes = [v for k, v in decoded_files.items() if k.endswith("instruction.txt")]
            self.assertEqual(prompt_writes, [prompt])

            cfg_writes = [
                json.loads(v)
                for k, v in decoded_files.items()
                if k.endswith("artemis.json")
            ]
            self.assertEqual(len(cfg_writes), 1)
            cfg = cfg_writes[0]
            self.assertEqual(cfg["model"], "bench/deepseek-v4.1-flash#max")
            prov = cfg["providers"]["bench"]
            self.assertEqual(prov["baseURL"], "http://127.0.0.1:4011/v1")
            self.assertEqual(prov["auth"], {"type": "none"})
            self.assertEqual(prov["protocol"], "openai-chat")
            m = prov["models"]["deepseek-v4.1-flash"]
            self.assertEqual(m["variants"][0]["settings"]["reasoningEffort"], "max")
            self.assertEqual(m["limit"]["output"], 131072)
            self.assertIn({"action": "question", "resource": "*", "effect": "deny"}, cfg["permissions"]["rules"])

            run_calls = [c for c in env.commands if "artemisd run" in c["command"] or "/opt/artemis-harness/artemisd run" in c["command"]]
            self.assertEqual(len(run_calls), 1)
            self.assertIn("--prompt-file", run_calls[0]["command"])
            self.assertIn("artemis-result.json", run_calls[0]["command"])


    async def test_proxy_install_script_does_zero_writes_when_runtime_present(self):
        import subprocess

        with tempfile.TemporaryDirectory() as td:
            home = Path(td) / "proxy"
            bindir = home / "venv" / "bin"
            bindir.mkdir(parents=True)
            (bindir / "litellm").write_text("#!/bin/sh\n", encoding="utf-8")
            (bindir / "model-proxy").write_text("#!/bin/sh\n", encoding="utf-8")
            (bindir / "litellm").chmod(0o755)
            (bindir / "model-proxy").chmod(0o755)

            script = "set -eu\n" + proxy_env.build_proxy_install_script(str(home))
            subprocess.run(["sh", "-c", script], check=True, timeout=10)
            # No uv dir, no python dir created, model-proxy still plain file (not replaced by symlink).
            self.assertFalse((home / "uv").exists())
            self.assertFalse((home / "python").exists())
            self.assertFalse((bindir / "model-proxy").is_symlink())

    def test_job_mounts_prewarmed_proxy_runtime_read_only(self):
        cfg = build_job.build_job_config(
            job_name="j",
            jobs_dir="/tmp/jobs",
            dataset_path="/tmp/tasks",
            upstream_model="deepseek-v4.1-flash",
            upstream_base_url="https://gateway.ijkzen.cn/v1",
            artemis_binary="/opt/bin/artemisd",
            proxy_cache_dir="/srv/cache/proxy-home",
        )
        self.assertEqual(
            cfg["environment"]["mounts"],
            [
                {
                    "type": "bind",
                    "source": "/srv/cache/proxy-home",
                    "target": "/opt/artemis-fhe-proxy",
                    "read_only": True,
                }
            ],
        )


class OpenCodeAdapterTests(unittest.IsolatedAsyncioTestCase):
    def test_run_logic_is_exact_harbor_opencode_implementation(self):
        # run() and its config/trajectory parsing must not diverge from Harbor's OpenCode.
        self.assertIs(opencode_agent.BenchOpenCode.run, OpenCode.run)
        self.assertEqual(opencode_agent.BenchOpenCode.name(), "opencode")

    async def test_install_uses_node_tarball_and_never_raw_github(self):
        agent = opencode_agent.BenchOpenCode(
            logs_dir=Path(tempfile.mkdtemp()),
            version="1.19.4",
        )
        env = FakeEnvironment()
        # Unit-test only our install script; SYSTEM_PACKAGES keys were verified
        # against real Harbor separately.
        agent.ensure_system_dependencies = mock.AsyncMock()
        await agent.install(env)
        all_cmds = "\n".join(c["command"] for c in env.commands)
        self.assertNotIn("raw.githubusercontent.com", all_cmds)
        self.assertNotIn("nvm", all_cmds)
        self.assertIn("nodejs.org/dist/", all_cmds)
        self.assertIn("opencode-linux-$narch", all_cmds)
        self.assertIn("1.19.4", all_cmds)
        self.assertNotIn("npm i -g", all_cmds)
        # Install runs as root into /usr/local; version check runs as agent user.
        root_calls = [c for c in env.commands if c["user"] == "root" and "opencode-bin" in c["command"]]
        self.assertEqual(len(root_calls), 1)


class JobConfigTests(unittest.TestCase):
    def test_job_config_defaults_pair_both_harnesses_on_same_loopback_proxy(self):
        cfg = build_job.build_job_config(
            job_name="j",
            jobs_dir="/tmp/jobs",
            dataset_path="/tmp/tasks",
            upstream_model="deepseek-v4.1-flash",
            upstream_base_url="https://gateway.ijkzen.cn/v1",
            artemis_binary="/opt/bin/artemisd",
            ripgrep_binary="/opt/bin/rg-16.0.0",
        )
        self.assertEqual(cfg["n_attempts"], 4)
        self.assertEqual(cfg["n_concurrent_trials"], 2)
        self.assertTrue(cfg["environment"]["force_build"])
        self.assertEqual(cfg["environment"]["import_path"], "proxy_env:ProxyDockerEnvironment")
        self.assertEqual(len(cfg["agents"]), 2)
        self.assertEqual(cfg["agents"][0]["import_path"], "artemis_agent:ArtemisAgent")
        self.assertEqual(cfg["agents"][1]["import_path"], "opencode_agent:BenchOpenCode")
        oc_kwargs = cfg["agents"][1]["kwargs"]
        self.assertEqual(oc_kwargs["version"], "1.19.4")
        self.assertTrue(oc_kwargs["disable_web_search"])
        oc_base = oc_kwargs["opencode_config"]["provider"]["bench"]["options"]["baseURL"]
        self.assertEqual(oc_base, "http://127.0.0.1:4011/v1")

    def test_harbor_job_plan_interleaves_harnesses_per_attempt_round(self):
        raw = build_job.build_job_config(
            job_name="j",
            jobs_dir="/tmp/jobs",
            dataset_path="/tmp/tasks",
            upstream_model="deepseek-v4.1-flash",
            upstream_base_url="https://gateway.ijkzen.cn/v1",
            artemis_binary="/opt/bin/artemisd",
            tasks=["*/task-a", "*/task-b"],
            attempts=2,
        )
        jc = JobConfig.model_validate(raw)
        t1 = TaskConfig(path=Path("/tmp/tasks/task-a"))
        t2 = TaskConfig(path=Path("/tmp/tasks/task-b"))
        trials = JobPlan.build_trial_configs(config=jc, task_configs=[t1, t2], job_id=uuid.uuid4())
        self.assertEqual(len(trials), 2 * 2 * 2)  # 2 attempts x 2 tasks x 2 agents

        def label(tc) -> tuple[str, str]:
            task_name = tc.task.path.name
            agent_name = "artemis" if (tc.agent.import_path and "ArtemisAgent" in tc.agent.import_path) else "opencode"
            return task_name, agent_name

        order = [label(tc) for tc in trials]
        # First 4 trials (round 1) must cover every (task, agent) pair once.
        self.assertEqual(len(set(order[:4])), 4)
        self.assertEqual(set(order[:4]), set(order[4:]))


class SupervisorTests(unittest.TestCase):
    def test_failed_start_is_followed_by_resume_and_clean_exit(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            marker = root / "called-run"
            fake_harbor = root / "fake-harbor"
            # First `run` fails after creating the job dir; subsequent `resume` exits 0.
            fake_harbor.write_text(
                    "#!/bin/sh\n"
                    f'if [ ! -f "{marker}" ]; then\n'
                    f'  touch "{marker}"\n'
                    f'  mkdir -p "{root}/job"\n'
                    '  echo "{}" > ' f'"{root}/job/config.json"\n'
                    '  exit 1\n'
                    "fi\n"
                    "exit 0\n",
                encoding="utf-8",
            )
            fake_harbor.chmod(0o755)
            job_json = root / "job.json"
            job_json.write_text("{}", encoding="utf-8")
            run_job.STOP_REQUESTED = False
            rc = run_job.run_supervised(
                job_json=job_json,
                job_dir=root / "job",
                harbor_bin=str(fake_harbor),
                pythonpath=str(root),
                backoff_base_sec=0.01,
                backoff_max_sec=0.02,
            )
            self.assertEqual(rc, 0)
            self.assertTrue(marker.exists())


if __name__ == "__main__":
    unittest.main()


class ArtemisLabelTests(unittest.TestCase):
    def test_label_overrides_reported_agent_info_name(self):
        with tempfile.TemporaryDirectory() as td:
            b = Path(td) / "artemisd"
            b.write_bytes(b"x")
            agent = artemis_agent.ArtemisAgent(logs_dir=Path(td), binary_path=str(b), label="artemis-p0")
            info = agent.to_agent_info()
            self.assertEqual(info.name, "artemis-p0")
            default_agent = artemis_agent.ArtemisAgent(logs_dir=Path(td), binary_path=str(b))
            self.assertEqual(default_agent.to_agent_info().name, "artemis")


class AbJobTests(unittest.TestCase):
    def test_ab_job_pairs_two_binaries_same_model(self):
        cfg = build_ab_job.build_ab_job_config(
            job_name="ab",
            jobs_dir="/tmp/jobs",
            dataset_path="/tmp/tasks",
            base_binary="/b/base",
            candidate_binary="/b/cand",
            ripgrep_binary="/b/rg",
            upstream_model="deepseek-v4.1-flash",
            upstream_base_url="https://example.com/v1",
            attempts=2,
            tasks=["t1"],
            proxy_cache_dir="/cache",
        )
        self.assertEqual(len(cfg["agents"]), 2)
        k0, k1 = cfg["agents"][0]["kwargs"], cfg["agents"][1]["kwargs"]
        self.assertEqual(k0["binary_path"], "/b/base")
        self.assertEqual(k1["binary_path"], "/b/cand")
        self.assertEqual(k0["label"], "artemis-base")
        self.assertEqual(k1["label"], "artemis-candidate")
        self.assertEqual(k0["model_id"], k1["model_id"])
        self.assertTrue(cfg["environment"]["kwargs"]["native_build"])
        self.assertEqual(cfg["environment"]["mounts"][0]["source"], "/cache")

    def test_harness_config_optional_passthrough_and_default_omission(self):
        base = artemis_agent.build_agent_config(model_id="deepseek-v4.1-flash")[0]
        self.assertNotIn("harness", base)
        merged, _ = artemis_agent.build_agent_config(
            model_id="deepseek-v4.1-flash",
            harness_config={"streamLoopGuard": True, "maxSteps": 120},
        )
        self.assertEqual(merged["harness"], {"streamLoopGuard": True, "maxSteps": 120})
        cfg = build_ab_job.build_ab_job_config(
            job_name="ab-p1",
            jobs_dir="/tmp/jobs",
            dataset_path="/tmp/tasks",
            base_binary="/b/base",
            candidate_binary="/b/cand",
            ripgrep_binary="/b/rg",
            upstream_model="deepseek-v4.1-flash",
            upstream_base_url="https://example.com/v1",
            candidate_harness_config={"verifyEditGuard": False},
        )
        self.assertNotIn("harness_config", cfg["agents"][0]["kwargs"])
        self.assertEqual(cfg["agents"][1]["kwargs"]["harness_config"], {"verifyEditGuard": False})

    def test_compare_ab_counts_empty_succeeded_and_pairs_rewards(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            for i, (label, outcome, text, rew) in enumerate([
                ("artemis-base", "succeeded", "", 0.0),
                ("artemis-candidate", "succeeded", "done", 1.0),
            ]):
                tdir = root / f"t1__case{i}"
                (tdir / "agent").mkdir(parents=True)
                (tdir / "config.json").write_text(json.dumps({"task": {"path": "/x/t1"}}))
                (tdir / "result.json").write_text(json.dumps({
                    "trial_name": f"t1__case{i}",
                    "agent_info": {"name": label},
                    "verifier_result": {"rewards": {"reward": rew}},
                }))
                (tdir / "agent" / "artemis-result.json").write_text(json.dumps({
                    "outcome": outcome, "text": text,
                }))
            import compare_ab
            s = compare_ab.analyze_job(root)
            self.assertEqual(s["variants"]["artemis-base"]["empty_succeeded"], 1)
            self.assertEqual(s["variants"]["artemis-candidate"]["empty_succeeded"], 0)
            self.assertEqual(s["variants"]["artemis-candidate"]["passes"], 1)
            self.assertEqual(s["tasks"]["t1"]["artemis-base"], [0.0])
            self.assertEqual(s["tasks"]["t1"]["artemis-candidate"], [1.0])
