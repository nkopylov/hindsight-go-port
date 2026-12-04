#!/bin/sh
# Pre-commit guard against committing private data. Usage: see guard_private.py.
set -eu
exec python3 -I "$(dirname "$0")/guard_private.py" "$@"
