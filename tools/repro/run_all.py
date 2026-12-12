"""Runs the Python repros of the TLC counterexamples (plan phase 4, P4.27) and checks their deviations rows.

  python -I tools/repro/run_all.py --json out/repro.json [--only queue] [--repro f2_cancel_frees_slot,...]

Each repro runs in its own reference interpreter (.venv-ref/bin/python -I) on a throwaway Postgres cluster and
answers one JSON object with a status: confirmed | not-reproducible (a counterexample), reachable | unreachable
(the Q6 audit). Every confirmed or reachable finding must have its fix-candidate row in docs/deviations.md naming
the repro file. Exit 0 when every repro produced a status and every such row is there, else 1.
"""

import argparse
import json
import os
import subprocess
import sys
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
PY = ROOT / ".venv-ref" / "bin" / "python"

# repro module, group, fix-candidate row
REPROS = [
    ("f2_cancel_frees_slot", "queue", "FC4-2"),
    ("f3_retry_lets_newer_first", "queue", "FC4-3"),
    ("f5_no_reclaim", "queue", "FC4-5"),
    ("f6_shared_worker_id", "queue", "FC4-6"),
    ("f7_cron_double_refresh", "queue", "FC4-7"),
    ("f11_stranded_parent", "queue", "FC4-9"),
    ("q7_shutdown_drain", "queue", "FC4-15"),
    ("q6_ettr_audit", "queue", "FC4-16"),
    ("n1_cancel_retry_running", "queue", "FC4-17"),
    ("n2_claim_race", "queue", "FC4-18"),
    ("n3_fold_retry_count", "queue", "FC4-19"),
    ("k1_lost_source", "consolidation", "FC4-11"),
    ("k4_two_jobs", "consolidation", "FC4-2"),
    ("n4_skipped_update_stamp", "consolidation", "FC4-22"),
    ("n5_dangling_source", "consolidation", "FC4-23"),
]


def deviation_row(fc: str) -> str | None:
    for line in (ROOT / "docs" / "deviations.md").read_text().splitlines():
        if line.startswith(f"| {fc} |"):
            return line
    return None


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--json", required=True)
    ap.add_argument("--only", choices=["queue", "consolidation"])
    ap.add_argument("--repro", help="comma-separated repro modules")
    a = ap.parse_args()
    picked = [x for x in REPROS if (not a.only or x[1] == a.only) and (not a.repro or x[0] in a.repro.split(","))]
    out, bad = [], []
    for mod, group, fc in picked:
        t0 = time.monotonic()
        p = subprocess.run([str(PY), "-I", str(ROOT / "tools" / "repro" / f"{mod}.py")], cwd=ROOT,
                           capture_output=True, text=True, timeout=600, env={**os.environ, "PYTHONHASHSEED": "0"})
        took = round(time.monotonic() - t0, 1)
        try:
            res = json.loads(p.stdout)
        except json.JSONDecodeError:
            res = {"status": "error", "stderr_tail": p.stderr[-2000:]}
        res.update({"repro": f"tools/repro/{mod}.py", "group": group, "deviation": fc, "seconds": took})
        status = res.get("status")
        if status not in ("confirmed", "not-reproducible", "reachable", "unreachable"):
            bad.append(f"{mod}: no status ({status})")
        elif status in ("confirmed", "reachable"):
            row = deviation_row(fc)
            if row is None or f"tools/repro/{mod}.py" not in row:
                bad.append(f"{mod}: {status}, but the {fc} row of docs/deviations.md does not name tools/repro/{mod}.py")
        out.append(res)
        print(f"{res.get('finding', mod):<15} {status:<17} {fc:<7} {took:>5}s  {', '.join(res.get('configs', []))}")
    Path(a.json).parent.mkdir(parents=True, exist_ok=True)
    Path(a.json).write_text(json.dumps(out, indent=2) + "\n")
    for b in bad:
        print("FAIL", b)
    print(f"run_all: {len(out)} repros, {len(bad)} problems")
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
