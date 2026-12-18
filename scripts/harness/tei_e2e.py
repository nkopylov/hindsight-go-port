"""Client half of scripts/harness/tei-e2e.sh: the same retains and recalls against the Python
reference and the Go server, both on TEI; prints the comparison as JSON.

Usage: tei_e2e.py --py URL --go URL --py-db DSN --go-db DSN [--out FILE]
Runs with the reference venv's python (asyncpg, numpy), stdlib otherwise.
"""

import argparse
import asyncio
import json
import math
import sys
import urllib.request

import asyncpg

BANK = "tei-e2e"
ITEMS = [
    "Alice moved to Berlin in March 2026 and works as a nurse at the Charité hospital.",
    "Bob adopted a golden retriever named Pixel; he walks it every morning before work.",
    "The team decided to migrate the billing service from MySQL to PostgreSQL by June.",
    "Carla is allergic to peanuts and always carries an epinephrine pen.",
    "Dmitri plays the cello in a community orchestra that rehearses on Thursdays.",
    "The quarterly offsite will be held in Lisbon; flights are booked for the 14th.",
    "Eve prefers green tea over coffee and drinks it without sugar.",
    "Frank's daughter starts primary school in September 2027.",
]
QUERIES = [
    "Where does Alice live and work?",
    "Which pets does anyone have?",
    "What database is billing moving to?",
    "Who has a food allergy?",
    "What does Eve like to drink?",
    "When is the offsite and where?",
]


def call(base, method, path, body=None):
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(base + path, data=data, method=method, headers={"Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=300) as resp:
        return json.loads(resp.read() or b"null")


def seed(base):
    call(base, "PUT", f"/v1/default/banks/{BANK}", {})
    for i, text in enumerate(ITEMS):
        call(base, "POST", f"/v1/default/banks/{BANK}/memories", {"items": [{"content": text, "document_id": f"doc-{i}"}]})


def recall(base, query):
    out = call(
        base,
        "POST",
        f"/v1/default/banks/{BANK}/memories/recall",
        {"query": query, "budget": "mid", "max_tokens": 4096, "trace": True},
    )
    return out


async def vectors(dsn):
    conn = await asyncpg.connect(dsn)
    try:
        rows = await conn.fetch("SELECT text, embedding::text AS e FROM memory_units ORDER BY text")
    finally:
        await conn.close()
    out = {}
    for r in rows:
        out.setdefault(r["text"], []).append([float(x) for x in r["e"].strip("[]").split(",")])
    return out


def cosine(a, b):
    dot = sum(x * y for x, y in zip(a, b))
    return dot / (math.sqrt(sum(x * x for x in a)) * math.sqrt(sum(y * y for y in b)))


def rerank_scores(resp):
    """The cross-encoder score of each result, from the recall trace, in result order."""
    trace = resp.get("trace") or {}
    by_id = {}
    for r in trace.get("reranked", []) or []:
        by_id[r.get("node_id")] = (r.get("score_components") or {}).get("cross_encoder_score")
    return [by_id.get(r["id"]) for r in resp.get("results", [])]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--py", required=True)
    ap.add_argument("--go", required=True)
    ap.add_argument("--py-db", required=True)
    ap.add_argument("--go-db", required=True)
    ap.add_argument("--out")
    a = ap.parse_args()

    for base in (a.py, a.go):
        seed(base)
    pv, gv = asyncio.run(vectors(a.py_db)), asyncio.run(vectors(a.go_db))
    report = {"facts": {"python": sum(map(len, pv.values())), "go": sum(map(len, gv.values()))}}
    same_texts = sorted(set(pv) & set(gv))
    report["facts"]["same_text"] = len(same_texts)
    report["facts"]["only_python"] = sorted(set(pv) - set(gv))
    report["facts"]["only_go"] = sorted(set(gv) - set(pv))
    max_abs, min_cos, equal = 0.0, 1.0, 0
    dims = set()
    for t in same_texts:
        p, g = pv[t][0], gv[t][0]
        dims.update({len(p), len(g)})
        equal += p == g
        max_abs = max(max_abs, max(abs(x - y) for x, y in zip(p, g)))
        min_cos = min(min_cos, cosine(p, g))
    report["embeddings"] = {"dimensions": sorted(dims), "byte_equal": equal, "compared": len(same_texts),
                            "max_abs_diff": max_abs, "min_cosine": min_cos}

    recalls = []
    for q in QUERIES:
        p, g = recall(a.py, q), recall(a.go, q)
        pt, gt = [r["text"] for r in p.get("results", [])], [r["text"] for r in g.get("results", [])]
        ps, gs = rerank_scores(p), rerank_scores(g)
        diffs = [abs(x - y) for x, y in zip(ps, gs) if x is not None and y is not None]
        recalls.append({"query": q, "same_order": pt == gt, "python": pt[:5], "go": gt[:5], "results": [len(pt), len(gt)],
                        "rerank_scores_compared": len(diffs), "rerank_max_abs_diff": max(diffs) if diffs else None})
    report["recall"] = recalls
    report["recall_same_order"] = sum(r["same_order"] for r in recalls)
    text = json.dumps(report, indent=1, ensure_ascii=False)
    if a.out:
        with open(a.out, "w") as f:
            f.write(text + "\n")
    print(text)
    scored = sum(r["rerank_scores_compared"] for r in recalls)
    ok = scored > 0 and report["embeddings"]["max_abs_diff"] == 0 and report["recall_same_order"] == len(QUERIES) and not report["facts"]["only_python"] and not report["facts"]["only_go"]
    sys.exit(0 if ok else 1)


if __name__ == "__main__":
    main()
