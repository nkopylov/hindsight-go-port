#!/bin/sh
# Switch familyclaw from the hybrid to the go-only topology (P6.17a): Go on 127.0.0.1:8888 starts and stops the
# pg0 instance, Python and hsfront are stopped and disabled (venv, unit and env file stay on disk).
# Usage: deploy/familyclaw/cutover.sh [--dry-run] [--window-days N] [--queries FILE]
#   1. remote/cutover-pre.sh, read-only: hybrid healthy, the kit of the current release, check-config of the go-only
#      env, no pinned route or skipped type, MCP on Go, the hsfront log covers N days (default 14; 0: no age) with
#      no request served by Python, no open operation and none of a type only Python runs, a backup < 25 h old.
#   2. remote/cutover.sh, as a transient unit: recall snapshot, pre-cutover dump, the switch, the checks; any
#      failed check returns to the hybrid automatically (exit 1; 3 when the return failed too).
# --queries FILE: a recall query file on the server (default: the kit's cutover-queries.txt).
set -eu
kit=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=deploy/familyclaw/lib.sh
. "$kit/lib.sh"
window=14
queries=
while [ $# -gt 0 ]; do
	case $1 in
	--dry-run) dry=1 ;;
	--window-days)
		window=$2
		shift
		;;
	--queries)
		queries=$2
		shift
		;;
	*)
		echo "usage: $0 [--dry-run] [--window-days N] [--queries FILE]" >&2
		exit 2
		;;
	esac
	shift
done
case $window in '' | *[!0-9]*)
	echo "cutover: --window-days wants a number" >&2
	exit 2
	;;
esac
case $queries in *[!A-Za-z0-9/._-]*)
	echo "cutover: --queries wants a plain path" >&2
	exit 2
	;;
esac
if ! on_server "pre-checks (read-only)" cutover-pre.sh "$window"; then
	echo "cutover: a pre-check failed; nothing was changed" >&2
	exit 1
fi
on_server_detached "switch to go-only" cutover.sh ${queries:+"$queries"} && rc=0 || rc=$?
case $rc in
0) echo "cutover: go-only; next: deploy/familyclaw/status.sh --expect go-only" ;;
1) echo "cutover: FAILED and returned to the hybrid; deploy/familyclaw/status.sh --expect hybrid" >&2 ;;
*) echo "cutover: FAILED and the return to the hybrid failed too (exit $rc); check the server by hand" >&2 ;;
esac
exit "$rc"
