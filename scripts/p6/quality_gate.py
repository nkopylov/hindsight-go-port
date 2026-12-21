"""G6.9 offline quality (plan phase 6 §5, P6.15) from the committed baselines.

    quality_gate.py [--parts scifact,recall-cases,...] [--out DIR] [--go-dir DIR] [--py-dir DIR]

scifact: baselines/go/scifact.json (seed-then-recall.py, 5 seedings): the median of Go over the seedings is at
    least the minimum of Python over the same seedings for nDCG@10, MAP@10 and Recall@10; every seeding clean.
recall-cases: baselines/go/recall-cases.json: on every seeding Go passes every case that Python passed in all
    runs (the prod runs of P0.25b and the Python side of every P6.15 seeding).
amb-locomo, amb-longmemeval: baselines/go/<part>.json against the Python rerun baselines/python-1.3.0/<part>-p6.json
    (same AMB sha, models and units, both within 48 h): Go accuracy is at least the lower bound of Python's 95% CI.
    For 1.3.3: --go-dir baselines/go-1.3.3 --py-dir baselines/python-1.3.3 (no -p6 file there, <part>.json is read).
evals-retain, evals-consolidation: pending until their baselines/go file exists (paid runs, P6.15b).
Writes DIR/report.json (default out/p6/quality); --go-dir and --py-dir replace baselines/go and
baselines/python-1.3.0. Exit 0: every selected part passes; 1: a part fails; 3: no failure, a part pending.
"""

from __future__ import annotations

import argparse
import json
import statistics
import sys
from datetime import datetime
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
GO = ROOT / "baselines" / "go"
PY = ROOT / "baselines" / "python-1.3.0"
SEEDS = 5
SCIFACT_METRICS = {"ndcg@10": ("ndcg", "10"), "map@10": ("map", "10"), "recall@10": ("recall", "10")}
AMB = ("amb-locomo", "amb-longmemeval")
PAID = (*AMB, "evals-retain", "evals-consolidation")
AMB_WINDOW_HOURS = 48
PARTS = ("scifact", "recall-cases", *PAID)


def load(path: Path) -> dict:
    return json.loads(path.read_text(encoding="utf-8"))


def seed_problems(doc: dict) -> list[str]:
    out = []
    if len(doc["seeds"]) != SEEDS:
        out.append(f"{len(doc['seeds'])} seedings, want {SEEDS}")
    for row in doc["seeds"]:
        bad = {k: row[k] for k in ("chat_requests_after_startup", "misses_in_session", "upstream_embeddings",
                                   "exit_code") if row[k]}
        if bad:
            out.append(f"seed {row['seed']}: {bad}")
    return out


def scifact(go_dir: Path, py_dir: Path) -> dict:
    doc = load(go_dir / "scifact.json")
    detail = {}
    failed = seed_problems(doc)
    for name, (metric, k) in SCIFACT_METRICS.items():
        go = statistics.median(r["go"][metric][k] for r in doc["seeds"])
        py = min(r["python"][metric][k] for r in doc["seeds"])
        detail[name] = {"go_median": go, "python_min": py, "pass": go >= py}
        if go < py:
            failed.append(f"{name}: Go median {go:.4f} < Python min {py:.4f}")
    return {"status": "fail" if failed else "pass", "failures": failed, "metrics": detail}


def recall_cases(go_dir: Path, py_dir: Path) -> dict:
    doc = load(go_dir / "recall-cases.json")
    p0 = [r for r in load(py_dir / "recall-cases.json")["runs"] if r["variant"] == "prod"]
    python_runs = [r["cases"] for r in p0] + [r["python"]["cases"] for r in doc["seeds"]]
    required = sorted(q for q in python_runs[0] if all(run[q]["correct"] for run in python_runs))
    failed = seed_problems(doc)
    per_seed = {}
    for row in doc["seeds"]:
        missing = [q for q in required if not row["go"]["cases"][q]["correct"]]
        per_seed[str(row["seed"])] = {"go_correct": row["go"]["correct"], "missing": missing}
        if missing:
            failed.append(f"seed {row['seed']}: Go fails {missing}")
    return {"status": "fail" if failed else "pass", "failures": failed, "required": required,
            "python_runs": {"p0.25b_prod": len(p0), "p6.15": len(doc["seeds"])}, "per_seed": per_seed}


def amb(part: str, go_dir: Path, py_dir: Path) -> dict:
    if not (go_dir / f"{part}.json").exists():
        return paid(part, go_dir)
    rerun = py_dir / f"{part}-p6.json"
    go, py = load(go_dir / f"{part}.json"), load(rerun if rerun.exists() else py_dir / f"{part}.json")
    failed = [f"{k} differs: Go {go[k]!r}, Python {py[k]!r}" for k in ("amb_sha", "models", "units", "dataset", "split")
              if go[k] != py[k]]
    times = [t for d in (go, py) for t in (d.get("window_utc") or [])]
    if len(times) != 4:
        failed.append("window_utc missing")
    else:
        hours = (max(map(datetime.fromisoformat, times)) - min(map(datetime.fromisoformat, times))).total_seconds() / 3600
        if hours > AMB_WINDOW_HOURS:
            failed.append(f"Go and Python runs span {hours:.1f} h > {AMB_WINDOW_HOURS} h")
    g, p = go["overall"], py["overall"]
    lower = p["ci95_bootstrap"][0]
    if g["questions"] != p["questions"]:
        failed.append(f"{g['questions']} Go questions, {p['questions']} Python")
    if g["accuracy"] < lower:
        failed.append(f"Go accuracy {g['accuracy']:.4f} < Python CI95 lower bound {lower:.4f}")
    py_q = {q["id"]: q["correct"] for q in py["questions"]}
    agree = sum(1 for q in go["questions"] if py_q.get(q["id"]) == q["correct"])
    return {"status": "fail" if failed else "pass", "failures": failed,
            "go": g, "python": p, "python_ci95_lower": lower,
            "agreement": {"questions": len(go["questions"]), "same_verdict": agree}}


def paid(part: str, go_dir: Path) -> dict:
    if not (go_dir / f"{part}.json").exists():
        return {"status": "pending", "failures": [], "reason": f"baselines/go/{part}.json missing: a paid run that "
                                                              "needs the user's budget decision (P6.15b)"}
    return {"status": "fail", "failures": [f"baselines/go/{part}.json exists but this gate does not check it yet"]}


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--parts", default=",".join(PARTS))
    ap.add_argument("--out", default=str(ROOT / "out" / "p6" / "quality"))
    ap.add_argument("--go-dir", default=str(GO))
    ap.add_argument("--py-dir", default=str(PY))
    args = ap.parse_args()
    go, py = Path(args.go_dir), Path(args.py_dir)
    parts = [p for p in args.parts.split(",") if p]
    if unknown := set(parts) - set(PARTS):
        ap.error(f"unknown parts {sorted(unknown)}, want {PARTS}")
    report = {}
    for part in parts:
        try:
            if part in AMB:
                report[part] = amb(part, go, py)
            elif part in PAID:
                report[part] = paid(part, go)
            else:
                report[part] = {"scifact": scifact, "recall-cases": recall_cases}[part](go, py)
        except (OSError, KeyError, ValueError) as e:
            report[part] = {"status": "fail", "failures": [f"{type(e).__name__}: {e}"]}
    statuses = {r["status"] for r in report.values()}
    verdict = "fail" if "fail" in statuses else "pending" if "pending" in statuses else "pass"
    doc = {"gate": "G6.9", "verdict": verdict, "parts": report}
    out = Path(args.out)
    out.mkdir(parents=True, exist_ok=True)
    (out / "report.json").write_text(json.dumps(doc, indent=1, sort_keys=True) + "\n", encoding="utf-8")
    for part, r in report.items():
        print(f"G6.9 {part}: {r['status']}" + "".join(f"\n  {f}" for f in r["failures"]))
    print(f"G6.9: {verdict} ({out / 'report.json'})")
    return {"pass": 0, "fail": 1, "pending": 3}[verdict]


if __name__ == "__main__":
    sys.exit(main())
