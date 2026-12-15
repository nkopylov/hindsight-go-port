#!/bin/sh
# G6.9 offline quality (plan phase 6 §5, P6.15). Usage: see quality_gate.py.
exec python3 -I "$(dirname "$0")/quality_gate.py" "$@"
