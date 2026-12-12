#!/bin/sh
# Pins routes to Python in hsfront on familyclaw and restarts hsfront only (Go and Python keep running).
# ROUTES: comma-separated "METHOD TEMPLATE" as in the hsfront log's method and route; '' unpins all.
# Usage: deploy/familyclaw/pin.sh [--dry-run] 'POST /v1/default/banks/{bank_id}/memories/recall'
#        deploy/familyclaw/pin.sh ''
set -eu
kit=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=deploy/familyclaw/lib.sh
. "$kit/lib.sh"
if [ "${1:-}" = --dry-run ]; then
	dry=1
	shift
fi
[ $# = 1 ] || {
	echo "usage: $0 [--dry-run] 'METHOD TEMPLATE[,METHOD TEMPLATE...]' | ''" >&2
	exit 2
}
case $1 in *[!A-Za-z0-9_/{}:.,\ -]*)
	echo "pin: unexpected character in $1" >&2
	exit 2
	;;
esac
cmd="HSFRONT_PYTHON_ROUTES='$1' sh -s"
if [ -n "$dry" ]; then
	printf '\n### pin routes to Python\n$ ssh %s "%s"  <<< remote/common.sh + remote/pin.sh\n' "$FC_HOST" "$cmd"
	sed -e '/^#!/d' -e 's/^/  | /' "$kit/remote/pin.sh"
	exit 0
fi
echo "familyclaw: pin routes to Python: ${1:-none}" >&2
cat "$kit/remote/common.sh" "$kit/remote/pin.sh" | remote_exec "$cmd"
