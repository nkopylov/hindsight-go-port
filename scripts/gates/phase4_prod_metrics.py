"""Production-mode gate G4.9 (plan phase 4 §5, P4.32): statistics of N Python and N Go runs per scenario.

Reads <out>/<scenario>/{py,go}/run-NN/<scenario>/{run.json,final-dump/}. Per scenario it is green when every
run finished without a harness error, status mismatch or invariant failure (G4.6); every operation of every Go
run is terminal; every Go fact whose consolidation did not fail has consolidated_at; and every Go run's
observation count lies in [min * (1 - tol), max] of the Python runs (tol: P0.24, 0.05 relative). A count
check the Python runs themselves fail (non-terminal operations, unconsolidated facts) becomes "within the
Python range" instead (07 §12 rule). Writes <metrics> as JSON and prints one line per scenario.
"""

from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path

TERMINAL = {"completed", "failed", "cancelled"}
FACT_TYPES = {"world", "experience"}


def jsonl(path: Path) -> list[dict]:
    if not path.exists():
        return []
    return [json.loads(line) for line in path.read_text().splitlines() if line.strip()]


def run_stats(run_dir: Path) -> dict:
    rf_path = run_dir / "run.json"
    if not rf_path.exists():
        return {"dir": str(run_dir), "problems": ["no run.json"]}
    rf = json.loads(rf_path.read_text())
    problems = []
    if rf.get("error"):
        problems.append("error: " + rf["error"])
    problems += ["status mismatch: " + m for m in rf.get("status_mismatches") or []]
    problems += ["invariant failure: " + m for m in rf.get("invariant_failures") or []]
    if rf.get("misses"):
        problems.append(f"misses: {rf['misses']}")
    dump = run_dir / (rf.get("final_dump") or "final-dump")
    ops = jsonl(dump / "async_operations.jsonl")
    units = jsonl(dump / "memory_units.jsonl")
    facts = [u for u in units if u.get("fact_type") in FACT_TYPES]
    if not (dump / "memory_units.jsonl").exists():
        problems.append("no final dump")
    return {
        "dir": str(run_dir),
        "problems": problems,
        "operations": len(ops),
        "operations_nonterminal": sum(1 for o in ops if o.get("status") not in TERMINAL),
        "facts": len(facts),
        "facts_consolidation_failed": sum(1 for f in facts if f.get("consolidation_failed_at") is not None),
        "facts_unconsolidated": sum(
            1 for f in facts if f.get("consolidation_failed_at") is None and f.get("consolidated_at") is None
        ),
        "observations": sum(1 for u in units if u.get("fact_type") == "observation"),
    }


def runs_of(side: Path, scenario: str) -> list[dict]:
    return [run_stats(d / scenario) for d in sorted(side.glob("run-*"))]


def zero_or_within(name: str, py: list[dict], go: list[dict]) -> list[str]:
    vals = [r[name] for r in py]
    lo, hi = (0, 0) if max(vals) == 0 else (min(vals), max(vals))
    return [f"{r['dir']}: {name} {r[name]} outside python [{lo}, {hi}]" for r in go if not lo <= r[name] <= hi]


def judge(scenario: str, py: list[dict], go: list[dict], runs: int, tol: float) -> dict:
    fails = []
    if len(py) != runs or len(go) != runs:
        fails.append(f"runs: python {len(py)}, go {len(go)}, want {runs} each")
    for r in py + go:
        fails += [f"{r['dir']}: {p}" for p in r["problems"]]
    out = {"scenario": scenario, "python": py, "go": go}
    if fails or not py or not go:
        out.update(status="fail", failures=fails)
        return out
    fails += zero_or_within("operations_nonterminal", py, go)
    fails += zero_or_within("facts_unconsolidated", py, go)
    obs = [r["observations"] for r in py]
    lo, hi = min(obs) * (1 - tol), max(obs)
    fails += [f"{r['dir']}: observations {r['observations']} outside [{lo:g}, {hi}]" for r in go if not lo <= r["observations"] <= hi]
    out["observations"] = {
        "python": obs,
        "go": [r["observations"] for r in go],
        "range": [lo, hi],
        "formula": "min(python) * (1 - tol) <= go <= max(python), every go run",
        "tol": tol,
    }
    out.update(status="fail" if fails else "pass", failures=fails)
    return out


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("out", type=Path)
    ap.add_argument("--scenarios", required=True, help="comma-separated scenario names")
    ap.add_argument("--runs", type=int, required=True)
    ap.add_argument("--tol", type=float, default=0.05)
    ap.add_argument("--metrics", type=Path, required=True)
    a = ap.parse_args()
    results = []
    for s in a.scenarios.split(","):
        r = judge(s, runs_of(a.out / s / "py", s), runs_of(a.out / s / "go", s), a.runs, a.tol)
        results.append(r)
        obs = r.get("observations", {})
        detail = "; ".join(r["failures"][:3]) or f"observations py {obs.get('python')} go {obs.get('go')}"
        print(f"phase4-prod: {s:<36} {r['status']}  {detail}")
    a.metrics.parent.mkdir(parents=True, exist_ok=True)
    green = all(r["status"] == "pass" for r in results)
    a.metrics.write_text(json.dumps({"runs": a.runs, "tol": a.tol, "green": green, "scenarios": results}, indent=1) + "\n")
    return 0 if green else 1


if __name__ == "__main__":
    sys.exit(main())
