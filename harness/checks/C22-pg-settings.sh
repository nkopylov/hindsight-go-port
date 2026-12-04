#!/usr/bin/env bash
# C22 (plan P0.17): SHOW of postgresql.exact.conf and the session GUCs the reference sends (log_statement=all).
# Result: runs/checks/C22/result.json.
set -euo pipefail
cd "$(dirname "$0")/../.."
exec go run ./cmd/hscheck c22
