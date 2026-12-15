#!/bin/sh
# go-only -> hybrid on familyclaw: Go stops (and with it pg0), Python starts pg0 again on :8889, Go on :8890 and
# hsfront on :8888 come back, with the units of the last deployed release. The database is not touched.
# Usage: deploy/familyclaw/rollback-to-hybrid.sh [--dry-run]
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
on_server_detached "go-only -> hybrid" to-hybrid.sh
