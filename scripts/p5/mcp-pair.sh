#!/usr/bin/env bash
# Runs a command against a Python and a Go server with MCP on (P5.29): hsrun pair, profile p1-ref with
# scripts/p5/mcp-e2e.env over it, LLM and embeddings from the scripted stub (rulebook mcp.py).
#   scripts/p5/mcp-pair.sh --out DIR [--servers python,go] [--seed DUMP] [--set K=V]... -- command...
# The command gets hsrun pair's environment (HS_PY_URL, HS_GO_URL, HSRUN_{A,B}_DATABASE_URL, HSRUN_CLOCK_FILE).
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
servers=python,go out='' seed=() sets=()
while [ $# -gt 0 ]; do
  case $1 in
    --out) out=$2; shift 2 ;;
    --servers) servers=$2; shift 2 ;;
    --seed) seed=(--seed "$2"); shift 2 ;;
    --set) sets+=(--set "$2"); shift 2 ;;
    --) shift; break ;;
    *) echo "mcp-pair: unknown argument $1" >&2; exit 2 ;;
  esac
done
[ -n "$out" ] && [ $# -gt 0 ] || { echo "usage: $0 --out DIR [--servers A,B] [--seed DUMP] [--set K=V]... -- command..." >&2; exit 2; }

bin=$(scripts/harness/build.sh)
py=harness/systest/.venv/bin/python
[ -x "$py" ] || { echo "no $py: run scripts/harness/setup-systest.sh" >&2; exit 2; }
/bin/rm -rf "$out"
mkdir -p "$out/stub"
port=$("$py" -I -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
"$py" -I harness/scripted/run_stub.py --rulebook harness/scripted/rulebooks/mcp.py --port "$port" \
  --log-dir "$out/stub" >"$out/stub/stdout.log" 2>&1 &
stub=$!
trap 'kill "$stub" 2>/dev/null || true; wait "$stub" 2>/dev/null || true' EXIT
for _ in $(seq 600); do curl -fs "http://127.0.0.1:$port/health" >/dev/null 2>&1 && break; sleep 0.1; done
curl -fs "http://127.0.0.1:$port/health" >/dev/null || { tail -20 "$out/stub/stdout.log" >&2; exit 1; }

env=()
while IFS= read -r line; do
  case $line in ''|'#'*) continue ;; esac
  env+=(--set "${line//\$\{STUB_URL\}/http://127.0.0.1:$port}")
done <scripts/p5/mcp-e2e.env
HS_BIN_DIR="$bin" "$bin/hsrun" pair --profile p1-ref --server "$servers" --go-bin "$bin/hindsight-api" \
  ${seed[@]+"${seed[@]}"} "${env[@]}" ${sets[@]+"${sets[@]}"} --out "$out/pair" -- "$@"
