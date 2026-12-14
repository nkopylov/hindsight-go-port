#!/usr/bin/env bash
# P5.20 check: httpdiff testdata/http/pages.jsonl (the 8 page routes and their 8 knowledge-base aliases)
# under hsrun pair, p1-ref profile (MockLLM, worker off).
#   scripts/p5/pages-httpdiff.sh [servers]      (default python,go; python,python is the self-check)
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
servers=${1:-python,go}
out=${P5_PAGES_OUT:-runs/p5/pages-httpdiff}
bin=$(scripts/harness/build.sh)
/bin/rm -rf "$out"
mkdir -p "$out"
"$bin/hsrun" pair --profile p1-ref --server "$servers" --go-bin "$bin/hindsight-api" --out "$out/pair" -- \
  "$bin/httpdiff" -corpus testdata/http/pages.jsonl -out "$out/httpdiff"
