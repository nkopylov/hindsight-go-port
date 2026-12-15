#!/bin/sh
# State of the familyclaw deployment: services, health, release, backups, queue and consolidation lag
# (remote/status.sql, read-only) and the hsfront log of the window (requests per side, 5xx, replays).
# Usage: deploy/familyclaw/status.sh [--expect hybrid|go-only|python] [--hours N] [--dry-run]
# With --expect, exits 1 when the topology differs or an operation failed in the window.
set -eu
kit=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=deploy/familyclaw/lib.sh
. "$kit/lib.sh"
expect=
hours=24
while [ $# -gt 0 ]; do
	case $1 in
	--expect)
		expect=$2
		shift
		;;
	--hours)
		hours=$2
		shift
		;;
	--dry-run) dry=1 ;;
	*)
		echo "usage: $0 [--expect hybrid|go-only|python] [--hours N] [--dry-run]" >&2
		exit 2
		;;
	esac
	shift
done
case $hours in '' | *[!0-9]*)
	echo "status: --hours wants a number" >&2
	exit 2
	;;
esac
tab=$(printf '\t')
psql_cmd="$FC_PGENV $FC_PG_BIN/psql -X -q -At -F '$tab' -v ON_ERROR_STOP=1 -v hours=$hours -v go_worker=$GO_WORKER_ID $FC_PGCONN"
journal_cmd="journalctl -u hsfront.service --since '$hours hours ago' -o cat --no-pager"
if [ -n "$dry" ]; then
	on_server "services and health" status.sh "$expect"
	printf '\n### queue and consolidation (read-only)\n$ ssh %s "%s" < remote/status.sql\n' "$FC_HOST" "$psql_cmd"
	printf '\n### hsfront log\n$ ssh %s "%s" | grep "^{" | jq -s -r -f hsfront-summary.jq\n' "$FC_HOST" "$journal_cmd"
	exit 0
fi

rc=0
echo "== services (expect ${expect:-any})"
on_server "services and health" status.sh "$expect" || rc=1
echo "== queue and consolidation, last ${hours}h"
sql=$(remote_exec "$psql_cmd" <"$kit/remote/status.sql")
printf '%s\n' "$sql"
failed=$(printf '%s\n' "$sql" | awk -F'\t' '$1 == "ops_failed_window" {print $2}')
if [ -n "$expect" ] && [ "${failed:-0}" != 0 ]; then
	echo "FAIL: $failed operations failed in the last ${hours}h"
	rc=1
fi
echo "== hsfront log, last ${hours}h"
remote_exec "$journal_cmd" | grep '^{' | jq -s -r -f "$kit/hsfront-summary.jq" || true
exit $rc
