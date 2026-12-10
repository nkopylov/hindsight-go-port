"""Writes the private scenario F02-family-rebuild from the familyclaw archive (plan P2.3). Run with python3 -I.

  rebuild_scenario.py --dump corpus/private/familyclaw-<date>.dump --out corpus/private/family/F02-family-rebuild.yaml
                      [--name F04-family-consolidation --corpus private/family/phase4]

One async POST per child `retain` operation of bank family in created_at order, the clock at each operation's
created_at; each body carries the operation's task_payload.contents as API items (event_date -> timestamp).
"""

import argparse
import json
import sys
from collections import OrderedDict
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import archive
from build_corpus import clock_value, dump

NAME = "F02-family-rebuild"


def scenario(arch, name=NAME, corpus=f"private/{archive.BANK}"):
    ops = archive.retain_ops(arch)
    steps = []
    for n, op in enumerate(ops, 1):
        if n > 1:
            steps.append(OrderedDict([("advance_clock", OrderedDict([("to", clock_value(op["created_at"]))]))]))
        items = [archive.api_item(it) for it in archive.payload_contents(op)]
        body = OrderedDict([("items", items), ("async", True)])
        steps.append(OrderedDict([("name", f"retain-{n}"), ("http", OrderedDict(
            [("method", "POST"), ("path", f"/v1/default/banks/{archive.BANK}/memories"), ("body", body)]))]))
    steps.append(OrderedDict([("dump", OrderedDict())]))
    steps.append(OrderedDict([("invariants", OrderedDict())]))
    docs = [d for d in arch["documents"] if d["bank_id"] == archive.BANK]
    units = [u for u in arch["memory_units"] if u["bank_id"] == archive.BANK]
    description = (f"Recreate bank `family` with its {len(ops)} prod child retain operations in created_at order "
                   f"(17 §3.5), items as API items of task_payload.contents (event_date sent as timestamp); "
                   f"prod had {len(docs)} documents and {len(units)} units.")
    return OrderedDict([
        ("name", name),
        ("corpus", corpus),
        ("description", description),
        ("t0", clock_value(ops[0]["created_at"])),
        ("steps", steps),
    ])


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--dump", required=True, type=Path)
    ap.add_argument("--out", required=True, type=Path)
    ap.add_argument("--name", default=NAME)
    ap.add_argument("--corpus", default=f"private/{archive.BANK}", help="fixture corpus under recordings/")
    a = ap.parse_args()
    arch = archive.tables(a.dump, ["async_operations", "documents", "memory_units"])
    scen = scenario(arch, a.name, a.corpus)
    dump(a.out, scen, f"scenario: rebuild bank family from the archive's retain operations (P2.3, {a.dump.name})")
    posts = [s for s in scen["steps"] if "http" in s]
    print(json.dumps({"scenario": a.name, "posts": len(posts),
                      "items": sum(len(s["http"]["body"]["items"]) for s in posts)}))


if __name__ == "__main__":
    main()
