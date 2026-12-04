#!/usr/bin/env bash
# C23 (plan P0.17): startup DDL under exact.env and canonical pg_dump --schema-only vs the committed 03 dump.
# Result: runs/checks/C23/result.json.
set -euo pipefail
cd "$(dirname "$0")/../.."
exec go run ./cmd/hscheck c23
