"""Expected analyzer stages for testdata/temporal/corpus.jsonl (plan phase 3 P3.12).

Run: .venv-ref/bin/python -I tools/temporalcorpus/expect.py --languages en,ru,de|all [--out PATH]
     .venv-ref/bin/python -I tools/temporalcorpus/expect.py --d7 out/p3/d7-impact.json
     .venv-ref/bin/python -I tools/temporalcorpus/expect.py --d7 OUT --queries RECALL.jsonl --t0 'YYYY-MM-DD HH:MM:SS'
The first form writes testdata/temporal/expected.<en-ru-de|all-locales>.jsonl, one {"id", **analyze_staged} line
per corpus row (tools/pyoracle/temporal.py). It re-executes itself with PYTHONHASHSEED=0 (§1.3 item 1; -I
ignores the variable). The second form compares the two expected files: rows whose window or detected language
changes with the locale set (D7, P3-D1), and agreement of the all-locales run with the upstream golden file.
The third form counts the same window changes over the distinct (query, reference time) pairs of a recall corpus.
"""

import argparse
import json
import os
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
DATA = os.path.join(ROOT, "testdata", "temporal")
CORPUS = os.path.join(DATA, "corpus.jsonl")
GOLDEN = os.path.join(ROOT, "reference", "hindsight-api-slim", "tests", "data", "query_analyzer_golden.json")


def _reexec():
    if os.environ.get("PYTHONHASHSEED") == "0" and not sys.flags.ignore_environment:
        return
    env = {k: v for k, v in os.environ.items() if not k.startswith("PYTHON")}
    env["PYTHONHASHSEED"] = "0"
    os.execve(sys.executable, [sys.executable, "-s", "-P", os.path.abspath(__file__), *sys.argv[1:]], env)


def _read(path):
    with open(path, encoding="utf-8") as f:
        return [json.loads(line) for line in f]


def expect(languages, out):
    import datetime as dt

    sys.path.insert(0, os.path.join(ROOT, "tools", "pyoracle"))
    import oracle_fns  # noqa: F401
    import temporal

    rows = _read(CORPUS)
    tmp = out + ".tmp"
    with open(tmp, "w", encoding="utf-8", newline="\n") as f:
        for i, r in enumerate(rows):
            res = temporal.analyze_staged(r["query"], dt.datetime.fromisoformat(r["ref"]), languages)
            f.write(json.dumps({"id": r["id"], **res}, ensure_ascii=False, separators=(",", ":")) + "\n")
            if i % 500 == 0:
                print(f"{i}/{len(rows)}", file=sys.stderr, flush=True)
    os.replace(tmp, out)
    print(f"wrote {len(rows)} rows to {os.path.relpath(out, ROOT)}")


def d7(out):
    rows = {r["id"]: r for r in _read(CORPUS)}
    ours = {e["id"]: e for e in _read(os.path.join(DATA, "expected.en-ru-de.jsonl"))}
    full = {e["id"]: e for e in _read(os.path.join(DATA, "expected.all-locales.jsonl"))}
    with open(GOLDEN, encoding="utf-8") as f:
        golden = json.load(f)

    def tally(ids, key):
        t = {}
        for i in ids:
            k = key(i)
            t[k] = t.get(k, 0) + 1
        return dict(sorted(t.items()))

    non_zh = [i for i, r in rows.items() if r["lang"] != "zh"]
    window = [i for i in non_zh if ours[i]["window"] != full[i]["window"]]
    lang = [i for i in non_zh if ours[i]["best_language"] != full[i]["best_language"]]
    dp_ours = [i for i in non_zh if ours[i]["path"] == "dateparser"]
    golden_rows = [i for i, r in rows.items() if r["source"] in ("golden", "zh")]
    golden_diff = [i for i in golden_rows if full[i]["window"] != golden[f"{rows[i]['ref']}\x1f{rows[i]['query']}"]]

    def example(i):
        r = rows[i]
        return {
            "id": i, "query": r["query"], "ref": r["ref"], "lang": r["lang"], "source": r["source"],
            "en_ru_de": {"best_language": ours[i]["best_language"], "window": ours[i]["window"]},
            "all_locales": {"best_language": full[i]["best_language"], "window": full[i]["window"]},
        }

    report = {
        "rows": len(rows),
        "non_zh_rows": len(non_zh),
        "paths_en_ru_de": tally(non_zh, lambda i: ours[i]["path"]),
        "dateparser_rows_en_ru_de": len(dp_ours),
        "window_changes": len(window),
        "window_changes_share_of_dateparser_rows": round(len(window) / len(dp_ours), 4) if dp_ours else None,
        "window_changes_by_lang": tally(window, lambda i: rows[i]["lang"]),
        "window_changes_by_source": tally(window, lambda i: rows[i]["source"]),
        "window_changes_null_vs_value": tally(window, lambda i: f"{'null' if ours[i]['window'] is None else 'value'}->{'null' if full[i]['window'] is None else 'value'}"),
        "best_language_changes": len(lang),
        "best_language_all_locales_on_changed_windows": tally(window, lambda i: str(full[i]["best_language"])),
        "examples": [example(i) for i in window[:40]],
        "golden_rows": len(golden_rows),
        "golden_disagreements_all_locales": len(golden_diff),
        "golden_disagreement_examples": [
            {"id": i, "query": rows[i]["query"], "ref": rows[i]["ref"],
             "golden": golden[f"{rows[i]['ref']}\x1f{rows[i]['query']}"], "all_locales": full[i]["window"]}
            for i in golden_diff[:20]
        ],
    }
    os.makedirs(os.path.dirname(os.path.abspath(out)), exist_ok=True)
    with open(out, "w", encoding="utf-8", newline="\n") as f:
        json.dump(report, f, ensure_ascii=False, indent=1)
        f.write("\n")
    print(json.dumps({k: v for k, v in report.items() if not k.endswith("examples")}, ensure_ascii=False))


def d7_queries(queries, t0, out):
    """D7 impact on a recall corpus (P3.22): counters only, no query text, as the corpus may be private."""
    import datetime as dt

    sys.path.insert(0, os.path.join(ROOT, "tools", "pyoracle"))
    import oracle_fns  # noqa: F401
    import temporal

    seen, bases = set(), []
    for r in _read(queries):
        body = json.loads(r["body"])
        if r["expect_status"] != 200 or r["embed_text"] is None or body.get("temporal_window"):
            continue
        ref = body.get("query_timestamp") or t0
        if (r["embed_text"], ref) in seen:
            continue
        seen.add((r["embed_text"], ref))
        bases.append((r, ref))

    def tally(items):
        t = {}
        for k in items:
            t[k] = t.get(k, 0) + 1
        return dict(sorted(t.items()))

    def cls(r):
        return r["cats"][0] if r["cats"] else "none"

    changed, rows = [], []
    for r, ref in bases:
        ours = temporal.analyze_staged(r["embed_text"], dt.datetime.fromisoformat(ref), ("en", "ru", "de"))
        full = temporal.analyze_staged(r["embed_text"], dt.datetime.fromisoformat(ref), None)
        rows.append((r, ours, full))
        if ours["window"] != full["window"]:
            changed.append((r, ours, full))
    report = {
        "queries": len(rows),
        "queries_by_class": tally(cls(r) for r, _, _ in rows),
        "paths_en_ru_de": tally(o["path"] for _, o, _ in rows),
        "window_changes": len(changed),
        "window_changes_by_class": tally(cls(r) for r, _, _ in changed),
        "window_changes_by_lang": tally(r["lang"] for r, _, _ in changed),
        "window_changes_null_vs_value": tally(
            f"{'null' if o['window'] is None else 'value'}->{'null' if f['window'] is None else 'value'}" for _, o, f in changed),
        "best_language_all_locales_on_changed_windows": tally(str(f["best_language"]) for _, _, f in changed),
        "best_language_changes": sum(1 for _, o, f in rows if o["best_language"] != f["best_language"]),
        "changed_ids": [r["id"] for r, _, _ in changed],
    }
    os.makedirs(os.path.dirname(os.path.abspath(out)), exist_ok=True)
    with open(out, "w", encoding="utf-8", newline="\n") as f:
        json.dump(report, f, ensure_ascii=False, indent=1)
        f.write("\n")
    print(json.dumps({k: v for k, v in report.items() if k != "changed_ids"}, ensure_ascii=False))


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--languages")
    ap.add_argument("--out")
    ap.add_argument("--d7")
    ap.add_argument("--queries", help="with --d7: a recall query corpus instead of the temporal corpus")
    ap.add_argument("--t0", help="with --queries: the reference time of rows without query_timestamp")
    a = ap.parse_args()
    if a.d7 and a.queries:
        if not a.t0:
            ap.error("--queries needs --t0")
        _reexec()
        d7_queries(a.queries, a.t0, a.d7)
        return
    if a.d7:
        d7(a.d7)
        return
    if a.languages not in ("en,ru,de", "all"):
        ap.error("--languages must be en,ru,de or all")
    _reexec()
    languages = None if a.languages == "all" else ("en", "ru", "de")
    name = "all-locales" if languages is None else "en-ru-de"
    expect(languages, a.out or os.path.join(DATA, f"expected.{name}.jsonl"))


if __name__ == "__main__":
    main()
