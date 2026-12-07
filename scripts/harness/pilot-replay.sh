#!/bin/sh
# P0.19a: one replay of every recorded pilot scenario on a fresh DB (no upstream, no key), then
# hsrun compare record vs replay per scenario; summary in runs/pilot/replay/summary.json.
#   pilot-replay.sh S10 S11 ...
# Needs HSRUN_REF_PY (the same unpatched venv copy the recording used).
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
: "${HSRUN_REF_PY:?unpatched reference python (runs/pilot/venv-ref/bin/python)}"
hsrun=${HSRUN_BIN:-runs/pilot/bin/hsrun}
unset OPENROUTER_API_KEY || true
list=$(echo "$@" | tr ' ' ',')
"$hsrun" run --profile exact --mode replay --recordings recordings/pilot --scenario "$list" \
	--out runs/pilot/replay/run || true
mkdir -p runs/pilot/replay/compare
for d in runs/pilot/replay/run/*/; do
	name=$(basename "$d")
	rec=$(ls -d runs/pilot/rec/pilot-*/"$name" 2>/dev/null | head -1)
	[ -n "$rec" ] || continue
	"$hsrun" compare --out "runs/pilot/replay/compare/$name.json" "$rec" "$d" >/dev/null 2>&1 || true
done
python3 -I - <<'EOF'
import json, glob, os
from collections import Counter
out = {}
for f in sorted(glob.glob("runs/pilot/replay/run/*/run.json")):
    rf = json.load(open(f))
    name = rf["scenario"]
    cmp_path = f"runs/pilot/replay/compare/{os.path.basename(os.path.dirname(f))}.json"
    cmp = json.load(open(cmp_path)) if os.path.exists(cmp_path) else None
    misses = Counter()
    mf = os.path.join(os.path.dirname(f), "misses.jsonl")
    if os.path.exists(mf):
        for ln in open(mf):
            if ln.strip():
                m = json.loads(ln)
                misses[f"{m['endpoint']}:{m['type']}"] += 1
    out[name] = {
        "error": rf.get("error") or None,
        "misses": rf.get("misses", 0),
        "miss_types": dict(sorted(misses.items())),
        "identical": cmp["identical"] if cmp else None,
        "diffs": dict(sorted(Counter(d["what"] for pr in (cmp or {}).get("pairs") or []
                                     for d in pr.get("diffs") or []).items())),
        "diff_steps": sorted({f'{d["what"]}:{d["step"]}' for pr in (cmp or {}).get("pairs") or []
                              for d in pr.get("diffs") or []}),
    }
tot = {"scenarios": len(out), "with_misses": sum(1 for v in out.values() if v["misses"]),
       "misses": sum(v["misses"] for v in out.values()),
       "errors": sum(1 for v in out.values() if v["error"]),
       "identical": sum(1 for v in out.values() if v["identical"])}
json.dump({"total": tot, "scenarios": out}, open("runs/pilot/replay/summary.json", "w"), indent=2)
print(json.dumps(tot))
EOF
