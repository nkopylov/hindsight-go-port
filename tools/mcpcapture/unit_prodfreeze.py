"""Run api-slim's MCP unit tests (reference/ at 47831d5) on the production freeze (P5.0b).

    .venv-ref/bin/python -I tools/mcpcapture/unit_prodfreeze.py           # rewrite the fail list
    .venv-ref/bin/python -I tools/mcpcapture/unit_prodfreeze.py --check   # rerun, compare with the committed list

The tests run against the installed 1.3.0 wheel in `.venv-ref` (fastmcp 4.2.6, mcp 2.3.0, pydantic 2.14.4), not
against `reference/`: they are copied into a scratch directory with their conftest. pytest and its plugins come
from a side directory (`runs/cache/pytest-prodfreeze`, versions pinned from reference/uv.lock) so `.venv-ref`
stays untouched. The conftest's database fixtures get a scratch pg0 Postgres. JUnit XML goes to
`runs/p5/mcp-unit-prodfreeze.xml`; the failing (and skipped) tests to `testdata/mcp/unit-prodfreeze-fail.txt`.
"""

from __future__ import annotations

import argparse
import os
import re
import shutil
import socket
import subprocess
import sys
import tempfile
import xml.etree.ElementTree as ET
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
REF_PY = REPO / ".venv-ref" / "bin" / "python"
TESTS = REPO / "reference" / "hindsight-api-slim" / "tests"
SITE = REPO / "runs" / "cache" / "pytest-prodfreeze"
JUNIT = REPO / "runs" / "p5" / "mcp-unit-prodfreeze.xml"
FAIL_LIST = REPO / "testdata" / "mcp" / "unit-prodfreeze-fail.txt"
REF_COMMIT = "47831d5"
PYTEST_PINS = [
    "pytest==9.0.3",
    "pytest-asyncio==1.3.0",
    "pytest-timeout==2.4.0",
    "pluggy==1.6.0",
    "iniconfig==2.3.0",
    "pytest-xdist==3.8.0",
    "execnet==2.1.2",
]
SHIM = """

@pytest.fixture(scope="session")
def embeddings():
    from hindsight_api.engine.embeddings import create_embeddings_from_env

    emb = create_embeddings_from_env()
    loop = asyncio.new_event_loop()
    try:
        loop.run_until_complete(emb.initialize())
    finally:
        loop.close()
    return emb


@pytest.fixture(scope="session")
def cross_encoder():
    from hindsight_api.engine.cross_encoder import RRFPassthroughCrossEncoder

    ce = RRFPassthroughCrossEncoder()
    loop = asyncio.new_event_loop()
    try:
        loop.run_until_complete(ce.initialize())
    finally:
        loop.close()
    return ce
"""
INI = """[pytest]
asyncio_mode = auto
asyncio_default_fixture_loop_scope = function
timeout = 300
markers =
    oracle: Oracle 23ai integration tests
    hs_llm_mat: LLM minimum acceptance tests
    hs_llm_core: core pipeline tests that need a real LLM
    integration: live external-API integration tests
    slow: slow tests
    memory_backend_incompatible: Postgres-internal state
"""


def ensure_site() -> None:
    have = (
        {
            p.name.split("-")[0].lower().replace("_", "-")
            + "=="
            + p.name.split("-")[1].removesuffix(".dist-info")
            for p in SITE.glob("*.dist-info")
        }
        if SITE.exists()
        else set()
    )
    if have == set(PYTEST_PINS):
        return
    shutil.rmtree(SITE, ignore_errors=True)
    subprocess.run(
        [
            "uv",
            "pip",
            "install",
            "--target",
            str(SITE),
            "--python",
            str(REF_PY),
            "--no-deps",
            *PYTEST_PINS,
        ],
        check=True,
    )


def free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def run_pytest(scratch: Path, junit: Path) -> int:
    from pg0 import Pg0

    tests = scratch / "tests"
    tests.mkdir(parents=True)
    (tests / "conftest.py").write_text(
        (TESTS / "conftest.py").read_text(encoding="utf-8") + SHIM, encoding="utf-8"
    )
    for f in sorted(TESTS.glob("test_mcp_*.py")):
        shutil.copy(f, tests / f.name)
    (scratch / "pytest.ini").write_text(INI, encoding="utf-8")
    import hindsight_api

    (scratch / "hindsight_api").symlink_to(
        Path(hindsight_api.__file__).parent, target_is_directory=True
    )
    pg = Pg0(
        name=f"hs-mcpunit-{os.getpid()}",
        port=free_port(),
        username="hindsight",
        password="hindsight",
        database="hindsight",
        data_dir=str(scratch / "pgdata"),
    )
    pg.start()
    stub = subprocess.Popen(
        [
            str(REF_PY),
            "-I",
            str(REPO / "harness" / "devstub" / "devstub.py"),
            "--port",
            "0",
        ],
        stdout=subprocess.PIPE,
        text=True,
        env={"PATH": "/usr/bin:/bin"},
    )
    try:
        stub_url = stub.stdout.readline().strip().rsplit(" ", 1)[-1]
        if not stub_url.startswith("http://"):
            raise RuntimeError(f"devstub did not start: {stub_url!r}")
        db_url = pg.uri if isinstance(pg.uri, str) else pg.uri()
        env = {
            "PATH": "/usr/bin:/bin",
            "HOME": os.environ.get("HOME", "/"),
            "PYTHONPATH": str(SITE),
            "PYTHONHASHSEED": "0",
            "PYTHONDONTWRITEBYTECODE": "1",
            "TZ": "UTC",
            "HINDSIGHT_API_DATABASE_URL": db_url,
            "HINDSIGHT_API_EMBEDDINGS_PROVIDER": "openai",
            "HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL": "openai/text-embedding-3-small",
            "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY": "dummy",
            "HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL": stub_url,
        }
        cmd = [
            str(REF_PY),
            "-s",
            "-m",
            "pytest",
            "-c",
            str(scratch / "pytest.ini"),
            "--rootdir",
            str(scratch),
            "-p",
            "no:cacheprovider",
            "--continue-on-collection-errors",
            "-q",
            "-rfEs",
            f"--junitxml={junit}",
            "tests",
        ]
        return subprocess.run(cmd, cwd=scratch, env=env, check=False).returncode
    finally:
        stub.terminate()
        stub.wait()
        try:
            pg.drop()
        except Exception as e:  # noqa: BLE001
            print(f"warning: pg0 drop: {e}", file=sys.stderr)


def first_line(msg: str) -> str:
    line = (msg or "").strip().splitlines()[0] if (msg or "").strip() else ""
    line = re.sub(r"0x[0-9a-f]+", "0x…", line)
    return line[:200]


def fail_list(junit: Path) -> str:
    root = ET.parse(junit).getroot()
    rows: dict[str, list[str]] = {"failed": [], "error": [], "skipped": []}
    total = 0
    for tc in root.iter("testcase"):
        total += 1
        cls = re.sub(r"^tests\.", "", tc.get("classname", ""))
        mod, _, klass = cls.partition(".")
        name = (
            (f"tests/{mod}.py::" + (f"{klass}::" if klass else "") + tc.get("name"))
            if mod
            else tc.get("name")
        )
        for status in ("failure", "error", "skipped"):
            el = tc.find(status)
            if el is not None:
                key = {"failure": "failed"}.get(status, status)
                rows[key].append(f"{key}\t{name}\t{first_line(el.get('message', ''))}")
                break
    head = [
        f"# api-slim tests/test_mcp_*.py at {REF_COMMIT} on the production freeze (hindsight-api-slim 1.3.0 wheel,",
        "# fastmcp 4.2.6, mcp 2.3.0, pydantic 2.14.4). Generated by tools/mcpcapture/unit_prodfreeze.py; do not edit.",
        "# Columns: status, test id, first line of the pytest message. P5.24-P5.28 do not port failed/error tests",
        "# (skipped: the test skips itself on this code).",
        "# Harness shim (appended to the copied conftest): `embeddings` = OpenAI-compatible against harness/devstub,",
        "# `cross_encoder` = RRFPassthroughCrossEncoder, so the `memory` fixture runs without the local-ml extra.",
        (
            f"# collected {total}: failed {len(rows['failed'])}, error {len(rows['error'])}, "
            f"skipped {len(rows['skipped'])}, passed {total - sum(len(v) for v in rows.values())}"
        ),
    ]
    body = sorted(rows["failed"]) + sorted(rows["error"]) + sorted(rows["skipped"])
    return "\n".join(head + body) + "\n"


def summary(text: str) -> str:
    return next(
        x for x in text.splitlines() if x.startswith("# collected ")
    ).removeprefix("# ")


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument(
        "--check",
        action="store_true",
        help="rerun and compare with the committed fail list",
    )
    args = ap.parse_args()
    ensure_site()
    with tempfile.TemporaryDirectory(prefix="mcpunit-") as tmp:
        junit = Path(tmp) / "junit.xml"
        code = run_pytest(Path(tmp) / "run", junit)
        if not junit.exists():
            print(f"pytest exited {code} without a JUnit report", file=sys.stderr)
            return 2
        JUNIT.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(junit, JUNIT)
        text = fail_list(junit)
    if args.check:
        if FAIL_LIST.read_text(encoding="utf-8") != text:
            print(f"{FAIL_LIST} differs from this run", file=sys.stderr)
            sys.stderr.write(text)
            return 1
        print(f"unit fail list equal to {FAIL_LIST}: " + summary(text))
        return 0
    FAIL_LIST.write_text(text, encoding="utf-8")
    print(f"wrote {FAIL_LIST} and {JUNIT}: " + summary(text))
    return 0


if __name__ == "__main__":
    sys.exit(main())
