"""Stub requests of the phase-5 system-test stories, Go against Python (plan P5.32).

  stories                              the in-scope phase-5 elements of harness/systest/scope.yaml, one per line
  collect --out F LOG...               keep those stories' requests of Python runs, as F (jsonl.zst); an earlier F is a LOG
  compare --python F --go LOG[,LOG]    exit 1 unless every Go run is one Python could have sent
  self-test

A request is its path and body with run-bound values masked: UUIDs, generated bank names and the session ids of story 47_live_session become <id>, dates
within 45 days of the day its story file ran become <dayN> relative to that day, every other date stays. Models a
search found equally relevant are put in name order: that search has no tie-break. Python orders other ties by random
ids, so one run is only one of its possible answers; F holds several. Per story file and for each Go run:
  - a Go request no Python run sent is an error;
  - a request sent by every Python run must be sent as often as in one of them (min..max);
  - the number of requests per path must lie in Python's min..max.
"""

from __future__ import annotations

import argparse
import collections
import datetime
import difflib
import io
import json
import re
import subprocess
import sys
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]
STORIES = re.compile(r"tests/test_(3\d|4[0-8]|54|56|64b|114|116_page|117|120_page|121|126|127_page)_")
IDS = re.compile(r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|systest-[0-9a-f]{12}|\b(?:live|drop|nodoc|replay|tq)-[0-9a-f]{8}\b|\b[0-9a-f]{32}\b")
ISO = re.compile(r"(\d{4}-\d\d-\d\d)([T ]\d\d:\d\d(?::\d\d(?:\.\d+)?)?(?:Z|\+00:00| UTC)?)?")
MONTHS = "January February March April May June July August September October November December".split()
LONG = re.compile(r"(?:(?:Mon|Tues|Wednes|Thurs|Fri|Satur|Sun)day, )?(%s) (\d\d?), (\d{4})" % "|".join(MONTHS))
MONTH = re.compile(r"\b(%s) (\d{4})\b" % "|".join(MONTHS))
NEAR = 45


def in_scope() -> list[str]:
    scope = yaml.safe_load((ROOT / "harness/systest/scope.yaml").read_text())
    return [n for n, v in scope.items() if v == "in_scope" and STORIES.match(n)]


def read(path: Path):
    if path.suffix == ".zst":
        with subprocess.Popen(["zstd", "-dc", str(path)], stdout=subprocess.PIPE) as p:
            yield from map(json.loads, io.TextIOWrapper(p.stdout, encoding="utf-8"))
        if p.returncode:
            raise SystemExit(f"{path}: zstd exit {p.returncode}")
    else:
        with path.open(encoding="utf-8") as f:
            yield from map(json.loads, f)


def run_day(bodies: list[str]) -> datetime.date:
    days = collections.Counter(d for b in bodies for d, t in ISO.findall(b) if "." in t)
    if not days:
        raise SystemExit("no timestamp with a fraction in the log: cannot tell the day of the run")
    return datetime.date.fromisoformat(days.most_common(1)[0][0])


def mask(body: str, day: datetime.date) -> str:
    def near(y: int, m: int, d: int) -> str | None:
        try:
            n = (datetime.date(y, m, d) - day).days
        except ValueError:
            return None
        return f"<day{n:+d}>" if abs(n) <= NEAR else None

    def iso(m):
        r = near(*map(int, m[1].split("-")))
        return m[0] if r is None else r + ("T" if m[2] else "")

    body = ISO.sub(iso, IDS.sub("<id>", body))
    body = LONG.sub(lambda m: near(int(m[3]), MONTHS.index(m[1]) + 1, int(m[2])) or m[0], body)
    return MONTH.sub(lambda m: "<month>" if (int(m[2]), MONTHS.index(m[1]) + 1) == (day.year, day.month) else m[0], body)


MODELS = '"mental_models": '


def order_ties(v):
    """v with every fully tied mental_models list of its embedded tool results in name order, aliases by position."""
    if isinstance(v, dict):
        return {k: order_ties(x) for k, x in v.items()}
    if isinstance(v, list):
        return [order_ties(x) for x in v]
    if not isinstance(v, str) or MODELS not in v:
        return v
    out, pos = [], 0
    while (at := v.find(MODELS, pos)) >= 0:
        at += len(MODELS)
        out.append(v[pos:at])
        pos = at
        try:
            models, end = json.JSONDecoder().raw_decode(v, at)
        except json.JSONDecodeError:
            continue
        if not isinstance(models, list) or not all(isinstance(m, dict) for m in models):
            continue
        if len(models) > 1 and len({m.get("relevance") for m in models}) == 1 and "relevance" in models[0]:
            aliases = [m.get("id") for m in models]
            models = [{**m, "id": a} for m, a in zip(sorted(models, key=lambda m: str(m.get("name"))), aliases)]
            out.append(json.dumps(models, ensure_ascii=False))
            pos = end
    return "".join(out) + v[pos:]


def calls(rows: list[dict]) -> dict[str, collections.Counter]:
    """Per story file, how often each masked (path, body) was sent in one run."""
    stories: dict[str, list[tuple[str, str]]] = collections.defaultdict(list)
    for r in rows:
        stories[r["test"].split("::")[0]].append((r["path"], json.dumps(order_ties(r["body"]), ensure_ascii=False, sort_keys=True)))
    run = run_day([b for sent in stories.values() for _, b in sent])
    out: dict[str, collections.Counter] = collections.defaultdict(collections.Counter)
    for story, sent in stories.items():
        # Each story's own day: a run can cross midnight between two stories.
        bodies = [b for _, b in sent]
        day = run_day(bodies) if any("." in t for b in bodies for _, t in ISO.findall(b)) else run
        out[story].update((p, mask(b, day)) for p, b in sent)
    return out


def nearest(body: str, others: list[str]) -> str:
    """The differing pieces against the most similar of others."""
    if not others:
        return "      no request of this path to compare with"
    best = max(others, key=lambda o: difflib.SequenceMatcher(None, o[-2500:], body[-2500:], False).ratio())
    lines = []
    for tag, i1, i2, j1, j2 in difflib.SequenceMatcher(None, best, body, False).get_opcodes():
        if tag != "equal":
            lines.append(f"      py ...{best[max(0, i1 - 60) : i1]}[{best[i1:i2][:200]}] go [{body[j1:j2][:200]}]")
    return "\n".join(lines[:8])


def compare(python: list[dict], go: dict) -> list[str]:
    problems = []
    for story in sorted(set().union(go, *python)):
        runs = [p.get(story, collections.Counter()) for p in python]
        mine = go.get(story, collections.Counter())
        known = set().union(*runs)
        for key in sorted(set(mine) - known):
            others = [b for p, b in known - set(mine) if p == key[0]] or [b for p, b in known if p == key[0]]
            problems.append(f"{story}: a request no Python run sent, {key[0]}\n{nearest(key[1], others)}")
        for key in sorted(known):
            counts = [r[key] for r in runs]
            if min(counts) > 0 and not min(counts) <= mine[key] <= max(counts):
                problems.append(f"{story}: {mine[key]} times instead of {min(counts)}..{max(counts)}, {key[0]} ...{key[1][-300:]}")
        for path in sorted({p for p, _ in known | set(mine)}):
            counts = [sum(n for (p, _), n in r.items() if p == path) for r in runs]
            n = sum(n for (p, _), n in mine.items() if p == path)
            if not min(counts) <= n <= max(counts):
                problems.append(f"{story}: {n} requests to {path}, Python sends {min(counts)}..{max(counts)}")
    return problems


def self_test() -> int:
    def row(body, day="2026-12-04", test="tests/test_30_x.py::a", path="/p"):
        return {"test": test, "path": path, "body": {"at": f"{day}T10:00:00.5+00:00", "b": body}}

    py = [calls([row("x Friday, December 04, 2026"), row(["a", "b"])]), calls([row("x Friday, December 04, 2026"), row(["b", "a"])])]
    ok = [row("x Saturday, December 12, 2026", "2026-12-12"), row(["b", "a"], "2026-12-12")]
    cases = [
        ("same request on another day, one of Python's orders", ok, 0),
        ("wrong day", [row("x Friday, December 11, 2026", "2026-12-12"), ok[1]], 2),
        ("scripted date changed", [*ok, row("2021-05-01", "2026-12-12")], 2),
        ("order Python never sent", [ok[0], row(["b", "a", "c"], "2026-12-12")], 1),
        ("call missing", [ok[0]], 1),
        ("call repeated", [ok[0], *ok], 2),
    ]

    def found(*models):
        body = json.dumps({"mental_models": [{"id": f"p{i + 1}", "name": n, "relevance": r} for i, (n, r) in enumerate(models)]})
        return calls([row(f"Result:\n{body}\nNext.")])

    bad = 0
    for name, a, b, same in [
        ("tied models", [("x", 0.0), ("y", 0.0)], [("y", 0.0), ("x", 0.0)], True),
        ("ranked models", [("x", 0.2), ("y", 0.1)], [("y", 0.1), ("x", 0.2)], False),
    ]:
        if (found(*a) == found(*b)) != same:
            bad += 1
            print(f"self-test: {name}: equal is not {same}", file=sys.stderr)
    for name, go, want in cases:
        got = compare(py, calls(go))
        if len(got) != want:
            bad += 1
            print(f"self-test: {name}: {len(got)} problems, want {want}: {got}", file=sys.stderr)
    other = "tests/test_31_y.py::a"
    late = [row("x Friday, December 04, 2026"), row("y", test=other), row("z", test=other)]
    crossed = [row("x Friday, December 11, 2026", "2026-12-11"), row("y", "2026-12-12", other), row("z", "2026-12-12", other)]
    if got := compare([calls(late)], calls(crossed)):
        bad += 1
        print(f"self-test: run across midnight between two stories: {len(got)} problems, want 0: {got}", file=sys.stderr)
    print(f"stublog_diff self-test: {len(cases) + 3 - bad}/{len(cases) + 3}")
    return 1 if bad else 0


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest="cmd", required=True)
    sub.add_parser("stories")
    sub.add_parser("self-test")
    c = sub.add_parser("collect")
    c.add_argument("--out", type=Path, required=True)
    c.add_argument("logs", type=Path, nargs="+")
    d = sub.add_parser("compare")
    d.add_argument("--python", type=Path, required=True)
    d.add_argument("--go", required=True)
    args = ap.parse_args()
    if args.cmd == "self-test":
        return self_test()
    wanted = in_scope()
    if args.cmd == "stories":
        print("\n".join(wanted))
        return 0
    keep = set(wanted)
    if args.cmd == "collect":
        runs: dict[tuple, int] = {}
        lines = [
            json.dumps({"run": runs.setdefault((i, r.get("run")), len(runs)), **{k: r[k] for k in ("test", "path", "body")}},
                       ensure_ascii=False, sort_keys=True)
            for i, log in enumerate(args.logs)
            for r in read(log)
            if r["test"] in keep
        ]
        subprocess.run(["zstd", "-q", "-19", "--long=27", "-f", "-", "-o", str(args.out)], input="\n".join(lines).encode() + b"\n", check=True)
        print(f"{args.out}: {len(lines)} requests of {len(runs)} runs")
        return 0
    by_run: dict[int, list[dict]] = collections.defaultdict(list)
    for r in read(args.python):
        if r["test"] in keep:
            by_run[r["run"]].append(r)
    python = [calls(rows) for _, rows in sorted(by_run.items())]
    failed = 0
    for log in args.go.split(","):
        go = calls([r for r in read(Path(log)) if r["test"] in keep])
        problems = compare(python, go)
        failed += len(problems)
        for p in problems:
            print(p)
        print(f"{log}: {sum(sum(c.values()) for c in go.values())} requests in {len(go)} story files, "
              f"{len(problems)} differences from {len(python)} Python runs")
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
