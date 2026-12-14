"""Reads the test reports of scripts/p5/sdk.sh and compares them with the Python baseline (P5.33, G5.7).

Each suite's report gives a test id -> passed | failed | skipped. Both sides must pass exactly the tests that the
baseline lists as passed; a report that is missing or empty fails, and so does a chat call that no rule of the
stub answered. With --record the baseline is written instead, if the two sides agree.
"""

from __future__ import annotations

import argparse
import json
import re
import subprocess
import sys
import xml.etree.ElementTree as ET
from pathlib import Path


def read_py(d: Path) -> dict[str, str]:
    res = {}
    for case in ET.parse(d / "py.xml").getroot().iter("testcase"):
        tags = {child.tag for child in case}
        status = "failed" if tags & {"failure", "error"} else "skipped" if "skipped" in tags else "passed"
        name = f"{case.get('classname').removeprefix('tests.')}::{case.get('name')}"
        # a teardown error is a second testcase of the same name
        res[name] = status if res.get(name, "passed") == "passed" else res[name]
    return res


def read_ts(d: Path, left_out: list[str]) -> dict[str, str]:
    status = {"passed": "passed", "failed": "failed"}
    return {
        t["fullName"]: status.get(t["status"], "skipped")
        for f in json.loads((d / "ts.json").read_text())["testResults"]
        for t in f["assertionResults"]
        if t["ancestorTitles"][0] not in left_out
    }


def read_go(d: Path) -> dict[str, str]:
    status = {"pass": "passed", "fail": "failed", "skip": "skipped"}
    events = [json.loads(line) for line in (d / "go.json").read_text().splitlines() if line.startswith("{")]
    return {e["Test"]: status[e["Action"]] for e in events if e.get("Test") and e["Action"] in status}


def read_rust(d: Path) -> dict[str, str]:
    status = {"ok": "passed", "FAILED": "failed", "ignored": "skipped"}
    found = re.findall(r"^test (\S+) \.\.\. (ok|FAILED|ignored)$", (d / "rust.txt").read_text(), re.MULTILINE)
    return {name: status[s] for name, s in found}


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--server", required=True)
    ap.add_argument("--suites", required=True)
    ap.add_argument("--out", required=True, type=Path)
    ap.add_argument("--left-out", required=True, type=Path)
    ap.add_argument("--baseline", required=True, type=Path)
    ap.add_argument("--record", action="store_true")
    a = ap.parse_args()

    rows = [line.split("\t") for line in a.left_out.read_text().splitlines() if line and not line.startswith("#")]
    readers = {
        "py": read_py,
        "ts": lambda d: read_ts(d, [r[1] for r in rows if r[0] == "ts"]),
        "go": read_go,
        "rust": read_rust,
    }
    base = {} if a.record else json.loads(a.baseline.read_text())["suites"]
    fails: list[str] = []
    suites: dict[str, dict] = {}
    for suite in a.suites.split(","):
        sides = {}
        for side in ("A", "B"):
            d = a.out / side
            try:
                res = readers[suite](d)
            except (OSError, ValueError, ET.ParseError) as e:
                fails.append(f"{suite} side {side}: no report ({e}; log {d / (suite + '.log')})")
                res = {}
            sides[side] = {s: sorted(t for t, got in res.items() if got == s) for s in ("passed", "failed", "skipped")}
            rc = int((d / f"{suite}.rc").read_text())
            if (rc != 0) != bool(sides[side]["failed"]):
                fails.append(f"{suite} side {side}: exit code {rc} with {len(sides[side]['failed'])} failed tests")
        suites[suite] = sides
        want = set(sides["A"]["passed"] if a.record else base[suite]["passed"])
        if not want:
            fails.append(f"{suite}: no passed test to compare with")
        for side, got in sides.items():
            have = set(got["passed"])
            fails += [f"{suite} side {side}: {t} passed on Python, not here" for t in sorted(want - have)]
            fails += [f"{suite} side {side}: {t} passed here, not on Python" for t in sorted(have - want)]
            print(f"sdk: {a.server} side {side} {suite:<4} passed {len(have)} (Python {len(want)}), "
                  f"failed {len(got['failed'])}, skipped {len(got['skipped'])}")

    hits = [json.loads(line) for line in (a.out / "stub" / "hits.jsonl").read_text().splitlines()]
    unmatched = [h for h in hits if h["rule"] is None]
    if not hits:
        fails.append("stub: no chat call arrived")
    if unmatched:
        fails.append(f"stub: {len(unmatched)} chat calls without a rule, first {unmatched[0]}")

    summary = {"server": a.server, "suites": suites, "chat_calls": len(hits), "unmatched_calls": len(unmatched), "failures": fails}
    (a.out / "summary.json").write_text(json.dumps(summary, indent=1, ensure_ascii=False) + "\n")
    for f in fails:
        print(f"sdk: FAIL {f}", file=sys.stderr)
    if fails:
        return 1
    if a.record:
        ref = subprocess.run(["git", "-C", "reference", "rev-parse", "HEAD"], check=True, capture_output=True, text=True)
        doc = {
            "source": "reference/hindsight-clients", "source_commit": ref.stdout.strip(), "profile": "sdk",
            "upstream": "harness/scripted/rulebooks/sdk.py",
            "left_out": [{"suite": s, "test": t, "reason": r} for s, t, r in rows],
            "suites": {s: sides["A"] for s, sides in suites.items()},
        }
        a.baseline.write_text(json.dumps(doc, indent=1, ensure_ascii=False) + "\n")
        print(f"sdk: wrote {a.baseline}")
    print(f"sdk: {a.server} green, {len(hits)} chat calls answered by the stub")
    return 0


if __name__ == "__main__":
    sys.exit(main())
