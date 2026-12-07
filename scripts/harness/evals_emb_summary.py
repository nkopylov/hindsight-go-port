"""Checks and summarises evals-emb.sh runs (plan P0.25a/b).

check DIR: run.json of one suite: no chat request after startup, no miss in the suite's session, pytest
    exit 0 or 1 (1 = failed assertions, a quality result), and the suite's output exists.
summary OUT SUITE...: OUT/summary.json; for a record run also the "evals_emb" entry of
    baselines/python-1.3.0/recording-cost.json.
"""

from __future__ import annotations

import json
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
FIXTURES = ROOT / "recordings" / "evals"
COST = ROOT / "baselines" / "python-1.3.0" / "recording-cost.json"
DATED = re.compile(r"\(happened (?:in|from) ([A-Z][a-z]+ \d{4})")


def load(path: Path) -> dict:
    return json.loads(path.read_text(encoding="utf-8"))


def problems(d: Path) -> list[str]:
    run_file = d / "run.json"
    if not run_file.exists():
        return [f"{run_file} missing"]
    run = load(run_file)
    out = []
    session = run["session"]
    after_startup = {s: n for s, n in run["chat_requests"].items() if s != ""}
    if after_startup:
        out.append(f"chat requests after startup: {after_startup}")
    if run["misses_by_session"].get(session):
        out.append(f"{run['misses_by_session'][session]} misses in session {session} (misses.jsonl)")
    if run["exit_code"] not in (0, 1):
        out.append(f"pytest exit code {run['exit_code']}: {run.get('error', '')}")
    expected = {"scifact": d / "retrieval.json", "recall-cases": d / "report.json"}[session]
    if not expected.exists():
        out.append(f"{expected} missing")
    elif session == "recall-cases" and load(expected)["total"] != 19:
        out.append(f"{load(expected)['total']} recall cases ran, want 19")
    return out


def check(d: Path) -> int:
    found = problems(d)
    for p in found:
        print(f"evals-emb {d.name}: {p}", file=sys.stderr)
    return 1 if found else 0


def fixture_stats(scenario: str) -> dict:
    files = sorted((FIXTURES / scenario / "emb").glob("*.json"))
    months: dict[str, int] = {}
    size = 0
    for f in files:
        size += f.stat().st_size
        for m in DATED.findall(load(f).get("text") or ""):
            months[m] = months.get(m, 0) + 1
    return {"files": len(files), "bytes": size, "dated_texts_by_month": dict(sorted(months.items()))}


def log_counts(path: Path) -> dict[str, int]:
    counts: dict[str, int] = {}
    for line in path.read_text(encoding="utf-8").splitlines():
        e = json.loads(line)
        k = f"{e['session'] or '(startup)'}|{e['endpoint']}|{e['source']}"
        counts[k] = counts.get(k, 0) + 1
    return dict(sorted(counts.items()))


def suite_summary(d: Path) -> dict:
    run = load(d / "run.json")
    emb = run["proxy"]["usage"].get("embeddings", {})
    s = {
        "mode": run["mode"],
        "seconds": round(run["seconds"]),
        "pytest_exit_code": run["exit_code"],
        "chat_requests": run["chat_requests"],
        "misses_by_session": run["misses_by_session"],
        "requests": run["proxy"]["requests"],
        "texts_by_session_endpoint_source": log_counts(d / "session.jsonl"),
        "embeddings_upstream": emb.get("upstream"),
        "embeddings_replayed": emb.get("replay"),
        "problems": problems(d),
    }
    if (d / "retrieval.json").exists():
        r = load(d / "retrieval.json")
        s["retrieval"] = {k: r[k] for k in ("queries", "metrics") if k in r} or r
    if (d / "report.json").exists():
        r = load(d / "report.json")
        s["recall_cases"] = {"total": r["total"], "correct": r["correct"],
                             "failed": sorted(i["question_id"] for i in r["items"] if not i["correct"])}
    return s


def summary(out: Path, suites: list[str]) -> int:
    doc = {"suites": {s: suite_summary(out / s) for s in suites},
           "fixtures": {s: fixture_stats(s) for s in ["_startup", *suites]}}
    (out / "summary.json").write_text(json.dumps(doc, indent=1, sort_keys=True) + "\n", encoding="utf-8")
    print(json.dumps(doc, indent=1, sort_keys=True))
    if any(doc["suites"][s]["mode"] != "record" for s in suites):
        return 0
    cost = load(COST) if COST.exists() else {}
    entry = cost.setdefault("evals_emb", {})
    first = (out / suites[0] / "session.jsonl").read_text(encoding="utf-8").splitlines()[0]
    entry["recorded_at"] = json.loads(first)["t_start"]
    entry["model"] = "openai/text-embedding-3-small via OpenRouter"
    for s in suites:
        u = doc["suites"][s]["embeddings_upstream"] or {}
        entry.setdefault("suites", {})[s] = {
            "embedding_texts_upstream": sum(n for k, n in doc["suites"][s]["texts_by_session_endpoint_source"].items()
                                            if k.endswith("|embeddings|upstream")),
            "prompt_tokens": u.get("prompt_tokens", 0),
            "usd": round(u.get("cost", 0.0), 9),
            "chat_requests_after_startup": sum(n for k, n in doc["suites"][s]["chat_requests"].items() if k),
            "fixture_files": doc["fixtures"][s]["files"],
        }
    entry["usd"] = round(sum(v["usd"] for v in entry["suites"].values()), 9)
    COST.parent.mkdir(parents=True, exist_ok=True)
    COST.write_text(json.dumps(cost, indent=2, sort_keys=True, ensure_ascii=False) + "\n", encoding="utf-8")
    print(f"updated {COST.relative_to(ROOT)}")
    return 0


if __name__ == "__main__":
    cmd, *rest = sys.argv[1:]
    if cmd == "check":
        sys.exit(check(Path(rest[0])))
    sys.exit(summary(Path(rest[0]), rest[1:]))
