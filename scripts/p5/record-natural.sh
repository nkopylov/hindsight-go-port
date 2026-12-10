#!/usr/bin/env bash
# Natural phase-5 cassettes (plan P5.15): Python records corpus/p5/<id>-*.yaml against the real model through
# OpenRouter into testdata/cassettes/p5/<scenario>/, under the shared spend cap; then two strict Python replays
# of the new cassette must be identical with 0 misses.
#   scripts/p5/record-natural.sh N02 N03
# The key is read from $OPENROUTER_ENV (default ~/.config/hindsight-go-port/openrouter.env) into this shell only.
# Cost summary of every natural cassette: scripts/p5/recording-cost.sh.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
cap=${P5_BUDGET_USD:-13.50}
ledger=${SPEND_LEDGER:-$HOME/.config/hindsight-go-port/spend.json}
out=${P5_RECORD_OUT:-runs/p5/record-natural}
hsrun=${HSRUN:-runs/cache/bin/hsrun}
[ -n "${HSRUN:-}" ] || go build -o "$hsrun" ./cmd/hsrun
[ $# -gt 0 ] || { echo "usage: $0 N02 [N03 ...]" >&2; exit 2; }

set -a
# shellcheck disable=SC1090
. "${OPENROUTER_ENV:-$HOME/.config/hindsight-go-port/openrouter.env}"
set +a
: "${OPENROUTER_API_KEY:?}"

rc=0
for id in "$@"; do
  scen=$(basename "$(ls corpus/p5/"$id"-*.yaml)" .yaml)
  /bin/rm -rf "testdata/cassettes/p5/$scen" "$out/p515-$id" "$out/verify-$id"
  if ! "$hsrun" run --server python --profile exact --mode record --upstream https://openrouter.ai/api/v1 \
    --recordings testdata/cassettes --budget-usd "$cap" --budget-ledger "$ledger" --quiesce-timeout 60m \
    --scenario "$scen" --out "$out/p515-$id"; then
    echo "record $scen: FAILED" >&2; rc=1; continue
  fi
  if env -u OPENROUTER_API_KEY "$hsrun" repeat --server python --runs 2 --profile exact --mode replay \
    --recordings testdata/cassettes --drop-pgdata --scenario "$scen" --out "$out/verify-$id"; then
    echo "record $scen: recorded, two strict replays identical"
  else
    echo "record $scen: replays differ or miss" >&2; rc=1
  fi
done
exit $rc
