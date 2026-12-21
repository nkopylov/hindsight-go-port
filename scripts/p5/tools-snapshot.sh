#!/usr/bin/env bash
# P5.11 input: the databases Python leaves after replaying R02, R03, R17 and R05 (strict, exact profile), as
# pg_dump archives in runs/p5/tools-snapshot/<scenario>.dump for TestOracleOnSnapshot.
#   scripts/p5/tools-snapshot.sh
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
out=${P5_TOOLS_SNAPSHOT:-runs/p5/tools-snapshot}
hsrun=${HSRUN:-runs/cache/bin/hsrun}
[ -n "${HSRUN:-}" ] || go build -o "$hsrun" ./cmd/hsrun

/bin/rm -rf "$out"
mkdir -p "$out"
for scen in R02-mid-fresh-pages R03-high-expand-read R17-tags R05-absent-before-recall; do
  "$hsrun" run --server python --profile exact --mode replay --recordings testdata/cassettes \
    --scenario "$scen" --out "$out/replay" >"$out/replay-$scen.log" 2>&1
  "$hsrun" pg-dump --pgdata "$out/replay/$scen/pgdata" --out "$out/$scen.dump"
  /bin/rm -rf "$out/replay"
  echo "$scen: $out/$scen.dump"
done
