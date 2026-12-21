"""Builds baselines/python-1.3.3/systest.json from the results files of run-systest.sh (plan P0.18).

A test whose status differs between runs is flaky; its reason comes from --flaky-reasons
(JSON {nodeid: reason}). Exit 1 if a flaky test has no reason, the passed sets differ outside
the flaky list, or the collected counts disagree.
"""

from __future__ import annotations

import argparse
import json
import re
import sys
from collections import Counter
from pathlib import Path


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("results", nargs="+", type=Path)
    ap.add_argument("--collected", type=Path, required=True, help="last line of `pytest --collect-only -q`")
    ap.add_argument("--flaky-reasons", type=Path, default=Path("baselines/python-1.3.3/systest-flaky.json"))
    ap.add_argument("--out", type=Path, required=True)
    args = ap.parse_args()

    m = re.search(r"(\d+) tests? collected", args.collected.read_text())
    if not m:
        print(f"no count in {args.collected}", file=sys.stderr)
        return 1
    expected = int(m.group(1))
    reasons = json.loads(args.flaky_reasons.read_text()) if args.flaky_reasons.exists() else {}
    runs = [json.loads(p.read_text()) for p in args.results]

    ok = True
    summary = []
    for path, run in zip(args.results, runs):
        counts = Counter(t["status"] for t in run["tests"].values())
        summary.append({"collected": run["collected"], "wall_seconds": run["wall_seconds"], **dict(sorted(counts.items()))})
        if run["collected"] != expected:
            print(f"{path}: collected {run['collected']} != {expected}", file=sys.stderr)
            ok = False

    tests = {}
    for nodeid in sorted(runs[0]["tests"]):
        statuses = [run["tests"].get(nodeid, {}).get("status", "missing") for run in runs]
        entry = {"status": statuses[0], "duration": runs[0]["tests"][nodeid]["duration"]}
        if len(runs) > 1:
            entry["statuses"] = statuses
        if len(set(statuses)) > 1:
            entry["flaky"] = reasons.get(nodeid, "UNEXPLAINED")
            if nodeid not in reasons:
                print(f"flaky without a reason: {nodeid} {statuses}", file=sys.stderr)
                ok = False
        tests[nodeid] = entry

    passed = [{n for n, t in run["tests"].items() if t["status"] == "passed"} for run in runs]
    for p in passed[1:]:
        for nodeid in sorted((p ^ passed[0]) - reasons.keys()):
            print(f"passed set differs without a flaky reason: {nodeid}", file=sys.stderr)
            ok = False
    out = {
        "reference": "hindsight-api-slim==1.3.3 (PyPI wheel, .venv-ref); hindsight-system-tests from tag v1.3.3",
        "collected_expected": expected,
        "runs": summary,
        "same_passed_set": all(p == passed[0] for p in passed),
        "same_passed_set_except_flaky": all(p - reasons.keys() == passed[0] - reasons.keys() for p in passed),
        "tests": tests,
    }
    args.out.parent.mkdir(parents=True, exist_ok=True)
    args.out.write_text(json.dumps(out, indent=1, sort_keys=True) + "\n")
    print(json.dumps({k: out[k] for k in ("collected_expected", "runs", "same_passed_set", "same_passed_set_except_flaky")}))
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
