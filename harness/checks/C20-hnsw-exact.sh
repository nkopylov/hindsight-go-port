#!/usr/bin/env bash
# C20 (plan P0.17): idx_mental_models_embedding_hnsw top-k vs seq scan for < 1000 rows under the server's session GUCs.
# Result: runs/checks/C20/result.json.
set -euo pipefail
cd "$(dirname "$0")/../.."
exec go run ./cmd/hscheck c20
