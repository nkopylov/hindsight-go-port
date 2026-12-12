#!/bin/sh
# Runs TLC over tla/cfg/*.cfg. Usage: see tlcrun.py --help.
set -eu
exec python3 -I "$(dirname "$0")/tlcrun.py" "$@"
