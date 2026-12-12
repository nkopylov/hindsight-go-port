"""Go-port harness additions (not upstream): stub request log, per-test invariants, results file.

Loaded as a pytest plugin through ``addopts = -p hindsight_system_tests.harness``. Every feature is off
unless its environment variable is set:

* ``HINDSIGHT_SYSTEST_REQUEST_LOG``: JSONL of every request the provider stub receives.
* ``HINDSIGHT_SYSTEST_INVARIANTS_CMD``: run after each test body; ``{url}`` and ``{dim}`` are substituted,
  each stdout line is one violation and goes to ``HINDSIGHT_SYSTEST_INVARIANTS_LOG``.
* ``HINDSIGHT_SYSTEST_RESULTS``: JSON with the status and duration of every collected item, and the crash message
  of a failed one.
"""

from __future__ import annotations

import json
import os
import shlex
import subprocess
import threading
import time
from collections.abc import Iterator
from pathlib import Path
from typing import Any

import pytest

from . import server

REQUEST_LOG_ENV = "HINDSIGHT_SYSTEST_REQUEST_LOG"
INVARIANTS_CMD_ENV = "HINDSIGHT_SYSTEST_INVARIANTS_CMD"
INVARIANTS_LOG_ENV = "HINDSIGHT_SYSTEST_INVARIANTS_LOG"
RESULTS_ENV = "HINDSIGHT_SYSTEST_RESULTS"

REPO_ROOT = Path(__file__).resolve().parents[3]
DEFAULT_INVARIANTS_LOG = REPO_ROOT / "runs" / "systest-invariants.jsonl"
INVARIANTS_TIMEOUT = 120.0

#: What ``pg0://hindsight-systest:15499`` resolves to (pg0.py defaults: user, password, database "hindsight").
PG_URL = f"postgresql://hindsight:hindsight@127.0.0.1:{server.PG0_PORT}/hindsight"
VECTOR_DIM = server.stub_environment("")["HINDSIGHT_API_EMBEDDINGS_OPENAI_DIMENSIONS"]

_current_test: str | None = None
_SKIPPED_HEADERS = {"host", "content-length"}


# --- stub request log ---------------------------------------------------------------------------


class RequestLogMiddleware:
    """Pure ASGI, so the body is captured as the app reads it and nothing is buffered twice."""

    def __init__(self, app: Any, path: str) -> None:
        self.app = app
        self.path = Path(path)
        self.path.parent.mkdir(parents=True, exist_ok=True)
        self._lock = threading.Lock()
        self._seq = 0

    async def __call__(self, scope: dict, receive: Any, send: Any) -> None:
        if scope["type"] != "http":
            await self.app(scope, receive, send)
            return
        with self._lock:
            self._seq += 1
            seq = self._seq
        test = _current_test
        chunks: list[bytes] = []
        status: list[int] = []

        async def logged_receive() -> dict:
            message = await receive()
            if message["type"] == "http.request":
                chunks.append(message.get("body", b""))
            return message

        async def logged_send(message: dict) -> None:
            if message["type"] == "http.response.start":
                status.append(message["status"])
            await send(message)

        try:
            await self.app(scope, logged_receive, logged_send)
        finally:
            self._write(scope, seq, test, b"".join(chunks), status[0] if status else None)

    def _write(self, scope: dict, seq: int, test: str | None, raw: bytes, status: int | None) -> None:
        try:
            body: Any = json.loads(raw) if raw else None
        except ValueError:
            body = {"raw": raw.decode("utf-8", "replace")}
        headers = {
            k.decode("latin-1").lower(): v.decode("latin-1")
            for k, v in scope.get("headers", [])
            if k.decode("latin-1").lower() not in _SKIPPED_HEADERS
        }
        record = {
            "seq": seq,
            "test": test,
            "method": scope["method"],
            "path": scope["path"],
            "query": scope.get("query_string", b"").decode("latin-1"),
            "status": status,
            "headers": headers,
            "body": body,
        }
        line = json.dumps(record, ensure_ascii=False, sort_keys=True)
        with self._lock, self.path.open("a", encoding="utf-8") as f:
            f.write(line + "\n")


def install_request_log(app: Any) -> None:
    path = os.environ.get(REQUEST_LOG_ENV)
    if path:
        app.add_middleware(RequestLogMiddleware, path=path)


@pytest.hookimpl(hookwrapper=True)
def pytest_runtest_protocol(item: pytest.Item, nextitem: pytest.Item | None) -> Iterator[None]:
    global _current_test
    _current_test = item.nodeid
    try:
        yield
    finally:
        _current_test = None


# --- invariants after each test -------------------------------------------------------------------


# At the end of the call phase, before fixture teardown deletes the test's bank, so the check sees what
# the story wrote; rows left by earlier tests' deletions are seen by the next test's check.
@pytest.hookimpl(hookwrapper=True)
def pytest_runtest_call(item: pytest.Item) -> Iterator[None]:
    yield
    _check_invariants(item.nodeid)


def _check_invariants(nodeid: str) -> None:
    template = os.environ.get(INVARIANTS_CMD_ENV, "").strip()
    # No server has started in this session yet: there is no database to check.
    if not template or server._database_lock is None:
        return
    argv = [arg.format(url=PG_URL, dim=VECTOR_DIM) for arg in shlex.split(template)]
    rows: list[Any] = []
    try:
        result = subprocess.run(argv, capture_output=True, text=True, timeout=INVARIANTS_TIMEOUT)
    except (OSError, subprocess.TimeoutExpired) as exc:
        rows.append({"error": f"{type(exc).__name__}: {exc}"})
    else:
        for line in result.stdout.splitlines():
            if line.strip():
                try:
                    rows.append(json.loads(line))
                except ValueError:
                    rows.append(line)
        if result.returncode != 0 and not rows:
            rows.append({"error": f"exit {result.returncode}", "stderr": result.stderr[-2000:]})
    if not rows:
        return
    log = Path(os.environ.get(INVARIANTS_LOG_ENV) or DEFAULT_INVARIANTS_LOG)
    log.parent.mkdir(parents=True, exist_ok=True)
    with log.open("a", encoding="utf-8") as f:
        for row in rows:
            f.write(json.dumps({"test": nodeid, "violation": row}, ensure_ascii=False) + "\n")


# --- results file ---------------------------------------------------------------------------------

_results: dict[str, dict[str, Any]] = {}
_collected: list[str] = []
_started = time.monotonic()


def pytest_sessionstart(session: pytest.Session) -> None:
    global _started
    _started = time.monotonic()


def pytest_collection_finish(session: pytest.Session) -> None:
    _collected[:] = [item.nodeid for item in session.items]


def pytest_runtest_logreport(report: pytest.TestReport) -> None:
    entry = _results.setdefault(report.nodeid, {"status": "passed", "duration": 0.0})
    entry["duration"] += report.duration
    if report.failed:
        if entry["status"] != "failed":
            entry["status"] = "failed"
            entry["when"] = report.when
            crash = getattr(report.longrepr, "reprcrash", None)
            if crash is not None:
                entry["message"] = crash.message[:2000]
    elif report.skipped and entry["status"] == "passed":
        # xfail is reported as skipped as well; the plan's status set is passed|failed|skipped.
        entry["status"] = "skipped"


def pytest_sessionfinish(session: pytest.Session, exitstatus: int) -> None:
    path = os.environ.get(RESULTS_ENV)
    if not path:
        return
    tests = {}
    for nodeid in _collected:
        entry = _results.get(nodeid, {"status": "not_run", "duration": 0.0})
        tests[nodeid] = {**entry, "duration": round(entry["duration"], 3)}
    out = {
        "collected": len(_collected),
        "exitstatus": int(exitstatus),
        "wall_seconds": round(time.monotonic() - _started, 1),
        "tests": tests,
    }
    Path(path).parent.mkdir(parents=True, exist_ok=True)
    Path(path).write_text(json.dumps(out, indent=1, sort_keys=True) + "\n")
