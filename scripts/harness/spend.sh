#!/bin/sh
# Phase-0 spend report (ledger + live key usage delta). Usage: see spend.py.
set -eu
exec python3 -I "$(dirname "$0")/spend.py" "$@"
