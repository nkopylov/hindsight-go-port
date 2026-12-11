#!/bin/sh
# Heavy-command semaphore. Usage: see heavy.py.
exec python3 -I "$(dirname "$0")/heavy.py" "$@"
