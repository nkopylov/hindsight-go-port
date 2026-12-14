"""Scripted LLM upstream for phase-5 cassettes (plan P5.1).

Runs the system-tests provider stub (harness/systest) on its own, answering from one scenario rulebook:

    harness/systest/.venv/bin/python -I harness/scripted/run_stub.py \
        --rulebook harness/scripted/rulebooks/R01.py --port 18123 --log-dir <dir>

A rulebook is a module with ``install(stubs)``; it may set ``EXPECT`` (see check.py). The stub writes
``<log-dir>/requests.jsonl`` (every request it received) and ``<log-dir>/hits.jsonl`` (one line per chat
call: the rule that answered it, or ``null`` for a ``no_stub_rule`` miss). ``<log-dir>/rules.json`` lists
the rulebook's rules, so check.py can tell which never fired.
"""

from __future__ import annotations

import argparse
import contextvars
import importlib.util
import json
import os
import re
import sys
import threading
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "harness" / "systest"))

BUILTIN_RULES = 1
_ONE_SHAPE_RX = re.compile(
    r"Call `([^`]+)` now[^\n]*\. Reply with one JSON object|functions this turn allows \(([^)]*)\)\. Reply with one JSON object"
)


def _load(path: Path):
    sys.path.insert(0, str(path.resolve().parent))
    spec = importlib.util.spec_from_file_location(f"rulebook_{path.stem}", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def _label(index: int, rule) -> str:
    from hindsight_system_tests.steps import STEP_ANCHORS

    anchors = {v: k for k, v in STEP_ANCHORS.items()}
    parts = [anchors.get(c, repr(c[:40])) for c in rule.contains]
    tool = f" tool={rule.tool}" if rule.tool else ""
    req = " requires_tools" if rule.requires_tools else ""
    return f"{index}: {'+'.join(parts) or '*'}{tool}{req}"


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--rulebook", required=True, type=Path)
    ap.add_argument("--port", required=True, type=int)
    ap.add_argument("--log-dir", required=True, type=Path)
    ap.add_argument("--embed-dim", type=int, default=1536, help="embedding width when a request names none")
    args = ap.parse_args()

    args.log_dir.mkdir(parents=True, exist_ok=True)
    os.environ["HINDSIGHT_SYSTEST_REQUEST_LOG"] = str(args.log_dir / "requests.jsonl")

    import uvicorn

    from hindsight_system_tests import stub_server, validation
    from hindsight_system_tests.rulebook import Stubs, UnmatchedCall
    from hindsight_system_tests.steps import STEP_ANCHORS

    stub_server.EMBEDDING_DIMENSION = args.embed_dim
    # The exact profile keeps the production openrouter provider, which adds its routing field.
    validation.CHAT_FIELDS = validation.CHAT_FIELDS | {"provider"}

    error_text: contextvars.ContextVar[str | None] = contextvars.ContextVar("error_text", default=None)
    provider_error = stub_server._provider_error

    def scripted_error(message, *, code, status=400, retry_after_seconds=None):
        if code == "stub_error" and error_text.get():
            message = error_text.get()
        return provider_error(message, code=code, status=status, retry_after_seconds=retry_after_seconds)

    stub_server._provider_error = scripted_error

    schema_tool_turn = stub_server._schema_tool_turn

    def one_shape_turn(body):
        # Claude gets one schema with every declared function on each turn (``as_call``), so what the turn
        # may call is in its request only.
        turn = schema_tool_turn(body)
        if turn is None or turn.named:
            return turn
        asked = _ONE_SHAPE_RX.findall(body["messages"][-1]["content"])
        if not asked:
            return turn
        named, allowed = asked[-1]
        return stub_server.SchemaToolTurn(tools=tuple(re.findall(r"`([^`]+)`", allowed)) or (named,), named=False)

    stub_server._schema_tool_turn = one_shape_turn

    stubs = Stubs()
    _load(args.rulebook).install(stubs)
    llm = stubs.llm
    labels = [_label(i, r) for i, r in enumerate(llm._rules)]
    (args.log_dir / "rules.json").write_text(
        json.dumps({"builtin": BUILTIN_RULES, "rules": labels}, indent=1) + "\n", encoding="utf-8"
    )

    hits = (args.log_dir / "hits.jsonl").open("a", encoding="utf-8")
    lock = threading.Lock()
    seq = [0]

    def resolve(request):
        llm.calls.append(request)
        text = request.all_text
        step = next((name for name, anchor in reversed(STEP_ANCHORS.items()) if anchor in text), None)
        matched = next((i for i, rule in enumerate(llm._rules) if rule.matches(request)), None)
        with lock:
            seq[0] += 1
            row = {"seq": seq[0], "step": step, "tools": list(request.tools),
                   "rule": matched, "label": labels[matched] if matched is not None else None}
            hits.write(json.dumps(row, ensure_ascii=False) + "\n")
            hits.flush()
        if matched is None:
            llm.unmatched.append(UnmatchedCall(tools=request.tools, prompt=text))
            return None
        reply = llm._rules[matched].respond(request)
        error_text.set(reply.message.get("error_message") if reply.error_status else None)
        return reply

    llm.resolve = resolve
    app = stub_server.create_stub_app(stubs)
    uvicorn.run(app, host="127.0.0.1", port=args.port, log_level="warning", access_log=False)
    return 0


if __name__ == "__main__":
    sys.exit(main())
