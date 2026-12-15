#!/usr/bin/env python3
"""Query-embedding fixtures of the recall corpora: public (plan P3.7, testdata/recall/fixtures/public) and
family (P3.8, --corpus family: corpus/private/recall/queries.jsonl -> corpus/private/recall/fixtures/family,
startup fixture and records from recordings/private).

  python3 -I tools/recallcorpus/fixtures.py [--corpus family] seed
      copies recordings/synthetic/_startup to public/_startup, and every phase-0 public embedding record
      whose text a row of public.jsonl embeds to public/queries/emb (so those texts are replayed, not
      fetched again).
  hsrun serve --profile prod --corpus public --session queries --recordings testdata/recall/fixtures \\
      --mode replay-or-record --chat deny --budget-usd 12.50 --restore <public-noindex.dump> --out DIR -- \\
      python3 -I tools/recallcorpus/fixtures.py [--corpus family] drive --out DIR/client
      sends every row of public.jsonl to the reference ($HSRUN_API_URL) and checks expect_status; the proxy
      records the embeddings of the texts it has no vector for.
"""
import argparse
import hashlib
import json
import os
import shutil
import sys
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
CORPORA = {
    "public": (ROOT / "testdata" / "recall" / "queries" / "public.jsonl", ROOT / "testdata" / "recall" / "fixtures" / "public",
               [ROOT / "recordings" / "synthetic", ROOT / "recordings" / "locomo"]),
    "family": (ROOT / "corpus" / "private" / "recall" / "queries.jsonl",
               ROOT / "corpus" / "private" / "recall" / "fixtures" / "family",
               [ROOT / "recordings" / "private" / "family"] + sorted((ROOT / "recordings" / "private" / "prodmode").glob("*/family"))),
}
QUERIES, FIXTURES, SOURCES = CORPORA["public"]


def rows():
    with QUERIES.open(encoding="utf-8") as f:
        for line in f:
            yield json.loads(line)


def seed():
    want = {hashlib.sha256(r["embed_text"].encode("utf-8")).hexdigest() for r in rows() if r["embed_text"] is not None}
    dst = FIXTURES / "_startup"
    if dst.exists():
        shutil.rmtree(dst)
    shutil.copytree(SOURCES[0] / "_startup", dst)
    out = FIXTURES / "queries" / "emb"
    out.mkdir(parents=True, exist_ok=True)
    copied = set()
    for src in SOURCES:
        for p in sorted(src.glob("*/emb/*.json")):
            rec = json.loads(p.read_text(encoding="utf-8"))
            if rec["text_sha256"] in want and p.name not in copied:
                shutil.copyfile(p, out / p.name)
                copied.add(p.name)
    print(f"seed: {len(want)} embedded texts, {len(copied)} copied from phase-0 recordings")


def drive(out):
    api = os.environ["HSRUN_API_URL"].rstrip("/")
    out = Path(out)
    out.mkdir(parents=True, exist_ok=True)
    bad = []
    statuses = {}
    with (out / "results.jsonl").open("w", encoding="utf-8") as res:
        for r in rows():
            url = f"{api}/v1/default/banks/{urllib.parse.quote(r['bank'], safe='')}/memories/recall"
            req = urllib.request.Request(url, data=r["body"].encode("utf-8", "surrogatepass"), method="POST",
                                         headers={"Content-Type": "application/json"})
            try:
                with urllib.request.urlopen(req, timeout=600) as resp:
                    status, body = resp.status, resp.read()
            except urllib.error.HTTPError as e:
                status, body = e.code, e.read()
            statuses[status] = statuses.get(status, 0) + 1
            n = None
            if status == 200:
                n = len(json.loads(body).get("results", []))
            res.write(json.dumps({"id": r["id"], "status": status, "results": n}) + "\n")
            if status != r["expect_status"]:
                bad.append(f"{r['id']}: status {status}, expected {r['expect_status']}: {body[:300]!r}")
    print(f"client: {sum(statuses.values())} requests, statuses {dict(sorted(statuses.items()))}, "
          f"{len(bad)} unexpected")
    for b in bad[:50]:
        print("  " + b)
    return 1 if bad else 0


def main():
    global QUERIES, FIXTURES, SOURCES
    ap = argparse.ArgumentParser()
    ap.add_argument("--corpus", choices=sorted(CORPORA), default="public")
    sub = ap.add_subparsers(dest="cmd", required=True)
    sub.add_parser("seed")
    d = sub.add_parser("drive")
    d.add_argument("--out", required=True)
    a = ap.parse_args()
    QUERIES, FIXTURES, SOURCES = CORPORA[a.corpus]
    if a.cmd == "seed":
        seed()
        return 0
    return drive(a.out)


if __name__ == "__main__":
    sys.exit(main())
