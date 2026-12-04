#!/usr/bin/env bash
# C14 (plan P0.16): recall on a never-written bank, one operation_id in two banks.
# Result: runs/checks/C14/result.json.
set -euo pipefail
cd "$(dirname "$0")/../.."
exec go run ./cmd/hscheck c14
