#!/usr/bin/env bash
# Captures the database snapshots the consolidation driver (plan P4.20) replays: the Python server
# runs the given P4.3 scenarios on replay with tools/oracle/consolidation_snapshot on PYTHONPATH,
# which copies every table before each consolidation batch. Output:
# testdata/consolidation/snapshots/<bank_id>/<n>/{<table>.csv,batch.json}.
#
# usage: tools/oracle/consolidation_snapshots.sh C01-hermes-shared-append,C02-... [hsrun flags]
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
scenarios=${1:?scenario list}
shift
work="$root/out/p420-snap.$$"
dest="$root/testdata/consolidation/snapshots"
profile="p420-snap-$$"
pfile="$root/harness/profiles/$profile.env"
cleanup() { /bin/rm -rf "$work" "$pfile"; }
trap cleanup EXIT
mkdir -p "$work/snap"
cat >"$pfile" <<EOF
include exact-queue-consol.env
PYTHONPATH=$root/tools/oracle/consolidation_snapshot
P420_SNAPSHOT_DIR=$work/snap
EOF
(cd "$root" && go build -o "$work/hsrun" ./cmd/hsrun)
"$work/hsrun" run --server python --profile "$profile" --mode replay --recordings "$root/recordings" \
  --scenario "$scenarios" --out "$work/run" --drop-pgdata "$@"
for f in "$work"/snap/*/*/*.csv; do
  [ "$(wc -l <"$f")" -le 1 ] && /bin/rm -f "$f"
done
for bank in "$work"/snap/*; do
  /bin/rm -rf "${dest:?}/$(basename "$bank")"
  mkdir -p "$dest"
  cp -R "$bank" "$dest/"
done
du -sh "$dest"/*
