"""Recall HTTP goldens (plan phase 3 P3.19): testdata/recall/http/<group>.json.

Run: python3 -I tools/pyoracle/record_http.py [--groups main,timeout,metadata] [--work runs/p319/http]

Builds the request rows of each group (rows of testdata/recall/queries/public.jsonl, whose query
embeddings the snapshot fixtures replay, plus hand-written error, rerank, include, metadata, timeout
and disconnect cases), then records them with `hsrun recall-compare --record-http`: the snapshot
restored under the recall-E1 profile, the reference answering side A (recorded) and the Go server
side B (compared live). Groups differ in server environment:

  main      recall-E1 as is; disconnect rows hold memory_units locked and leave after 500 ms
  timeout   HINDSIGHT_API_DB_COMMAND_TIMEOUT=1 with a table locked during the request (504, 500)
  metadata  rows whose setup rewrites stored metadata (non-string values, non-object values)
"""

import argparse
import json
import os
import subprocess
import sys

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
QUERIES = os.path.join(ROOT, "testdata", "recall", "queries", "public.jsonl")
OUT = os.path.join(ROOT, "testdata", "recall", "http")

BANK = "locomo-1"
QUERY = "When did Caroline go to the LGBTQ support group?"
SAMPLE_CATS = [
    "rerank:empty", "rerank:null", "rerank:prune", "rerank:dedup", "rerank:both", "rerank:nulls",
    "dims:tag_groups", "tag_groups:fuzzy", "dims:temporal_window", "dims:include",
    "dims:prefer_observations", "query_timestamp:naive", "query_timestamp:z", "query_timestamp:aware",
    "query_timestamp:null", "query_timestamp:absent", "tags_match:any", "tags_match:all",
    "tags_match:any_strict", "tags_match:all_strict", "tags_match:exact", "dims:min_scores",
    "dims:budget", "dims:max_tokens", "dims:types", "types:empty", "unicode",
]
PER_CAT = 4
MAX_TOKENS = 1024


def row(rid, body, bank=BANK, status=200, **extra):
    r = {"id": rid, "base": rid, "profile": "http", "bank": bank, "scenario": "", "lang": "en",
         "cats": ["http"], "expect_status": status, "query_tokens": 0, "embed_text": QUERY,
         "body": body if isinstance(body, str) else json.dumps(body)}
    r.update(extra)
    return r


def corpus_rows():
    rows = [json.loads(line) for line in open(QUERIES, encoding="utf-8")]
    out, seen = [], set()

    def take(r):
        if r["id"] in seen:
            return
        seen.add(r["id"])
        r = dict(r)
        try:
            body = json.loads(r["body"])
        except ValueError:
            body = None
        if isinstance(body, dict):
            if body.get("trace") is True:
                return
            if r["expect_status"] == 200 and "dims:max_tokens" not in r["cats"]:
                body["max_tokens"] = min(int(body.get("max_tokens") or 4096), MAX_TOKENS)
                r["body"] = json.dumps(body, ensure_ascii=False)
        r["id"] += ".http"
        out.append(r)

    for r in rows:
        if r["expect_status"] == 404:
            take(r)
    n422 = 0
    for r in rows:
        if r["expect_status"] == 422 and n422 < 30:
            n = len(out)
            take(r)
            n422 += len(out) - n
    for cat in SAMPLE_CATS:
        n = 0
        for r in rows:
            if n >= PER_CAT:
                break
            if cat in r["cats"] and r["expect_status"] == 200 and r["id"] not in seen:
                before = len(out)
                take(r)
                n += len(out) - before
    for profile in ("hermes", "sdk-default", "exact"):
        n = 0
        for r in rows:
            if n >= 3:
                break
            if r["profile"] == profile and r["expect_status"] == 200 and r["id"] not in seen:
                before = len(out)
                take(r)
                n += len(out) - before
    return out


def q(**kw):
    b = {"query": QUERY, "max_tokens": 512}
    b.update(kw)
    return b


def main_rows():
    rows = corpus_rows()
    for i, ts in enumerate(["not-a-date", "2023-02-30T00:00:00", "2023-07-06 25:00", "07/06/2023", "2023-07-06T23:00:00+25:00"]):
        rows.append(row(f"http.query_timestamp.bad{i}", q(query_timestamp=ts), status=400))
    for i, ts in enumerate(["", "2023-07-06", "2023-07-06T23:00:00Z", "2023-07-06T23:00:00.123456-05:30"]):
        rows.append(row(f"http.query_timestamp.ok{i}", q(query_timestamp=ts)))
    reranks = {"absent": None, "null": "null", "empty": {}, "prune": {"prune": True}, "dedup": {"dedup": True},
               "prune_false": {"prune": False}, "both": {"prune": True, "dedup": False},
               "nulls": {"prune": None, "dedup": None}, "bad": {"prune": "yes please"}, "extra": {"other": 1}}
    for k, v in reranks.items():
        b = q()
        if v == "null":
            b["rerank"] = None
        elif v is not None:
            b["rerank"] = v
        rows.append(row(f"http.rerank.{k}", b, status=422 if k == "bad" else 200))
    rows += [
        row("http.tags_and_groups", q(tags=["a"], tag_groups=[{"tags": ["b"]}]), status=422),
        row("http.query.blank", q(query="   "), status=422),
        row("http.query.punct", q(query="?!...---"), status=422),
        row("http.window.reversed", q(temporal_window={"start": "2023-06-01T00:00:00Z", "end": "2023-05-01T00:00:00Z"}), status=422),
        row("http.window.naive", q(temporal_window={"start": "2023-05-01T00:00:00", "end": "2023-07-01T00:00:00"})),
        row("http.window.offset", q(temporal_window={"start": "2023-05-01T00:00:00+05:00", "end": "2023-07-01"})),
        row("http.window.unix", q(temporal_window={"start": 1682899200, "end": 1688169600000})),
        row("http.window.equal", q(temporal_window={"start": "2023-05-08", "end": "2023-05-08"})),
        row("http.include.entities", q(include={"entities": {"max_tokens": 50}})),
        row("http.include.chunks", q(include={"chunks": {"max_tokens": 100}})),
        row("http.include.source_facts", q(types=["observation"], include={"source_facts": {"max_tokens": 200, "max_tokens_per_observation": 50}})),
        row("http.include.empty", q(include={})),
        row("http.include.null", q(include=None)),
        row("http.include.all_null", q(include={"entities": None, "chunks": None, "source_facts": None})),
        row("http.trace.false", q(trace=False)),
        row("http.types.opinion_sf", q(types=["opinion"], include={"source_facts": {}})),
        row("http.tag_groups.nested", q(tag_groups=[{"or": [{"tags": ["x"]}, {"not": {"tags": ["y"], "match": "all"}}]}])),
        row("http.tag_groups.fuzzy", q(tag_groups=[{"tags": ["caroline"], "resolve": "fuzzy"}])),
        row("http.missing_bank", q(), bank="no-such-bank-p319", status=404),
    ]
    for i, body in enumerate([q(), q(include={"entities": {}}), q(budget="high")]):
        rows.append(row(f"http.disconnect.{i}", body, status=499, lock="memory_units", disconnect_ms=500))
    return rows


def timeout_rows():
    return [
        row("http.timeout.banks0", q(), status=504, lock="banks"),
        row("http.timeout.banks1", q(include={"chunks": {}}), status=504, lock="banks"),
        row("http.timeout.banks2", q(budget="low", max_tokens=100), status=504, lock="banks"),
        row("http.timeout.memory_units0", q(), status=500, lock="memory_units"),
        row("http.timeout.memory_units1", q(types=["world"]), status=500, lock="memory_units"),
    ]


SAVE = "CREATE TABLE hsrun_p319_md AS SELECT id, metadata FROM memory_units WHERE bank_id = 'locomo-1'"
RESTORE = ["UPDATE memory_units m SET metadata = s.metadata FROM hsrun_p319_md s WHERE m.id = s.id",
           "DROP TABLE hsrun_p319_md"]


def metadata_rows():
    def set_md(value):
        return [SAVE, "UPDATE memory_units SET metadata = '%s'::jsonb WHERE bank_id = 'locomo-1'" % value]

    mixed = json.dumps({"n": 348, "f": 1.5, "big": 1e100, "b": True, "nul": None, "l": [1, "a", None],
                        "d": {"k": 1}, "s": "x", "u": "é"})
    return [
        row("http.metadata.mixed", q(), setup=set_md(mixed), teardown=RESTORE),
        row("http.metadata.mixed_sf", q(types=["observation"], include={"source_facts": {}}), setup=set_md(mixed), teardown=RESTORE),
        row("http.metadata.all_null", q(), setup=set_md('{"a": null}'), teardown=RESTORE),
        row("http.metadata.string", q(), status=500, setup=set_md('"oops"'), teardown=RESTORE),
        row("http.metadata.number", q(), status=500, setup=set_md("5"), teardown=RESTORE),
        row("http.metadata.list", q(), status=500, setup=set_md('[1, "a"]'), teardown=RESTORE),
        row("http.metadata.json_null", q(), setup=set_md("null"), teardown=RESTORE),
    ]


GROUPS = {"main": (main_rows, []), "timeout": (timeout_rows, ["HINDSIGHT_API_DB_COMMAND_TIMEOUT=1"]),
          "metadata": (metadata_rows, [])}


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--groups", default="main,timeout,metadata")
    ap.add_argument("--work", default=os.path.join(ROOT, "runs", "p319", "http"))
    ap.add_argument("--hsrun", default="go run ./cmd/hsrun")
    args = ap.parse_args()
    os.makedirs(args.work, exist_ok=True)
    failed = []
    for g in args.groups.split(","):
        build, sets = GROUPS[g]
        rows = build()
        path = os.path.join(args.work, g + ".jsonl")
        with open(path, "w", encoding="utf-8") as f:
            for r in rows:
                f.write(json.dumps(r, ensure_ascii=False) + "\n")
        cmd = args.hsrun.split() + ["recall-compare", "--profile", "recall-E1", "--snapshot", "public-noindex",
                                    "--queries", path, "--exclude", "analyzer_path=dateparser", "--bytes",
                                    "--out", os.path.join(args.work, g + "-run"),
                                    "--record-http", os.path.join(OUT, g + ".json")]
        for s in sets:
            cmd += ["--set", s]
        print("record_http:", g, len(rows), "rows", flush=True)
        if subprocess.run(cmd, cwd=ROOT).returncode != 0:
            failed.append(g)
    if failed:
        print("record_http: recall-compare reported differences in", ", ".join(failed), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
