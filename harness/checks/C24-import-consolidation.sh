#!/usr/bin/env bash
# C24 (plan P0.16): SciFact bank import: queued consolidation and chat calls.
# Result: runs/checks/C24/result.json.
set -euo pipefail
cd "$(dirname "$0")/../.."
exec go run ./cmd/hscheck c24
