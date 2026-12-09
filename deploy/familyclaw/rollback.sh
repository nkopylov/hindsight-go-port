#!/bin/sh
# One command back to pure Python on familyclaw: stops and disables hsfront and Go, removes the Python port
# drop-in, restarts Python on 127.0.0.1:8888 and waits for its /health. The database is not touched; Go's
# leftover 'processing' rows are counted and the command that releases them is printed.
# Usage: deploy/familyclaw/rollback.sh [--dry-run]
set -eu
kit=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=deploy/familyclaw/lib.sh
. "$kit/lib.sh"
case ${1:-} in
--dry-run) dry=1 ;;
'') ;;
*)
	echo "usage: $0 [--dry-run]" >&2
	exit 2
	;;
esac
on_server "rollback to pure Python" rollback.sh
