"""Client half of scripts/harness/local-e2e.sh. Both servers run the default local models.

    local_e2e.py seed --py URL --go URL --db PYTHON_DSN GO_DSN --out FILE
    local_e2e.py same --py URL --go URL --db DSN --out FILE

seed retains the same texts on both servers, each on its own database, and compares the vectors.
same has both servers on one database: they must recall the same, in the order Python has when it
is asked twice, and each finds what the other adds. Both check the model id of every write.
"""

import argparse
import asyncio
import json
import os
import sys
from collections import Counter

import asyncpg
import yaml

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import tei_e2e as tei  # noqa: E402

ROOT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..")
ADDED = [
    ("Grace keeps bees on the roof of her house in Porto and sells the honey in autumn.", "Who keeps bees?"),
    ("Henrik repairs old clocks in a workshop behind the train station of Aarhus.", "Who repairs clocks?"),
]
TIE = 2e-5
MODEL_ID = "local:BAAI/bge-small-en-v1.5:384"


def corpus():
    with open(os.path.join(ROOT, "corpus/locomo/L01-locomo-sessions-1-6.yaml")) as f:
        steps = yaml.safe_load(f)["steps"]
    turns = [t for s in steps for i in s.get("http", {}).get("body", {}).get("items", []) for t in i["content"].split("\n")]
    queries = [s["http"]["body"]["query"] for s in steps if s.get("http", {}).get("path", "").endswith("/recall")]
    return tei.ITEMS + list(dict.fromkeys(t for t in turns if len(t) > 40)), tei.QUERIES + queries


async def sql(dsn, query):
    conn = await asyncpg.connect(dsn)
    try:
        return await conn.fetch(query)
    finally:
        await conn.close()


def retain(base, texts, prefix):
    items = [{"content": t, "document_id": f"{prefix}-{i}"} for i, t in enumerate(texts)]
    for i in range(0, len(items), 20):
        tei.call(base, "POST", f"/v1/default/banks/{tei.BANK}/memories", {"items": items[i : i + 20]})


def recalls(base, queries):
    out = []
    for q in queries:
        r = tei.recall(base, q)
        seen = Counter()
        texts = []
        for x in r["results"]:  # two memories can have the same text
            seen[x["text"]] += 1
            texts.append(x["text"] + f" #{seen[x['text']]}")
        out.append([texts, tei.rerank_scores(r)])
    return out


def compare(name, a, b, report):
    """The same results in the same order, but for neighbours whose scores are less than TIE apart."""
    worst, same, scored, other, moved = 0.0, 0, 0, 0, []
    for (ta, sa), (tb, sb) in zip(a, b):
        at = {t: i for i, t in enumerate(tb)}
        same += ta == tb
        other += len(set(ta) ^ set(tb))
        for i, t in enumerate(ta):
            if t in at and sa[i] is not None and sb[at[t]] is not None:
                scored += 1
                worst = max(worst, abs(sa[i] - sb[at[t]]))
        for i, j in ((i, j) for j in range(len(ta)) for i in range(j)):
            if ta[i] in at and ta[j] in at and at[ta[i]] > at[ta[j]]:
                moved.append({"places": [i, j], "score_gap": abs((sa[i] or 0) - (sa[j] or 0))})
    report[name] = {"recalls": len(a), "same_order": same, "results": sum(len(t) for t, _ in a), "only_on_one_side": other,
                    "scores_compared": scored, "max_score_diff": worst, "swapped": moved}
    return other == 0 and scored > 0 and worst < 1e-4 and all(m["score_gap"] < TIE for m in moved)


def seed(a, report):
    texts, _ = corpus()
    for base in (a.py, a.go):
        tei.call(base, "PUT", f"/v1/default/banks/{tei.BANK}", {})
        retain(base, texts, "doc")
    pv, gv = (asyncio.run(tei.vectors(d)) for d in a.db)
    diff = max(abs(x - y) for t in pv.keys() & gv.keys() for x, y in zip(pv[t][0], gv[t][0]))
    report["vectors"] = {"python": len(pv), "go": len(gv), "same_texts": len(pv.keys() & gv.keys()), "max_abs_diff": diff}
    for d in a.db:  # so that the statistics, and with them the plans, stay as they are
        asyncio.run(sql(d, "VACUUM ANALYZE"))
    return pv.keys() == gv.keys() and len(pv) > 100 and diff < 2e-6


def same(a, report):
    _, queries = corpus()
    p, g, again = recalls(a.py, queries), recalls(a.go, queries), recalls(a.py, queries)
    compare("python_twice", p, again, report)
    ok = compare("python_and_go", p, g, report)
    for who, base, text, query in (("python", a.py, *ADDED[0]), ("go", a.go, *ADDED[1])):
        retain(base, [text], who)
        found = [recalls(b, [query])[0][0][0] for b in (a.py, a.go)]
        report["added_by_" + who] = found
        ok = ok and all(f.startswith(text) for f in found)
    return ok


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("mode", choices=["seed", "same"])
    for n in ("--py", "--go", "--out"):
        ap.add_argument(n, required=True)
    ap.add_argument("--db", nargs="+", required=True)
    a = ap.parse_args()
    report = {}
    for d in a.db:  # for the time of the test: which model id the writing session carries
        asyncio.run(sql(d, "ALTER TABLE memory_units ADD COLUMN e2e_model text"))
        asyncio.run(sql(d, "ALTER TABLE memory_units ALTER COLUMN e2e_model SET DEFAULT current_setting('hindsight.embedding_model', true)"))
    ok = (seed if a.mode == "seed" else same)(a, report)
    for d in a.db:
        ids = asyncio.run(sql(d, "SELECT e2e_model, vector_dims(embedding), count(*) FROM memory_units WHERE e2e_model IS NOT NULL GROUP BY 1, 2"))
        asyncio.run(sql(d, "ALTER TABLE memory_units DROP COLUMN e2e_model"))
        report.setdefault("model_ids", []).append([tuple(r) for r in ids])
        ok = ok and len(ids) == 1 and tuple(ids[0])[:2] == (MODEL_ID, 384)
    text = json.dumps(report, indent=1, ensure_ascii=False)
    with open(a.out, "w") as f:
        f.write(text + "\n")
    print(text)
    sys.exit(0 if ok else 1)


if __name__ == "__main__":
    main()
