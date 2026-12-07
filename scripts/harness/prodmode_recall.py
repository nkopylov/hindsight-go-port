"""Production-mode recall variance on one database (plan P0.23, H9 part 1).

    prodmode_recall.py client --queries FILE [--scenario NAME] --out DIR [--hsrun BIN]
    prodmode_recall.py aggregate RUNS_DIR [--out FILE]

client runs inside `hsrun serve --restore` (HSRUN_API_URL, HSRUN_DATABASE_URL): it runs `hsrun invariants
--vector-indexes` on the restored database, counts the per-bank HNSW indexes, then sends every query of FILE
(corpus/queries/*.yaml filtered by --scenario, or the private set corpus/private/queries.yaml) to recall in
file order and writes DIR/results.json.

aggregate reads RUNS_DIR/<variant>/<k>/<scenario>/{run.json,results.json}, compares the top-10 of every query
between all run pairs of a variant with the phase-6 P6.7 key and formula, and writes the baseline with the raw
top-10 lists. Private scenarios contribute only numbers to it; their raw lists go to a gitignored file.
"""

from __future__ import annotations

import asyncio
import itertools
import json
import math
import os
import subprocess
import sys
import unicodedata
import urllib.error
import urllib.request
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]
OUT = ROOT / "baselines" / "python-1.3.0" / "prodmode-recall-variance.json"
PRIVATE_OUT = ROOT / "baselines" / "python-1.3.0" / "private-prodmode-recall-top10.json"  # gitignored
TOP = 10
CAP = 0.95


def load_queries(path: Path, scenario: str | None) -> list[dict]:
    doc = yaml.safe_load(path.read_text(encoding="utf-8"))
    out = []
    if "bank_id" in doc:  # private set: one bank, defaults per query
        d = doc["defaults"]
        for q in doc["queries"]:
            body = {"query": q["query"], "types": q.get("types", d["types"]),
                    "query_timestamp": q.get("query_timestamp", d["query_timestamp"]),
                    "budget": q.get("budget", d["budget"]), "max_tokens": q.get("max_tokens", d["max_tokens"])}
            out.append({"id": q["id"], "bank": doc["bank_id"], "body": body})
        return out
    for q in doc["queries"]:
        if scenario and q["scenario"] != scenario:
            continue
        out.append({"id": q["id"], "bank": q["bank"],
                    "body": {"query": q["query"], "types": q["types"], "query_timestamp": q["query_timestamp"]}})
    if not out:
        raise SystemExit(f"{path}: no queries for scenario {scenario}")
    return out


async def index_counts(url: str) -> dict:
    import asyncpg

    conn = await asyncpg.connect(url)
    try:
        banks = await conn.fetchval("SELECT count(*) FROM banks")
        idx = await conn.fetchval("SELECT count(*) FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid "
                                  "WHERE i.indrelid = 'memory_units'::regclass AND c.relname LIKE 'idx\\_mu\\_emb\\_%'")
        units = await conn.fetchval("SELECT count(*) FROM memory_units")
    finally:
        await conn.close()
    return {"banks": banks, "idx_mu_emb": idx, "memory_units": units}


def client(args: list[str]) -> int:
    opts = dict(zip(args[::2], args[1::2]))
    queries = load_queries(Path(opts["--queries"]), opts.get("--scenario"))
    out = Path(opts["--out"])
    api, db = os.environ["HSRUN_API_URL"], os.environ["HSRUN_DATABASE_URL"]
    hsrun = opts.get("--hsrun", str(ROOT / "runs" / "p023" / "bin" / "hsrun"))
    inv = subprocess.run([hsrun, "invariants", "--url", db, "--vector-indexes", "--json", str(out / "invariants.json")],
                         capture_output=True, text=True)
    (out / "invariants.txt").write_text(inv.stdout + inv.stderr, encoding="utf-8")
    rep = json.loads((out / "invariants.json").read_text(encoding="utf-8"))
    vec = [r for r in rep["results"] if r["name"] == "bank_vector_indexes"]
    res = {"invariants_ok": rep["ok"], "bank_vector_indexes_rows": vec[0]["rows"] if vec else None,
           "bank_vector_indexes_skipped": vec[0].get("skipped", "") if vec else "missing",
           **asyncio.run(index_counts(db)), "queries": {}}
    for q in queries:
        req = urllib.request.Request(f"{api}/v1/default/banks/{q['bank']}/memories/recall",
                                     data=json.dumps(q["body"]).encode(), method="POST",
                                     headers={"Content-Type": "application/json"})
        try:
            with urllib.request.urlopen(req, timeout=600) as r:
                status, body = r.status, json.loads(r.read())
        except urllib.error.HTTPError as e:
            status, body = e.code, {}
        res["queries"][q["id"]] = {"status": status, "results": [
            {"id": x["id"], "type": x["type"], "text": x["text"]} for x in body.get("results", [])]}
    (out / "results.json").write_text(json.dumps(res, indent=1, sort_keys=True) + "\n", encoding="utf-8")
    bad = [k for k, v in res["queries"].items() if v["status"] != 200]
    print(f"client: {len(queries)} queries, {len(bad)} not 200, invariants ok={res['invariants_ok']}, "
          f"banks={res['banks']} idx_mu_emb={res['idx_mu_emb']}")
    return 1 if bad or not res["invariants_ok"] else 0


def fact_key(r: dict) -> tuple[str, str]:
    """Phase-6 P6.7 fact key: (type, NFC + strip + collapsed whitespace text)."""
    return r["type"], " ".join(unicodedata.normalize("NFC", r["text"]).split())


def top(res: dict, q: str) -> list[tuple[str, str]]:
    return [fact_key(r) for r in res["queries"][q]["results"][:TOP]]


def overlap(a: list, b: list) -> float | None:
    """|A ∩ B| / max(|A|, |B|) over fact keys (P6.7); None when both are empty."""
    sa, sb = set(a), set(b)
    n = max(len(sa), len(sb))
    return None if n == 0 else len(sa & sb) / n


def quantile(xs: list[float], p: float) -> float:
    """Lower empirical quantile: the smallest value with at least a fraction p of the sample at or below it."""
    s = sorted(xs)
    return s[max(0, math.ceil(p * len(s)) - 1)]


def summary(vals: list[float], orders: list[bool], both_empty: int) -> dict:
    n = len(vals)
    p5 = quantile(vals, 0.05)
    return {"n": n, "both_empty": both_empty, "min": min(vals), "p1": quantile(vals, 0.01), "p5": p5,
            "median": quantile(vals, 0.5), "mean": round(sum(vals) / n, 6),
            "share_equal_sets": round(sum(v == 1.0 for v in vals) / n, 6),
            "share_equal_order": round(sum(orders) / n, 6), "threshold": min(p5, CAP)}


def load(p: Path) -> dict:
    return json.loads(p.read_text(encoding="utf-8"))


def raw_lists(scen: dict, variants: list[str], names: list[str]) -> dict:
    """Per query: its distinct fact keys and, per variant, every run's top-10 as indexes into them."""
    out: dict = {}
    for name in names:
        for q in sorted(scen[variants[0]][name][0]["queries"]):
            facts: list = []
            runs: dict = {}
            for v in variants:
                runs[v] = []
                for res in scen[v][name]:
                    idx = []
                    for k in top(res, q):
                        if list(k) not in facts:
                            facts.append(list(k))
                        idx.append(facts.index(list(k)))
                    runs[v].append(idx)
            out[q] = {"scenario": name, "facts": facts, "top10": runs}
    return out


def aggregate(args: list[str]) -> int:
    base = Path(args[0])
    out = Path(args[args.index("--out") + 1]) if "--out" in args else OUT
    meta = load(base / "meta.json")
    private = set(meta["private_scenarios"])
    variants: dict = {}
    scen_by_variant: dict = {}
    problems = []
    for vname in meta["variants"]:
        vdir = base / vname
        runs = sorted((d for d in vdir.iterdir() if d.is_dir() and d.name.isdigit()), key=lambda d: int(d.name))
        scen: dict = {}
        for r in runs:
            for sdir in sorted(d for d in r.iterdir() if d.is_dir()):
                run, res = load(sdir / "run.json"), load(sdir / "results.json")
                chat = sum(n for s, n in run["chat_requests"].items() if s)
                miss = run["misses_by_session"].get(run["session"], 0)
                not200 = sum(v["status"] != 200 for v in res["queries"].values())
                if chat or miss or not200 or run["exit_code"] or not res["invariants_ok"] \
                        or res["idx_mu_emb"] != 3 * res["banks"]:
                    problems.append(f"{vname}/{r.name}/{sdir.name}: chat {chat}, misses {miss}, "
                                    f"not 200 {not200}, exit {run['exit_code']}, invariants {res['invariants_ok']}, "
                                    f"idx {res['idx_mu_emb']} for {res['banks']} banks")
                scen.setdefault(sdir.name, []).append(res)
        bad = {k: len(v) for k, v in scen.items() if len(v) != len(runs)}
        if bad:
            problems.append(f"{vname}: scenarios without all {len(runs)} runs: {bad}")
        scen_by_variant[vname] = scen
        parts: dict = {}
        per_query: dict = {}
        for name, rs in sorted(scen.items()):
            part = "private" if name in private else "public"
            for a, b in itertools.combinations(range(len(rs)), 2):
                for q in sorted(rs[0]["queries"]):
                    x, y = top(rs[a], q), top(rs[b], q)
                    o = overlap(x, y)
                    for key in (part, "all"):
                        vals, orders, empty = parts.setdefault(key, ([], [], [0]))
                        if o is None:
                            empty[0] += 1
                        else:
                            vals.append(o)
                            orders.append(x == y)
                    if part == "public" and o is not None:
                        pq = per_query.setdefault(q, {"scenario": name, "min_overlap": 1.0, "unequal_order_pairs": 0})
                        pq["min_overlap"] = min(pq["min_overlap"], o)
                        pq["unequal_order_pairs"] += x != y
        variants[vname] = {
            "description": meta["variants"][vname],
            "runs": len(runs), "pairs": len(runs) * (len(runs) - 1) // 2,
            "public_queries_by_scenario": {k: len(v[0]["queries"]) for k, v in sorted(scen.items()) if k not in private},
            "private_queries": sum(len(v[0]["queries"]) for k, v in scen.items() if k in private),
            "pairwise_top10": {k: summary(p[0], p[1], p[2][0]) for k, p in sorted(parts.items())},
            "public_queries_not_stable": {q: v for q, v in sorted(per_query.items())
                                          if v["min_overlap"] < 1.0 or v["unequal_order_pairs"]},
        }
    if problems:
        print("\n".join(problems), file=sys.stderr)
        return 1
    p5 = min(variants[v]["pairwise_top10"]["all"]["p5"] for v in meta["threshold_from"])
    vlist = list(meta["variants"])
    names = sorted(scen_by_variant[vlist[0]])
    doc = {
        "plan": "phase-0 P0.23 (H9 part 1): recall top-10 spread between fresh instances restored from one database",
        "method": meta["method"],
        "fact_key": "(type, NFC + strip + collapsed whitespace text), phase-6 P6.7",
        "overlap": "|A ∩ B| / max(|A|, |B|) over the fact keys of the two top-10 lists, per query and run pair "
                   "(phase-6 P6.7; equals |A ∩ B| / 10 when both lists have 10 distinct keys); pairs where both "
                   "lists are empty are counted in both_empty and left out of the distribution",
        "quantiles": "lower empirical quantile over all (run pair, query) values",
        "threshold_formula": f"min(p5 of pairwise top-10 overlap, {CAP}) over variants {meta['threshold_from']}, "
                             "public and private queries pooled ('all'); the smaller of the two",
        "proposed_threshold": min(p5, CAP),
        "variants": variants,
        "threshold_random_hash_seed": variants["prod-noseed"]["pairwise_top10"]["all"]["threshold"]
        if "prod-noseed" in variants else None,
        "threshold_random_hash_seed_note": "same formula on prod-noseed: production runs without PYTHONHASHSEED, "
                                           "prod.env keeps RP-1 (PYTHONHASHSEED=0)",
        "raw_top10": raw_lists(scen_by_variant, vlist, [n for n in names if n not in private]),
        "raw_top10_private": str(PRIVATE_OUT.relative_to(ROOT)) + " (gitignored, Mac only)" if private else None,
    }
    out.write_text(json.dumps(doc, indent=1, sort_keys=True, ensure_ascii=False) + "\n", encoding="utf-8")
    if private:
        priv = {"raw_top10": raw_lists(scen_by_variant, vlist, sorted(private))}
        PRIVATE_OUT.write_text(json.dumps(priv, indent=1, sort_keys=True, ensure_ascii=False) + "\n", encoding="utf-8")
    print(f"wrote {out}: proposed threshold {doc['proposed_threshold']}")
    return 0


def main() -> int:
    if len(sys.argv) < 2 or sys.argv[1] not in ("client", "aggregate"):
        sys.stderr.write(__doc__)
        return 2
    return client(sys.argv[2:]) if sys.argv[1] == "client" else aggregate(sys.argv[2:])


if __name__ == "__main__":
    sys.exit(main())
