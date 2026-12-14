#!/usr/bin/env bash
# G2.6 production-mode gate (plan phase 2 §5, P2.38): the retain recordings of recordings/retain-gate.tsv replayed N
# times on Python and N times on Go under harness/profiles/prod-retain.env - real clock, default concurrency, HNSW on,
# auto-consolidation off; run k of both series gets concurrent chat answers in the same permuted order (perm:k), as a
# real LLM would finish them in no particular order. scripts/gate/phase2_prod_metrics.py judges the runs against thresholds it takes from the
# Python runs. Left out: scenarios with a retain without an explicit event_date (--only-explicit-event-date; their
# prompts carry the current time) and the rows of scripts/gate/phase2-prod.excluded.tsv.
#
#   scripts/gate/phase2-prod.sh [--runs 5] [--only R01,S13-long-document,...] [--out DIR] [--keep] [--resume]
#
# The Python and the Go series run side by side, each hsrun call under heavy.sh. --resume keeps the finished runs of
# an interrupted series on the same commit. Output in DIR (default out/prod): {python,go}/run-NN/<scenario>/,
# {python,go}-NN.log, metrics.json, summary.json. Run directories are removed after a green gate unless --keep.
set -uo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1

runs=5 only='' out=out/prod keep=0 resume=0
while [ $# -gt 0 ]; do
	case "$1" in
	--runs) runs=$2; shift ;;
	--only) only=$2; shift ;;
	--out) out=$2; shift ;;
	--keep) keep=1 ;;
	--resume) resume=1 ;;
	*) echo "phase2-prod: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done

registry=recordings/retain-gate.tsv
excluded=scripts/gate/phase2-prod.excluded.tsv
heavy=scripts/harness/heavy.sh
[ "$resume" -eq 1 ] || /bin/rm -rf "$out"
mkdir -p "$out/python" "$out/go"
head=$(git rev-parse HEAD)
if [ "$resume" -eq 1 ] && [ "$(cat "$out/head" 2>/dev/null)" != "$head" ]; then
	echo "phase2-prod: --resume: $out is not a series of $head" >&2
	exit 2
fi
echo "$head" >"$out/head"

if ! python3 -I scripts/harness/retain_recordings.py --check >"$out/registry.log" 2>&1; then
	echo "phase2-prod: $registry is stale or a recording is missing (log $out/registry.log)" >&2
	exit 1
fi
if ! bin=$(scripts/harness/build.sh 2>"$out/build.log"); then
	echo "phase2-prod: go build failed (log $out/build.log)" >&2
	exit 1
fi
if ! "$bin/hsrun" doctor >"$out/doctor.log" 2>&1; then
	echo "phase2-prod: hsrun doctor failed (log $out/doctor.log)" >&2
	exit 1
fi

while IFS=$'\t' read -r s id _; do
	case $s in '' | \#*) continue ;; esac
	grep -qF "| $id |" docs/deviations.md || { echo "phase2-prod: $excluded cites $id, not in docs/deviations.md" >&2; exit 1; }
	awk -F'\t' -v s="$s" 'NR > 1 && $1 == s {f = 1} END {exit !f}' "$registry" || { echo "phase2-prod: $excluded names $s, not in $registry" >&2; exit 1; }
done <"$excluded"

scenarios=()
while IFS= read -r s; do
	if [ -n "$only" ]; then
		match=0
		IFS=, read -r -a want <<<"$only"
		for w in "${want[@]}"; do
			[ "$s" = "$w" ] || [ "${s#"$w"-}" != "$s" ] && match=1
		done
		[ "$match" -eq 1 ] || continue
	fi
	scenarios+=("$s")
done < <(awk -F'\t' 'NR == FNR {if ($0 !~ /^#/) skip[$1]; next} FNR > 1 && !($1 in skip) {print $1}' "$excluded" "$registry")
[ "${#scenarios[@]}" -gt 0 ] || { echo "phase2-prod: no scenario selected" >&2; exit 2; }
list=$(IFS=,; echo "${scenarios[*]}")

# series <python|go>: N runs of every scenario on one server; a run that fails is judged from its run.json.
series() {
	local side=$1 k
	for k in $(seq -f %02g 1 "$runs"); do
		[ -f "$out/$side/run-$k/.done" ] && continue
		"$heavy" -- "$bin/hsrun" run --server "$side" --go-bin "$bin/hindsight-api" --profile prod-retain --mode replay \
			--recordings recordings --normalize-times --only-explicit-event-date --llm-reply-delay 0 \
			--reply-order "perm:$((10#$k))" --drop-pgdata \
			--scenario "$list" --out "$out/$side/run-$k" >"$out/$side-$k.log" 2>&1 ||
			echo "phase2-prod: $side run $k not ok (log $out/$side-$k.log)"
		touch "$out/$side/run-$k/.done"
	done
}
series python &
series go &
wait

selected=()
for s in "${scenarios[@]}"; do
	grep -qxF "left out (a retain without event_date): $s" "$out/python-01.log" || selected+=("$s")
done
[ "${#selected[@]}" -gt 0 ] || { echo "phase2-prod: no scenario ran (log $out/python-01.log)" >&2; exit 1; }
python3 -I scripts/gate/phase2_prod_metrics.py "$out" --runs "$runs" "${selected[@]}"
rc=$?
echo "phase2-prod: metrics $out/metrics.json, summary $out/summary.json"
[ "$rc" -ne 0 ] || [ "$keep" -eq 1 ] || /bin/rm -rf "$out/python" "$out/go"
exit "$rc"
