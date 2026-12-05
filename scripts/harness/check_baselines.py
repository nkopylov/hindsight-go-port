"""Gate G0.12 (plan phase 0 §5): the phase-0 baselines and check results are recorded.

  python3 -I scripts/harness/check_baselines.py [--checks-dir runs/checks] [--json OUT]

Checks, from the repository root:
  - every baseline file exists and has its required keys (the "schema" is the key list in BASELINES plus the
    per-file rules below); the numbers themselves are statistics, not thresholds;
  - docs/research/18-phase0-checks.md has a result for every check id the plan defines (C1-C10, C14, C17, C19,
    C20, C22-C24; the plan defines no C11-C13, C15, C16, C18, C21) and the "Дельта v1.3.0..47831d5" section;
  - with --checks-dir: every runs/checks/<ID>/result.json with expected=false is named in docs/deviations.md or
    in the plan's Appendix A ("Решения к пересмотру").
Reduced scopes (budget) are reported as notes, not failures. Exit 1 on any failure.
"""

import argparse
import json
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
BASE = ROOT / "baselines" / "python-1.3.0"
CHECK_IDS = ["C1", "C2", "C3", "C4", "C5", "C6", "C7", "C8", "C9", "C10", "C14", "C17", "C19", "C20", "C22",
             "C23", "C24"]
BASELINES = {
    "systest.json": ["collected_expected", "tests", "runs"],
    "scifact.json": ["runs", "summary", "variants"],
    "recall-cases.json": ["runs", "summary", "variants"],
    "amb-cost-estimate.json": ["amb_sha", "scopes", "prices_per_m_usd"],
    "amb-locomo.json": ["amb_sha", "overall", "scope", "runs"],
    "amb-longmemeval.json": ["amb_sha", "overall", "scope", "runs"],
    "prodmode-recall-variance.json": ["overlap", "quantiles", "proposed_threshold"],
    "prodmode-e2e-variance.json": ["runs", "pairs", "corpora"],
    "recording-cost.json": ["pilot", "final"],
}


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--checks-dir", type=Path)
    ap.add_argument("--json", type=Path)
    a = ap.parse_args()
    fails: list[str] = []
    notes: list[str] = []
    files: dict[str, str] = {}
    for name, keys in BASELINES.items():
        p = BASE / name
        try:
            d = json.loads(p.read_text())
        except (OSError, ValueError) as e:
            fails.append(f"{name}: {e}")
            files[name] = "missing or invalid"
            continue
        missing = [k for k in keys if k not in d]
        if missing:
            fails.append(f"{name}: missing keys {missing}")
        files[name] = "ok" if not missing else "schema"
        if name == "systest.json" and not missing:
            if len(d["tests"]) != d["collected_expected"]:
                fails.append(f"systest.json: {len(d['tests'])} tests, collected_expected {d['collected_expected']}")
        if name == "scifact.json" and not missing:
            n = sum(1 for r in d["runs"] if r.get("variant") == "prod")
            if n < 5:
                fails.append(f"scifact.json: {n} prod runs, need >= 5")
        if "scope" in keys and not missing and "reduced" in str(d["scope"]):
            notes.append(f"{name}: scope reduced: {d['scope']}")
    notes_md = (ROOT / "docs" / "research" / "18-phase0-checks.md").read_text()
    for cid in CHECK_IDS:
        if not re.search(rf"\b{cid}\b", notes_md):
            fails.append(f"18-phase0-checks.md: no result for {cid}")
    if "Дельта v1.3.0..47831d5" not in notes_md:
        fails.append("18-phase0-checks.md: no section 'Дельта v1.3.0..47831d5'")
    unexpected: dict[str, str] = {}
    if a.checks_dir and a.checks_dir.is_dir():
        devs = (ROOT / "docs" / "deviations.md").read_text()
        plan = (ROOT / "docs" / "plan" / "phase-0-harness.md").read_text()
        appendix = plan.split("## Приложение A", 1)[-1]
        for f in sorted(a.checks_dir.glob("*/result.json")):
            r = json.loads(f.read_text())
            if r.get("expected") is False:
                cid = r.get("id", f.parent.name)
                where = [w for w, txt in (("deviations.md", devs), ("Appendix A", appendix))
                         if re.search(rf"\b{cid}\b", txt)]
                unexpected[cid] = ", ".join(where) or "nowhere"
                if not where:
                    fails.append(f"{cid}: unexpected result with no row in deviations.md or Appendix A")
    elif a.checks_dir:
        notes.append(f"{a.checks_dir}: not found, unexpected-result rows not checked")
    out = {"ok": not fails, "failures": fails, "notes": notes, "files": files, "check_ids": CHECK_IDS,
           "unexpected_checks": unexpected}
    text = json.dumps(out, indent=2, sort_keys=True, ensure_ascii=False) + "\n"
    if a.json:
        a.json.write_text(text)
    sys.stdout.write(text)
    return 0 if not fails else 1


if __name__ == "__main__":
    sys.exit(main())
