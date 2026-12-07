#!/usr/bin/env bash
# C6 (plan P0.16): hindsight.embedding_model for openai+base URL vs openrouter.
# Result: runs/checks/C6/result.json.
set -euo pipefail
cd "$(dirname "$0")/../.."
exec go run ./cmd/hscheck c6
