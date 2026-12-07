#!/usr/bin/env bash
# C1 (plan P0.16): null fields in recall and other bodies (trace:false gives "trace": null).
# Result: runs/checks/C1/result.json.
set -euo pipefail
cd "$(dirname "$0")/../.."
exec go run ./cmd/hscheck c1
