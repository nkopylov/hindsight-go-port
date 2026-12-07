#!/usr/bin/env bash
# C3 (plan P0.16): served /openapi.json vs the committed one; diff in testdata/openapi/.
# Result: runs/checks/C3/result.json.
set -euo pipefail
cd "$(dirname "$0")/../.."
exec go run ./cmd/hscheck c3
