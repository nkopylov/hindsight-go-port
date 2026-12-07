"""Builds the private familyclaw corpus from a read-only export (plan P0.15). Run with $REF_PY -I.

  build_corpus.py <export.json> <journal-queries.json> <out-dir>

Reads <out-dir>/fact-questions.yaml (hand-written questions over the bank's facts; each `expect` entry is a
unit id prefix). Writes into <out-dir> (corpus/private, gitignored):
  family/NN-<document id>.yaml   one per document: retain_params, times, text, the retain calls that built it
  family/rebuild.yaml            scenario: the 8 prod retain calls in prod order, clock at each call's time
  queries.yaml                   recall query set: journal queries (full text) + fact questions
  .text-hashes                   guard-private.sh segment hashes of every private text
"""

import json
import subprocess
import sys
from collections import OrderedDict
from datetime import datetime, timezone
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]
BANK = "family"
# Hermes plugin 1.2.4 recall shape (17 §2): budget mid (= 300 in the journal), types observation,world.
RECALL_DEFAULTS = {"types": ["observation", "world"], "budget": "mid", "max_tokens": 4096}
BUDGETS = {100: "low", 300: "mid", 1000: "high"}
QUERY_TIMESTAMP = "2026-12-04T13:00:00+01:00"


class _Dumper(yaml.SafeDumper):
    pass


def _str(dumper, s):
    style = "|" if "\n" in s else None
    return dumper.represent_scalar("tag:yaml.org,2002:str", s, style=style)


_Dumper.add_representer(str, _str)
_Dumper.add_representer(OrderedDict, lambda d, m: d.represent_dict(m.items()))


def dump(path, obj, header):
    text = yaml.dump(obj, Dumper=_Dumper, allow_unicode=True, sort_keys=False, width=100000)
    path.write_text(f"# {header}\n# private: never committed (corpus/private is gitignored)\n{text}", encoding="utf-8")


def clock_value(iso):
    # Whole seconds: libfaketime's double loses a microsecond at 2026 epochs and hsrun's clock check fails.
    return datetime.fromisoformat(iso).astimezone(timezone.utc).strftime("%Y-%m-%d %H:%M:%S")


def retain_body(op):
    # Items as the server stored them in async_operations.task_payload.contents; Hermes sent them with
    # retain_async (17 §2). The SDK wire bytes (explicit nulls) come from tools/sdkcapture (P0.14).
    return OrderedDict([("items", op["items"]), ("async", True)])


def build_documents(exp, out):
    fam = out / "family"
    fam.mkdir(parents=True, exist_ok=True)
    for old in fam.glob("*.yaml"):
        old.unlink()
    by_doc = {}
    for op in exp["retain_ops"]:
        for doc_id in op["document_ids"] or []:
            by_doc.setdefault(doc_id, []).append(op)
    for n, doc in enumerate(exp["documents"], 1):
        ops = by_doc.get(doc["id"], [])
        rec = OrderedDict(
            [
                ("order", n),
                ("document_id", doc["id"]),
                ("bank_id", doc["bank_id"]),
                ("created_at", doc["created_at"]),
                ("updated_at", doc["updated_at"]),
                ("content_hash", doc["content_hash"]),
                ("retain_params", doc["retain_params"]),
                ("tags", doc["tags"]),
                ("chunks", doc["chunks"]),
                ("units", doc["units"]),
                ("retains", [OrderedDict([("operation_id", op["operation_id"]), ("created_at", op["created_at"]),
                                          ("completed_at", op["completed_at"]), ("items", op["items"])]) for op in ops]),
                ("original_text", doc["original_text"]),
            ]
        )
        safe = doc["id"].replace("/", "_")
        dump(fam / f"{n:02d}-{safe}.yaml", rec, f"familyclaw document {n} of {len(exp['documents'])} (P0.15)")

    # P0.8 scenario schema (internal/harness/scenario); prod ids and counts are kept in the step names only.
    steps = []
    for n, op in enumerate(exp["retain_ops"], 1):
        if n > 1:  # t0 is the first call's time
            steps.append(OrderedDict([("advance_clock", OrderedDict([("to", clock_value(op["created_at"]))]))]))
        steps.append(
            OrderedDict(
                [
                    ("name", f"retain-{n}"),
                    ("http", OrderedDict([("method", "POST"), ("path", f"/v1/default/banks/{BANK}/memories"),
                                          ("body", retain_body(op))])),
                ]
            )
        )
    steps.append(OrderedDict([("dump", OrderedDict())]))
    steps.append(OrderedDict([("invariants", OrderedDict())]))
    scen = OrderedDict(
        [
            ("name", "F01-family-rebuild"),
            ("corpus", f"private/{BANK}"),
            ("description", f"Recreate bank `family` with the {len(exp['retain_ops'])} prod retain calls in prod order "
                            f"(17 §3.5); prod had {len(exp['documents'])} documents and {len(exp['units'])} units."),
            ("t0", clock_value(exp["retain_ops"][0]["created_at"])),
            ("steps", steps),
        ]
    )
    dump(fam / "rebuild.yaml", scen, "scenario: rebuild bank family from its prod retain calls (P0.15)")


def resolve(prefix, units):
    hits = [u["id"] for u in units if u["id"].startswith(str(prefix))]
    if len(hits) != 1:
        sys.exit(f"fact-questions: unit prefix {prefix!r} matches {len(hits)} units")
    return hits[0]


def build_queries(exp, calls, out):
    groups = OrderedDict()
    for c in calls:
        if c["query"] is None:
            sys.exit(f"journal query at {c['ts']} has no full text (prefix {c['prefix']!r})")
        key = (c["query"], c["budget"], c["max_tokens"])
        g = groups.setdefault(key, {"first": c["ts"], "last": c["ts"], "count": 0, "sources": set()})
        g["last"], g["count"] = c["ts"], g["count"] + 1
        g["sources"].add(c["source"])
    queries = []
    for n, ((q, budget, max_tokens), g) in enumerate(groups.items(), 1):
        kind = "cron" if q.startswith("[IMPORTANT: You are running as a scheduled cron job") else "chat"
        rec = OrderedDict([("id", f"journal-{n:03d}"), ("kind", kind), ("query", q),
                           ("budget", BUDGETS.get(budget, budget)), ("max_tokens", max_tokens),
                           ("seen", OrderedDict([("first", g["first"]), ("last", g["last"]), ("count", g["count"])])),
                           ("source", sorted(g["sources"]))])
        queries.append(rec)
    facts = yaml.safe_load((out / "fact-questions.yaml").read_text(encoding="utf-8"))
    units = exp["units"]
    for n, f in enumerate(facts["questions"], 1):
        rec = OrderedDict([("id", f"fact-{n:03d}"), ("kind", "fact" if f.get("expect") else "negative"),
                           ("lang", f["lang"]), ("query", f["q"])])
        if f.get("note"):
            rec["note"] = f["note"]
        rec["expect_any"] = [resolve(p, units) for p in f.get("expect") or []]
        queries.append(rec)
    doc = OrderedDict(
        [
            ("bank_id", BANK),
            ("defaults", OrderedDict(list(RECALL_DEFAULTS.items()) + [("query_timestamp", QUERY_TIMESTAMP)])),
            ("counts", OrderedDict((k, sum(1 for q in queries if q["kind"] == k)) for k in ("cron", "chat", "fact", "negative"))),
            ("queries", queries),
        ]
    )
    dump(out / "queries.yaml", doc, "recall query set for bank family: prod journal queries + fact questions (P0.15, 17 F6)")
    return queries


def private_texts(exp, queries):
    # Item contexts are Hermes config labels and metadata values are short ids, so neither is hashed.
    texts = [d["original_text"] for d in exp["documents"]]
    texts += [it.get("content") or "" for op in exp["retain_ops"] for it in op["items"]]
    texts += [u["text"] for u in exp["units"]]
    texts += [q["query"] for q in queries if q["kind"] != "cron"]  # the cron hint is public Hermes text
    return "\n".join(t for t in texts if t)


def main():
    exp = json.loads(Path(sys.argv[1]).read_text(encoding="utf-8"))
    calls = json.loads(Path(sys.argv[2]).read_text(encoding="utf-8"))
    out = Path(sys.argv[3])
    if exp.get("transaction_read_only") != "on":
        sys.exit("export was not taken in a read-only transaction")
    build_documents(exp, out)
    queries = build_queries(exp, calls, out)
    hashes = subprocess.run(
        [str(ROOT / "scripts/harness/guard-private.sh"), "--hash-text"],
        input=private_texts(exp, queries), capture_output=True, text=True, check=True,
    ).stdout
    (out / ".text-hashes").write_text(hashes, encoding="utf-8")
    n_hashes = sum(1 for line in hashes.splitlines() if line and not line.startswith("#"))
    print(json.dumps({"documents": len(exp["documents"]), "retain_ops": len(exp["retain_ops"]),
                      "queries": len(queries), "text_hashes": n_hashes}))


if __name__ == "__main__":
    main()
