#!/usr/bin/env bash
# Builds the phase-1 seed testdata/seed/p1.dump (plan P1.24): the reference under exact-mock with the
# worker on plays testdata/seed/p1-seed.yaml (retain + consolidation), then hsrun pg-dump applies the
# synthetic SQL fixtures and writes the pg_dump -Fc archive.
#   make-p1-seed.sh            build and replace testdata/seed/p1.dump
#   make-p1-seed.sh --check    build twice and compare the canonical dumps (hsdump); writes nothing
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"

check=0
case "${1:-}" in
  --check) check=1 ;;
  "") ;;
  *) echo "usage: $0 [--check]" >&2; exit 2 ;;
esac

scenario=testdata/seed/p1-seed.yaml
t0=$(sed -n 's/^t0: "\(.*\)"$/\1/p' "$scenario")
fixtures=(testdata/seed/p1-mm.sql testdata/seed/p1-ops.sql)

mkdir -p runs
work=$(mktemp -d "$root/runs/p1-seed.XXXXXX")
cleanup() { /bin/rm -rf "$work"; }
trap cleanup EXIT

go build -o "$work/hsrun" ./cmd/hsrun
go build -o "$work/hsdump" ./cmd/hsdump

build() { # $1: run name
  local run=$work/$1
  "$work/hsrun" run --profile exact-mock --scenario "$scenario" --out "$run" >"$run.log" 2>&1 ||
    { tail -40 "$run.log" >&2; echo "make-p1-seed: reference run $1 failed (log above)" >&2; return 1; }
  local sql=()
  for f in "${fixtures[@]}"; do sql+=(--sql "$f"); done
  "$work/hsrun" pg-dump --pgdata "$run/p1-seed/pgdata" --out "$run.dump" "${sql[@]}" --uncompressed \
    --hsdump "$run.hsdump" --t0 "$t0" >/dev/null
}

build run1
if [ "$check" = 1 ]; then
  build run2
  if "$work/hsdump" diff "$work/run1.hsdump" "$work/run2.hsdump"; then
    echo "make-p1-seed: --check ok, two runs give the same hsdump"
  else
    trap - EXIT
    echo "make-p1-seed: --check FAILED, dumps differ (kept in $work)" >&2
    exit 1
  fi
else
  cp "$work/run1.dump" testdata/seed/p1.dump
  echo "make-p1-seed: wrote testdata/seed/p1.dump ($(wc -c <testdata/seed/p1.dump | tr -d ' ') bytes)"
fi
