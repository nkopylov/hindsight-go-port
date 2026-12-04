"""Asserts that a fold scenario run folded its appends into one retain task (plan P0.14, S15b/S21f).

    python3 -I tools/corpus/check_fold.py runs/<out>/run-01/S15b-append-fold [--appends 2]

Reads final-dump/async_operations.jsonl (hsdump). A retain task that ran writes document_events into
its result_metadata; a peer folded into it keeps the metadata written at submit time (07 §3.7: terminal
writes fan out over the members, the members' own metadata is not rebuilt).
"""

import argparse
import json
import os
import sys


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("run")
    ap.add_argument("--appends", type=int, default=2)
    a = ap.parse_args()
    rows = []
    with open(os.path.join(a.run, "final-dump", "async_operations.jsonl"), encoding="utf-8") as f:
        for line in f:
            rows.append(json.loads(line))
    retains = [r for r in rows if r["operation_type"] == "retain"]
    ran = [r for r in retains if "document_events" in (r.get("result_metadata") or {})]
    problems = []
    if len(retains) != a.appends:
        problems.append(f"{len(retains)} retain rows, want {a.appends}")
    if any(r["status"] != "completed" for r in retains):
        problems.append("not every retain row is completed: " + ", ".join(r["status"] for r in retains))
    if len(ran) != 1:
        problems.append(f"{len(ran)} retain rows ran a retain pass (document_events), want 1")
    keys = {r.get("serialization_key") for r in retains}
    if len(keys) != 1:
        problems.append(f"retain rows have serialization keys {sorted(map(str, keys))}, want one")
    for p in problems:
        print("FAIL:", p)
    if not problems:
        print(f"ok: {a.appends} appends, {len(ran)} retain pass, serialization key {keys.pop()}")
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main())
