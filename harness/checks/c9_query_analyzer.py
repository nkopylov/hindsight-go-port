"""C9: DateparserQueryAnalyzer with all locales (prod) vs en,ru,de (H-2, D7).

Inputs: the v1.3.0 golden tests/data/query_analyzer_golden.json without its Han-script keys (H-10), plus
every string under a "query" key in corpus/**/*.{yaml,yml,json,jsonl} (corpus/private only with --private),
each at the six golden reference dates. Results go through extract_temporal_constraint, the recall entry
point. Writes <out>/cases.jsonl and <out>/result.json; run with the reference venv: $REF_PY -I.
"""

import argparse
import json
import platform
import re
import sys
from datetime import datetime
from pathlib import Path

import dateparser
import yaml
from hindsight_api.engine.query_analyzer import DateparserQueryAnalyzer
from hindsight_api.engine.search.temporal_extraction import extract_temporal_constraint

HAN = re.compile(r"[㐀-䶿一-鿿]")
CYRILLIC = re.compile(r"[Ѐ-ӿ]")
GERMAN = re.compile(r"[äöüßÄÖÜ]")
LANGUAGES = ["en", "ru", "de"]


def encode(result):
    if result is None:
        return None
    start, end = result
    return [start.isoformat(), end.isoformat()]


def script_of(query):
    if CYRILLIC.search(query):
        return "cyrillic"
    if GERMAN.search(query):
        return "german"
    return "other"


def corpus_queries(root, private):
    out = []

    def walk(v):
        if isinstance(v, dict):
            for k, x in v.items():
                if k == "query" and isinstance(x, str):
                    out.append(x)
                else:
                    walk(x)
        elif isinstance(v, list):
            for x in v:
                walk(x)

    base = root / "corpus"
    if not base.is_dir():
        return []
    for p in sorted(base.rglob("*")):
        if not p.is_file() or (not private and "private" in p.relative_to(base).parts):
            continue
        try:
            if p.suffix in (".yaml", ".yml"):
                for doc in yaml.safe_load_all(p.read_text(encoding="utf-8")):
                    walk(doc)
            elif p.suffix == ".json":
                walk(json.loads(p.read_text(encoding="utf-8")))
            elif p.suffix == ".jsonl":
                for line in p.read_text(encoding="utf-8").splitlines():
                    if line.strip():
                        walk(json.loads(line))
        except (yaml.YAMLError, json.JSONDecodeError, UnicodeDecodeError):
            continue
    return list(dict.fromkeys(out))


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--root", required=True)
    ap.add_argument("--out", required=True)
    ap.add_argument("--private", action="store_true")
    ap.add_argument("--examples", type=int, default=40)
    args = ap.parse_args()
    root = Path(args.root)
    out = Path(args.out)
    out.mkdir(parents=True, exist_ok=True)

    golden_path = root / ".ref-v1.3.0/hindsight-api-slim/tests/data/query_analyzer_golden.json"
    golden = json.loads(golden_path.read_text(encoding="utf-8"))
    refs = sorted({k.split("\x1f", 1)[0] for k in golden})

    cases = []  # (source, ref, query, golden value or missing)
    han = 0
    for key in sorted(golden):
        ref, query = key.split("\x1f", 1)
        if HAN.search(query):
            han += 1
            continue
        cases.append(("golden", ref, query, golden[key]))
    cq = corpus_queries(root, args.private)
    for query in cq:
        for ref in refs:
            cases.append(("corpus", ref, query, "missing"))

    all_locales = DateparserQueryAnalyzer()
    enrude = DateparserQueryAnalyzer(languages=LANGUAGES)
    all_locales.load()
    enrude.load()

    counts = {
        "cases": len(cases),
        "golden_cases": sum(1 for c in cases if c[0] == "golden"),
        "golden_han_excluded": han,
        "corpus_queries": len(cq),
        "corpus_cases": sum(1 for c in cases if c[0] == "corpus"),
        "all_vs_enrude_differ": 0,
        "all_vs_golden_differ": 0,
        "enrude_vs_golden_differ": 0,
    }
    by_kind = {}
    by_script = {}
    differing = {}
    examples = []
    golden_drift = []
    with (out / "cases.jsonl").open("w", encoding="utf-8") as fh:
        for source, ref, query, gold in cases:
            r = datetime.fromisoformat(ref)
            a = encode(extract_temporal_constraint(query, reference_date=r, analyzer=all_locales))
            e = encode(extract_temporal_constraint(query, reference_date=r, analyzer=enrude))
            rec = {"source": source, "ref": ref, "query": query, "all": a, "enrude": e}
            if gold != "missing":
                rec["golden"] = gold
                if a != gold:
                    counts["all_vs_golden_differ"] += 1
                    if len(golden_drift) < args.examples:
                        golden_drift.append(rec)
                if e != gold:
                    counts["enrude_vs_golden_differ"] += 1
            if a != e:
                counts["all_vs_enrude_differ"] += 1
                kind = "lost" if e is None else "gained" if a is None else "changed"
                by_kind[kind] = by_kind.get(kind, 0) + 1
                s = script_of(query)
                by_script[s] = by_script.get(s, 0) + 1
                differing[query] = differing.get(query, 0) + 1
                if len(examples) < args.examples:
                    examples.append(rec)
            fh.write(json.dumps(rec, ensure_ascii=False) + "\n")

    distinct = {q: script_of(q) for _, _, q, _ in cases}
    result = {
        "id": "C9",
        "platform": f"{sys.platform}/{platform.machine()}",
        "python": platform.python_version(),
        "dateparser": dateparser.__version__,
        "languages": LANGUAGES,
        "counts": counts,
        "queries_by_script": {s: sum(1 for v in distinct.values() if v == s) for s in ("cyrillic", "german", "other")},
        "differ_by_kind": dict(sorted(by_kind.items())),
        "differ_by_script": dict(sorted(by_script.items())),
        "differing_queries": dict(sorted(differing.items())),
        "examples": examples,
        "golden_drift_examples": golden_drift,
        # The expectation is a measurement for Q1, not a pass/fail value.
        "expected": True,
    }
    (out / "result.json").write_text(json.dumps(result, ensure_ascii=False, indent=1) + "\n", encoding="utf-8")
    print(json.dumps({"id": "C9", "counts": counts, "differ_by_kind": result["differ_by_kind"],
                      "differ_by_script": result["differ_by_script"]}, ensure_ascii=False))


if __name__ == "__main__":
    main()
