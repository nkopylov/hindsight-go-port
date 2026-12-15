#!/usr/bin/env bash
# P5.29 check: harness/integration tests/test_mcp_e2e.py (upstream's tests, its own lock: mcp 1.30.0) against the
# Python server and the Go server under scripts/p5/mcp-pair.sh. Prints one line per server; exit 1 unless
# every run passes all 4 tests.
#   scripts/p5/mcp-e2e.sh [--servers python,go] [--front | --front-python] [--out DIR]
# --front is the deployed topology: the tests run once against hsfront, and Go must answer every /mcp request.
# --front-python is the way back: the Go server has HINDSIGHT_GO_SERVE_MCP=false, and every /mcp request must be
# a Go 501 that Python answered.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
servers=python,go out=runs/p5/mcp-e2e front='' sets=()
while [ $# -gt 0 ]; do
  case $1 in
    --servers) servers=$2; shift 2 ;;
    --front) front=go; shift ;;
    --front-python) front=python sets=(--set HINDSIGHT_GO_SERVE_MCP=false); shift ;;
    --out) out=$2; shift 2 ;;
    *) echo "mcp-e2e: unknown argument $1" >&2; exit 2 ;;
  esac
done
(cd harness/integration && uv sync --frozen --no-config --python 3.12 -q)
if [ -n "$front" ]; then
  HS_BIN_DIR=$(scripts/harness/build.sh)
  export HS_BIN_DIR
  # shellcheck disable=SC2016 # expanded by the inner shell, from hsrun pair's environment
  scripts/p5/mcp-pair.sh --out "$out" --servers python,go ${sets[@]+"${sets[@]}"} -- bash -c '
    set -u
    out=$1 side=$2 log=$1/hsfront.jsonl
    port=$(.venv-ref/bin/python -I -c "import socket; s=socket.socket(); s.bind((\"127.0.0.1\",0)); print(s.getsockname()[1])")
    "$HS_BIN_DIR/hsfront" -listen "127.0.0.1:$port" -go "$HS_GO_URL" -python "$HS_PY_URL" -log "$log" 2>"$out/hsfront.err" &
    front=$!
    trap "kill $front 2>/dev/null; wait $front 2>/dev/null" EXIT
    for _ in $(seq 100); do curl -fs "http://127.0.0.1:$port/healthz" >/dev/null 2>&1 && break; sleep 0.1; done
    cd harness/integration
    HINDSIGHT_API_URL=http://127.0.0.1:$port .venv/bin/python -m pytest tests/test_mcp_e2e.py -q -p no:cacheprovider >"$out/pytest-front.log" 2>&1
    code=$?
    last=$(tail -1 "$out/pytest-front.log")
    echo "mcp-e2e hsfront: $last"
    [ $code -eq 0 ] && grep -q "4 passed" <<<"$last" || exit 1
    jq -es --arg side "$side" "map(select((.path // .route) | startswith(\"/mcp\")))
      | {side: \$side, mcp_requests: length,
         other: map(select(if \$side == \"go\" then .side != \"go\" or .go_status != null
                           else .side != \"python\" or .go_status != 501 end)) | length}
      | (., .mcp_requests > 0 and .other == 0)" "$log"' mcp-e2e "$root/$out" "$front"
  exit
fi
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
