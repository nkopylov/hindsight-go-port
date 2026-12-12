#!/usr/bin/env bash
# P5.29 check: harness/integration tests/test_mcp_e2e.py (upstream's tests, its own lock: mcp 1.30.0) against the
# Python server and the Go server under scripts/p5/mcp-pair.sh. Prints one line per server; exit 1 unless
# every run passes all 4 tests.
#   scripts/p5/mcp-e2e.sh [--servers python,go] [--out DIR]
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
servers=python,go out=runs/p5/mcp-e2e
while [ $# -gt 0 ]; do
  case $1 in
    --servers) servers=$2; shift 2 ;;
    --out) out=$2; shift 2 ;;
    *) echo "mcp-e2e: unknown argument $1" >&2; exit 2 ;;
  esac
done
(cd harness/integration && uv sync --frozen --no-config --python 3.12 -q)
# shellcheck disable=SC2016 # expanded by the inner shell, from hsrun pair's environment
scripts/p5/mcp-pair.sh --out "$out" --servers "$servers" -- bash -c '
  set -u
  out=$1 rc=0
  cd harness/integration
  for side in A B; do
    url=HSRUN_${side}_URL kind=HSRUN_${side}_KIND
    log=$out/pytest-$side-${!kind}.log
    HINDSIGHT_API_URL=${!url} .venv/bin/python -m pytest tests/test_mcp_e2e.py -q -p no:cacheprovider >"$log" 2>&1
    code=$?
    last=$(tail -1 "$log")
    echo "mcp-e2e ${!kind}: $last"
    { [ $code -eq 0 ] && grep -q "4 passed" <<<"$last"; } || rc=1
  done
  exit $rc' mcp-e2e "$root/$out"
