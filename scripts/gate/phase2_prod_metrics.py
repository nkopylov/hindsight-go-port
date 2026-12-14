"""Judge of the production-mode retain gate G2.6 (plan phase 2 §5, P2.38; scripts/gate/phase2-prod.sh).

Reads OUT/{python,go}/run-NN/<scenario>/{run.json,final-dump/}, N runs of each server on the real clock. A
scenario is green when
  1. every run finished without a harness error, an unexpected HTTP status, an invariant violation or a replay miss;
  2. per document the multiset of (fact_type, text) of every Go run equals Python's;
  3. the set of lower(canonical_name) of every Go run equals Python's;
  4. per link type every Go run's number of links lies in [min, max] of the Python runs;
  5. for t in temporal, semantic every Go run g has mean_p J_t(g, p) >= min_{p<p'} J_t(p, p'), J the Jaccard index
     of the multisets of links (a link is its end points' bank, document, fact type and text).
In 2 and 3 Python may disagree with itself: its streaming retain commits chunks in the order their LLM answers come,
and entity resolution depends on that order. Go commits in chunk order (P2-DV-25), so a Go run that differs from a
Python run passes only when it equals RECORDED/<scenario>, the Python run that made the recording under the exact
profile, in chunk order. Such scenarios are listed as order_dependent. Writes the values to OUT/metrics.json and the verdicts to OUT/summary.json.
"""

from __future__ import annotations

import argparse
import itertools
import json
import sys
from collections import Counter
from pathlib import Path

JACCARD_TYPES = ("temporal", "semantic")


def rows(path: Path) -> list[dict]:
    return [json.loads(line) for line in path.read_text(encoding="utf-8").splitlines() if line]


def read_run(run: Path) -> dict:
    """facts: {(bank, document): Counter((fact_type, text))}, names: set, links: {type: Counter((from, to))}."""
    if not (run / "run.json").exists():
        return {"problems": ["no run.json"]}
    meta = json.loads((run / "run.json").read_text(encoding="utf-8"))
    problems = [f"error: {meta['error']}"] if meta.get("error") else []
    problems += [f"unexpected status: {m}" for m in meta.get("status_mismatches") or []]
    problems += [f"invariant: {m}" for m in meta.get("invariant_failures") or []]
    if meta.get("misses"):
        problems.append(f"{meta['misses']} replay misses")
    dump = run / (meta.get("final_dump") or "final-dump")
    if not (dump / "memory_units.jsonl").exists():
        return {"problems": [*problems, "no final dump"]}
    units, facts, links = {}, {}, {}
    for u in rows(dump / "memory_units.jsonl"):
        if u["fact_type"] == "observation":
            continue
        units[u["id"]] = (u["bank_id"], u["document_id"], u["fact_type"], u["text"])
        facts.setdefault((u["bank_id"], u["document_id"]), Counter())[(u["fact_type"], u["text"])] += 1
    for ln in rows(dump / "memory_links.jsonl"):
        if ln["from_unit_id"] not in units or ln["to_unit_id"] not in units:
            continue
        links.setdefault(ln["link_type"], Counter())[(units[ln["from_unit_id"]], units[ln["to_unit_id"]])] += 1
    names = {(e["bank_id"], e["canonical_name"].lower()) for e in rows(dump / "entities.jsonl")}
    return {"problems": problems, "facts": facts, "names": names, "links": links,
            "time_twins": (meta.get("proxy") or {}).get("time_twins", 0)}


def jaccard(a: Counter, b: Counter) -> float:
    union = (a | b).total()
    return (a & b).total() / union if union else 1.0


def judge(scenario: str, python: list[dict], go: list[dict], recorded: dict) -> dict:
    fails = [f"{side} run {i}: {p}" for side, rs in (("python", python), ("go", go))
             for i, r in enumerate(rs, 1) for p in r["problems"]]
    out: dict = {"scenario": scenario, "failures": fails}
    if any("facts" not in r for r in python + go):
        return out
    out["facts"] = sum(c.total() for c in go[0]["facts"].values())
    out["entities"] = len(go[0]["names"])
    out["order_dependent"] = []
    out["time_twins"] = [r["time_twins"] for r in python + go]
    for what in ("facts", "names"):
        if all(r[what] == python[0][what] for r in python + go):
            continue
        bad = [i for i, r in enumerate(go, 1) if r[what] != recorded.get(what)]
        fails += [f"go run {i}: {what} differ from python's and from the recorded run's" for i in bad]
        if not bad:
            out["order_dependent"].append(what)
    out["links"] = {}
    for t in sorted({t for r in python + go for t in r["links"]}):
        lp, lg = [r["links"].get(t, Counter()) for r in python], [r["links"].get(t, Counter()) for r in go]
        np, ng = [c.total() for c in lp], [c.total() for c in lg]
        out["links"][t] = m = {"python": np, "go": ng}
        fails += [f"go run {i}: {n} {t} links outside python [{min(np)}, {max(np)}]"
                  for i, n in enumerate(ng, 1) if not min(np) <= n <= max(np)]
        if t in JACCARD_TYPES:
            m["python_pairs"] = [jaccard(a, b) for a, b in itertools.combinations(lp, 2)]
            m["go_mean"] = [sum(jaccard(g, p) for p in lp) / len(lp) for g in lg]
            m["threshold"] = min(m["python_pairs"], default=1.0)
            fails += [f"go run {i}: mean {t} Jaccard {j:.4f} below python's minimum {m['threshold']:.4f}"
                      for i, j in enumerate(m["go_mean"], 1) if j < m["threshold"] - 1e-12]
    return out


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("out", type=Path)
    ap.add_argument("--runs", type=int, default=5)
    ap.add_argument("--recorded", type=Path, default=Path("recordings/record-runs"))
    ap.add_argument("scenarios", nargs="+")
    args = ap.parse_args()
    results = []
    for s in args.scenarios:
        sides = [[read_run(args.out / side / f"run-{k:02d}" / s) for k in range(1, args.runs + 1)] for side in ("python", "go")]
        r = judge(s, *sides, read_run(args.recorded / s))
        r["status"] = "fail" if r["failures"] else "pass"
        results.append(r)
        detail = "; ".join(r["failures"][:4])[:700] or f"{r['facts']} facts, {r['entities']} entities, links " + (
            ", ".join(f"{t} {min(m['go'])}..{max(m['go'])} in {min(m['python'])}..{max(m['python'])}" for t, m in r["links"].items()) or "none") + (
            f"; {', '.join(r['order_dependent'])} equal the chunk-order run's" if r["order_dependent"] else "")
        print(f"phase2-prod: {s:<34} {r['status']}  {detail}")
    failed = [r["scenario"] for r in results if r["failures"]]
    (args.out / "metrics.json").write_text(json.dumps({
        "runs": args.runs,
        "formula": "counts: min(python) <= go <= max(python); jaccard: mean_p J(g, p) >= min_{p<p'} J(p, p')",
        "failed": failed, "scenarios": results}, indent=1, ensure_ascii=False) + "\n")
    (args.out / "summary.json").write_text(json.dumps({"runs": args.runs, "scenarios": len(results),
        "passed": len(results) - len(failed), "failed": failed}, indent=1) + "\n")
    print(f"phase2-prod: {len(results) - len(failed)}/{len(results)} scenarios green ({args.runs} python and {args.runs} go runs)")
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
