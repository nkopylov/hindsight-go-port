#!/usr/bin/env bash
# P5.12/P5.13 input: per scenario, the database Python leaves after a strict replay (exact profile) as a
# pg_dump archive, and each reflect step's exchange, in runs/p5/agent-snapshot/ for TestAgentReplay.
#   scripts/p5/agent-snapshot.sh [scenario...]
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
out=${P5_AGENT_SNAPSHOT:-runs/p5/agent-snapshot}
hsrun=${HSRUN:-runs/cache/bin/hsrun}
[ -n "${HSRUN:-}" ] || go build -o "$hsrun" ./cmd/hsrun

scenarios=("$@")
[ ${#scenarios[@]} -gt 0 ] || scenarios=(R01-low-observations R02-mid-fresh-pages R03-high-expand-read
  R05-absent-before-recall R06-search-first R07-invented-tool R08-format-reask R14-iteration-cap R15-llm-errors
  R04-directives R09-compaction R10-map-reduce R11-empty-done R12-length-rewrite R13-structured
  R18-output-language R19-mission-disposition)
mkdir -p "$out"
for scen in "${scenarios[@]}"; do
  /bin/rm -rf "${out:?}/replay" "${out:?}/$scen" "${out:?}/$scen.dump"
  "$hsrun" run --server python --profile exact --mode replay --recordings testdata/cassettes \
    --scenario "$scen" --out "$out/replay" >"$out/replay-$scen.log" 2>&1
  grep -q '^identical: true, misses: 0' "$out/replay-$scen.log" || { echo "$scen: python replay not clean" >&2; exit 1; }
  "$hsrun" pg-dump --pgdata "$out/replay/$scen/pgdata" --out "$out/$scen.dump"
  mkdir -p "$out/$scen"
  for d in "$out/replay/$scen/steps/"*-reflect*; do
    cp "$d/exchange.json" "$out/$scen/$(basename "$d").json"
  done
  /bin/rm -rf "$out/replay"
  echo "$scen: $out/$scen.dump"
done
