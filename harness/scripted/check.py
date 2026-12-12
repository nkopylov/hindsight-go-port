"""Checks that each phase-5 cassette took the branch its rulebook scripts (plan P5.1).

    harness/systest/.venv/bin/python -I harness/scripted/check.py --runs runs/p5/replay/run-01 [ids...]

Per scenario: the stub log (testdata/cassettes/p5/<scenario>/stub/hits.jsonl) has no ``no_stub_rule``
miss and every rulebook rule answered at least once; the rulebook's ``EXPECT`` holds:

* ``steps``: steps (harness/systest steps.py) whose anchor some recorded LLM request carries;
* ``requests`` / ``absent``: substrings that some / no recorded LLM request carries;
* ``replies``: substrings that some recorded stub reply carries;
* ``responses``: substrings of the scenario's HTTP exchanges or final dump in each run directory;
* ``scopes``: ``llm_requests.scope`` values in the final dump of each run directory;
* ``trace``: ``[step, marker]`` pairs, checked in ``<run>/<scenario>/trace.jsonl``, which this script writes
  from the run: one ``llm`` row per request the replay served (with the step whose anchor the request
  carries) and one ``log`` row per Python engine/API log line. Each chat request in the Python log (the
  ``httpx2`` request lines, in log order) is matched to the answered chat requests in order of completion; a
  ``log`` row belongs to the scenario step of the last chat request above it in its process log. A pair
  holds when a ``log`` row carrying the marker belongs to a scenario step in which a request of the step
  was served.
"""

from __future__ import annotations

import argparse
import importlib.util
import json
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "harness" / "systest"))
RULEBOOKS = ROOT / "harness" / "scripted" / "rulebooks"
sys.path.insert(0, str(RULEBOOKS))
CORPUS = ROOT / "corpus" / "p5"

from hindsight_system_tests.steps import STEP_ANCHORS, anchor_for  # noqa: E402

_LOG_RX = re.compile(r"^\S+ \S+ - (INFO|WARNING|ERROR|CRITICAL) - (hindsight_api\.(?:engine|api)\S*) - (.*)$")
_CHAT_RX = re.compile(r"^\S+ \S+ - INFO - httpx2? - HTTP Request: POST \S+/chat/completions ")


def _expect(rid: str) -> dict:
    spec = importlib.util.spec_from_file_location(f"rulebook_{rid}", RULEBOOKS / f"{rid}.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return getattr(module, "EXPECT", {})


def _request_texts(cassette: Path) -> list[str]:
    texts = []
    for f in sorted((cassette / "chat").glob("*.json")):
        body = json.loads(f.read_text(encoding="utf-8"))["key_obj"]["body"]
        parts = []
        for m in body.get("messages", []):
            c = m.get("content")
            parts.append(c if isinstance(c, str) else json.dumps(c, ensure_ascii=False))
        parts.append(json.dumps(body.get("response_format"), ensure_ascii=False))
        texts.append("\n".join(parts))
    return texts


def _reply_texts(cassette: Path) -> list[str]:
    return [
        json.dumps(r.get("body"), ensure_ascii=False)
        for f in sorted((cassette / "chat").glob("*.json"))
        for r in json.loads(f.read_text(encoding="utf-8")).get("responses", [])
    ]


def _step_of(text: str) -> str | None:
    return next((name for name, anchor in reversed(STEP_ANCHORS.items()) if anchor in text), None)


def write_trace(run: Path, cassette: Path) -> tuple[list[dict], list[str]]:
    requests = {}
    for f in (cassette / "chat").glob("*.json"):
        body = json.loads(f.read_text(encoding="utf-8"))["key_obj"]["body"]
        requests[f.stem] = "\n".join(
            m.get("content") if isinstance(m.get("content"), str) else json.dumps(m.get("content"), ensure_ascii=False)
            for m in body.get("messages", [])
        )
    rows = []
    session = run / "session.jsonl"
    for line in session.read_text(encoding="utf-8").splitlines() if session.exists() else []:
        s = json.loads(line)
        rows.append({"kind": "llm", "seq": s["seq"], "scenario_step": s["step"], "endpoint": s["endpoint"],
                     "step": _step_of(requests.get(s["key"], "")) if s["endpoint"] == "chat" else None,
                     "status": s.get("status"), "source": s.get("source"), "t_end": s.get("t_end")})
    # A request the client abandoned (499) never gets a response, so the Python log has no line for it.
    answered = sorted((r for r in rows if r["endpoint"] == "chat" and r["status"] != 499),
                      key=lambda r: (r["t_end"] or "", r["seq"]))
    chats = iter(answered)
    problems, logged = [], 0
    logs = sorted(run.glob("python-*.log"), key=lambda p: int(p.stem.split("-")[1]))
    for log in logs:
        current = None
        for n, line in enumerate(log.read_text(encoding="utf-8", errors="replace").splitlines(), start=1):
            if _CHAT_RX.match(line):
                logged += 1
                current = next(chats, None)
                continue
            m = _LOG_RX.match(line)
            if m:
                rows.append({"kind": "log", "file": log.name, "line": n, "level": m.group(1),
                             "logger": m.group(2), "message": m.group(3),
                             "after_llm_seq": current and current["seq"],
                             "scenario_step": current and current["scenario_step"]})
    if logged != len(answered):
        problems.append(f"{run}: {logged} chat request(s) in the Python log, {len(answered)} answered by the replay")
    (run / "trace.jsonl").write_text(
        "".join(json.dumps(r, ensure_ascii=False) + "\n" for r in rows), encoding="utf-8")
    return rows, problems


def _run_text(run: Path) -> str:
    parts = [p.read_text(encoding="utf-8") for p in sorted(run.glob("steps/*/exchange.json"))]
    parts += [p.read_text(encoding="utf-8") for p in sorted(run.glob("final-dump/*.jsonl"))]
    return "\n".join(parts)


def _scopes(run: Path) -> set[str]:
    path = run / "final-dump" / "llm_requests.jsonl"
    if not path.exists():
        return set()
    return {json.loads(line).get("scope") for line in path.read_text(encoding="utf-8").splitlines() if line}


def check(rid: str, cassettes: Path, runs: list[Path]) -> list[str]:
    scen = next(CORPUS.glob(f"{rid}-*.yaml")).stem
    cassette = cassettes / scen
    problems = []
    hits = [json.loads(line) for line in (cassette / "stub" / "hits.jsonl").read_text().splitlines() if line]
    rules = json.loads((cassette / "stub" / "rules.json").read_text())
    if any(h["rule"] is None for h in hits):
        problems.append(f"no_stub_rule: {sum(h['rule'] is None for h in hits)} call(s)")
    fired = {h["rule"] for h in hits}
    for i, label in enumerate(rules["rules"][rules["builtin"]:], start=rules["builtin"]):
        if i not in fired:
            problems.append(f"rule never fired: {label}")
    expect = _expect(rid)
    texts = _request_texts(cassette)
    problems += [
        f"step never reached the stub: {s}"
        for s in expect.get("steps", [])
        if not any(anchor_for(s) in t for t in texts)
    ]
    problems += [f"no request carries {s!r}" for s in expect.get("requests", []) if not any(s in t for t in texts)]
    problems += [f"a request carries {s!r}" for s in expect.get("absent", []) if any(s in t for t in texts)]
    replies = _reply_texts(cassette)
    problems += [f"no stub reply carries {s!r}" for s in expect.get("replies", []) if not any(s in t for t in replies)]
    for run in runs:
        d = run / scen
        body = _run_text(d)
        problems += [f"{d}: no response or dump carries {s!r}" for s in expect.get("responses", []) if s not in body]
        scopes = _scopes(d)
        problems += [f"{d}: no llm_requests scope {s!r}" for s in expect.get("scopes", []) if s not in scopes]
        trace, trace_problems = write_trace(d, cassette)
        problems += trace_problems
        served = {(r["scenario_step"], r["step"]) for r in trace if r["kind"] == "llm"}
        for step, marker in expect.get("trace", []):
            marked = [r for r in trace if r["kind"] == "log" and marker in r["message"]]
            if not marked:
                problems.append(f"{d}/trace.jsonl: no log line carries {marker!r}")
            elif not any((r["scenario_step"], step) in served for r in marked):
                problems.append(f"{d}/trace.jsonl: no scenario step logs {marker!r} and serves a {step!r} request")
    return problems


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--cassettes", type=Path, default=ROOT / "testdata" / "cassettes" / "p5")
    ap.add_argument("--runs", type=Path, action="append", default=[], help="a run-NN directory (repeatable)")
    ap.add_argument("ids", nargs="*")
    args = ap.parse_args()
    ids = args.ids or sorted(p.stem for p in RULEBOOKS.glob("[RM][0-9]*.py"))
    bad = 0
    for rid in ids:
        problems = check(rid, args.cassettes, args.runs)
        print(f"{rid}: {'ok' if not problems else 'FAIL'}")
        for p in problems:
            print(f"   {p}")
        bad += bool(problems)
    print(f"{len(ids) - bad}/{len(ids)} ok")
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
