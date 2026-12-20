#!/bin/sh
# Restores a pg_dump -Fc archive into an empty pg0 instance, in either topology. The services stop (the owner
# of pg0 stops it), the instance directory moves aside, the pg0 CLI creates the instance "hindsight" anew on port
# 5432, pg_restore loads the archive, the CLI stops it, and the services start again: the owner of pg0 starts it.
# A failure before the services start moves the old instance back. Args: DUMP (a path on the server) [RELEASE]:
# with RELEASE, current points at releases/RELEASE before the services start (the old one comes back on a failure).
dump=$1
release=${2:-}
inst=/home/openclaw/.pg0/instances/hindsight
ts=$(date -u +%Y%m%dT%H%M%SZ)
aside=$inst.pre-restore-$ts
[ -f "$dump" ] || {
	echo "restore: no archive $dump" >&2
	exit 1
}
"$PG_BIN/pg_restore" --list "$dump" >/dev/null || {
	echo "restore: pg_restore --list cannot read $dump" >&2
	exit 1
}
if [ -n "$release" ]; then
	[ -x "$GO_HOME/releases/$release/hindsight-api" ] || {
		echo "restore: no release $release in $GO_HOME/releases; nothing was changed" >&2
		exit 1
	}
	[ "$(topology)" = go-only ] || {
		echo "restore: a release with the restore is for the go-only topology; nothing was changed" >&2
		exit 1
	}
fi
was=$(readlink "$GO_HOME/current" 2>/dev/null || true)
was=${was##*/}
pg0=$GO_PG0
[ -x "$pg0" ] || pg0=$PY_PG0
pg0cli() { runuser -u openclaw -- env HOME=/home/openclaw "$pg0" "$@"; }
psql_rw() { PGPASSWORD=hindsight "$PG_BIN/psql" -X -q -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -p 5432 -U hindsight -d hindsight -c "$1"; }
topo=$(topology)
start_services() {
	if [ "$topo" = go-only ]; then
		systemctl start hindsight-go.service
		wait_http http://127.0.0.1:8888/health 300
	else
		systemctl start hindsight.service
		wait_http http://127.0.0.1:8889/health 300
		systemctl start hindsight-go.service
		wait_http http://127.0.0.1:8890/health 300
		systemctl start hsfront.service
		wait_http http://127.0.0.1:8888/healthz 60
	fi
}
undo() {
	echo "restore: FAILED: $*; the old instance comes back" >&2
	pg0cli stop --name hindsight >/dev/null 2>&1 || true
	wait_no_postmaster 60 || true
	if [ -d "$aside" ]; then
		rm -rf "$inst"
		mv "$aside" "$inst"
	fi
	[ -z "$release" ] || [ -z "$was" ] || set_current "$was"
	start_services || echo "restore: the services did not come back; check them by hand" >&2
	exit 1
}

t0=$(date +%s.%N)
if [ "$topo" = go-only ]; then
	systemctl stop hindsight-go.service
else
	systemctl stop hsfront.service hindsight-go.service hindsight.service
fi
wait_no_postmaster 60 || {
	echo "restore: a postmaster still runs on $PG_DATA ($(postmasters | xargs)); nothing was changed" >&2
	exit 1
}
mv "$inst" "$aside" || {
	start_services || true
	echo "restore: the instance could not be moved aside; nothing was changed" >&2
	exit 1
}
echo "old instance moved to $aside ($(du -sh "$aside" | cut -f1))"
pg0cli start --name hindsight --port 5432 --username hindsight --password hindsight --database hindsight >/dev/null ||
	undo "pg0 could not create the empty instance"
[ "$(psql_rw "SELECT count(*) FROM pg_tables WHERE schemaname = 'public'")" = 0 ] || undo "the new instance is not empty"
PGPASSWORD=hindsight "$PG_BIN/pg_restore" --exit-on-error -h 127.0.0.1 -p 5432 -U hindsight -d hindsight "$dump" ||
	undo "pg_restore failed"
echo "restored $(basename "$dump"): $(psql_rw "SELECT count(*) FROM pg_tables WHERE schemaname = 'public'") tables," \
	"alembic $(psql_rw 'SELECT version_num FROM alembic_version')," \
	"$(psql_rw 'SELECT count(*) FROM banks') banks, $(psql_rw 'SELECT count(*) FROM memory_units') memory units"
pg0cli stop --name hindsight >/dev/null || undo "pg0 could not stop the restored instance"
wait_no_postmaster 60 || undo "the restored instance did not stop"
if [ -n "$release" ]; then
	set_current "$release"
	echo "current release $was -> $release"
fi
start_services || {
	echo "restore: the services did not come up on the restored instance (old instance: $aside)" >&2
	exit 1
}
t1=$(date +%s.%N)
owner=$(pg_owner)
want=hindsight.service
[ "$topo" = hybrid ] || want=hindsight-go.service
[ "$owner" = "$want" ] || {
	echo "restore: pg0 runs in $owner, not $want" >&2
	exit 1
}
r=$(recall_ids 8888 'deploy health check')
case $r in http*)
	echo "restore: recall on bank family answered $r" >&2
	exit 1
	;;
esac
echo "restore done ($topo): pg0 owned by $owner, recall 200; downtime_s $(awk -v a="$t0" -v b="$t1" 'BEGIN { printf "%.1f", b - a }')"
echo "the old instance stays at $aside; delete it once the restore is confirmed"
