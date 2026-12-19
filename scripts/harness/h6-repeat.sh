#!/bin/sh
# P0.21: H6 as `hsrun repeat --runs N` over every scenario, sharded by scenario into parallel hsrun processes,
# then one merged <out>/report.json (pairs per scenario plus each run's replay misses). pgdata is dropped after
# each run's dump. Default: exact-mock; --recordings DIR replays DIR on the exact profile. No upstream, no key.
#   h6-repeat.sh [--runs 10] [--jobs 6] [--out runs/h6-mock] [--scenario S10,S11,...] [--recordings DIR]
# HSRUN_BIN (default: build ./cmd/hsrun into <out>/hsrun) and HSRUN_REF_PY pass through.
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
unset OPENROUTER_API_KEY || true
runs=10 jobs=6 out=runs/h6-mock recordings=
all=S10,S11,S12,S13,S14,S15a,S15b,S16,S17,S18,S19,S20,S21a,S21b,S21c,S21d,S21e,S21f,S21g,S21h,S21i,S21j,S21k,S21l,S21m,S21n,S21o,S21p,S21q,S30,L01
while [ $# -gt 0 ]; do
	case $1 in
	--runs) runs=$2 ;;
	--jobs) jobs=$2 ;;
	--out) out=$2 ;;
	--scenario) all=$2 ;;
	--recordings) recordings=$2 ;;
	*) echo "usage: $0 [--runs N] [--jobs N] [--out DIR] [--scenario LIST] [--recordings DIR]" >&2; exit 2 ;;
	esac
	shift 2
done
profile="--profile exact-mock"
[ -z "$recordings" ] || profile="--profile exact --mode replay --recordings $recordings"
/bin/rm -rf "$out"
mkdir -p "$out"
hsrun=${HSRUN_BIN:-}
if [ -z "$hsrun" ]; then
	hsrun=$out/hsrun
	go build -o "$hsrun" ./cmd/hsrun
fi

# Round-robin shards keep the long scenarios (S13, S21a, L01) apart.
pids=""
k=0
while [ $k -lt "$jobs" ]; do
	shard=$(echo "$all" | tr ',' '\n' | awk -v k=$k -v n="$jobs" 'NR % n == k' | paste -sd, -)
	if [ -n "$shard" ]; then
		# shellcheck disable=SC2086
		"$hsrun" repeat --runs "$runs" $profile --drop-pgdata --scenario "$shard" \
			--out "$out/shard-$k" >"$out/shard-$k.log" 2>&1 &
		pids="$pids $!"
	fi
	k=$((k + 1))
done
for p in $pids; do wait "$p" || true; done

python3 -I - "$out" "$runs" <<'EOF'
import json, sys
from pathlib import Path
out = Path(sys.argv[1])
runs = int(sys.argv[2])
merged = {"identical": True, "misses": 0, "runs": [], "errors": [], "pairs": []}
for rep in sorted(out.glob("shard-*/report.json")):
    r = json.loads(rep.read_text())
    merged["identical"] &= r["identical"]
    merged["misses"] += r["misses"]
    merged["runs"] += r["runs"]
    merged["errors"] += r.get("errors") or []
    merged["pairs"] += r["pairs"]
shards = len(list(out.glob("shard-*.log")))
if len(list(out.glob("shard-*/report.json"))) != shards:
    merged["identical"] = False
    merged["errors"].append("a shard wrote no report.json")
by_sc: dict = {}
for p in merged["pairs"]:
    sc = Path(p["a"]).name
    s = by_sc.setdefault(sc, {"pairs": 0, "identical": 0, "kinds": {}})
    s["pairs"] += 1
    s["identical"] += p["identical"]
    for d in p.get("diffs") or []:
        s["kinds"][d["what"]] = s["kinds"].get(d["what"], 0) + 1
    if p.get("accepted"):
        s["accepted"] = s.get("accepted", 0) + 1
misses: dict = {}
for run in merged["runs"]:
    f = Path(run) / "misses.jsonl"
    lines = f.read_text().splitlines() if f.exists() else []
    keys = [(m["step"], m["endpoint"], m["key"], m["occurrence"]) for m in map(json.loads, lines)]
    misses.setdefault(Path(run).name, []).append(keys)
for sc, per_run in misses.items():
    if not any(per_run):
        continue
    s = by_sc.setdefault(sc, {"pairs": 0, "identical": 0, "kinds": {}})
    s["miss_runs"] = sum(1 for k in per_run if k)
    s["misses_same_in_every_run"] = len(per_run) == runs and all(k == per_run[0] for k in per_run)
    s["first_miss"] = list(next(k for k in per_run if k)[0])
merged["by_scenario"] = dict(sorted(by_sc.items()))
(out / "report.json").write_text(json.dumps(merged, indent=2, sort_keys=True) + "\n")
diff = {k: v for k, v in by_sc.items() if v["identical"] != v["pairs"] or v.get("miss_runs")}
print(json.dumps({"identical": merged["identical"], "misses": merged["misses"], "runs": len(merged["runs"]),
                  "pairs": len(merged["pairs"]), "scenarios": len(by_sc), "errors": merged["errors"],
                  "scenarios_with_diffs": diff}, indent=1, sort_keys=True))
sys.exit(0 if merged["identical"] else 1)
EOF
