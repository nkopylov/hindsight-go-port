"""AMB baseline files from amb-run.sh run directories (plan P0.26).

  python3 -I tools/evals/amb_summary.py --dataset locomo --split locomo10 --scope "conversations ..." \
      --estimate baselines/python-1.3.0/amb-cost-estimate.json --out baselines/python-1.3.0/amb-locomo.json \
      runs/p026/locomo/conv-26 runs/p026/locomo/conv-30 ...

Per question: correctness and category. Overall and per category: accuracy with a percentile bootstrap 95% CI
(10,000 resamples over questions, seed 0). Spend: proxy token usage of the server (gpt-6-luna, embeddings) and of
AMB's answer/judge proxy, and the ledger rows of each run, against the pre-run estimate of the same units.
"""

import argparse
import json
import os
import random
from collections import defaultdict
from pathlib import Path

LEDGER = os.path.expanduser("~/.config/hindsight-go-port/spend.json")
FIELDS = ("prompt_tokens", "completion_tokens", "reasoning_tokens", "cost")


def bootstrap(xs: list[int], n: int = 10000, seed: int = 0) -> list[float]:
    rng = random.Random(seed)
    k = len(xs)
    means = sorted(sum(xs[rng.randrange(k)] for _ in range(k)) / k for _ in range(n))
    return [round(means[int(0.025 * n)], 4), round(means[int(0.975 * n) - 1], 4)]


def acc(xs: list[int]) -> dict:
    return {"questions": len(xs), "correct": sum(xs), "accuracy": round(sum(xs) / len(xs), 4),
            "ci95_bootstrap": bootstrap(xs)}


def usage(path: Path) -> dict:
    out = defaultdict(lambda: {k: 0 for k in FIELDS} | {"calls": 0})
    if not path.exists():
        return {}
    for line in path.open(encoding="utf-8"):
        e = json.loads(line)
        if e.get("source") != "upstream":
            continue
        u = out[e["endpoint"]]
        u["calls"] += 1
        for k in FIELDS:
            u[k] += e.get("usage", {}).get(k, 0)
    return {k: v | {"cost": round(v["cost"], 6)} for k, v in sorted(out.items())}


def unit_estimate(u: dict, answered: int) -> float:
    """Pre-run estimate of a unit: all of its retain and embeddings, answer and judge for the questions asked."""
    e = u["usd"]
    return e["retain"] + e["consolidation"] + e["embeddings"] + (e["answer"] + e["judge"]) * answered / u["queries"]


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--dataset", required=True)
    ap.add_argument("--split", required=True)
    ap.add_argument("--scope", required=True, help="human description of the scope that ran")
    ap.add_argument("--estimate", required=True, type=Path)
    ap.add_argument("--out", required=True, type=Path)
    ap.add_argument("--task", default="P0.26")
    ap.add_argument("--server", default="hindsight-api-slim 1.3.0 reference, harness/profiles/prod.env "
                                        "(+ H-22 embeddings batch 16 in record)")
    ap.add_argument("runs", nargs="+", type=Path)
    a = ap.parse_args()

    est = json.loads(a.estimate.read_text())
    split_est = next(v for v in est["splits"].values() if v["dataset"] == a.dataset)
    est_units = {u["unit"]: u for u in split_est["units"]}
    ledger = json.loads(Path(LEDGER).read_text()).get("runs", {}) if Path(LEDGER).exists() else {}

    questions, runs, units_seen, times = [], [], [], []
    manifest, seen = {}, set()
    for run in a.runs:
        session = run.name
        res = json.loads((run / "amb" / a.dataset / session / "rag" / f"{a.split}.json").read_text())
        # a run resumed with --skip-ingested also holds the earlier run's results: count each question once
        results = [r for r in res["results"] if r["query_id"] not in seen]
        seen.update(r["query_id"] for r in results)
        correct = sum(1 for r in results if r.get("correct"))
        srv = json.loads((run / "server" / "run.json").read_text())
        for k in ("answer_llm", "judge_llm", "memory_provider", "mode"):
            manifest.setdefault(k, res.get(k))
        led = {lbl: ledger.get(lbl, {}).get("usd", 0.0) for lbl in
               (f"hsrun/serve/amb-{a.dataset}/{session}", f"hsreplay/amb-qa/{a.dataset}/{session}")}
        for log in (run / "server" / "session.jsonl", run / "qa" / "session.jsonl"):
            times += [t for line in log.open(encoding="utf-8") for e in [json.loads(line)]
                      for t in (e.get("t_start"), e.get("t_end")) if t]
        answered = defaultdict(int)
        for r in results:
            answered[str(r.get("meta", {}).get("sample_id") or r["query_id"])] += 1
        units = sorted(answered)
        units_seen += units
        runs.append({
            "session": session, "units": units, "queries": len(results), "correct": correct,
            "accuracy": correct / len(results),
            **({"reused_questions": len(res["results"]) - len(results)} if len(results) < len(res["results"]) else {}),
            "ingested_docs": res.get("ingested_docs"),
            "ingestion_time_ms": res.get("ingestion_time_ms"), "avg_context_tokens_cl100k": res.get("avg_context_tokens"),
            "server_exit": srv.get("exit_code"), "server_seconds": round(srv.get("seconds", 0), 1),
            "server_misses": srv.get("misses_by_session"), "server_chat_requests": srv.get("chat_requests"),
            "usage_server": usage(run / "server" / "session.jsonl"), "usage_qa": usage(run / "qa" / "session.jsonl"),
            "ledger_usd": {k: round(v, 6) for k, v in led.items()},
            "estimate_usd": round(sum(unit_estimate(est_units[u], answered[u]) for u in units if u in est_units), 6),
        })
        for r in results:
            m = r.get("meta") or {}
            questions.append({"id": r["query_id"], "unit": str(m.get("sample_id") or r["query_id"]),
                              "category": m.get("category") or m.get("question_type"),
                              "correct": int(bool(r.get("correct"))), "context_tokens_cl100k": r.get("context_tokens")})
    questions.sort(key=lambda q: q["id"])
    by_cat = defaultdict(list)
    for q in questions:
        by_cat[q["category"]].append(q["correct"])
    spend = round(sum(sum(r["ledger_usd"].values()) for r in runs), 6)
    estimate = round(sum(r["estimate_usd"] for r in runs), 6)
    doc = {
        "task": a.task,
        "dataset": a.dataset,
        "split": a.split,
        "scope": a.scope,
        "amb_sha": est["amb_sha"],
        "amb_runtime_fix": "H-29: cli.py imports get_answer_llm (NameError at 8e44b881 otherwise)",
        "server": a.server,
        "window_utc": [min(times), max(times)] if times else None,
        "models": est["models"] | {k: manifest.get(k) for k in ("answer_llm", "judge_llm")},
        "memory_provider": manifest.get("memory_provider"),
        "mode": manifest.get("mode"),
        "units": sorted(set(units_seen)),
        "overall": acc([q["correct"] for q in questions]),
        "by_category": {c: acc(v) for c, v in sorted(by_cat.items(), key=lambda kv: str(kv[0]))},
        "spend": {"ledger_usd": spend, "estimate_usd": estimate,
                  "ratio_to_estimate": round(spend / estimate, 3) if estimate else None},
        "runs": runs,
        "questions": questions,
    }
    a.out.parent.mkdir(parents=True, exist_ok=True)
    a.out.write_text(json.dumps(doc, indent=2, ensure_ascii=False) + "\n")
    o = doc["overall"]
    print(f"{a.dataset}: {o['questions']} questions, accuracy {o['accuracy']} CI {o['ci95_bootstrap']}, "
          f"spend ${spend} vs estimate ${estimate} -> {a.out}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
