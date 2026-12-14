"""System-tests gate G4.7 (plan phase 4 §5): records a Python baseline and compares a server's runs with it.

annotate: adds the list, the env patch and the invariant violations of the runs to a baseline built by
  scripts/harness/systest_baseline.py.
compare: green when every test that passed in all baseline runs passed in all compared runs, a test flaky on
  the baseline passes at least as often, no test violates an invariant (by name) the baseline does not, every
  baseline test outside the skip file ran, and every skip row names a row of docs/deviations.md. A test of the
  race file (--racy) may fail in at most one compared run, and only with a crash message matching its row's regex.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import re
import sys
from pathlib import Path


def statuses(entry: dict) -> list[str]:
    return entry.get("statuses", [entry["status"]])


def read_invariants(paths: list[Path]) -> dict[str, list[str]]:
    out: dict[str, set[str]] = {}
    for p in paths:
        if not p.exists():
            continue
        for line in p.read_text().splitlines():
            if line.strip():
                row = json.loads(line)
                v = row["violation"]
                out.setdefault(row["test"], set()).add(v["name"] if isinstance(v, dict) and "name" in v else str(v))
    return {k: sorted(v) for k, v in sorted(out.items())}


def read_skips(path: Path) -> list[dict[str, str]]:
    rows = []
    for n, line in enumerate(path.read_text().splitlines(), 1):
        if not line.strip() or line.startswith("#"):
            continue
        cols = line.split("\t")
        if len(cols) != 3 or not all(c.strip() for c in cols):
            raise SystemExit(f"{path}:{n}: want nodeid<TAB>deviation<TAB>reason")
        rows.append({"nodeid": cols[0], "deviation": cols[1], "reason": cols[2]})
    return rows


def read_racy(path: Path | None) -> list[dict[str, str]]:
    if path is None:
        return []
    rows = []
    for n, line in enumerate(path.read_text().splitlines(), 1):
        if not line.strip() or line.startswith("#"):
            continue
        cols = line.split("\t")
        if len(cols) != 4 or not all(c.strip() for c in cols):
            raise SystemExit(f"{path}:{n}: want nodeid<TAB>deviation<TAB>failure regex<TAB>reason")
        rows.append({"nodeid": cols[0], "deviation": cols[1], "failure": cols[2], "reason": cols[3]})
    return rows


def race_problem(nodeid: str, race: dict[str, str], entries: list[dict]) -> str | None:
    failed = [e for e in entries if e.get("status") != "passed"]
    if len(failed) > 1:
        return f"{nodeid}: race row {race['deviation']} allows one failed run, got {len(failed)}"
    for e in failed:
        if e.get("status") != "failed" or not re.search(race["failure"], e.get("message", ""), re.M):
            return f"{nodeid}: failure is not the race of {race['deviation']}: {e.get('status')} {e.get('message')!r}"
    return None


def skipped(nodeid: str, skips: list[dict[str, str]]) -> dict[str, str] | None:
    for s in skips:
        if nodeid == s["nodeid"] or nodeid.startswith(s["nodeid"] + "::"):
            return s
    return None


def annotate(args: argparse.Namespace) -> int:
    base = json.loads(args.baseline.read_text())
    base["list"] = str(args.list)
    base["env_patch"] = str(args.env_patch) if args.env_patch else None
    base["env_patch_sha256"] = hashlib.sha256(args.env_patch.read_bytes()).hexdigest() if args.env_patch else None
    base["invariants"] = read_invariants(args.invariants)
    args.baseline.write_text(json.dumps(base, indent=1, sort_keys=True) + "\n")
    return 0


def compare(args: argparse.Namespace) -> int:
    base = json.loads(args.baseline.read_text())
    if args.list:
        listed = [x for line in args.list.read_text().splitlines() if (x := line.strip()) and not x.startswith("#")]
        base["tests"] = {n: e for n, e in base["tests"].items() if any(n == x or n.startswith(x + "::") for x in listed)}
    runs = [json.loads(p.read_text()) for p in args.results]
    skips = read_skips(args.skip)
    racy = {r["nodeid"]: r for r in read_racy(args.racy)}
    deviations = args.deviations.read_text()
    problems: list[str] = []

    for kind, rows_ in (("skip", skips), ("race", list(racy.values()))):
        for s in rows_:
            if not re.search(r"^\| " + re.escape(s["deviation"]) + r" \|", deviations, re.M):
                problems.append(f"{kind} {s['nodeid']}: no row {s['deviation']} in {args.deviations}")
    for nodeid in sorted(racy.keys() - base["tests"].keys()):
        problems.append(f"race {nodeid}: not in the baseline")

    if args.env_patch:
        sha = hashlib.sha256(args.env_patch.read_bytes()).hexdigest()
        if sha != base.get("env_patch_sha256"):
            problems.append(f"env patch {args.env_patch} differs from the one the baseline was recorded on")

    go_invariants = read_invariants(args.invariants)
    py_invariants = base.get("invariants", {})
    rows = []
    for nodeid, entry in sorted(base["tests"].items()):
        skip = skipped(nodeid, skips)
        py = statuses(entry)
        entries = [run["tests"].get(nodeid, {"status": "missing"}) for run in runs]
        go = [e["status"] for e in entries]
        row = {"test": nodeid, "python": py, "go": go}
        if skip:
            row["skip"] = skip["deviation"]
            rows.append(row)
            continue
        py_rate = py.count("passed") / len(py)
        go_rate = go.count("passed") / len(go)
        race = racy.get(nodeid)
        if "missing" in go:
            problems.append(f"{nodeid}: did not run {go}")
        elif race and py_rate == 1 and go_rate < 1:
            row["race"] = race["deviation"]
            if problem := race_problem(nodeid, race, entries):
                problems.append(problem)
        elif py_rate == 1 and go_rate < 1:
            problems.append(f"{nodeid}: passed in every baseline run, {go}")
        elif go_rate < py_rate:
            problems.append(f"{nodeid}: pass rate {go_rate:.2f} < baseline {py_rate:.2f} ({go} vs {py})")
        new = sorted(set(go_invariants.get(nodeid, [])) - set(py_invariants.get(nodeid, [])))
        if new:
            problems.append(f"{nodeid}: invariant violations the baseline does not have: {new}")
        rows.append(row)

    extra = sorted({n for run in runs for n in run["tests"]} - base["tests"].keys())
    for nodeid in extra:
        problems.append(f"{nodeid}: not in the baseline")

    summary = {
        "baseline": str(args.baseline),
        "runs": len(runs),
        "tests": len(rows),
        "skipped": sum(1 for r in rows if "skip" in r),
        "passed_all_runs": sum(1 for r in rows if "skip" not in r and set(r["go"]) == {"passed"}),
        "race_failures_tolerated": sorted(r["test"] for r in rows if "race" in r),
        "baseline_passed_all_runs": sum(1 for r in rows if "skip" not in r and set(r["python"]) == {"passed"}),
        "tests_with_invariant_violations": {"go": len(go_invariants), "python": len(py_invariants)},
        "problems": problems,
    }
    if args.out:
        args.out.write_text(json.dumps({**summary, "rows": rows}, indent=1) + "\n")
    print(json.dumps(summary, indent=1))
    return 1 if problems else 0


def main() -> int:
    ap = argparse.ArgumentParser()
    sub = ap.add_subparsers(dest="cmd", required=True)
    a = sub.add_parser("annotate")
    a.add_argument("--baseline", type=Path, required=True)
    a.add_argument("--list", type=Path, required=True)
    a.add_argument("--env-patch", type=Path)
    a.add_argument("--invariants", type=Path, nargs="*", default=[])
    c = sub.add_parser("compare")
    c.add_argument("--baseline", type=Path, required=True)
    c.add_argument("--list", type=Path, help="count only the baseline tests of this list")
    c.add_argument("--skip", type=Path, required=True)
    c.add_argument("--racy", type=Path)
    c.add_argument("--deviations", type=Path, default=Path("docs/deviations.md"))
    c.add_argument("--env-patch", type=Path)
    c.add_argument("--invariants", type=Path, nargs="*", default=[])
    c.add_argument("--out", type=Path)
    c.add_argument("--results", type=Path, nargs="+", required=True)
    args = ap.parse_args()
    return annotate(args) if args.cmd == "annotate" else compare(args)


if __name__ == "__main__":
    sys.exit(main())
