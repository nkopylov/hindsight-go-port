"""Refpatch proof (plan P0.21, gate G0.10): each reference patch is load-bearing under a deterministic perturbation.

  python3 -I scripts/harness/refpatch_proof.py --patch 01=S13,S14,... [--patch 02=...] [--out runs/refpatch-proof]
      [--venv runs/refpatch-proof/venv-ref] [--recordings recordings/pilot]

The proof runs on a clone of .venv-ref (`cp -cR`, made if missing); the shared .venv-ref is never touched. For
each patch NN, "without" (refpatch apply --without NN) and "with" (all patches), it runs every scenario once
unperturbed and once under each perturbation (`hsrun run --permute-insert-order reverse`,
`--python-hash-seed 1`, `--reverse-unordered spreading,obs-sources`) on exact-mock (with --recordings: a replay of those recordings on the exact profile),
compares each perturbed run with the unperturbed one (`hsrun compare`) and writes <out>/report.json (one entry
per patch). A comparison is red on any `hsrun compare` difference: `hsdump diff`, per-step request multisets,
normalised responses (the H6 criterion), webhooks, statuses or misses. A scenario may be a corpus name or a
file (harness/refpatch/proof/*.yaml). The patch is proven if every scenario is red
without it under some perturbation and green with it under all of them. All patches are applied to the clone
again at the end, whatever happens.
"""

import argparse
import json
import os
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
PERTURBATIONS = {
    "insert-reverse": ["--permute-insert-order", "reverse"],
    "hashseed-1": ["--python-hash-seed", "1"],
    "unordered-reverse": ["--reverse-unordered", "spreading,obs-sources"],
}
COUNTED = {"dump", "requests", "request", "response", "webhooks", "misses", "status", "steps", "run"}
SHARED_VENV = ROOT / ".venv-ref"


def sh(cmd: list[str], log: Path, check: bool = True, env: dict | None = None) -> int:
    with log.open("a") as f:
        f.write("$ " + " ".join(cmd) + "\n")
        f.flush()
        rc = subprocess.run(cmd, cwd=ROOT, stdout=f, stderr=subprocess.STDOUT,
                            env=None if env is None else os.environ | env).returncode
    if check and rc != 0:
        raise SystemExit(f"{' '.join(cmd)}: exit {rc} (see {log})")
    return rc


def summarize(report: dict) -> dict:
    pair = report["pairs"][0]
    kinds: dict[str, int] = {}
    tables: set[str] = set()
    for d in pair.get("diffs") or []:
        kinds[d["what"]] = kinds.get(d["what"], 0) + 1
        if d["what"] == "dump":
            for line in d["lines"]:
                if ": " in line and ("changed" in line or "only in" in line) and not line.startswith(" "):
                    tables.add(line.split(":", 1)[0])
    red = any(k in COUNTED for k in kinds) or report.get("misses", 0) > 0
    return {"red": red, "diff_kinds": dict(sorted(kinds.items())), "dump_tables": sorted(tables),
            "misses": report.get("misses", 0)}


def refpatch(venv: Path, log: Path, *args: str) -> None:
    sh([str(venv / "bin" / "python"), "-I", "scripts/harness/refenv.py", "refpatch", "apply", *args], log)


def prove(nn: str, scenarios: list[str], out: Path, hsrun: str, venv: Path, log: Path, profile: list[str]) -> dict:
    patch = next(p.name for p in sorted((ROOT / "harness" / "refpatch").glob(f"{nn}-*.patch")))
    result: dict = {"patch": patch, "scenarios": scenarios, "variants": {}}
    env = {"HSRUN_REF_PY": str(venv / "bin" / "python")}
    for variant in ("without", "with"):
        refpatch(venv, log, *(["--without", nn] if variant == "without" else []))
        vdir = out / patch.removesuffix(".patch") / variant
        for name, extra in [("base", [])] + list(PERTURBATIONS.items()):
            sh([hsrun, "run", *profile, "--drop-pgdata", "--scenario", ",".join(scenarios),
                "--out", str(vdir / name)] + list(extra), log, check=False, env=env)
        per: dict = {}
        for rd in sorted((vdir / "base").iterdir()):
            if not rd.is_dir() or not (rd / "run.json").exists():
                continue
            per[rd.name] = {}
            for name in PERTURBATIONS:
                rep = vdir / f"compare-{rd.name}-{name}.json"
                sh([hsrun, "compare", "--out", str(rep), str(rd), str(vdir / name / rd.name)], log, check=False)
                per[rd.name][name] = summarize(json.loads(rep.read_text()))
        result["variants"][variant] = per
    verdict = {}
    for sc, with_ in result["variants"]["with"].items():
        without = result["variants"]["without"].get(sc, {})
        verdict[sc] = {"red_without": any(v["red"] for v in without.values()),
                       "green_with": not any(v["red"] for v in with_.values())}
    result["verdict"] = verdict
    result["proven"] = bool(verdict) and all(v["red_without"] and v["green_with"] for v in verdict.values())
    return result


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--patch", action="append", required=True, help="NN=S13,S14,... (NN of harness/refpatch/NN-*.patch)")
    ap.add_argument("--out", default="runs/refpatch-proof")
    ap.add_argument("--hsrun", default="")
    ap.add_argument("--venv", default="", help="reference venv clone (default <out>/venv-ref, cloned from .venv-ref)")
    ap.add_argument("--recordings", default="",
                    help="replay these recordings on the exact profile instead of running exact-mock (no upstream)")
    a = ap.parse_args()
    profile = ["--profile", "exact-mock"]
    if a.recordings:
        profile = ["--profile", "exact", "--mode", "replay", "--recordings", a.recordings]
    out = (ROOT / a.out).resolve()
    out.mkdir(parents=True, exist_ok=True)
    log = out / "proof.log"
    venv = (ROOT / a.venv).resolve() if a.venv else out / "venv-ref"
    if venv == SHARED_VENV.resolve():
        raise SystemExit("--venv: the proof reverts patches; use a clone, never the shared .venv-ref")
    if not venv.exists():
        sh(["cp", "-cR" if sys.platform == "darwin" else "-a", str(SHARED_VENV), str(venv)], log)
    hsrun = a.hsrun or str(out / "hsrun")
    if not a.hsrun:
        sh(["go", "build", "-o", hsrun, "./cmd/hsrun"], log)
    report: dict = {"perturbations": PERTURBATIONS, "profile": profile,
                    "criterion": "red = any hsrun compare difference vs the unperturbed run: hsdump diff, request "
                                 "multiset, normalised response, webhook, status or miss",
                    "patches": []}
    try:
        for spec in a.patch:
            nn, scen = spec.split("=", 1)
            report["patches"].append(
                prove(nn, [x.strip() for x in scen.split(",") if x.strip()], out, hsrun, venv, log, profile))
    finally:
        refpatch(venv, log)
    report["proven"] = all(p["proven"] for p in report["patches"])
    (out / "report.json").write_text(json.dumps(report, indent=2, sort_keys=True) + "\n")
    print(json.dumps({p["patch"]: p["verdict"] for p in report["patches"]} | {"proven": report["proven"]},
                     indent=2, sort_keys=True))
    return 0 if report["proven"] else 1


if __name__ == "__main__":
    sys.exit(main())
