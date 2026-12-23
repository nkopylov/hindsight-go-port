"""Records what Hindsight's claude-code, cursor, antigravity and github-copilot providers do to their programs.

Run with a clean environment, so that nothing of the machine reaches the recordings:

    env -i PATH=/usr/bin:/bin .venv-ref/bin/python tools/clicapture/record.py

It runs every case of cases.json through the original provider with fake.py in place of the real program
and a home directory of its own, and writes testdata/agentcli/<provider>.json: each case with the launches
(arguments, environment changes, input), the reply or the error, and the trace records.
"""

import asyncio
import json
import logging
import os
import pathlib
import re
import shutil
import sys
import tempfile
import types

HERE = pathlib.Path(__file__).resolve().parent
ROOT = HERE.parent.parent
OUT = ROOT / "testdata" / "agentcli"
PROGRAMS = {
    "claude-code": "claude",
    "cursor": "cursor-agent",
    "antigravity": "agy",
    "github-copilot": "copilot-runtime",
}

work = pathlib.Path(tempfile.mkdtemp(prefix="clicapture-")).resolve()
home, bin_dir, tmp = work / "home", work / "bin", work / "tmp"
for d in (home / ".copilot", bin_dir, tmp):
    d.mkdir(parents=True)
(home / ".copilot" / "config.json").write_text('{"lastLoggedInUser":"someone"}')
(home / ".copilot" / "hooks.json").write_text("{}")
for program in PROGRAMS.values():
    (bin_dir / program).write_text(f"#!{sys.executable} -I\n" + (HERE / "fake.py").read_text())
    (bin_dir / program).chmod(0o755)
os.environ.clear()
os.environ.update(
    PATH=f"{bin_dir}:/usr/bin:/bin",
    HOME=str(home),
    TMPDIR=str(tmp),
    HINDSIGHT_API_LLM_PROVIDER="mock",
    COPILOT_CLI_PATH=str(bin_dir / "copilot-runtime"),
    # What an operator's shell may hold.
    ANTHROPIC_API_KEY="ambient-anthropic-key",
    OPENAI_API_KEY="ambient-openai-key",
    CLAUDECODE="1",
    CLAUDE_CODE_ENTRYPOINT="cli",
    CLAUDE_CODE_EFFORT_LEVEL="max",
    CLAUDE_AGENT_SDK_DERIVED_CLIENT_APP="outer/1",
)
tempfile.tempdir = str(tmp)

import claude_agent_sdk._internal.transport.subprocess_cli as subprocess_cli  # noqa: E402

import hindsight_api.config as config  # noqa: E402
import hindsight_api.tracing as tracing  # noqa: E402
from hindsight_api.engine.llm_trace import stash_response_usage  # noqa: E402
from hindsight_api.engine.llm_wrapper import create_llm_provider  # noqa: E402
from hindsight_api.engine.providers.tools_via_schema import ResponseSchema, schema_format  # noqa: E402

# The SDK's wheel brings a real claude: the recording must never start it.
subprocess_cli.SubprocessCLITransport._find_bundled_cli = lambda self: None

logging.disable(logging.CRITICAL)


class Spans:
    def __init__(self):
        self.calls = []

    def record_llm_call(self, **kw):
        error = kw.get("error")
        self.calls.append(
            {
                "response": kw["response_content"],
                "input": kw["input_tokens"],
                "output": kw["output_tokens"],
                "cached": kw.get("cached_tokens") or 0,
                "thoughts": kw.get("thoughts_tokens") or 0,
                "finish_reason": kw.get("finish_reason"),
                "error": f"{type(error).__name__}: {error}" if error else None,
            }
        )


sleeps = []
real_sleep = asyncio.sleep


async def sleep(delay, *args):
    if sys._getframe(1).f_globals["__name__"].startswith("hindsight_api.engine.providers"):
        sleeps.append(delay)
        delay = 0
    return await real_sleep(delay, *args)


asyncio.sleep = sleep


def normal(text):
    text = re.sub(r"[^\s\"'=]*/(hindsight-[a-z-]+-)[A-Za-z0-9_]{8}\b", r"<\1>", text)
    text = re.sub(r"\breq_1_[0-9a-f]{8}\b", "req_1_<hex>", text)
    text = re.sub(r"\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b", "<uuid>", text)
    return text.replace(str(bin_dir), "<bin>").replace(str(tmp), "<tmp>").replace(str(home), "<home>")


def launches(fake_dir):
    out = []
    for i in range(len(list(fake_dir.glob("launch-*.json")))):
        launch = json.loads((fake_dir / f"launch-{i}.json").read_text())
        env = launch.pop("env")
        for own in ("__CF_USER_TEXT_ENCODING", "LC_CTYPE"):  # added by macOS and by the fake's Python
            env.pop(own, None)
        launch["set"] = {k: normal(v) for k, v in sorted(env.items()) if os.environ.get(k) != v}
        launch["unset"] = sorted(k for k in os.environ if k not in env)
        launch["argv"] = [normal(a) for a in launch["argv"]]
        launch["cwd"], launch["stdin"] = normal(launch["cwd"]), normal(launch["stdin"])
        if "frames" in launch:
            launch["frames"] = [normal(f) for f in launch["frames"]]
        out.append({k: v for k, v in launch.items() if v not in ("", {}, [])})
    return out


async def bridge(reader, writer):
    """A runtime at a TCP address: every connection gets a fake process."""
    process = await asyncio.create_subprocess_exec(
        bin_dir / "copilot-runtime", stdin=asyncio.subprocess.PIPE, stdout=asyncio.subprocess.PIPE
    )

    async def pump(source, sink):
        while data := await source.read(65536):
            sink.write(data)
            await sink.drain()
        sink.close()

    await asyncio.gather(pump(reader, process.stdin), pump(process.stdout, writer))
    await process.wait()


async def run(case):
    fake_dir = pathlib.Path(tempfile.mkdtemp(prefix="fake-", dir=work))
    (fake_dir / "scripts.json").write_text(json.dumps(case.get("scripts") or [[]]))
    os.environ["FAKE_DIR"] = str(fake_dir)
    settings = None
    if "settings" in case:
        (home / "settings.json").write_text(case["settings"])
        settings = "~/settings.json"
    cfg = types.SimpleNamespace(llm_claude_code_settings=settings, llm_temperature_verification=0.0)
    config.get_config = lambda: cfg
    spans = Spans()
    tracing.get_span_recorder = lambda: spans
    sleeps.clear()
    stash_response_usage(None)
    fmt = case.get("format")
    base_url = case.get("base_url", "")
    server = None
    if case.get("url"):
        server = await asyncio.start_server(bridge, "127.0.0.1", 0)
        base_url = f"http://127.0.0.1:{server.sockets[0].getsockname()[1]}/"
    want = {}
    provider = None
    try:
        provider = create_llm_provider(
            provider=case["provider"],
            api_key=case.get("api_key", ""),
            base_url=base_url,
            model=case.get("model", "some-model"),
            reasoning_effort=case.get("effort"),
            timeout=case.get("timeout"),
        )
        if case.get("verify"):
            await provider.verify_connection()
        else:
            result = await provider.call(
                messages=case["messages"],
                response_format=schema_format(ResponseSchema(name=fmt["name"], schema=fmt["schema"])) if fmt else None,
                scope="test",
                max_retries=case.get("max_retries", 0),
            )
            want["content"] = result.content
            u = result.usage
            want["usage"] = [u.input_tokens, u.output_tokens, u.total_tokens, u.cached_tokens, u.thoughts_tokens]
    except Exception as e:
        want["error"] = {"class": type(e).__name__, "message": normal(str(e))}
        if getattr(e, "retry_at", None):
            want["error"]["retry_at"] = True
    if provider is not None:
        await provider.cleanup()
    if server is not None:
        server.close()
    want["launches"] = launches(fake_dir)
    if case.get("url"):  # the bridge started it, not the provider
        for launch in want["launches"]:
            del launch["cwd"]
    want["spans"] = [
        {k: normal(v) if isinstance(v, str) else v for k, v in s.items() if v not in (None, 0)} for s in spans.calls
    ]
    want["sleeps"] = list(sleeps)
    del os.environ["FAKE_DIR"]
    return {**case, "want": {k: v for k, v in want.items() if v != []}}


async def main():
    cases = json.loads((HERE / "cases.json").read_text())
    OUT.mkdir(parents=True, exist_ok=True)
    for provider in PROGRAMS:
        recorded = [await run(c) for c in cases if c["provider"] == provider]
        path = OUT / f"{provider}.json"
        path.write_text(json.dumps(recorded, indent=1, ensure_ascii=False) + "\n")
        print(f"{path.relative_to(ROOT)}: {len(recorded)} cases")


try:
    asyncio.run(main())
finally:
    shutil.rmtree(work)
