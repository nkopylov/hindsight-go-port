"""Corpus and expected answers of text2date 0.1.3 for internal/text2date (catch-up L3, D-1).

Run: .venv-ref/bin/python -I tools/text2date/corpus.py [--check]

testdata/text2date/corpus.jsonl, one {"id", "text", "anchor", "tz", "lang", "source"} per line:
  source "temporal": every query of testdata/temporal/corpus.jsonl at its reference time, tz UTC;
  source "readme": the examples table of the text2date 0.1.3 README (anchor 2026-11-18, its time zones);
  source "phrases": tools/text2date/phrases.py, the 16 languages text2date names, each date expression in two
  frames, each no-date question bare and with filler, and long texts of several sentences (chunking).
testdata/text2date/expected.jsonl, one {"id", "chunks": [[piece, code, confidence], ...], "ranges": [[start, end], ...]}:
  runtime._chunks, Parser.code per piece and Parser.parse (null = open end).
Deterministic (random.Random with a fixed seed, no network). --check regenerates both into memory and fails if a
file on disk differs.
"""

import json
import os
import random
import re
import sys
from datetime import datetime
from importlib import metadata

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
DATA = os.path.join(ROOT, "testdata", "text2date")
TEMPORAL = os.path.join(ROOT, "testdata", "temporal", "corpus.jsonl")
ANCHORS = ["2026-11-18T12:00:00", "2024-02-29T23:30:00", "2025-01-01T00:10:00", "2027-07-15T08:00:00",
           "2026-03-30T15:45:00", "2023-12-31T21:00:00"]

from phrases import FILLER, LANGS  # noqa: E402


def readme_rows():
    text = metadata.metadata("text2date").get_payload()
    body = text.split("<!-- examples:start -->")[1].split("<!-- examples:end -->")[0]
    rows = []
    for line in body.splitlines():
        cols = [c.strip() for c in line.strip().strip("|").split("|")]
        if len(cols) != 4 or cols[0] in ("Kind", "---") or set(cols[0]) <= {"-"}:
            continue
        rows.append({"text": cols[1], "anchor": "2026-11-18T12:00:00", "tz": cols[2] or "UTC", "lang": "readme",
                     "source": "readme"})
    return rows


def phrase_rows():
    rng = random.Random(20261219)
    rows = []
    for lang, spec in LANGS.items():
        frames, tz = spec["frames"], spec["tz"]
        for expr in spec["dates"]:
            for frame in rng.sample(frames, 2):
                rows.append({"text": frame.format(expr), "anchor": rng.choice(ANCHORS),
                             "tz": rng.choice([tz, "UTC"]), "lang": lang, "source": "phrases"})
        for q in spec["none"]:
            rows.append({"text": q, "anchor": rng.choice(ANCHORS), "tz": tz, "lang": lang, "source": "phrases"})
            rows.append({"text": f"{q} {rng.choice(FILLER)}", "anchor": rng.choice(ANCHORS), "tz": "UTC",
                         "lang": lang, "source": "phrases"})
        for _ in range(6):
            parts = [rng.choice(frames).format(rng.choice(spec["dates"])) for _ in range(rng.randint(6, 14))]
            enders = [". ", "! ", "? ", "。", "\n", " ", ", "]
            text = "".join(p + rng.choice(enders) for p in parts).strip()
            rows.append({"text": text, "anchor": rng.choice(ANCHORS), "tz": tz, "lang": lang, "source": "phrases"})
    return rows


def corpus():
    rows = []
    with open(TEMPORAL, encoding="utf-8") as f:
        for line in f:
            r = json.loads(line)
            rows.append({"text": r["query"], "anchor": r["ref"], "tz": "UTC", "lang": r["lang"], "source": "temporal"})
    rows += readme_rows()
    rows += phrase_rows()
    return [{"id": f"d{i:05d}", **r} for i, r in enumerate(rows)]


def expected(rows):
    from text2date.runtime import Parser, _chunks

    p = Parser()
    out = []
    for r in rows:
        anchor = datetime.fromisoformat(r["anchor"])
        chunks = [[part, *p.code(part)] for part in _chunks(r["text"])]
        ranges = [[None if x.start is None else x.start.isoformat(), None if x.end is None else x.end.isoformat()]
                  for x in p.parse(r["text"], anchor, r["tz"])]
        out.append({"id": r["id"], "chunks": chunks, "ranges": ranges})
    return out


def dump(rows):
    return "".join(json.dumps(r, ensure_ascii=False, separators=(",", ":")) + "\n" for r in rows).encode()


def main():
    if metadata.version("text2date") != "0.1.3":
        sys.exit("needs text2date 0.1.3")
    rows = corpus()
    files = {os.path.join(DATA, "corpus.jsonl"): dump(rows), os.path.join(DATA, "expected.jsonl"): dump(expected(rows))}
    if "--check" in sys.argv[1:]:
        stale = []
        for path, data in files.items():
            if not os.path.exists(path) or open(path, "rb").read() != data:
                stale.append(os.path.relpath(path, ROOT))
        if stale:
            sys.exit("stale: " + ", ".join(stale) + "; regenerate with tools/text2date/corpus.py")
        print(f"text2date corpus: {len(rows)} rows, up to date")
        return
    os.makedirs(DATA, exist_ok=True)
    for path, data in files.items():
        with open(path, "wb") as f:
            f.write(data)
        print(f"wrote {os.path.relpath(path, ROOT)}")
    by = {}
    for r in rows:
        by[r["source"]] = by.get(r["source"], 0) + 1
    print(f"{len(rows)} rows: {by}; languages: {sorted({r['lang'] for r in rows if r['source'] == 'phrases'})}")


if __name__ == "__main__":
    main()
