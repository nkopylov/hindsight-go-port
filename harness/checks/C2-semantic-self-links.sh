#!/usr/bin/env bash
# C2 (plan P0.16): semantic self-links after retain = world+experience units (17 F4).
# Result: runs/checks/C2/result.json.
set -euo pipefail
cd "$(dirname "$0")/../.."
exec go run ./cmd/hscheck c2
