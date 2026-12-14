#!/usr/bin/env bash
# P5.29 check: tools/mcpdiff over testdata/mcp/calls.yaml, on the bank-id and on the session-bank endpoint,
# each on a fresh copy of testdata/seed/p1.dump per server.
#   scripts/p5/mcpdiff.sh [--profile default|audit] [--servers python,go] [--mode multi|single] [--only a,b] [--out DIR]
# --profile audit turns the audit log on and compares its rows; python,python is the self-check.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
profile=default servers=python,go modes=(multi single) only='' out=''
while [ $# -gt 0 ]; do
  case $1 in
    --profile) profile=$2; shift 2 ;;
    --servers) servers=$2; shift 2 ;;
    --mode) modes=("$2"); shift 2 ;;
    --only) only=$2; shift 2 ;;
    --out) out=$2; shift 2 ;;
    *) echo "mcpdiff: unknown argument $1" >&2; exit 2 ;;
  esac
done
out=${out:-runs/p5/mcpdiff-$profile}
args=() sets=()
case $profile in
  default) ;;
  audit) args+=(--audit); sets+=(--set HINDSIGHT_API_AUDIT_LOG_ENABLED=true) ;;
  *) echo "mcpdiff: unknown profile $profile" >&2; exit 2 ;;
esac
HS_BIN_DIR=$(scripts/harness/build.sh)
export HS_BIN_DIR
/bin/rm -rf "$out"
mkdir -p "$out"
rc=0
for mode in "${modes[@]}"; do
  scripts/p5/mcp-pair.sh --out "$out/$mode" --servers "$servers" --seed testdata/seed/p1.dump \
    ${sets[@]+"${sets[@]}"} -- .venv-ref/bin/python tools/mcpdiff/mcpdiff.py --corpus testdata/mcp/calls.yaml \
    --mode "$mode" --only "$only" --out "$out/$mode" ${args[@]+"${args[@]}"} || rc=1
done
exit $rc
