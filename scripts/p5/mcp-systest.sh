#!/usr/bin/env bash
# P5.29 check: system test 114 (scripts/p5/mcp-systest.txt) on the Go server, compared by scripts/gates/systest.sh with
# the Python baseline. On the prod freeze two of its four tests fail in Python too (H-ST1).
#   scripts/p5/mcp-systest.sh [--runs N]
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
bin=$(scripts/harness/build.sh)
HINDSIGHT_SYSTEST_SERVER_CMD="$bin/hindsight-api" HINDSIGHT_SYSTEST_WORKER_CMD="$bin/hindsight-api worker" \
  scripts/gates/systest.sh --list scripts/p5/mcp-systest.txt --baseline baselines/python-1.3.0/systest.json \
  --skip /dev/null --racy /dev/null --label p529-go --pg0 hindsight-systest-p529:15494 "$@"
