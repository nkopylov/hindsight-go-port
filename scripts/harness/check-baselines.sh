#!/bin/sh
# Gate G0.12: baselines and check results recorded. Usage: see check_baselines.py.
set -eu
exec python3 -I "$(dirname "$0")/check_baselines.py" "$@"
