"""G5.9 over system-test runs: fails on an invariant violation that Python does not show at the same test.

    python3 -I scripts/p5/systest_invariants.py runs/systest/<label>-<n>.invariants.jsonl [...]

The accepted rows are scripts/p5/invariants-python.accepted.tsv (invariant, test regex, deviation row).
"""

import json
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]

rows = [line.split("\t") for line in (ROOT / "scripts/p5/invariants-python.accepted.tsv").read_text().splitlines()
        if line.strip() and not line.startswith("#")]
deviations = (ROOT / "docs/deviations.md").read_text(encoding="utf-8")
bad = [f"no row {r[2]} in docs/deviations.md" for r in rows if f"| {r[2]} |" not in deviations]
accepted = 0
for path in sys.argv[1:]:
    for line in Path(path).read_text(encoding="utf-8").splitlines():
        if not line.strip():
            continue
        r = json.loads(line)
        name = r["violation"].get("name") if isinstance(r["violation"], dict) else None
        if any(name == a[0] and re.search(a[1], r["test"]) for a in rows):
            accepted += 1
        else:
            bad.append(f"{path}: {r['test']}: {name or r['violation']}")
for b in bad:
    print(f"systest-invariants: {b}")
print(f"systest-invariants: {accepted} violation(s) of accepted rows, {len(bad)} other")
sys.exit(1 if bad else 0)
