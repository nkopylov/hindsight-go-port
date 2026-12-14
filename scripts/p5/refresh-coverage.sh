#!/usr/bin/env bash
# Refresh outcome coverage (plan P5.18): replays the mental-model scenarios on Python and on Go, reads every
# refresh_mental_model operation's (outcome, failure_reason) and every stored trace's mode_fallback_reason out of
# the final dumps, and fails unless Go's multiset equals Python's per scenario and every outcome and failure
# reason a refresh can end in appears in the Python runs. Left out: delta_not_applied (a delta that did not land
# always names its fallback), retrieval_failed (R16, and system test 34) and candidate_rejected (P5-DV-15).
#   scripts/p5/refresh-coverage.sh [--python-only] [M01 M03 ...]   (default: M01-M11 and M16 present in corpus/p5)
# P5_COVERAGE_RUNS=DIR reads the finished runs DIR/{python,go}/<scenario> instead of replaying.
# Writes runs/p5/refresh-coverage.json.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

servers=(python go)
if [ "${1:-}" = --python-only ]; then
	servers=(python)
	shift
fi
ids=("$@")
if [ ${#ids[@]} -eq 0 ]; then
	for id in M01 M02 M03 M04 M05 M06 M07 M08 M09 M10 M11 M16; do
		ls corpus/p5/"$id"-*.yaml >/dev/null 2>&1 && ids+=("$id")
	done
fi
out=${P5_COVERAGE_OUT:-runs/p5/refresh-coverage}
runs=${P5_COVERAGE_RUNS:-}
mkdir -p "$(dirname "$out")"
[ -n "$runs" ] || bin=$(scripts/harness/build.sh)
rc=0
scens=()
for id in "${ids[@]}"; do
	f=$(ls corpus/p5/"$id"-*.yaml 2>/dev/null || true)
	if [ -z "$f" ]; then
		echo "refresh-coverage: no scenario $id" >&2
		rc=1
		continue
	fi
	scen=$(basename "$f" .yaml)
	scens+=("$scen")
	[ -z "$runs" ] || continue
	for server in "${servers[@]}"; do
		if ! scripts/harness/heavy.sh -- "$bin/hsrun" run --server "$server" --go-bin "$bin/hindsight-api" --profile exact \
			--mode replay --recordings testdata/cassettes --scenario "$scen" --out "$out/$server/$scen" --drop-pgdata \
			>"$out.$server.$scen.log" 2>&1; then
			echo "refresh-coverage: $server replay of $scen failed (log $out.$server.$scen.log)" >&2
			rc=1
		fi
	done
done

python3 -I - "${runs:-$out}" "${servers[*]}" "${scens[@]}" <<'EOF' || rc=1
import collections, json, os, sys

out, servers, scens = sys.argv[1], sys.argv[2].split(), sys.argv[3:]
OUTCOMES = ["content_written", "content_unchanged", "content_preserved_no_new_facts",
            "refresh_failed_empty_candidate", "refresh_failed_delta_not_applied",
            "refresh_failed_structured_output", "refresh_failed_error"]
FAILURES = ["empty_candidate", "delta_ops_failed", "delta_ops_all_skipped", "structured_output_failed", "no_answer",
            "unexpected_error"]


def rows(path):
    if not os.path.exists(path):
        return []
    with open(path) as f:
        return [json.loads(line) for line in f if line.strip()]


def observed(server, scen):
    dump = next((d for d in (os.path.join(out, server, scen, "final-dump"), os.path.join(out, server, scen, scen, "final-dump"))
                 if os.path.isdir(d)), None)
    if dump is None:
        return None
    seen = collections.Counter()
    for op in rows(os.path.join(dump, "async_operations.jsonl")):
        if op.get("operation_type") == "refresh_mental_model":
            md = op.get("result_metadata") or {}
            seen[f"outcome:{md.get('outcome')}"] += 1
            if md.get("failure_reason"):
                seen[f"failure:{md['failure_reason']}"] += 1
    for mm in rows(os.path.join(dump, "mental_models.jsonl")):
        trace = (mm.get("reflect_response") or {}).get("trace") or {}
        if trace.get("mode_fallback_reason"):
            seen[f"fallback:{trace['mode_fallback_reason']}"] += 1
    return seen


report, ok, union = {}, True, collections.Counter()
for scen in scens:
    per = {s: observed(s, scen) for s in servers}
    report[scen] = {s: (dict(v) if v is not None else None) for s, v in per.items()}
    if per["python"] is None:
        print(f"refresh-coverage: {scen}: no Python dump")
        ok = False
        continue
    union += per["python"]
    if "go" in per and per["go"] != per["python"]:
        print(f"refresh-coverage: {scen}: Go {dict(per['go'] or {})} != Python {dict(per['python'])}")
        ok = False
missing = [f"outcome:{o}" for o in OUTCOMES if not union[f"outcome:{o}"]] + \
          [f"failure:{r}" for r in FAILURES if not union[f"failure:{r}"]]
report["_missing_in_python"] = missing
os.makedirs("runs/p5", exist_ok=True)
with open("runs/p5/refresh-coverage.json", "w") as f:
    json.dump(report, f, indent=2, sort_keys=True)
for m in missing:
    print(f"refresh-coverage: no Python scenario reaches {m}")
print(json.dumps({k: v for k, v in report.items()}, sort_keys=True))
sys.exit(0 if ok and not missing else 1)
EOF
exit $rc
