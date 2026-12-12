#!/usr/bin/env bash
# P5.1 check: the scripted phase-5 cassettes replay twice on Python with equal dumps and no misses, and each
# scenario took its scripted branch (harness/scripted/check.py).
#   scripts/p5/scripted.sh [R01 R02 ...]        (default: every scenario with a rulebook)
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
out=${P5_SCRIPTED_OUT:-runs/p5/scripted}
hsrun=${HSRUN:-runs/cache/bin/hsrun}
[ -n "${HSRUN:-}" ] || go build -o "$hsrun" ./cmd/hsrun

ids=("$@")
if [ ${#ids[@]} -eq 0 ]; then
  for f in harness/scripted/rulebooks/[RM][0-9]*.py; do ids+=("$(basename "$f" .py)"); done
fi
scens=()
for id in "${ids[@]}"; do scens+=("$(basename "$(ls corpus/p5/"$id"-*.yaml)" .yaml)"); done
list=$(IFS=,; echo "${scens[*]}")

status=0
"$hsrun" repeat --runs 2 --server python --profile exact --mode replay --recordings testdata/cassettes \
  --scenario "$list" --out "$out" --drop-pgdata || status=1
harness/systest/.venv/bin/python -I harness/scripted/check.py --runs "$out/run-01" --runs "$out/run-02" "${ids[@]}" || status=1
exit $status
