#!/usr/bin/env bash
# C9 (plan P0.17): query analyzer with all dateparser locales (prod) vs en,ru,de (H-2), on the v1.3.0
# golden without Han keys (H-10) plus corpus queries. Result: runs/checks/C9/result.json.
# Usage: C9-query-analyzer.sh [--private]
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
exec "$root/.venv-ref/bin/python" -I "$root/harness/checks/c9_query_analyzer.py" \
	--root "$root" --out "$root/runs/checks/C9" "$@"
