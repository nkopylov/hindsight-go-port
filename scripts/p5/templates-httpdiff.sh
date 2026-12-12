#!/usr/bin/env bash
# P5.21 check: httpdiff of the template routes. testdata/http/templates.jsonl runs without a default
# bank template; templates-default.jsonl with the one below, and the same corpus again with a default
# template the schema refuses (logged and ignored on bank creation).
#   scripts/p5/templates-httpdiff.sh [servers]      (default python,go; python,python is the self-check)
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
servers=${1:-python,go}
out=${P5_TPL_OUT:-runs/p5/templates-httpdiff}
hsrun=runs/cache/bin/hsrun
gobin=runs/cache/bin/hindsight-api
go build -o "$hsrun" ./cmd/hsrun
go build -o "$gobin" ./cmd/hindsight-api
go build -o runs/cache/bin/httpdiff ./tools/httpdiff

default='{"version": "1", "bank": {"reflect_mission": "Default mission.", "disposition_skepticism": 4, "recall_budget_min": 100}, "mental_models": [{"id": "default-mm", "name": "Default MM", "source_query": "What is known?"}], "directives": [{"name": "Default rule", "content": "Be brief.", "priority": 3}]}'
broken='{"version": "1", "bank": {"disposition_empathy": 9}, "directives": [{"name": "Default rule", "content": "Be brief."}]}'

/bin/rm -rf "$out"
mkdir -p "$out"
rc=0
run() {
  local name=$1 corpus=$2
  shift 2
  echo "== $name ($servers)"
  if ! "$hsrun" pair --profile p1-ref --server "$servers" --go-bin "$gobin" "$@" --out "$out/$name" -- \
    runs/cache/bin/httpdiff -corpus "$corpus" -out "$out/$name/httpdiff"; then
    rc=1
  fi
}
run plain testdata/http/templates.jsonl
run default testdata/http/templates-default.jsonl --set "HINDSIGHT_API_DEFAULT_BANK_TEMPLATE=$default"
run broken-default testdata/http/templates-default.jsonl --set "HINDSIGHT_API_DEFAULT_BANK_TEMPLATE=$broken"
exit $rc
