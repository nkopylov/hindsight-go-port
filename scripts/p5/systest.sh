#!/usr/bin/env bash
# G5.6 (plan phase 5, P5.31): the whole system-test suite on the Go server, compared with the Python baseline over
# harness/systest/scope.yaml. Writes runs/systest-<label>[-i].xml, the stub request logs
# runs/systest-<label>[-i]-requests.jsonl.zst and the table runs/p5/systest-<label>.txt. A run of the whole suite
# also compares the stub requests of the phase-5 stories with Python's (P5.32, scripts/p5/stublog_diff.py).
#   scripts/p5/systest.sh [--runs N] [--label L] [--strict] [-- pytest args]
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
runs=1 label=go strict=()
while [ $# -gt 0 ]; do
	case $1 in
	--runs) runs=$2; shift 2 ;;
	--label) label=$2; shift 2 ;;
	--strict) strict=(--strict); shift ;;
	--) shift; break ;;
	*) echo "usage: $0 [--runs N] [--label L] [--strict] [-- pytest args]" >&2; exit 2 ;;
	esac
done

pg0=hindsight-systest-p5:15493
export PG0_EXECUTABLE=${PG0_EXECUTABLE:-$root/.venv-ref/lib/python3.12/site-packages/pg0/bin/pg0}
export HINDSIGHT_SYSTEST_PG0=$pg0
drop_pg0() { "$PG0_EXECUTABLE" drop --name "${pg0%%:*}" --force >/dev/null 2>&1 || true; }
drop_pg0
trap drop_pg0 EXIT

bin=$root/out/systest-bin
go run ./cmd/hindsight-build --server . --with ./harness/systest/plugins -o "$bin" # with the extensions some tests load
HINDSIGHT_SYSTEST_SERVER_CMD="$bin/hindsight-api" HINDSIGHT_SYSTEST_WORKER_CMD="$bin/hindsight-api worker" \
	HINDSIGHT_SYSTEST_ADMIN_CMD="$bin/hindsight-admin" \
	HINDSIGHT_SYSTEST_INVARIANTS_CMD="$bin/hsrun invariants --url {url} --dims {dim} --violations" \
	scripts/harness/run-systest.sh --runs "$runs" --label "$label" -- "${@:-tests}"

full=0
[ $# -gt 0 ] || full=1
junit=() logs=()
for i in $(seq 1 "$runs"); do
	suffix=$label
	[ "$i" = 1 ] || suffix=$label-$i
	junit+=("runs/systest-$suffix.xml")
	logs+=("runs/systest/$label-$i.requests.jsonl")
	zstd -q -f "runs/systest/$label-$i.requests.jsonl" -o "runs/systest-$suffix-requests.jsonl.zst"
done
mkdir -p runs/p5
rc=0
go run ./tools/systestcmp --python baselines/python-1.3.3/systest.json --go "$(IFS=,; echo "${junit[*]}")" \
	--scope harness/systest/scope.yaml ${strict[@]+"${strict[@]}"} | tee "runs/p5/systest-$label.txt" || rc=1
if [ "$full" = 1 ]; then
	.venv-ref/bin/python -I scripts/p5/stublog_diff.py compare --python baselines/python-1.3.3/systest-p5-requests.jsonl.zst \
		--go "$(IFS=,; echo "${logs[*]}")" | tee "runs/p5/stublog-$label.txt" || [ ${#strict[@]} -eq 0 ] || rc=1
fi
exit $rc
