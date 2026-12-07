#!/usr/bin/env bash
# C8 (plan P0.16): exact and exact-mock knobs resolved, worker slots, chat retries.
# Result: runs/checks/C8/result.json.
set -euo pipefail
cd "$(dirname "$0")/../.."
exec go run ./cmd/hscheck c8
