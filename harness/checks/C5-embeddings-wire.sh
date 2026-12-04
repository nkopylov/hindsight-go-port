#!/usr/bin/env bash
# C5 (plan P0.16): /embeddings bodies (base64, no dimensions, startup probe) and the SDK decoder.
# Result: runs/checks/C5/result.json.
set -euo pipefail
cd "$(dirname "$0")/../.."
exec go run ./cmd/hscheck c5
