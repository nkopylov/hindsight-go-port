"""G5.11 comparison (scripts/p5/prodmode.sh): side a and side b of each scenario, run in production mode.

Per scenario: both hsrun runs exited 0 with no unexpected HTTP status and no invariant violation; the multiset of
(operation_type, status, result_metadata.outcome) over async_operations is equal; the stub answered every chat call,
and the multiset of (step anchor, offered tools, rule) over its calls is equal. Writes OUT/compare.json.
"""

from __future__ import annotations

import argparse
import collections
import json
import sys
from pathlib import Path


def rows(path: Path) -> list[dict]:
    return [json.loads(line) for line in path.read_text(encoding="utf-8").splitlines() if line]


def read_side(d: Path, scen: str) -> tuple[dict, list[str]]:
    run = d / "run" / scen
    problems = []
    rc = (d / "rc").read_text().strip() if (d / "rc").exists() else "missing"
    if rc != "0":
        problems.append(f"hsrun exit {rc} (log {d / 'hsrun.log'})")
    if not (run / "run.json").exists() or not (run / "final-dump" / "async_operations.jsonl").exists():
        return {"ops": collections.Counter(), "stub": collections.Counter(), "checks": 0}, [*problems, "no finished run"]
    meta = json.loads((run / "run.json").read_text(encoding="utf-8"))
    problems += [f"unexpected status: {m}" for m in meta.get("status_mismatches") or []]
    problems += [f"invariant: {m}" for m in meta.get("invariant_failures") or []]
    checks = len(list(run.glob("steps/*/invariants.json")))
    if checks == 0:
        problems.append("no invariants checked")
    ops = collections.Counter(
        (r["operation_type"], r["status"], (r.get("result_metadata") or {}).get("outcome"))
        for r in rows(run / "final-dump" / "async_operations.jsonl")
    )
    hits = rows(d / "stub" / "hits.jsonl")
    unanswered = sum(h["rule"] is None for h in hits)
    if unanswered:
        problems.append(f"{unanswered} chat call(s) without a stub rule")
    stub = collections.Counter((h["step"], ",".join(h["tools"]), h["label"]) for h in hits)
    return {"ops": ops, "stub": stub, "checks": checks}, problems


def diff(what: str, a: collections.Counter, b: collections.Counter) -> list[str]:
    return [f"{what} {k}: {a[k]} vs {b[k]}" for k in sorted(a.keys() | b.keys(), key=str) if a[k] != b[k]]


def compare(out: Path, scen: str, names: list[str]) -> dict:
    a, pa = read_side(out / "a" / scen, scen)
    b, pb = read_side(out / "b" / scen, scen)
    problems = [f"{names[0]}: {p}" for p in pa] + [f"{names[1]}: {p}" for p in pb]
    problems += diff("operation", a["ops"], b["ops"]) + diff("stub step", a["stub"], b["stub"])
    return {"scenario": scen, "operations": b["ops"].total(), "stub_calls": b["stub"].total(),
            "invariant_checks": [a["checks"], b["checks"]], "problems": problems}


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", type=Path, required=True)
    ap.add_argument("--servers", default="python,go")
    ap.add_argument("scenarios", nargs="+")
    args = ap.parse_args()
    names = args.servers.split(",")
    results = [compare(args.out, s, names) for s in args.scenarios]
    bad = [r for r in results if r["problems"]]
    for r in results:
        if r["problems"]:
            print(f"{r['scenario']}: FAILED")
            for p in r["problems"]:
                print(f"   {p}")
        else:
            print(f"{r['scenario']}: equal, {r['operations']} operations, {r['stub_calls']} stub calls")
    (args.out / "compare.json").write_text(json.dumps({"servers": names, "scenarios": results, "failed": len(bad)}, indent=1) + "\n")
    print(f"prodmode: {len(results) - len(bad)}/{len(results)} scenarios equal ({args.servers})")
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
