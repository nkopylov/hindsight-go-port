#!/usr/bin/env bash
# bash, not sh: dash (Ubuntu's /bin/sh) drops exported bash functions on the way to the command.
# Heavy-command semaphore. Usage: see heavy.py.
exec python3 -I "$(dirname "$0")/heavy.py" "$@"
