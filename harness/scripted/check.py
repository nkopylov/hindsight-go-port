"""Checks that each phase-5 cassette took the branch its rulebook scripts (plan P5.1).

    harness/systest/.venv/bin/python -I harness/scripted/check.py --runs runs/p5/replay/run-01 [ids...]

Per scenario: the stub log (testdata/cassettes/p5/<scenario>/stub/hits.jsonl) has no ``no_stub_rule``
miss and every rulebook rule answered at least once; the rulebook's ``EXPECT`` holds:

* ``steps``: steps (harness/systest steps.py) whose anchor some recorded LLM request carries;
* ``requests`` / ``absent``: substrings that some / no recorded LLM request carries;
* ``responses``: substrings of the scenario's HTTP exchanges or final dump in each run directory;
* ``scopes``: ``llm_requests.scope`` values in the final dump of each run directory.
"""

from __future__ import annotations

import argparse
import importlib.util
import json
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "harness" / "systest"))
RULEBOOKS = ROOT / "harness" / "scripted" / "rulebooks"
sys.path.insert(0, str(RULEBOOKS))
CORPUS = ROOT / "corpus" / "p5"

from hindsight_system_tests.steps import anchor_for  # noqa: E402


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
    for run in runs:
        d = run / scen
        body = _run_text(d)
        problems += [f"{d}: no response or dump carries {s!r}" for s in expect.get("responses", []) if s not in body]
        scopes = _scopes(d)
        problems += [f"{d}: no llm_requests scope {s!r}" for s in expect.get("scopes", []) if s not in scopes]
    return problems


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--cassettes", type=Path, default=ROOT / "testdata" / "cassettes" / "p5")
    ap.add_argument("--runs", type=Path, action="append", default=[], help="a run-NN directory (repeatable)")
    ap.add_argument("ids", nargs="*")
    args = ap.parse_args()
    ids = args.ids or sorted(p.stem.split("-")[0] for p in CORPUS.glob("*.yaml"))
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
