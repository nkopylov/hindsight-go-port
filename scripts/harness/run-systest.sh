#!/usr/bin/env bash
# Runs harness/systest against a server (plan P0.18). Defaults to the reference venv (.venv-ref, direct exec);
# override HINDSIGHT_SYSTEST_{SERVER,WORKER,ADMIN}_CMD for another server. Each run i writes
# runs/systest/<label>-<i>.{results.json,requests.jsonl,invariants.jsonl,log} and runs/systest-<label>[-i].xml.
# HINDSIGHT_SYSTEST_INVARIANTS_CMD defaults to bin/hsrun invariants (P0.9); set it empty to skip the checks.
# Usage: run-systest.sh [--runs N] [--label L] [--baseline] [-- pytest args]
#   --baseline: build baselines/python-1.3.0/systest.json and systest-requests.jsonl.zst from the runs.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

runs=1 label=python baseline=0
while [ $# -gt 0 ]; do
	case $1 in
	--runs) runs=$2; shift 2 ;;
	--label) label=$2; shift 2 ;;
	--baseline) baseline=1; shift ;;
	--) shift; break ;;
	*) echo "usage: $0 [--runs N] [--label L] [--baseline] [-- pytest args]" >&2; exit 2 ;;
	esac
done

py=$root/.venv-ref/bin/python
export HINDSIGHT_SYSTEST_SERVER_CMD=${HINDSIGHT_SYSTEST_SERVER_CMD:-"$py -m hindsight_api.main"}
export HINDSIGHT_SYSTEST_WORKER_CMD=${HINDSIGHT_SYSTEST_WORKER_CMD:-"$py -m hindsight_api.worker.main"}
export HINDSIGHT_SYSTEST_ADMIN_CMD=${HINDSIGHT_SYSTEST_ADMIN_CMD:-"$py -m hindsight_api.admin.cli"}
if [ -z "${HINDSIGHT_SYSTEST_INVARIANTS_CMD+x}" ]; then
	go build -o bin/hsrun ./cmd/hsrun
	export HINDSIGHT_SYSTEST_INVARIANTS_CMD="$root/bin/hsrun invariants --url {url} --dims {dim} --violations"
fi

[ $# -gt 0 ] || set -- tests
out=runs/systest
mkdir -p "$out"
cd harness/systest
pytest=(uv run --frozen --no-config pytest)

collected=$("${pytest[@]}" --collect-only -q "$@" | tail -1)
echo "$collected" > "../../$out/$label.collected"
printf '==> %s\n' "$collected" >&2

for i in $(seq 1 "$runs"); do
	junit=../../runs/systest-$label.xml
	[ "$i" = 1 ] || junit=../../runs/systest-$label-$i.xml
	rm -f "../../$out/$label-$i.requests.jsonl" "../../$out/$label-$i.invariants.jsonl"
	printf '==> run %s/%s\n' "$i" "$runs" >&2
	HINDSIGHT_SYSTEST_RESULTS=../../$out/$label-$i.results.json \
		HINDSIGHT_SYSTEST_REQUEST_LOG=$root/$out/$label-$i.requests.jsonl \
		HINDSIGHT_SYSTEST_INVARIANTS_LOG=$root/$out/$label-$i.invariants.jsonl \
		"${pytest[@]}" -q -p no:cacheprovider --junitxml="$junit" "$@" > "../../$out/$label-$i.log" 2>&1 || true
	tail -1 "../../$out/$label-$i.log" >&2
done

cd "$root"
if [ "$baseline" = 1 ]; then
	results=()
	for i in $(seq 1 "$runs"); do results+=("$out/$label-$i.results.json"); done
	"$py" -I scripts/harness/systest_baseline.py --collected "$out/$label.collected" \
		--out baselines/python-1.3.0/systest.json "${results[@]}"
	zstd -q -19 -f "$out/$label-1.requests.jsonl" -o baselines/python-1.3.0/systest-requests.jsonl.zst
fi
