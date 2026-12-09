#!/usr/bin/env bash
# Phase-5 replay check (plan §4.0): each corpus/p5 scenario replays its testdata/cassettes/p5 cassette
# on Python and on Go in strict mode, then hsrun compare (no misses, equal dumps and answers).
#   scripts/p5/replay.sh M13 R04 ...      (default: every corpus/p5 scenario)
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
profile=${P5_PROFILE:-exact}
out=${P5_REPLAY_OUT:-runs/p5/replay}
hsrun=runs/cache/bin/hsrun
gobin=runs/cache/bin/hindsight-api
go build -o "$hsrun" ./cmd/hsrun
go build -o "$gobin" ./cmd/hindsight-api

ids=("$@")
if [ ${#ids[@]} -eq 0 ]; then
  for f in corpus/p5/*.yaml; do b=$(basename "$f" .yaml); ids+=("${b%%-*}"); done
fi

rc=0
for id in "${ids[@]}"; do
  scen=$(basename "$(ls corpus/p5/"$id"-*.yaml)" .yaml)
  ok=1
  for server in python go; do
    if ! "$hsrun" run --server "$server" --go-bin "$gobin" --profile "$profile" --mode replay \
      --recordings testdata/cassettes --scenario "$scen" --out "$out/$server" --drop-pgdata; then
      ok=0
    fi
  done
  if [ $ok = 1 ] && "$hsrun" compare "$out/python/$scen" "$out/go/$scen"; then
    echo "replay $scen: green"
  else
    echo "replay $scen: FAILED" >&2
    rc=1
  fi
done
exit $rc
