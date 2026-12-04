"""Collects quality-baseline.sh runs into baselines/python-1.3.0/{scifact,recall-cases}.json (plan P0.25b).

    quality_baseline.py RUNS_DIR

RUNS_DIR holds one evals-emb.sh output per run, named <variant>-<k>. Fails if a run has a chat request
after startup, a miss in its eval session, or no output; upstream floors are recorded, never enforced.
"""

from __future__ import annotations

import json
import re
import statistics
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
OUT = ROOT / "baselines" / "python-1.3.0"
EVALS = ROOT / ".ref-v1.3.0" / "hindsight-system-evals"
TEST = EVALS / "evals" / "recall" / "test_recall.py"
RUN_NAME = re.compile(r"^(prod|prod-exact|prod-py)-(\d+)$")
VARIANTS = {
    "prod": "harness/profiles/prod.env",
    "prod-exact": "harness/profiles/prod.env + HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS=1000000000 (no per-bank HNSW)",
    "prod-py": "harness/profiles/prod-py.env (prod.env without H-2: QUERY_ANALYZER_LANGUAGES unset)",
}
KEY_METRICS = ["ndcg@10", "map@10", "recall@10", "hit@10", "ndcg@1", "r_precision", "mrr", "mean_retrieved"]


def load(path: Path) -> dict:
    return json.loads(path.read_text(encoding="utf-8"))


def runs(base: Path) -> list[tuple[str, str, int, Path]]:
    found = []
    for d in base.iterdir():
        m = RUN_NAME.match(d.name)
        if m and d.is_dir() and (d / "summary.json").exists():
            found.append((d.name, m.group(1), int(m.group(2)), d))
    return sorted(found, key=lambda r: (list(VARIANTS).index(r[1]), r[2]))


def session_checks(d: Path) -> dict:
    run = load(d / "run.json")
    return {
        "chat_requests_after_startup": sum(n for s, n in run["chat_requests"].items() if s),
        "misses_in_session": run["misses_by_session"].get(run["session"], 0),
        "startup_chat_misses": run["misses_by_session"].get("", 0),
        "upstream_embeddings": run["proxy"]["usage"].get("embeddings", {}).get("upstream") is not None,
        "pytest_exit_code": run["exit_code"],
        "seconds": round(run["seconds"]),
    }


def stats(values: list[float]) -> dict:
    return {"min": min(values), "max": max(values), "median": statistics.median(values),
            "distinct": len(set(values))}


def floors() -> dict:
    src = TEST.read_text(encoding="utf-8")
    return {m.group(1).lower(): float(m.group(2)) for m in re.finditer(r"^MIN_([A-Z_0-9]+) = ([0-9.]+)$", src, re.M)}


def scifact(found: list) -> dict:
    out_runs = []
    for name, variant, _, d in found:
        r = load(d / "scifact" / "retrieval.json")
        row = {"run": name, "variant": variant, **session_checks(d / "scifact"),
               "queries": r["queries"], "mean_retrieved": r["mean_retrieved"], "mrr": r["mrr_untruncated"],
               "r_precision": r["r_precision"]}
        for metric in ("ndcg", "map", "recall", "precision", "hit", "mrr_at"):
            row[metric] = {k: r[metric][k] for k in sorted(r[metric], key=int)}
        pq = sorted(r["per_query"], key=lambda q: int(q["query_id"]))
        row["per_query"] = {q["query_id"]: {"ndcg_10": q["ndcg_10"], "first_hit_rank": q["first_hit_rank"],
                                            "retrieved": q["retrieved"]} for q in pq}
        out_runs.append(row)
    summary = {}
    for variant in VARIANTS:
        rows = [r for r in out_runs if r["variant"] == variant]
        if not rows:
            continue
        flat = [{"ndcg@10": r["ndcg"]["10"], "map@10": r["map"]["10"], "recall@10": r["recall"]["10"],
                 "hit@10": r["hit"]["10"], "ndcg@1": r["ndcg"]["1"], "r_precision": r["r_precision"],
                 "mrr": r["mrr"], "mean_retrieved": r["mean_retrieved"]} for r in rows]
        qids = list(rows[0]["per_query"])
        varying = [q for q in qids if len({r["per_query"][q]["ndcg_10"] for r in rows}) > 1]
        summary[variant] = {"runs": len(rows), **{m: stats([f[m] for f in flat]) for m in KEY_METRICS},
                            "queries_with_varying_ndcg_10": varying}
    return {
        "plan": "P0.25b",
        "test": "evals/recall/test_recall.py::test_recall_benchmark_beir_scifact (hindsight-system-evals v1.3.0)",
        "fixtures": "recordings/evals/{_startup,scifact}/emb (replay, chat denied)",
        "variants": VARIANTS,
        "upstream_floors_not_gates": floors(),
        "upstream_floors_note": "set on the local embedder with reranker and BM25 on; prod config has both off",
        "summary": summary,
        "runs": out_runs,
    }


def recall_cases(found: list) -> dict:
    out_runs = []
    for name, variant, _, d in found:
        r = load(d / "recall-cases" / "report.json")
        items = sorted(r["items"], key=lambda i: i["question_id"])
        out_runs.append({
            "run": name, "variant": variant, **session_checks(d / "recall-cases"),
            "total": r["total"], "correct": r["correct"], "correct_rate": r["correct_rate"],
            "by_category": {c: {"total": v["total"], "correct": v["correct"]}
                            for c, v in sorted(r["by_category"]["recall"].items())},
            "cases": {i["question_id"]: {"category": i["category"], "correct": i["correct"],
                                         "hit_trap": i["hit_trap"], "reason": i["reason"]} for i in items},
        })
    summary = {}
    for variant in VARIANTS:
        rows = [r for r in out_runs if r["variant"] == variant]
        if not rows:
            continue
        passes = {q: sum(r["cases"][q]["correct"] for r in rows) for q in rows[0]["cases"]}
        summary[variant] = {
            "runs": len(rows),
            "correct": stats([r["correct"] for r in rows]),
            "always_pass": sorted(q for q, n in passes.items() if n == len(rows)),
            "always_fail": sorted(q for q, n in passes.items() if n == 0),
            "flaky": {q: n for q, n in sorted(passes.items()) if 0 < n < len(rows)},
        }
    return {
        "plan": "P0.25b",
        "test": "evals/recall/test_recall.py::test_recall --full (hindsight-system-evals v1.3.0)",
        "fixtures": "recordings/evals/{_startup,recall-cases}/emb (replay, chat denied); valid in December 2026 "
                    "UTC only (undated decoys embed the current month, P0.25a)",
        "variants": VARIANTS,
        "summary": summary,
        "runs": out_runs,
    }


def main() -> int:
    found = runs(Path(sys.argv[1]))
    if not found:
        print("quality_baseline: no runs", file=sys.stderr)
        return 1
    bad = []
    for name, _, _, d in found:
        for suite in ("scifact", "recall-cases"):
            c = session_checks(d / suite)
            if c["chat_requests_after_startup"] or c["misses_in_session"] or c["upstream_embeddings"] \
                    or c["pytest_exit_code"] not in (0, 1):
                bad.append(f"{name}/{suite}: {c}")
    for b in bad:
        print(f"quality_baseline: {b}", file=sys.stderr)
    if bad:
        return 1
    OUT.mkdir(parents=True, exist_ok=True)
    for fname, doc in (("scifact.json", scifact(found)), ("recall-cases.json", recall_cases(found))):
        (OUT / fname).write_text(json.dumps(doc, indent=1, sort_keys=True) + "\n", encoding="utf-8")
        print(f"wrote {(OUT / fname).relative_to(ROOT)}")
        print(json.dumps(doc["summary"], indent=1, sort_keys=True))
    return 0


if __name__ == "__main__":
    sys.exit(main())
