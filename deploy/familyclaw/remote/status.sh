#!/bin/sh
# Service state and health. Args: [hybrid|go-only|python] (expected topology; any mismatch counts as a failure).
expect=${1:-}
fails=0
fact() { printf '%s\t%s\n' "$1" "$2"; }
want() {
	if [ -z "$expect" ] || [ "$2" = "$3" ]; then
		fact "$1" "$2"
	else
		fact "$1" "$2 (want $3)"
		fails=$((fails + 1))
	fi
}
state() { systemctl is-active "$1" 2>/dev/null || true; }
# want_off UNIT: disabled, or not-found once P6.17 removed the unit
want_off() {
	e=$(systemctl is-enabled "$1" 2>/dev/null || true)
	e=${e:-not-found}
	if [ "$e" = not-found ]; then want "$1_enabled" "$e" not-found; else want "$1_enabled" "$e" disabled; fi
}
http() { curl -s -o /dev/null -w '%{http_code}' --max-time 10 "$1" || true; }

dropin=absent
[ -f "$DROPIN/hybrid-port.conf" ] && dropin=present
release=$(readlink "$GO_HOME/current" 2>/dev/null || echo -)
fact release "${release##*/}"
fact topology "$(topology)"
fact pg0_owner "$(pg_owner)"
fact alembic_version "$(PGPASSWORD=hindsight PGOPTIONS='-c default_transaction_read_only=on' "$PG_BIN/psql" -X -q -At -h 127.0.0.1 \
	-p 5432 -U hindsight -d hindsight -c 'SELECT version_num FROM alembic_version' 2>/dev/null || echo -)"
pinned=$(sed -n 's/^HSFRONT_PYTHON_ROUTES=//p' "$GO_HOME/hsfront.env" 2>/dev/null | tr -d '"' || true)
fact hsfront_pinned_to_python "${pinned:-none}"
skipped=$(sed -n 's/^HINDSIGHT_GO_WORKER_SKIP_TYPES=//p' "$GO_HOME/worker.env" 2>/dev/null | tr -d '"' || true)
fact go_worker_skip_types "${skipped:-none}"
fact hindsight-backup.timer "$(state hindsight-backup.timer)"
last=$(find /root/backups/hindsight -name 'hindsight-*.dump' -printf '%T@ %f\n' 2>/dev/null | sort -n | tail -n 1)
if [ -n "$last" ]; then
	age_h=$((($(date +%s) - ${last%%.*}) / 3600))
	fact last_backup "${last#* } (${age_h}h ago)"
else
	fact last_backup none
fi
fact hindsight-invariants.timer "$(state hindsight-invariants.timer)"
inv=/var/lib/hindsight-invariants
if [ -f "$inv/last.json" ]; then
	last=$(sed -n 's/^  "summary": "\(.*\)",$/\1/p' "$inv/last.json")
	last="$last ($((($(date +%s) - $(stat -L -c %Y "$inv/last.json")) / 3600))h ago)"
else
	last="no report"
fi
if [ "$(state hindsight-invariants.service)" = failed ] || grep -qs '^  "ok": false' "$inv/last.json"; then
	fact last_invariants "FAILED: $last"
	[ -z "$expect" ] || fails=$((fails + 1))
else
	fact last_invariants "$last"
fi
fact invariants_alerts "$(find "$inv/alerts" -name '*-prod.json' 2>/dev/null | sort | awk -F/ '{ last = $NF } END { print NR (NR ? " (last " last ")" : "") }')"
for u in hindsight.service hindsight-go.service hsfront.service; do
	fact "memory_mb_$u" "$(systemctl show -p MemoryCurrent --value "$u" 2>/dev/null | awk '{ if ($1 ~ /^[0-9]+$/) print int($1 / 1048576); else print "-" }')"
done

case $expect in
hybrid | '')
	want topology "$(topology)" hybrid
	want hindsight.service "$(state hindsight.service)" active
	want hindsight-go.service "$(state hindsight-go.service)" active
	want hsfront.service "$(state hsfront.service)" active
	want python_port_dropin "$dropin" present
	want front_version_8888 "$(http http://127.0.0.1:8888/v1/version)" 200
	want front_healthz_8888 "$(http http://127.0.0.1:8888/healthz)" 200
	since=$(date +%s)
	want front_mcp_8888 "$(mcp_status 8888)" 200
	want front_mcp_side_8888 "$(mcp_side "$since")" "$(mcp_expected_side)"
	want go_health_8890 "$(http http://127.0.0.1:8890/health)" 200
	want python_health_8889 "$(http http://127.0.0.1:8889/health)" 200
	;;
go-only)
	want topology "$(topology)" go-only
	want hindsight.service "$(state hindsight.service)" inactive
	want_off hindsight.service
	want hsfront.service "$(state hsfront.service)" inactive
	want_off hsfront.service
	want hindsight-go.service "$(state hindsight-go.service)" active
	want hindsight-go.service_enabled "$(systemctl is-enabled hindsight-go.service 2>/dev/null || true)" enabled
	want go_listens_8888 "$(go_listens 8888)" yes
	want pg0_postmasters "$(postmasters | wc -l | tr -d ' ')" 1
	want pg0_in_go_unit "$(pg_owner)" hindsight-go.service
	want go_health_8888 "$(http http://127.0.0.1:8888/health)" 200
	want go_version_8888 "$(http http://127.0.0.1:8888/v1/version)" 200
	want go_mcp_8888 "$(mcp_status 8888)" 200
	want pg0_binary "$([ -x "$GO_PG0" ] && echo present || echo missing)" present
	;;
python)
	want hindsight.service "$(state hindsight.service)" active
	want hindsight-go.service "$(state hindsight-go.service)" inactive
	want hsfront.service "$(state hsfront.service)" inactive
	want python_port_dropin "$dropin" absent
	want python_health_8888 "$(http http://127.0.0.1:8888/health)" 200
	;;
*)
	echo "status: expect must be hybrid, go-only or python" >&2
	exit 2
	;;
esac
fact status_failures "$fails"
[ "$fails" = 0 ]
