#!/usr/bin/env bash
# Plan P5.28 / G5.8: the MCP unit tests of api-slim (02 §8) are each ported (a passing Go test) or excluded
# with a class, per docs/port/upstream-tests-mcp.tsv.
#   scripts/p5/mcp-ported-count.sh     prints ported/excluded and the counts per class; exit 0 when consistent
# HS_NO_CACHE=1 runs the Go tests with -count=1.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
tmp=$(mktemp -d)
trap '/bin/rm -rf "$tmp"' EXIT

count=()
[ "${HS_NO_CACHE:-0}" = 1 ] && count=(-count=1)
status=0
go test ${count[@]+"${count[@]}"} -json ./internal/mcp/... >"$tmp/go.json" || status=$?
if [ "$status" -ne 0 ]; then
	jq -r 'select(.Action=="fail" and .Test!=null) | "FAIL \(.Package) \(.Test)"' "$tmp/go.json" >&2 || true
	echo "mcp-ported-count: go test ./internal/mcp/... failed" >&2
fi
python3 -I tools/port/check_mcp_tsv.py --go-json "$tmp/go.json" || status=1
exit "$status"
