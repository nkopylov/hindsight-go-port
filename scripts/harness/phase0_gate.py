"""Summaries for scripts/harness/phase0-gate.sh (plan phase 0 §5, G0.1-G0.13). Reads only what the gate wrote.

  phase0_gate.py records BASE CLONE HSRUN --record-dirs D1:D2   hsrun compare record run vs each replay under BASE/run
  phase0_gate.py pass    PASS_DIR CLONE [--proof REPORT]          PASS_DIR/gate-summary.json
  phase0_gate.py final   GATE_DIR [--linux SUMMARY]               GATE_DIR/gate-summary.json (G0.13 over the passes)

Status per gate: green | red | incomplete (a required input is missing; the reason says which) | not_run.
"""

import argparse
import hashlib
import json
import os
import re
import subprocess
import sys
from collections import Counter
from pathlib import Path

ALL = [f"G0.{i}" for i in range(1, 13)]
ARTIFACTS = ["prompts/manifest.lock.json", "testdata/prompts/golden", "testdata/schemas", "testdata/mcp"]


def rc_of(p: Path, name: str):
    f = p / f"{name}.rc"
    return int(f.read_text().strip()) if f.exists() else None


def tail(p: Path, n: int = 3) -> list[str]:
    if not p.exists():
        return []
    return [ln for ln in p.read_text(errors="replace").splitlines() if ln.strip()][-n:]


def simple(p: Path, names: list[str], what: str) -> dict:
    rcs = {n: rc_of(p, n) for n in names}
    if all(v is None for v in rcs.values()):
        return {"status": "not_run", "reason": "not selected"}
    st = "green" if all(v == 0 for v in rcs.values()) else "red"
    return {"status": st, "what": what, "rc": rcs, "log_tail": {n: tail(p / f"{n}.log") for n in names}}


def session_keys(f: Path) -> Counter:
    c: Counter = Counter()
    if f.exists():
        for ln in f.read_text().splitlines():
            if ln.strip():
                m = json.loads(ln)
                c[(m.get("step"), m.get("endpoint"), m.get("key"), m.get("occurrence"))] += 1
    return c


def run_dirs(base: Path) -> list[Path]:
    return sorted(d.parent for d in base.rglob("run.json") if (d.parent / "final-dump").exists()
                  or (d.parent / "steps").exists())


def load(f: Path) -> dict:
    try:
        return json.loads(f.read_text())
    except (OSError, ValueError):
        return {}


def recording_dir(clone: Path, rf: dict) -> Path:
    return clone / "recordings" / rf.get("corpus", "") / rf.get("scenario", "")


def find_record(name: str, rec_session: Path, record_dirs: list[Path]) -> Path | None:
    if not rec_session.exists():
        return None
    want = rec_session.read_bytes()
    for base in record_dirs:
        if not base.is_dir():
            continue
        for s in sorted(base.rglob(f"{name}/session.jsonl")):
            if s.read_bytes() == want and load(s.parent / "run.json").get("mode") == "record":
                return s.parent
    return None


def g08(p: Path, clone: Path) -> dict:
    base = p / "g08"
    if not base.is_dir():
        return {"status": "not_run", "reason": "not selected"}
    per = {}
    for d in run_dirs(base / "run"):
        rf = load(d / "run.json")
        name = rf.get("scenario", d.name)
        rec = recording_dir(clone, rf)
        same_requests = session_keys(d / "session.jsonl") == session_keys(rec / "session.jsonl")
        cmp = load(base / "compare" / f"{name}.json")
        rec_dir = (base / "compare" / f"{name}.record").read_text().strip() \
            if (base / "compare" / f"{name}.record").exists() else ""
        per[name] = {
            "error": rf.get("error") or None,
            "misses": rf.get("misses", 0),
            "hallucinated_ids": (rf.get("proxy") or {}).get("hallucinated_ids") or 0,
            "requests_equal_recording": same_requests,
            "record_run": rec_dir or None,
            "record_compare_identical": cmp.get("identical") if cmp else None,
            "record_compare_diffs": sorted(Counter(df["what"] for pr in cmp.get("pairs") or []
                                                   for df in pr.get("diffs") or []).items()) if cmp else None,
        }
    red = sorted(n for n, v in per.items() if v["error"] or v["misses"] or v["hallucinated_ids"]
                 or not v["requests_equal_recording"] or v["record_compare_identical"] is False)
    no_rec = sorted(n for n, v in per.items() if v["record_compare_identical"] is None)
    out = {"scenarios": len(per), "red": red, "without_record_run": no_rec,
           "misses": sum(v["misses"] for v in per.values()), "per_scenario": per}
    if not per:
        out.update(status="red", reason="no replay ran")
    elif red:
        out["status"] = "red"
    elif no_rec:
        out.update(status="incomplete",
                   reason="no record run whose session.jsonl equals the committed recording: dump/response "
                          "comparison record vs replay not possible for " + ",".join(no_rec))
    else:
        out["status"] = "green"
    return out


def g09(p: Path, sub: str = "g09") -> dict:
    rep = load(p / sub / "report.json")
    if not rep:
        return {"status": "not_run" if not (p / sub).exists() else "red", "reason": "no report.json"}
    by = rep.get("by_scenario") or {}
    diff = {k: v for k, v in by.items() if v.get("identical") != v.get("pairs") or v.get("miss_runs")}
    return {"status": "green" if rep.get("identical") else "red", "runs": len(rep.get("runs") or []),
            "pairs": len(rep.get("pairs") or []), "misses": rep.get("misses"), "errors": len(rep.get("errors") or []),
            "scenarios": len(by), "scenarios_with_diffs": diff}


def g10(p: Path, clone: Path, proof: Path | None) -> dict:
    h7 = load(p / "g10-h7" / "report.json")
    reasons = rc_of(p, "g10-reasons")
    if not h7 and reasons is None:
        return {"status": "not_run", "reason": "not selected"}
    h7_ok = bool(h7) and h7.get("identical") is not None
    conclusion = None
    if h7:
        conclusion = ("delay not needed for S13,S14 (5 runs at 0 ms identical, 0 misses)" if h7.get("identical")
                      else "delay needed: 5 runs at 0 ms differ or miss")
    patches = sorted(x.name for x in (clone / "harness" / "refpatch").glob("[0-9][0-9]-*.patch"))
    pr = load(proof) if proof else {}
    proven = {e["patch"]: e.get("proven") for e in pr.get("patches") or []}
    proof_ok = bool(pr) and pr.get("proven") is True and sorted(proven) == patches and all(proven.values())
    out = {"h7_conclusion": conclusion, "h7_runs": len(h7.get("runs") or []), "reasons_rc": reasons,
           "proof_report": str(proof) if proof else None, "patches": patches, "proven": proven}
    if not pr:
        out.update(status="incomplete", reason="no refpatch proof report")
    elif h7_ok and reasons == 0 and proof_ok:
        out["status"] = "green"
    else:
        out["status"] = "red"
    return out


def g11(p: Path) -> dict:
    runs = run_dirs(p / "g08" / "run") + run_dirs(p / "g09")
    if not runs:
        return {"status": "not_run", "reason": "no scenario runs"}
    viol: Counter = Counter()
    missing = []
    for d in runs:
        files = sorted((d / "steps").glob("*invariants*/invariants.json"))
        if not files:
            missing.append(str(d.relative_to(p)))
            continue
        for f in files:
            for r in load(f).get("results") or []:
                if r.get("severity") == "gate" and r.get("rows"):
                    viol[r["name"]] += r["rows"]
    st = "green" if not viol and not missing else "red"
    return {"status": st, "scenario_runs": len(runs), "runs_without_invariants": missing[:20],
            "runs_without_invariants_count": len(missing), "violations": dict(sorted(viol.items()))}


def g01(p: Path) -> dict:
    out = simple(p, ["g01-test", "g01-fuzz"], "go test ./internal/clock/... ./internal/harness/... ./cmd/...; "
                 "FuzzEmbeddingRebatch 60s")
    return out


def g05(p: Path) -> dict:
    out = simple(p, ["g05"], "render_goldens.py --check")
    m = re.search(r"(\d+)\s+(?:cases|golden)", "\n".join(tail(p / "g05.log", 20)))
    if m:
        out["cases"] = int(m.group(1))
        if out["status"] == "green" and out["cases"] < 380:
            out.update(status="red", reason="fewer than 380 cases")
    return out


def artifacts_sha(clone: Path) -> dict:
    res = {}
    for a in ARTIFACTS:
        p = clone / a
        files = [p] if p.is_file() else sorted(x for x in p.rglob("*") if x.is_file())
        h = hashlib.sha256()
        for f in files:
            h.update(str(f.relative_to(clone)).encode() + b"\0" + hashlib.sha256(f.read_bytes()).digest())
        res[a] = {"files": len(files), "sha256": h.hexdigest()}
    return res


def private(p: Path, clone: Path) -> dict | None:
    if not (p / "private").exists():
        return None
    h5 = p / "private" / "g08"
    rf = load(next(iter(sorted(h5.rglob("run.json"))), Path("/nonexistent")))
    rec = recording_dir(clone, rf) if rf else None
    h6 = g09(p / "private", "g09")
    out = {"g08": {"misses": rf.get("misses"), "error": rf.get("error") or None,
                   "hallucinated_ids": (rf.get("proxy") or {}).get("hallucinated_ids") or 0,
                   "requests_equal_recording": bool(rec) and session_keys(h5 / rf.get("scenario", "") /
                                                                          "session.jsonl")
                   == session_keys(rec / "session.jsonl"),
                   "record_run": None} if rf else {"status": "red", "reason": "no run"},
           "g09": h6}
    g = out["g08"]
    if rf:
        g["status"] = "red" if g["misses"] or g["error"] or g["hallucinated_ids"] or not g[
            "requests_equal_recording"] else "incomplete"
        if g["status"] == "incomplete":
            g["reason"] = "no record run dir for the private recording: dump/response comparison not possible"
    inv = g11_private(p / "private")
    out["g11"] = inv
    return out


def g11_private(p: Path) -> dict:
    q = Path(p)
    runs = run_dirs(q / "g08") + run_dirs(q / "g09")
    viol: Counter = Counter()
    missing = 0
    for d in runs:
        files = sorted((d / "steps").glob("*invariants*/invariants.json"))
        missing += not files
        for f in files:
            for r in load(f).get("results") or []:
                if r.get("severity") == "gate" and r.get("rows"):
                    viol[r["name"]] += r["rows"]
    return {"status": "green" if runs and not viol and not missing else "red", "scenario_runs": len(runs),
            "runs_without_invariants": missing, "violations": dict(viol)}


def cmd_records(a) -> int:
    base, clone = Path(a.base), Path(a.clone)
    dirs = [Path(x) for x in a.record_dirs.split(":") if x]
    (base / "compare").mkdir(parents=True, exist_ok=True)
    for d in run_dirs(base / "run"):
        rf = load(d / "run.json")
        name = rf.get("scenario", d.name)
        rec = find_record(name, recording_dir(clone, rf) / "session.jsonl", dirs)
        if rec is None:
            continue
        (base / "compare" / f"{name}.record").write_text(str(rec) + "\n")
        subprocess.run([a.hsrun, "compare", "--out", str(base / "compare" / f"{name}.json"), str(rec), str(d)],
                       cwd=clone, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    return 0


def cmd_pass(a) -> int:
    p, clone = Path(a.pass_dir), Path(a.clone)
    proof = Path(a.proof) if a.proof else None
    s = {
        "G0.1": g01(p),
        "G0.2": simple(p, ["g02"], "hsrun check-clock --profile exact --server python (this host)"),
        "G0.3": simple(p, ["g03"], "doctor.sh vs harness/ref/doctor.expected.json"),
        "G0.4": simple(p, ["g04"], "extract.py --check --steps systest steps.py"),
        "G0.5": g05(p),
        "G0.6": simple(p, ["g06"], "dump_schemas.py --check"),
        "G0.7": simple(p, ["g07-selftest", "g07-go"], "pyoracle selftest; go test ./internal/harness/oracle"),
        "G0.8": g08(p, clone),
        "G0.9": g09(p),
        "G0.10": g10(p, clone, proof),
        "G0.11": g11(p),
        "G0.12": simple(p, ["g12"], "check-baselines.sh"),
    }
    b = load(p / "g12.json")
    if b:
        s["G0.12"]["failures"] = b.get("failures")
        s["G0.12"]["notes"] = b.get("notes")
    priv = private(p, clone)
    if priv:
        s["private"] = priv
    s["artifacts"] = artifacts_sha(clone)
    s["host"] = {"platform": sys.platform, "machine": os.uname().machine}
    (p / "gate-summary.json").write_text(json.dumps(s, indent=2, sort_keys=True, ensure_ascii=False) + "\n")
    print(json.dumps({g: s[g]["status"] for g in ALL}, indent=1))
    return 0


def cmd_final(a) -> int:
    gate = Path(a.gate_dir)
    passes = sorted(gate.glob("pass-*/gate-summary.json"))
    sums = [load(f) for f in passes]
    out: dict = {"commit": (gate / "commit.txt").read_text().strip() if (gate / "commit.txt").exists() else None,
                 "passes": [str(f.parent.name) for f in passes]}
    gates = {}
    for g in ALL:
        sts = [s.get(g, {}).get("status", "not_run") for s in sums]
        if all(x == "green" for x in sts):
            st = "green"
        elif "red" in sts:
            st = "red"
        elif "incomplete" in sts:
            st = "incomplete"
        else:
            st = "not_run"
        gates[g] = {"status": st, "per_pass": sts}
    if len(sums) >= 2:
        gates["G0.13"] = g13(gate, sums)
    else:
        gates["G0.13"] = {"status": "not_run", "reason": "one pass only (run with --twice)"}
    if any("private" in s for s in sums):
        out["private"] = [s.get("private") for s in sums]
    if a.linux:
        out["linux"] = load(Path(a.linux)) or {"status": "not_run", "reason": f"{a.linux} unreadable"}
    out["gates"] = gates
    out["ok"] = all(v["status"] == "green" for v in gates.values())
    (gate / "gate-summary.json").write_text(json.dumps(out, indent=2, sort_keys=True, ensure_ascii=False) + "\n")
    print(json.dumps({k: v["status"] for k, v in gates.items()}, indent=1))
    return 0 if out["ok"] else 1


def g13(gate: Path, sums: list[dict]) -> dict:
    a, b = sums[0], sums[1]
    cmp_dir = gate / "g13"
    per = {}
    for f in sorted(cmp_dir.glob("*.json")):
        r = load(f)
        per[f.stem] = {"identical": r.get("identical"),
                       "diffs": sorted(Counter(d["what"] for pr in r.get("pairs") or []
                                               for d in pr.get("diffs") or []).items())}
    misses = [s.get("G0.8", {}).get("misses") for s in sums]
    inv = [s.get("G0.11", {}).get("violations") for s in sums]
    art_equal = a.get("artifacts") == b.get("artifacts")
    dumps_equal = bool(per) and all(v["identical"] for v in per.values())
    status = "green" if dumps_equal and misses[0] == misses[1] == 0 and inv[0] == inv[1] == {} and art_equal \
        else "red"
    return {"status": status, "scenarios_compared": len(per),
            "scenarios_different": sorted(k for k, v in per.items() if not v["identical"]),
            "per_scenario": per, "misses_per_pass": misses, "invariant_violations_per_pass": inv,
            "misses_equal": misses[0] == misses[1], "invariants_equal": inv[0] == inv[1],
            "artifacts_equal": art_equal, "artifacts": a.get("artifacts")}


def main() -> int:
    ap = argparse.ArgumentParser()
    sub = ap.add_subparsers(dest="cmd", required=True)
    p1 = sub.add_parser("pass")
    p1.add_argument("pass_dir")
    p1.add_argument("clone")
    p1.add_argument("--proof", default="")
    p0 = sub.add_parser("records")
    p0.add_argument("base")
    p0.add_argument("clone")
    p0.add_argument("hsrun")
    p0.add_argument("--record-dirs", default="")
    p2 = sub.add_parser("final")
    p2.add_argument("gate_dir")
    p2.add_argument("--linux", default="")
    a = ap.parse_args()
    return {"records": cmd_records, "pass": cmd_pass, "final": cmd_final}[a.cmd](a)


if __name__ == "__main__":
    sys.exit(main())
