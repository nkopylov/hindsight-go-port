"""BEIR SciFact and the 19 recall cases: Python seeds, Python and Go recall the same bank (plan P6.15, DV6-06).

    python3 -I scripts/p6/seed-then-recall.py [--seeds 5] [--out DIR] [--go-bin PATH] [--baselines] [SUITE...]
    python3 -I scripts/p6/seed-then-recall.py --selftest [--out DIR]

Each seeding k is one `hsrun serve --profile prod --mode replay --chat deny --go-bin` per suite: a fresh
cluster, Python seeds the bank exactly as hindsight-system-evals v1.3.0 does (SciFact: `restore_bank`;
a recall case: the import and haystack of `run_case`), then the eval's own recall and grading run against
Python and then against Go on that bank. Query embeddings come from recordings/evals (no upstream).
--selftest is one seeding with Python on both sides; it fails unless both sides score the same.
--baselines writes baselines/go/{scifact,recall-cases}.json. Suites: scifact, recall-cases (default both).
The `--inner` mode runs inside the serve command under the evals venv.
"""

from __future__ import annotations

import argparse
import json
import os
import shutil
import statistics
import subprocess
import sys
import uuid
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
EVALS = ROOT / ".ref-v1.3.0" / "hindsight-system-evals"
SUITES = ("scifact", "recall-cases")
SIDES = ("python", "go")
KEY_METRICS = ["ndcg@10", "map@10", "recall@10", "hit@10", "ndcg@1", "r_precision", "mrr", "mean_retrieved"]
EVAL_ENV = {"HINDSIGHT_EVAL_LLM_PROVIDER": "none", "HINDSIGHT_EVAL_LLM_MODEL": "none"}


# ── inner: runs under the evals venv with HSRUN_API_URL (Python) and HSRUN_GO_API_URL ──────────────────

async def inner(suite: str, result: Path, b_url: str) -> None:
    from hindsight_client import Hindsight

    from hindsight_system_evals import wait_until_settled

    a = Hindsight(base_url=os.environ["HSRUN_API_URL"])
    b = Hindsight(base_url=b_url)
    try:
        sides = await (inner_scifact(a, b, wait_until_settled) if suite == "scifact"
                       else inner_cases(a, b, wait_until_settled))
    finally:
        await a.aclose()
        await b.aclose()
    result.write_text(json.dumps({"suite": suite, "b_url_is_python": b_url == os.environ["HSRUN_API_URL"],
                                  "sides": sides}, indent=1, sort_keys=True) + "\n", encoding="utf-8")


async def inner_scifact(a, b, wait_until_settled) -> dict:
    from hindsight_system_evals.beir import load_beir_slice
    from hindsight_system_evals.retrieval import read_manifest, restore_bank, run_label, run_notes, score
    from hindsight_system_evals.retrieval_metrics import as_record

    async def settle(bank: str) -> None:
        await wait_until_settled(a, bank, timeout=1800.0)

    target = await restore_bank(a, f"syseval-{uuid.uuid4().hex[:10]}", settle)
    sliced = load_beir_slice()
    notes = run_notes(read_manifest())
    return {side: as_record(await score(client, target, sliced), label=run_label(), notes=notes)
            for side, client in zip(SIDES, (a, b))}


class RecallOnly:
    """A client for `run_case` that only recalls: the bank is already seeded through Python."""

    def __init__(self, client) -> None:
        self.client = client
        self.document_transfer = self

    async def aupdate_bank_config(self, *args, **kwargs) -> None:
        pass

    async def import_documents(self, *args, **kwargs) -> None:
        pass

    async def aretain_batch(self, *args, **kwargs) -> None:
        pass

    async def arecall(self, *args, **kwargs):
        return await self.client.arecall(*args, **kwargs)


async def inner_cases(a, b, wait_until_settled) -> dict:
    from hindsight_system_evals.recall_capabilities import CASES, RECORD, run_case

    if RECORD:
        raise SystemExit("HINDSIGHT_EVAL_RECALL_RECORD=1 re-extracts with a model: unset it")

    async def settled(bank: str) -> None:
        await wait_until_settled(a, bank)

    async def nothing(bank: str) -> None:
        pass

    sides: dict = {side: {} for side in SIDES}
    for case in CASES:
        bank = f"syseval-{uuid.uuid4().hex[:10]}"
        for side, client, settle in (("python", a, settled), ("go", RecallOnly(b), nothing)):
            outcome = await run_case(client, bank, settle, case)
            sides[side][case.id] = {"category": case.category, "correct": not outcome.failed,
                                    "reason": "; ".join(outcome.failed) or "ok"}
    return sides


# ── outer: plain python3, drives hsrun serve ─────────────────────────────────────────────────────────

def load(path: Path) -> dict:
    return json.loads(path.read_text(encoding="utf-8"))


def build() -> Path:
    out = subprocess.run([str(ROOT / "scripts" / "harness" / "build.sh")], cwd=ROOT, check=True,
                         capture_output=True, text=True)
    return Path(out.stdout.strip().splitlines()[-1])


def serve(bindir: Path, go_bin: Path, suite: str, d: Path, selftest: bool) -> None:
    py = EVALS / ".venv" / "bin" / "python"
    cmd = [str(bindir / "hsrun"), "serve", "--profile", "prod", "--corpus", "evals", "--session", suite,
           "--mode", "replay", "--chat", "deny", "--go-bin", str(go_bin), "--out", str(d), "--",
           "env", *(f"{k}={v}" for k, v in EVAL_ENV.items()), str(py), "-I", str(Path(__file__).resolve()),
           "--inner", suite, "--result", str(d / "pairs.json")] + (["--b-python"] if selftest else [])
    env = {k: v for k, v in os.environ.items() if k != "OPENROUTER_API_KEY"}
    d.parent.mkdir(parents=True, exist_ok=True)
    with open(d.parent / f"{d.name}.log", "w", encoding="utf-8") as log:
        subprocess.run(cmd, cwd=ROOT, env=env, stdout=log, stderr=subprocess.STDOUT, check=False)


def checks(d: Path) -> dict:
    run = load(d / "run.json")
    return {
        "chat_requests_after_startup": sum(n for s, n in run["chat_requests"].items() if s),
        "misses_in_session": run["misses_by_session"].get(run["session"], 0),
        "startup_misses": run["misses_by_session"].get("", 0),
        "upstream_embeddings": run["proxy"]["usage"].get("embeddings", {}).get("upstream") is not None,
        "exit_code": run["exit_code"],
        "seconds": round(run["seconds"]),
    }


def problems(c: dict, d: Path) -> list[str]:
    bad = [f"{k}={c[k]}" for k in ("chat_requests_after_startup", "misses_in_session", "upstream_embeddings",
                                   "exit_code") if c[k]]
    if not (d / "pairs.json").exists():
        bad.append("no pairs.json")
    return bad


def scifact_row(r: dict) -> dict:
    row = {"queries": r["queries"], "mean_retrieved": r["mean_retrieved"], "mrr": r["mrr_untruncated"],
           "r_precision": r["r_precision"]}
    for metric in ("ndcg", "map", "recall", "precision", "hit", "mrr_at"):
        row[metric] = {k: r[metric][k] for k in sorted(r[metric], key=int)}
    pq = sorted(r["per_query"], key=lambda q: int(q["query_id"]))
    row["per_query"] = {q["query_id"]: {"ndcg_10": q["ndcg_10"], "first_hit_rank": q["first_hit_rank"],
                                        "retrieved": q["retrieved"]} for q in pq}
    return row


def flat(row: dict) -> dict:
    return {"ndcg@10": row["ndcg"]["10"], "map@10": row["map"]["10"], "recall@10": row["recall"]["10"],
            "hit@10": row["hit"]["10"], "ndcg@1": row["ndcg"]["1"], "r_precision": row["r_precision"],
            "mrr": row["mrr"], "mean_retrieved": row["mean_retrieved"]}


def stats(values: list[float]) -> dict:
    return {"min": min(values), "max": max(values), "median": statistics.median(values), "distinct": len(set(values))}


def collect(out: Path, seeds: list[int], suite: str) -> dict:
    rows = []
    for k in seeds:
        d = out / f"seed-{k}" / suite
        pairs = load(d / "pairs.json")["sides"]
        row = {"seed": k, **checks(d)}
        for side in SIDES:
            if suite == "scifact":
                row[side] = scifact_row(pairs[side])
            else:
                cases = dict(sorted(pairs[side].items()))
                row[side] = {"total": len(cases), "correct": sum(c["correct"] for c in cases.values()),
                             "cases": cases}
        rows.append(row)
    summary = {}
    for side in SIDES:
        if suite == "scifact":
            f = [flat(r[side]) for r in rows]
            summary[side] = {"seeds": len(rows), **{m: stats([x[m] for x in f]) for m in KEY_METRICS}}
        else:
            passes = {q: sum(r[side]["cases"][q]["correct"] for r in rows) for q in rows[0][side]["cases"]}
            summary[side] = {"seeds": len(rows), "correct": stats([r[side]["correct"] for r in rows]),
                             "always_pass": sorted(q for q, n in passes.items() if n == len(rows)),
                             "always_fail": sorted(q for q, n in passes.items() if n == 0),
                             "flaky": {q: n for q, n in sorted(passes.items()) if 0 < n < len(rows)}}
    test = {"scifact": "evals/recall/test_recall.py::test_recall_benchmark_beir_scifact",
            "recall-cases": "evals/recall/test_recall.py::test_recall --full"}[suite]
    return {
        "plan": "P6.15a",
        "runner": "scripts/p6/seed-then-recall.py (DV6-06): Python seeds, Python then Go recall the same bank",
        "test": f"{test} (hindsight-system-evals v1.3.0), grading code unchanged",
        "profile": "harness/profiles/prod.env (Go: same env, worker off)",
        "fixtures": f"recordings/evals/{{_startup,{suite}}}/emb (replay, chat denied)",
        "summary": summary,
        "seeds": rows,
    }


def selftest_diff(out: Path, suites: list[str]) -> list[str]:
    bad = []
    for suite in suites:
        sides = load(out / "seed-1" / suite / "pairs.json")["sides"]
        if sides["python"] != sides["go"]:
            if suite == "scifact":
                diff = [q["query_id"] for q, p in zip(sides["python"]["per_query"], sides["go"]["per_query"]) if q != p]
            else:
                diff = [q for q in sides["python"] if sides["python"][q] != sides["go"].get(q)]
            bad.append(f"{suite}: Python against Python differs ({diff[:10]})")
    return bad


def outer(args: argparse.Namespace) -> int:
    suites = args.suites or list(SUITES)
    seeds = [1] if args.selftest else list(range(1, args.seeds + 1))
    out = Path(args.out or ROOT / "runs" / "p6" / ("seed-then-recall-selftest" if args.selftest else "seed-then-recall"))
    if not (EVALS / ".venv" / "bin" / "python").exists():
        print("seed-then-recall: run scripts/harness/setup-evals.sh first", file=sys.stderr)
        return 2
    bindir = build()
    go_bin = Path(args.go_bin).resolve() if args.go_bin else bindir / "hindsight-api"
    bad = []
    for k in seeds:
        for suite in suites:
            d = out / f"seed-{k}" / suite
            if (d / "pairs.json").exists() and not problems(checks(d), d):
                print(f"==> seed {k} {suite}: done before, kept", flush=True)
                continue
            print(f"==> seed {k} {suite}", flush=True)
            serve(bindir, go_bin, suite, d, args.selftest)
            found = problems(checks(d), d) if (d / "run.json").exists() else ["no run.json"]
            bad += [f"seed {k} {suite}: {p} (log {d}.log)" for p in found]
            if not found:
                shutil.rmtree(d / "pgdata", ignore_errors=True)
    if not bad:
        bad = selftest_diff(out, suites) if args.selftest else []
    summary = {"selftest": args.selftest, "problems": bad, "go_bin": str(go_bin)}
    if not bad and not args.selftest:
        for suite in suites:
            doc = collect(out, seeds, suite)
            summary[suite] = doc["summary"]
            (out / f"{suite}.json").write_text(json.dumps(doc, indent=1, sort_keys=True) + "\n", encoding="utf-8")
            if args.baselines:
                dest = ROOT / "baselines" / "go" / f"{suite}.json"
                dest.parent.mkdir(parents=True, exist_ok=True)
                dest.write_text(json.dumps(doc, indent=1, sort_keys=True) + "\n", encoding="utf-8")
                print(f"wrote {dest.relative_to(ROOT)}")
    (out / "summary.json").write_text(json.dumps(summary, indent=1, sort_keys=True) + "\n", encoding="utf-8")
    print(json.dumps(summary, indent=1, sort_keys=True))
    for p in bad:
        print(f"seed-then-recall: {p}", file=sys.stderr)
    return 1 if bad else 0


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("suites", nargs="*", metavar="SUITE")
    ap.add_argument("--seeds", type=int, default=5)
    ap.add_argument("--out")
    ap.add_argument("--go-bin")
    ap.add_argument("--baselines", action="store_true")
    ap.add_argument("--selftest", action="store_true")
    ap.add_argument("--inner", choices=SUITES)
    ap.add_argument("--result")
    ap.add_argument("--b-python", action="store_true")
    args = ap.parse_args()
    if unknown := set(args.suites) - set(SUITES):
        ap.error(f"unknown suites {sorted(unknown)}, want {SUITES}")
    if args.inner:
        import asyncio
        b_url = os.environ["HSRUN_API_URL"] if args.b_python else os.environ["HSRUN_GO_API_URL"]
        asyncio.run(inner(args.inner, Path(args.result), b_url))
        return 0
    return outer(args)


if __name__ == "__main__":
    sys.exit(main())
