"""Keep the comparable part of record runs next to the recordings, so G0.8 (H5) can compare a replay with the
record run on a clean clone (P0.27).

  record_runs.py --out recordings/record-runs runs/p019b/rec/final-*/S*/ ...

For each scenario run directory it copies run.json, session.jsonl, misses.jsonl, steps/*/{exchange.json,
webhooks.jsonl,dump/} and final-dump/ into <out>/<scenario>/ (replacing what was there); pgdata, logs and the
server's working directory are left out. A run that failed, missed or whose session.jsonl differs from the
committed recording's is refused.
"""

import argparse
import filecmp
import json
import shutil
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
STEP_FILES = ("exchange.json", "webhooks.jsonl")


def save(run: Path, out: Path, recordings: Path) -> str:
    rf = json.loads((run / "run.json").read_text())
    name = rf["scenario"]
    if rf.get("error") or rf.get("misses"):
        raise SystemExit(f"{run}: run failed or missed")
    rec = recordings / rf["corpus"] / name / "session.jsonl"
    if not filecmp.cmp(run / "session.jsonl", rec, shallow=False):
        raise SystemExit(f"{run}: session.jsonl differs from {rec}")
    dst = out / name
    if dst.exists():
        shutil.rmtree(dst)
    dst.mkdir(parents=True)
    for f in ("run.json", "session.jsonl", "misses.jsonl"):
        if (run / f).exists():
            shutil.copy2(run / f, dst / f)
    for step in sorted((run / "steps").iterdir()):
        sd = dst / "steps" / step.name
        sd.mkdir(parents=True)
        for f in STEP_FILES:
            if (step / f).exists():
                shutil.copy2(step / f, sd / f)
        if (step / "dump").is_dir():
            shutil.copytree(step / "dump", sd / "dump")
    if rf.get("final_dump"):
        shutil.copytree(run / rf["final_dump"], dst / rf["final_dump"])
    return name


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", required=True)
    ap.add_argument("--recordings", default="recordings")
    ap.add_argument("runs", nargs="+")
    a = ap.parse_args()
    out = (ROOT / a.out).resolve()
    for r in a.runs:
        print(save(Path(r).resolve(), out, (ROOT / a.recordings).resolve()))
    return 0


if __name__ == "__main__":
    sys.exit(main())
