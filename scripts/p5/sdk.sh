#!/usr/bin/env bash
# G5.7 (plan phase 5, P5.33): the live tests of the four reference SDKs (py, ts, go, rust) against one kind of
# server, in production mode (profile sdk: real clock, worker and auto-consolidation on). The scripted stub
# (rulebook sdk.py) is the live LLM and embeddings upstream. hsrun pair starts two servers of the kind, each
# on its own database, and every suite runs on both. Exit 0 only if, per SDK, both sides passed exactly the
# tests that baselines/python-1.3.0/sdk.json lists as passed on Python, and the stub had a rule for every call.
#
#   scripts/p5/sdk.sh --server python|go [--suites py,ts,go,rust] [--out DIR] [--record]
#
# --record (python only) writes the baseline instead of comparing; both sides must agree.
# The SDK sources are copied from reference/ (unchanged) into .sdk-cache/ and run from there. Tests left out:
# scripts/p5/sdk.lst. Results: DIR/summary.json (default runs/p5/sdk-<server>).
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

PY_VERSION=3.12.3
cache=$root/.sdk-cache
clients=reference/hindsight-clients
lst=scripts/p5/sdk.lst
baseline=baselines/python-1.3.0/sdk.json

server='' suites=py,ts,go,rust out='' record='' inner=''
while [ $# -gt 0 ]; do
  case $1 in
    --server) server=$2; shift 2 ;;
    --suites) suites=$2; shift 2 ;;
    --out) out=$2; shift 2 ;;
    --record) record=1; shift ;;
    --inner) inner=1; shift ;;
    *) echo "sdk: unknown argument $1" >&2; exit 2 ;;
  esac
done
case $server in python | go) ;; *) echo "usage: $0 --server python|go [--suites py,ts,go,rust] [--out DIR] [--record]" >&2; exit 2 ;; esac
[ -z "$record" ] || { [ "$server" = python ] && [ "$suites" = py,ts,go,rust ]; } || { echo "sdk: --record needs --server python and every suite" >&2; exit 2; }
out=${out:-runs/p5/sdk-$server}

want() { case ",$suites," in *",$1,"*) ;; *) return 1 ;; esac; }
locked() { awk -v n="$1" '$0 == "name = \"" n "\"" { getline; gsub(/version = |"/, ""); print; exit }' reference/uv.lock; }
left_out() { awk -F'\t' -v s="$1" '$1 == s { print $2 }' "$lst"; }

setup() {
  mkdir -p "$cache"
  if want py; then
    local pins=() p v
    for p in pytest pytest-asyncio pytest-timeout; do
      v=$(locked "$p")
      [ -n "$v" ] || { echo "sdk: $p not in reference/uv.lock" >&2; exit 2; }
      pins+=("$p==$v")
    done
    rsync -a --delete --exclude .venv "$clients/python/" "$cache/python/"
    if [ ! -x "$cache/venv/bin/python" ]; then
      uv python install "$PY_VERSION"
      uv venv --no-config --managed-python --python "$PY_VERSION" --clear "$cache/venv"
    fi
    uv pip install --no-config --quiet --python "$cache/venv" --default-index https://pypi.org/simple "$cache/python[test]" "${pins[@]}"
  fi
  if want ts; then
    rsync -a --delete --exclude node_modules --exclude dist "$clients/typescript/" "$cache/typescript/"
    if [ ! -d "$cache/typescript/node_modules" ] || [ "$cache/typescript/package.json" -nt "$cache/typescript/node_modules" ]; then
      (cd "$cache/typescript" && npm install --no-audit --no-fund --loglevel=error && touch node_modules)
    fi
  fi
  if want go; then
    rsync -a --delete "$clients/go/" "$cache/go/"
    (cd "$cache/go" && go mod download)
  fi
  if want rust; then
    # build.rs reads ../../hindsight-docs/static/openapi.json
    mkdir -p "$cache/hindsight-docs/static" "$cache/hindsight-clients/rust"
    rsync -a reference/hindsight-docs/static/openapi.json "$cache/hindsight-docs/static/"
    rsync -a --delete --exclude target "$clients/rust/" "$cache/hindsight-clients/rust/"
    (cd "$cache/hindsight-clients/rust" && CARGO_PROFILE_TEST_DEBUG=0 cargo test --locked --lib --no-run)
  fi
}

run_py() {
  local k
  k=$(left_out py | awk '{ printf "%s%s", (NR > 1 ? " or " : ""), $0 }')
  cd "$cache/python" && ../venv/bin/python -m pytest -o addopts="--timeout 300 -v" -p no:cacheprovider --junitxml="$1/py.xml" \
    tests/test_main_operations.py tests/test_attachment_download.py -k "not ($k)"
}
run_ts() {
  local names
  names=$(left_out ts | paste -sd'|' -)
  cd "$cache/typescript" && npx jest tests/main_operations.test.ts -t "^(?!(?:$names) )" --json --outputFile="$1/ts.json"
}
run_go() {
  local names
  names=$(sed -n 's/^func \(Test[A-Za-z0-9_]*\)(t \*testing.T).*/\1/p' "$cache/go/integration_test.go" | paste -sd'|' -)
  cd "$cache/go" && go test -count=1 -json -tags=integration -run "^($names)\$" . >"$1/go.json"
}
run_rust() {
  cd "$cache/hindsight-clients/rust" && CARGO_PROFILE_TEST_DEBUG=0 cargo test --locked --lib -- --exact tests::test_memory_lifecycle >"$1/rust.txt"
}

if [ -n "$inner" ]; then
  for side in A B; do
    url=HSRUN_${side}_URL
    d=$out/$side
    mkdir -p "$d"
    for s in ${suites//,/ }; do
      rc=0
      (HINDSIGHT_API_URL=${!url} "run_$s" "$d") >"$d/$s.log" 2>&1 || rc=$?
      echo "$rc" >"$d/$s.rc"
    done
  done
  exit 0
fi

/bin/rm -rf "$out"
mkdir -p "$out/stub"
out=$(cd "$out" && pwd)
setup >"$out/setup.log" 2>&1 || { tail -30 "$out/setup.log" >&2; exit 1; }
bin=$(scripts/harness/build.sh)
py=harness/systest/.venv/bin/python
[ -x "$py" ] || { echo "no $py: run scripts/harness/setup-systest.sh" >&2; exit 2; }
port=$("$py" -I -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
"$py" -I harness/scripted/run_stub.py --rulebook harness/scripted/rulebooks/sdk.py --port "$port" \
  --log-dir "$out/stub" >"$out/stub/stdout.log" 2>&1 &
stub=$!
trap 'kill "$stub" 2>/dev/null || true; wait "$stub" 2>/dev/null || true' EXIT
for _ in $(seq 600); do curl -fs "http://127.0.0.1:$port/health" >/dev/null 2>&1 && break; sleep 0.1; done
curl -fs "http://127.0.0.1:$port/health" >/dev/null || { tail -20 "$out/stub/stdout.log" >&2; exit 1; }

"$bin/hsrun" pair --profile sdk --server "$server,$server" --go-bin "$bin/hindsight-api" --out "$out/pair" \
  --set HINDSIGHT_API_LLM_PROVIDER=openrouter --set "HINDSIGHT_API_LLM_BASE_URL=http://127.0.0.1:$port/v1" \
  --set "HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=http://127.0.0.1:$port/v1" -- \
  "$root/scripts/p5/sdk.sh" --inner --server "$server" --suites "$suites" --out "$out"
python3 -I scripts/p5/sdk_results.py --server "$server" --suites "$suites" --out "$out" --left-out "$lst" \
  --baseline "$baseline" ${record:+--record}
