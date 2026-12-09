#!/bin/sh
# Phase-5 preflight (plan phase 5, P5.0): exit 0 when nothing blocks the milestones asked for.
#   preflight.sh [--milestone 5A|5B|5C|all] [--out runs/p5/preflight.json]
# Checks: reference doctor and versions, phase gates G1/G2-prod/M3a/G4-prod/G4-full, prompt/schema/MCP golden
# --check runs, MCP kb-off goldens (39/36 and the MCP_INSTRUCTIONS/MCP_ENABLED_TOOLS variants), reflect tool
# definitions, §2 Go packages, phase-4 hooks (scripts/p5/phase4-hooks.tsv), S20, pyoracle, system-tests baseline.
set -u
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root" || exit 1
py=.venv-ref/bin/python
if [ ! -x "$py" ]; then
	echo "FAIL  reference venv: $py missing (scripts/harness/setup-ref.sh)"
	exit 1
fi
exec "$py" -I scripts/p5/preflight.py "$@"
