"""Check the MCP unit-test port table (plan phase 5, P5.28; gate G5.8).

Run: python -I tools/port/check_mcp_tsv.py --go-json FILE [TSV]

TSV (default docs/port/upstream-tests-mcp.tsv), tab-separated, '#' lines are comments:

    file  test  plan  note

- file: one of FILES under reference/hindsight-api-slim/tests; test: `func` or `Class::func`, one row per test
  function (parametrize cases count once).
- plan: `ported:<package dir>.<TestName>[/<subtest>]`, the Go test as `go test -json` names it, which must have
  passed in FILE; or `excluded:<class>` with a note, class one of CLASSES.
- a test in testdata/mcp/unit-prodfreeze-fail.txt must be excluded as fails-on-prod-freeze, and only those are.

Prints ported/excluded and the counts per class. 02 §8 counts the files with `grep -c "def test_"` (376); the
difference to the test functions is the nested `def test_…` helpers inside tests, listed as not-a-test.
"""

import argparse
import ast
import collections
import json
import pathlib
import re
import sys

ROOT = pathlib.Path(__file__).resolve().parents[2]
REF_TESTS = ROOT / "reference" / "hindsight-api-slim" / "tests"
DEFAULT_TSV = ROOT / "docs" / "port" / "upstream-tests-mcp.tsv"
FAIL_LIST = ROOT / "testdata" / "mcp" / "unit-prodfreeze-fail.txt"
FILES = [
    "test_mcp_tools.py",
    "test_mcp_string_coercion.py",
    "test_mcp_routing.py",
    "test_mcp_endpoint_routing.py",
    "test_mcp_server_instructions.py",
    "test_mcp_tool_filtering.py",
    "test_mcp_tool_pair_parity.py",
    "test_mcp_error_payloads.py",
    "test_mcp_server_version.py",
    "test_mcp_extension.py",
    "test_knowledge_banks_mcp.py",
]
CLASSES = ["KB", "extension", "validator", "fails-on-prod-freeze", "superseded-by-golden"]
HEADER = ["file", "test", "plan", "note"]
REF_RE = re.compile(r"^(internal/[A-Za-z0-9_/]+)\.(Test[A-Za-z0-9_]+(?:/\S+)?)$")


def functions(path):
    """Test functions as `func` / `Class::func`, and the other `def test_…` (helpers nested in a fixture or test)."""
    tree = ast.parse(path.read_text(encoding="utf-8"), filename=str(path))
    funcs = (ast.FunctionDef, ast.AsyncFunctionDef)
    tests, seen = [], set()
    for node in tree.body:
        if isinstance(node, funcs) and node.name.startswith("test_"):
            tests.append(node.name)
            seen.add(id(node))
        elif isinstance(node, ast.ClassDef):
            for m in node.body:
                if isinstance(m, funcs) and m.name.startswith("test_"):
                    tests.append(f"{node.name}::{m.name}")
                    seen.add(id(m))
    nested = [f"{n.name} (line {n.lineno})" for n in ast.walk(tree)
              if isinstance(n, funcs) and n.name.startswith("test_") and id(n) not in seen]
    return tests, nested


def grep_count(path):
    return sum(1 for line in path.read_text(encoding="utf-8").splitlines() if "def test_" in line)


def prodfreeze_failures():
    out = set()
    for line in FAIL_LIST.read_text(encoding="utf-8").splitlines():
        if line.startswith("failed\t"):
            tid = line.split("\t")[1].split("[", 1)[0]
            f, test = tid.split("::", 1)
            out.add((f.removeprefix("tests/"), test))
    return out


def passed_tests(go_json):
    out = set()
    for line in go_json.read_text(encoding="utf-8").splitlines():
        try:
            ev = json.loads(line)
        except ValueError:
            continue
        if ev.get("Action") == "pass" and ev.get("Test"):
            pkg = ev["Package"].split("/hindsight-go-port/", 1)[-1]
            out.add(f"{pkg}.{ev['Test']}")
    return out


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--go-json", type=pathlib.Path, required=True, help="go test -json output of ./internal/mcp/...")
    ap.add_argument("tsv", nargs="?", type=pathlib.Path, default=DEFAULT_TSV)
    a = ap.parse_args()

    errors = []
    rows = {}
    header_seen = False
    for n, line in enumerate(a.tsv.read_text(encoding="utf-8").splitlines(), 1):
        if not line.strip() or line.startswith("#"):
            continue
        cols = line.split("\t")
        if not header_seen:
            header_seen = True
            if cols != HEADER:
                errors.append(f"line {n}: header {cols}, want {HEADER}")
            continue
        if len(cols) != len(HEADER):
            errors.append(f"line {n}: {len(cols)} columns")
            continue
        key = (cols[0], cols[1])
        if key in rows:
            errors.append(f"line {n}: duplicate row {key}")
        rows[key] = (n, cols[2], cols[3])

    expected, nested, grep_total = set(), [], 0
    for f in FILES:
        tests, inner = functions(REF_TESTS / f)
        expected |= {(f, t) for t in tests}
        nested += [f"{f}::{x}" for x in inner]
        grep_total += grep_count(REF_TESTS / f)
    for key in sorted(expected - rows.keys()):
        errors.append(f"no row for {key[0]}::{key[1]}")
    for key in sorted(rows.keys() - expected):
        errors.append(f"line {rows[key][0]}: {key[0]}::{key[1]} is not a test function of {FILES}")

    passed = passed_tests(a.go_json)
    fails = prodfreeze_failures()
    counts = collections.Counter()
    for key, (n, plan, note) in sorted(rows.items(), key=lambda kv: kv[1][0]):
        kind, _, arg = plan.partition(":")
        if kind == "ported":
            m = REF_RE.match(arg)
            if not m:
                errors.append(f"line {n}: bad Go reference {arg!r}")
            elif arg not in passed:
                errors.append(f"line {n}: {arg} did not pass in {a.go_json}")
            if key in fails:
                errors.append(f"line {n}: {key[1]} fails on the prod freeze and must not be ported")
            counts["ported"] += 1
        elif kind == "excluded":
            if arg not in CLASSES:
                errors.append(f"line {n}: class {arg!r} not in {CLASSES}")
            if not note.strip():
                errors.append(f"line {n}: an excluded test needs a note")
            if (arg == "fails-on-prod-freeze") != (key in fails):
                errors.append(f"line {n}: fails-on-prod-freeze must be exactly the tests of {FAIL_LIST.name}")
            counts["excluded"] += 1
            counts[f"excluded:{arg}"] += 1
        else:
            errors.append(f"line {n}: plan {plan!r} is neither ported:… nor excluded:…")

    total = counts["ported"] + counts["excluded"]
    print(f"ported {counts['ported']}  excluded {counts['excluded']}  (test functions {len(expected)})")
    for c in CLASSES:
        print(f"  excluded:{c} {counts['excluded:' + c]}")
    print(f"ported + excluded = {total}; nested non-test defs {len(nested)} ({', '.join(nested)})")
    print(f"ported + excluded + not-a-test = {total + len(nested)}; grep -c 'def test_' = {grep_total}")
    if total != len(expected):
        errors.append(f"ported + excluded = {total}, want {len(expected)}")
    if total + len(nested) != grep_total:
        errors.append(f"ported + excluded + not-a-test = {total + len(nested)}, grep count {grep_total}")
    for e in errors:
        print("error:", e, file=sys.stderr)
    return 1 if errors else 0


if __name__ == "__main__":
    sys.exit(main())
