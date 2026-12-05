"""P0.24: variance of live production-mode runs (H9 part 2) -> baselines/python-1.3.0/prodmode-e2e-variance.json.

Reads runs/p024/prodmode-run-<k>-{synthetic,private}/<scenario>/ written by scripts/harness/prodmode-e2e.sh:
final-dump/*.jsonl, steps/*/invariants.json, steps/*-q-*/exchange.json and run.json. Every metric compares the
runs pairwise. The private corpus is reported as aggregates only (no ids, no texts).

  .venv-ref/bin/python -I scripts/harness/prodmode_variance.py --runs 1,2,3 [--out FILE]
"""

import argparse
import itertools
import json
import math
import os
import statistics
import sys
import unicodedata

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
FACT_TYPES = ("world", "experience")


def norm(s):
    return " ".join(unicodedata.normalize("NFC", s or "").casefold().split())


def jsonl(path):
    if not os.path.exists(path):
        return []
    with open(path, encoding="utf-8") as f:
        return [json.loads(line) for line in f if line.strip()]


def scenario_state(d):
    """Per-scenario facts, observations, entities, query top-10 and invariant counters of one run dir."""
    st = {"docs": {}, "doc_texts": {}, "obs": {}, "entities": {}, "queries": {}, "inv_rows": 0, "inv_fail": 0}
    # Documents retained without an id get a random UUID: key them by content hash so runs line up.
    labels_path = os.path.join(d, "final-dump", "labels.json")
    labels = json.load(open(labels_path, encoding="utf-8")) if os.path.exists(labels_path) else {}
    hashes = {doc["id"]: doc.get("content_hash") or doc["id"]
              for doc in jsonl(os.path.join(d, "final-dump", "documents.jsonl"))}

    def doc_key(raw):
        return hashes.get(labels.get(raw, raw), raw)

    def chunk_key(bank, cid):
        doc, _, idx = cid[len(bank) + 1:].rpartition("_") if cid.startswith(bank + "_") else (cid, "", "")
        return (doc_key(doc), idx)

    units = jsonl(os.path.join(d, "final-dump", "memory_units.jsonl"))
    for u in units:
        bank = u.get("bank_id")
        if u.get("fact_type") in FACT_TYPES:
            key = (bank, doc_key(u.get("document_id") or ""))
            st["docs"][key] = st["docs"].get(key, 0) + 1
            st["doc_texts"].setdefault(key, set()).add(norm(u.get("text")))
        elif u.get("fact_type") == "observation":
            st["obs"][bank] = st["obs"].get(bank, 0) + 1
    for e in jsonl(os.path.join(d, "final-dump", "entities.jsonl")):
        st["entities"].setdefault(e.get("bank_id"), set()).add(norm(e.get("canonical_name")))
    steps = os.path.join(d, "steps")
    for name in sorted(os.listdir(steps)) if os.path.isdir(steps) else []:
        inv = os.path.join(steps, name, "invariants.json")
        if os.path.exists(inv):
            with open(inv, encoding="utf-8") as f:
                rep = json.load(f)
            expected = set((rep.get("expected_violations") or {}).keys())
            for r in rep.get("results") or []:
                if r.get("severity") == "gate" and r.get("rows", 0) > 0 and r["name"] not in expected:
                    st["inv_rows"] += r["rows"]
                    st["inv_fail"] += 1
        ex = os.path.join(steps, name, "exchange.json")
        if "-q-" in name and os.path.exists(ex):
            with open(ex, encoding="utf-8") as f:
                e = json.load(f)
            body = e.get("body")
            results = body.get("results") if e.get("status") == 200 and isinstance(body, dict) else None
            qid = name.split("-q-", 1)[1]
            bank = e.get("path", "").split("/banks/", 1)[-1].split("/", 1)[0]
            if results is None:
                st["queries"][qid] = None
                continue
            top = results[:10]
            st["queries"][qid] = {
                "texts": {norm(r.get("text")) for r in top},
                "chunks": {chunk_key(bank, r["chunk_id"]) for r in top if r.get("chunk_id")},
                "n": len(top),
            }
    return st


def load_run(base):
    """scenario name -> state, plus run-level counters from run.json."""
    out, meta = {}, {"errors": [], "status_mismatches": 0, "invariant_failures": 0, "scenarios": 0}
    if not os.path.isdir(base):
        return None, None
    for name in sorted(os.listdir(base)):
        d = os.path.join(base, name)
        rf = os.path.join(d, "run.json")
        if not os.path.exists(rf):
            continue
        with open(rf, encoding="utf-8") as f:
            run = json.load(f)
        meta["scenarios"] += 1
        if run.get("error"):
            meta["errors"].append(name)
        meta["status_mismatches"] += len(run.get("status_mismatches") or [])
        meta["invariant_failures"] += len(run.get("invariant_failures") or [])
        out[name] = scenario_state(d)
    return out, meta


def summary(values):
    if not values:
        return {"n": 0}
    v = sorted(values)
    p = lambda q: v[min(len(v) - 1, int(q * (len(v) - 1) + 0.5))]  # noqa: E731
    return {"n": len(v), "min": round(v[0], 4), "p5": round(p(0.05), 4), "median": round(statistics.median(v), 4),
            "p95": round(p(0.95), 4), "max": round(v[-1], 4)}


def rel_diff(a, b):
    return 0.0 if max(a, b) == 0 else abs(a - b) / max(a, b)


def jaccard(a, b):
    return 1.0 if not a and not b else len(a & b) / len(a | b)


def ceil_to(x, step):
    return round(math.ceil(x / step - 1e-9) * step, 4)


def floor_to(x, step):
    return round(math.floor(x / step + 1e-9) * step, 4)


def compare(runs):
    """Pairwise metrics over the scenario states of several runs (dicts scenario -> state)."""
    m = {k: [] for k in ("facts_rel_diff", "fact_text_jaccard", "obs_rel_diff", "entity_jaccard",
                         "top10_text_overlap", "top10_chunk_overlap")}
    failed_queries = 0
    pair_medians = {k: [] for k in m}
    for a, b in itertools.combinations(runs, 2):
        start = {k: len(v) for k, v in m.items()}
        for sc in sorted(set(a) & set(b)):
            sa, sb = a[sc], b[sc]
            for key in sorted(set(sa["docs"]) | set(sb["docs"])):
                m["facts_rel_diff"].append(rel_diff(sa["docs"].get(key, 0), sb["docs"].get(key, 0)))
                m["fact_text_jaccard"].append(jaccard(sa["doc_texts"].get(key, set()), sb["doc_texts"].get(key, set())))
            for bank in sorted(set(sa["obs"]) | set(sb["obs"])):
                m["obs_rel_diff"].append(rel_diff(sa["obs"].get(bank, 0), sb["obs"].get(bank, 0)))
            for bank in sorted(set(sa["entities"]) | set(sb["entities"])):
                m["entity_jaccard"].append(jaccard(sa["entities"].get(bank, set()), sb["entities"].get(bank, set())))
            for q in sorted(set(sa["queries"]) & set(sb["queries"])):
                qa, qb = sa["queries"][q], sb["queries"][q]
                if qa is None or qb is None:
                    failed_queries += 1
                    continue
                if qa["n"] or qb["n"]:
                    m["top10_text_overlap"].append(len(qa["texts"] & qb["texts"]) / max(qa["n"], qb["n"]))
                if qa["chunks"] or qb["chunks"]:
                    m["top10_chunk_overlap"].append(
                        len(qa["chunks"] & qb["chunks"]) / max(len(qa["chunks"]), len(qb["chunks"])))
        for k, v in m.items():
            if len(v) > start[k]:
                pair_medians[k].append(statistics.median(v[start[k]:]))
    out = {k: summary(v) for k, v in m.items()}
    rules = {
        "facts_rel_diff": ("max", "per document: |n_go - n_py| / max(n_go, n_py) <= max observed, rounded up to 0.05"),
        "obs_rel_diff": ("max", "per bank: |obs_go - obs_py| / max(obs_go, obs_py) <= max observed, rounded up to 0.05"),
        "entity_jaccard": ("min", "per bank: Jaccard(entity names) >= min observed, rounded down to 0.05"),
        "fact_text_jaccard": ("min", "per document: Jaccard(normalised fact texts) >= min observed, rounded down to 0.05"),
        "top10_text_overlap": ("p5", "per query: |top10_go ∩ top10_py| / 10 (normalised texts) >= min(p5, 0.95), rounded down to 0.05"),
        "top10_chunk_overlap": ("p5", "per query: overlap of source chunk ids in top-10 >= min(p5, 0.95), rounded down to 0.05"),
    }
    for k, (stat, formula) in rules.items():
        s = out[k]
        if not s["n"]:
            continue
        if k.endswith("rel_diff"):
            tol = min(1.0, ceil_to(s[stat], 0.05))
        elif k.startswith("top10"):
            tol = floor_to(min(s[stat], 0.95), 0.05)
        else:
            tol = floor_to(s[stat], 0.05)
        s["suggested_tolerance"] = tol
        s["formula"] = formula
        pm = pair_medians[k]
        s["pair_median"] = {"min": round(min(pm), 4), "max": round(max(pm), 4)}
        if k.endswith("rel_diff"):
            s["suggested_aggregate_tolerance"] = min(1.0, ceil_to(max(pm), 0.05))
            s["aggregate_formula"] = "median over the corpus <= worst pair median observed, rounded up to 0.05"
        else:
            s["suggested_aggregate_tolerance"] = floor_to(min(pm), 0.05)
            s["aggregate_formula"] = "median over the corpus >= worst pair median observed, rounded down to 0.05"
    out["failed_query_pairs"] = failed_queries
    return out


def totals(state):
    return {
        "documents": len({k for s in state.values() for k in s["docs"]}),
        "facts": sum(n for s in state.values() for n in s["docs"].values()),
        "observations": sum(n for s in state.values() for n in s["obs"].values()),
        "entities": sum(len(v) for s in state.values() for v in s["entities"].values()),
        "queries": sum(len(s["queries"]) for s in state.values()),
        "queries_failed": sum(1 for s in state.values() for q in s["queries"].values() if q is None),
        "invariant_gate_rows": sum(s["inv_rows"] for s in state.values()),
        "invariant_gate_failures": sum(s["inv_fail"] for s in state.values()),
    }


def ledger_cost(ledger, label):
    try:
        with open(ledger, encoding="utf-8") as f:
            runs = json.load(f).get("runs", {})
    except FileNotFoundError:
        return None
    r = runs.get(label)
    return None if r is None else {"usd": round(r.get("usd", 0), 6), "calls": r.get("calls", 0)}


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--runs", default="1,2,3")
    ap.add_argument("--base", default=os.path.join(ROOT, "runs", "p024"))
    ap.add_argument("--ledger", default=os.path.expanduser("~/.config/hindsight-go-port/spend.json"))
    ap.add_argument("--out", default=os.path.join(ROOT, "baselines", "python-1.3.0", "prodmode-e2e-variance.json"))
    a = ap.parse_args()
    ks = [int(k) for k in a.runs.split(",")]
    doc = {
        "schema": "prodmode-e2e-variance/1",
        "task": "P0.24",
        "profile": "harness/profiles/prod.env (real clock, default concurrency, HNSW on)",
        "model": "openai/gpt-6-luna via OpenRouter, embeddings openai/text-embedding-3-small",
        "reference": ".venv-ref (hindsight-api-slim 1.3.0 + refpatch applied.lock)",
        "runs": ks,
        "pairs": len(ks) * (len(ks) - 1) // 2,
        "notes": [
            "Each metric is computed over every pair of runs and every document, bank or query of the corpus.",
            "rel_diff = |a-b|/max(a,b); Jaccard over casefolded, NFC, whitespace-collapsed strings.",
            "top10_* use the first 10 results of the scenario's recall queries (corpus/queries/synthetic.yaml, "
            "corpus/private/queries.yaml), run at the end of each scenario.",
            "Private corpus: aggregates only.",
        ],
        "corpora": {},
    }
    ok = True
    for corpus in ("synthetic", "private"):
        states, per_run = [], []
        for k in ks:
            st, meta = load_run(os.path.join(a.base, f"prodmode-run-{k}-{corpus}"))
            if st is None:
                print(f"missing run {k} {corpus}", file=sys.stderr)
                ok = False
                continue
            states.append(st)
            row = {"run": k, **{x: meta[x] for x in ("scenarios", "status_mismatches", "invariant_failures")},
                   "errors": len(meta["errors"]) if corpus == "private" else meta["errors"], **totals(st),
                   "cost": ledger_cost(a.ledger, f"hsrun/prodmode-run-{k}-{corpus}")}
            per_run.append(row)
        metrics = compare(states) if len(states) >= 2 else {}
        inv_zero = all(r["invariant_gate_rows"] == 0 for r in per_run)
        doc["corpora"][corpus] = {"per_run": per_run, "metrics": metrics, "invariants_zero_in_all_runs": inv_zero}
    os.makedirs(os.path.dirname(a.out), exist_ok=True)
    with open(a.out, "w", encoding="utf-8") as f:
        json.dump(doc, f, ensure_ascii=False, indent=2, sort_keys=True)
        f.write("\n")
    print(a.out)
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
