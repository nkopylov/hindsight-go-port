#!/usr/bin/env bash
# P5.19 check: httpdiff testdata/http/mm-refresh.jsonl (POST …/refresh, …/dry-run-refresh) on the database
# Python leaves after M01.
#   scripts/p5/mm-refresh-httpdiff.sh [servers]      (default python,go; python,python is the self-check)
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
servers=${1:-python,go}
out=${P5_MMR_OUT:-runs/p5/mm-refresh-httpdiff}
hsrun=runs/cache/bin/hsrun
gobin=runs/cache/bin/hindsight-api
go build -o "$hsrun" ./cmd/hsrun
go build -o "$gobin" ./cmd/hindsight-api
go build -o runs/cache/bin/httpdiff ./tools/httpdiff

/bin/rm -rf "$out"
mkdir -p "$out"
scen=M01-create-full
"$hsrun" run --server python --profile exact --mode replay --recordings testdata/cassettes \
  --scenario "$scen" --out "$out/replay" >"$out/replay-$scen.log" 2>&1
"$hsrun" pg-dump --pgdata "$out/replay/$scen/pgdata" --out "$out/$scen.dump"
/bin/rm -rf "$out/replay"
"$hsrun" pair --profile p1-ref --server "$servers" --go-bin "$gobin" --seed "$out/$scen.dump" \
  --out "$out/pair" -- runs/cache/bin/httpdiff -corpus testdata/http/mm-refresh.jsonl -out "$out/pair/httpdiff"
