#!/usr/bin/env bash
# P4.16 check: httpdiff of the webhook routes on testdata/http/webhooks.jsonl, then specdiff over its
# observations.
#   scripts/p4/webhooks-httpdiff.sh [servers]      (default python,go; python,python is the self-check)
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
servers=${1:-python,go}
out=${P4_WH_OUT:-runs/p4/webhooks-httpdiff/${servers/,/-}}
bin=$(scripts/harness/build.sh)

/bin/rm -rf "$out"
mkdir -p "$out"
rc=0
"$bin/hsrun" pair --profile p1-ref --server "$servers" --go-bin "$bin/hindsight-api" --out "$out/pair" -- \
  "$bin/httpdiff" -corpus testdata/http/webhooks.jsonl -out "$out/httpdiff" || rc=1
go run ./tools/specdiff -observed "$out/httpdiff" -out "$out/specdiff.json" || rc=1
exit $rc
