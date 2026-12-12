"""Writes the private scenario N04-family-reflect-ru-de from the familyclaw archive (plan P5.15m). Run with python3 -I.

  reflect_scenario.py --dump corpus/private/familyclaw-<date>.dump --out corpus/private/family/N04-family-reflect-ru-de.yaml

Bank family rebuilt as in F02 (rebuild_scenario.py), then one reflect in Russian and one in German.
"""

import argparse
import json
import sys
from collections import OrderedDict
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import archive
import rebuild_scenario
from build_corpus import dump

NAME = "N04-family-reflect-ru-de"
CORPUS = f"private/{archive.BANK}/p5"
REFLECTS = [
    ("reflect-ru", OrderedDict([
        ("query", "Кто входит в семью, кто за что отвечает и что было запланировано на декабрь?"),
        ("budget", "mid"),
        ("include", OrderedDict([("facts", OrderedDict()), ("tool_calls", OrderedDict())])),
    ])),
    ("reflect-de", OrderedDict([
        ("query", "Welche Termine und Aufgaben hatte die Familie im November, und wer kümmert sich darum?"),
        ("budget", "low"),
        ("include", OrderedDict([("facts", OrderedDict())])),
    ])),
]


def scenario(arch):
    scen = rebuild_scenario.scenario(arch, NAME, CORPUS)
    steps = [s for s in scen["steps"] if "dump" not in s and "invariants" not in s]
    steps.append(OrderedDict([("advance_clock", OrderedDict([("by", "1h")]))]))
    for name, body in REFLECTS:
        steps.append(OrderedDict([("name", name), ("http", OrderedDict(
            [("method", "POST"), ("path", f"/v1/default/banks/{archive.BANK}/reflect"), ("body", body)]))]))
    steps.append(OrderedDict([("dump", OrderedDict())]))
    steps.append(OrderedDict([("invariants", OrderedDict())]))
    scen["description"] = ("Natural reflect cassette on the private bank: " + scen["description"]
                           + " Then reflect ru (budget mid, facts and tool calls) and de (budget low, facts).")
    scen["steps"] = steps
    return scen


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--dump", required=True, type=Path)
    ap.add_argument("--out", required=True, type=Path)
    a = ap.parse_args()
    arch = archive.tables(a.dump, ["async_operations", "documents", "memory_units"])
    scen = scenario(arch)
    dump(a.out, scen, f"scenario: bank family rebuilt from the archive's retain operations, then reflect ru/de (P5.15m, {a.dump.name})")
    posts = [s for s in scen["steps"] if "http" in s and s["http"]["path"].endswith("/memories")]
    print(json.dumps({"scenario": NAME, "posts": len(posts),
                      "items": sum(len(s["http"]["body"]["items"]) for s in posts),
                      "reflects": len(REFLECTS)}))


if __name__ == "__main__":
    main()
