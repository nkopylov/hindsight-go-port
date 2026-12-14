#!/usr/bin/env bash
# G4.7 system-tests gate (plan phase 4 §5): runs the tests of --list N times on the server of
# HINDSIGHT_SYSTEST_{SERVER,WORKER}_CMD with the env patch of --env-patch and compares the runs with the
# Python baseline (scripts/gates/systest_gate.py compare). --record runs the reference venv instead and
# writes the baseline. Skip rows (--skip, nodeid<TAB>deviation<TAB>reason) are deselected on the compared side;
# race rows (--racy, nodeid<TAB>deviation<TAB>failure regex<TAB>reason) may fail once, with that failure only.
# Only the baseline tests named by --list count, so a list can be compared with the full baselines/python-1.3.0/systest.json.
# The runs use a pg0 instance of their own (--pg0 name:port), dropped before and after, so other system-test
# runs on the shared instance cannot claim their work or stop their database.
#   scripts/gates/systest.sh --record --env-patch harness/systest/env-phase4.patch --list harness/systest/phase4-prod.txt
#   HINDSIGHT_SYSTEST_SERVER_CMD=".../hindsight-api" HINDSIGHT_SYSTEST_WORKER_CMD=".../hindsight-api worker" \
#     scripts/gates/systest.sh --env-patch harness/systest/env-phase4.patch --list harness/systest/phase4-prod.txt --runs 3
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

runs=3 record=0 env_patch='' list=harness/systest/phase4-prod.txt skip=harness/systest/phase4-skip.tsv
racy=harness/systest/phase4-racy.tsv
baseline=baselines/python-1.3.0/systest-phase4.json label='' pg0=hindsight-systest-gate:15497
while [ $# -gt 0 ]; do
	case $1 in
	--runs) runs=$2; shift 2 ;;
	--env-patch) env_patch=$2; shift 2 ;;
	--list) list=$2; shift 2 ;;
	--skip) skip=$2; shift 2 ;;
	--racy) racy=$2; shift 2 ;;
	--baseline) baseline=$2; shift 2 ;;
	--label) label=$2; shift 2 ;;
	--record) record=1; shift ;;
	--pg0) pg0=$2; shift 2 ;;
	*) echo "usage: $0 [--record] [--env-patch F] [--list F] [--skip F] [--racy F] [--baseline F] [--runs N] [--label L] [--pg0 name:port]" >&2; exit 2 ;;
	esac
done

py=$root/.venv-ref/bin/python
export PG0_EXECUTABLE=${PG0_EXECUTABLE:-$root/.venv-ref/lib/python3.12/site-packages/pg0/bin/pg0}
export HINDSIGHT_SYSTEST_PG0=$pg0
drop_pg0() { "$PG0_EXECUTABLE" drop --name "${pg0%%:*}" --force >/dev/null 2>&1 || true; }
drop_pg0
trap drop_pg0 EXIT
if [ -n "$env_patch" ]; then
	export HINDSIGHT_SYSTEST_ENV_PATCH=$root/$env_patch
else
	unset HINDSIGHT_SYSTEST_ENV_PATCH
fi

args=()
while IFS= read -r line; do
	case $line in '' | '#'*) continue ;; esac
	args+=("$line")
done < "$list"

if [ "$record" = 1 ]; then
	unset HINDSIGHT_SYSTEST_SERVER_CMD HINDSIGHT_SYSTEST_WORKER_CMD HINDSIGHT_SYSTEST_ADMIN_CMD
	label=${label:-systest-gate-python}
else
	: "${HINDSIGHT_SYSTEST_SERVER_CMD:?set HINDSIGHT_SYSTEST_SERVER_CMD (and _WORKER_CMD) to the server under test}"
	label=${label:-systest-gate}
	while IFS=$'\t' read -r nodeid _; do
		case $nodeid in '' | '#'*) continue ;; esac
		args+=(--deselect "$nodeid")
	done < "$skip"
fi

scripts/harness/run-systest.sh --runs "$runs" --label "$label" -- "${args[@]}"

out=runs/systest
results=() invariants=()
for i in $(seq 1 "$runs"); do
	results+=("$out/$label-$i.results.json")
	invariants+=("$out/$label-$i.invariants.jsonl")
done
patch_arg=()
[ -z "$env_patch" ] || patch_arg=(--env-patch "$env_patch")

if [ "$record" = 1 ]; then
	flaky=${baseline%.json}-flaky.json
	"$py" -I scripts/harness/systest_baseline.py --collected "$out/$label.collected" --flaky-reasons "$flaky" \
		--out "$baseline" "${results[@]}"
	"$py" -I scripts/gates/systest_gate.py annotate --baseline "$baseline" --list "$list" ${patch_arg[@]+"${patch_arg[@]}"} \
		--invariants "${invariants[@]}"
else
	"$py" -I scripts/gates/systest_gate.py compare --baseline "$baseline" --list "$list" --skip "$skip" --racy "$racy" ${patch_arg[@]+"${patch_arg[@]}"} \
		--invariants "${invariants[@]}" --out "$out/$label.compare.json" --results "${results[@]}"
fi
