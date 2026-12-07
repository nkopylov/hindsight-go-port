#!/bin/sh
# P0.19b H5: one replay of every recorded scenario on a fresh DB (patched shared .venv-ref, no upstream, no key),
# then hsrun compare of the record run (runs/p019b/rec/final-*/<scenario>) against the replay, per scenario.
# Summary with misses, hallucinated ids, errors and diff kinds in <out>/summary.json.
#   final-replay.sh [--out runs/p019b/replay] S10 S11 ... | corpus/private/family/rebuild.yaml
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
unset OPENROUTER_API_KEY || true
hsrun=${HSRUN_BIN:-runs/p019b/bin/hsrun}
out=runs/p019b/replay
if [ "${1:-}" = --out ]; then
	out=$2
	shift 2
fi
list=$(echo "$@" | tr ' ' ',')
/bin/rm -rf "$out"
"$hsrun" run --profile exact --mode replay --recordings recordings --drop-pgdata --scenario "$list" \
	--out "$out/run" >"$out.log" 2>&1 || true
mkdir -p "$out/compare"
for d in "$out"/run/*/; do
	name=$(basename "$d")
	rec=$(find runs/p019b/rec -mindepth 2 -maxdepth 2 -type d -name "$name" | head -1)
	[ -n "$rec" ] || continue
	"$hsrun" compare --out "$out/compare/$name.json" "$rec" "$d" >/dev/null 2>&1 || true
done
python3 -I - "$out" <<'EOF'
import json, glob, os, sys
from collections import Counter
out_dir = sys.argv[1]
out = {}
for f in sorted(glob.glob(f"{out_dir}/run/*/run.json")):
    rf = json.load(open(f))
    name = rf["scenario"]
    cmp_path = f"{out_dir}/compare/{os.path.basename(os.path.dirname(f))}.json"
    cmp = json.load(open(cmp_path)) if os.path.exists(cmp_path) else None
    misses = Counter()
    mf = os.path.join(os.path.dirname(f), "misses.jsonl")
    if os.path.exists(mf):
        for ln in open(mf):
            if ln.strip():
                m = json.loads(ln)
                misses[f"{m['endpoint']}:{m['type']}"] += 1
    diffs = [d for pr in (cmp or {}).get("pairs") or [] for d in pr.get("diffs") or []]
    out[name] = {
        "error": rf.get("error") or None,
        "misses": rf.get("misses", 0),
        "miss_types": dict(sorted(misses.items())),
        "hallucinated_ids": (rf.get("proxy") or {}).get("hallucinated_ids") or 0,
        "compared": cmp is not None,
        "identical": cmp["identical"] if cmp else None,
        "diffs": dict(sorted(Counter(d["what"] for d in diffs).items())),
        "diff_steps": sorted({f'{d["what"]}:{d["step"]}' for d in diffs}),
    }
tot = {"scenarios": len(out), "with_misses": sum(1 for v in out.values() if v["misses"]),
       "misses": sum(v["misses"] for v in out.values()),
       "hallucinated_ids": sum(v["hallucinated_ids"] for v in out.values()),
       "errors": sum(1 for v in out.values() if v["error"]),
       "not_compared": sum(1 for v in out.values() if not v["compared"]),
       "identical": sum(1 for v in out.values() if v["identical"])}
json.dump({"total": tot, "scenarios": out}, open(f"{out_dir}/summary.json", "w"), indent=2, sort_keys=True)
print(json.dumps(tot))
sys.exit(0 if tot["identical"] == tot["scenarios"] and not tot["misses"] and not tot["hallucinated_ids"] else 1)
EOF
