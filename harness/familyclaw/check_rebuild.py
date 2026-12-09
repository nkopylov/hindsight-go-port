"""Checks the private rebuild scenario against the familyclaw archive and the dumps of its runs (plan P2.3).

  check_rebuild.py --dump corpus/private/familyclaw-<date>.dump --scenario corpus/private/family/F02-family-rebuild.yaml
                   [--run <hsdump dir>]...

Scenario: one async POST per child `retain` operation of bank family, in created_at order, with the clock at the
operation's created_at (whole seconds), whose items are stored by the retain handler exactly as the operation's
task_payload.contents. Run: documents, chunks per document, content hashes and retain_params (times as hsdump
writes them) equal the archive's, and so do the retain counts of appended documents. Prints counts only.
"""

import argparse
import json
import re
import sys
from collections import Counter
from pathlib import Path

import yaml

sys.path.insert(0, str(Path(__file__).resolve().parent))
import archive

_ISO = re.compile(r"^(\d{4}-\d{2}-\d{2})[T ](\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?)(Z|[+-]\d{2}(?::?\d{2})?)?$")


def t0_form(v, t0):
    """Time strings as hsdump renders them: T0+<seconds>.<6 digits>, naive read as UTC."""
    if isinstance(v, dict):
        return {k: t0_form(x, t0) for k, x in v.items()}
    if isinstance(v, list):
        return [t0_form(x, t0) for x in v]
    if not isinstance(v, str) or not _ISO.match(v):
        return v
    s = v if _ISO.match(v).group(3) else v + "+00:00"
    d = archive.parse_ts(s.replace(" ", "T")) - t0
    us = d.days * 86_400_000_000 + d.seconds * 1_000_000 + d.microseconds
    sign = "+" if us >= 0 else "-"
    return f"T0{sign}{abs(us) // 1_000_000}.{abs(us) % 1_000_000:06d}"


def check_scenario(arch, scen, fail):
    ops = archive.retain_ops(arch)
    posts, clocks = [], [scen["t0"]]
    for st in scen["steps"]:
        if "advance_clock" in st:
            clocks.append(st["advance_clock"]["to"])
        elif "http" in st:
            posts.append(st["http"])
    fail(len(posts) == len(ops), f"POST steps {len(posts)}, prod child retain operations {len(ops)}")
    fail(len(clocks) == len(posts), f"clock settings {len(clocks)} for {len(posts)} POST steps")
    same = 0
    for n, (post, op) in enumerate(zip(posts, ops), 1):
        body = post["body"]
        ok = (post["method"] == "POST" and post["path"] == f"/v1/default/banks/{archive.BANK}/memories"
              and set(body) == {"items", "async"} and body["async"] is True
              and all(set(i) <= archive.ITEM_FIELDS for i in body["items"])
              and [archive.stored_item(i) for i in body["items"]] == archive.payload_contents(op)
              and n <= len(clocks)
              and clocks[n - 1] == archive.parse_ts(op["created_at"]).strftime("%Y-%m-%d %H:%M:%S"))
        fail(ok, f"step {n}: items (as API items), async flag or clock differ from the operation's task_payload and created_at")
        same += ok
    dated = sum(1 for p in posts for i in p["body"]["items"] if "timestamp" in i)
    return {"retain_operations": len(ops), "post_steps": len(posts), "steps_equal": same,
            "items": sum(len(p["body"]["items"]) for p in posts), "items_with_timestamp": dated}


def check_run(arch, run, t0, fail):
    rows = {t: [json.loads(x) for x in (run / f"{t}.jsonl").read_text().splitlines() if x]
            for t in ("documents", "chunks", "async_operations")}
    prod_docs = [d for d in arch["documents"] if d["bank_id"] == archive.BANK]
    prod_chunks = Counter(c["document_id"] for c in arch["chunks"] if c["bank_id"] == archive.BANK)
    run_chunks = Counter(c["document_id"] for c in rows["chunks"])

    def shape(docs, chunks, params):
        return Counter((d["content_hash"], chunks[d["id"]], json.dumps(params(d), sort_keys=True)) for d in docs)

    want = shape(prod_docs, prod_chunks, lambda d: t0_form(json.loads(d["retain_params"]), t0))
    got = shape(rows["documents"], run_chunks, lambda d: d["retain_params"])
    fail(len(rows["documents"]) == len(prod_docs), f"documents {len(rows['documents'])}, prod {len(prod_docs)}")
    fail(len(rows["chunks"]) == sum(prod_chunks.values()),
         f"chunks {len(rows['chunks'])}, prod {sum(prod_chunks.values())}")
    fail(got == want, f"(content_hash, chunks, retain_params) per document: {sum((got & want).values())} of "
                      f"{len(prod_docs)} equal")

    def appended(ops, doc_ids):
        per = Counter(i for o in ops if o["operation_type"] == "retain" for i in doc_ids(o) or [])
        return sorted(n for n in per.values() if n > 1)

    prod_ops = [o for o in arch["async_operations"] if o["bank_id"] == archive.BANK]
    want_app = appended(prod_ops, lambda o: json.loads(o["result_metadata"]).get("document_ids"))
    got_app = appended(rows["async_operations"], lambda o: (o.get("result_metadata") or {}).get("document_ids"))
    fail(got_app == want_app, f"documents with >1 retain: {got_app}, prod {want_app}")
    dated = sum(1 for d in rows["documents"] if d["retain_params"].get("event_date"))
    return {"documents": len(rows["documents"]), "chunks": len(rows["chunks"]),
            "chunks_per_document": sorted(run_chunks.values(), reverse=True),
            "documents_with_event_date": dated, "retains_per_appended_document": got_app}


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--dump", required=True, type=Path)
    ap.add_argument("--scenario", required=True, type=Path)
    ap.add_argument("--run", action="append", default=[], type=Path)
    a = ap.parse_args()
    arch = archive.tables(a.dump, ["async_operations", "documents", "chunks"])
    scen = yaml.safe_load(a.scenario.read_text(encoding="utf-8"))
    t0 = archive.parse_ts(scen["t0"].replace(" ", "T") + "+00:00")
    failures = []

    def fail(ok, msg):
        if not ok:
            failures.append(msg)

    res = {"scenario": check_scenario(arch, scen, fail)}
    for r in a.run:
        res[str(r)] = check_run(arch, r, t0, fail)
    res["failures"] = failures
    print(json.dumps(res, indent=1))
    sys.exit(1 if failures else 0)


if __name__ == "__main__":
    main()
