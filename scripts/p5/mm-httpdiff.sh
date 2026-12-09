#!/usr/bin/env bash
# P5.17 check: httpdiff testdata/http/mental-models.jsonl on the databases Python leaves after M01-M03.
#   scripts/p5/mm-httpdiff.sh [servers]      (default python,go; python,python is the self-check)
# Each scenario replays its testdata/cassettes/p5 cassette on Python in strict mode, the final database
# becomes a pg_dump seed, and hsrun pair restores it into both sides before the corpus runs.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
servers=${1:-python,go}
out=${P5_MM_OUT:-runs/p5/mm-httpdiff}
hsrun=runs/cache/bin/hsrun
gobin=runs/cache/bin/hindsight-api
go build -o "$hsrun" ./cmd/hsrun
go build -o "$gobin" ./cmd/hindsight-api
go build -o runs/cache/bin/httpdiff ./tools/httpdiff

/bin/rm -rf "$out"
mkdir -p "$out"
rc=0
for scen in M01-create-full M02-repeat-unchanged M03-delta-new-memory; do
  "$hsrun" run --server python --profile exact --mode replay --recordings testdata/cassettes \
    --scenario "$scen" --out "$out/replay" >"$out/replay-$scen.log" 2>&1
  "$hsrun" pg-dump --pgdata "$out/replay/$scen/pgdata" --out "$out/$scen.dump"
  echo "== $scen ($servers)"
  if ! "$hsrun" pair --profile p1-ref --server "$servers" --go-bin "$gobin" --seed "$out/$scen.dump" \
    --out "$out/pair-$scen" -- runs/cache/bin/httpdiff -corpus testdata/http/mental-models.jsonl \
    -out "$out/pair-$scen/httpdiff"; then
    rc=1
  fi
  /bin/rm -rf "$out/replay"
done
exit $rc
