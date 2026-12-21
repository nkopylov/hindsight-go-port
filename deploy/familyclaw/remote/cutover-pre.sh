#!/bin/sh
# Read-only pre-checks of the switch to the go-only topology. Args: WINDOW_DAYS (the hsfront log must cover that
# many days and hold no request served by Python; 0 checks the whole log without an age). Prints key=value facts
# and one "FAIL ..." line per failed check; exits 1 when any failed.
window=$1
fails=0
fact() { echo "$1=$2"; }
fail() {
	echo "FAIL $*"
	fails=$((fails + 1))
}
q() {
	PGPASSWORD=hindsight PGOPTIONS='-c default_transaction_read_only=on' "$PG_BIN/psql" -X -q -At -v ON_ERROR_STOP=1 \
		-h 127.0.0.1 -p 5432 -U hindsight -d hindsight -c "$1"
}

fact topology "$(topology)"
[ "$(topology)" = hybrid ] || fail "the topology is $(topology), not hybrid"
for u in hindsight.service hindsight-go.service hsfront.service; do
	s=$(systemctl is-active "$u" 2>/dev/null || true)
	fact "$u" "$s"
	[ "$s" = active ] || fail "$u is $s"
done
fact pg0_owner "$(pg_owner)"
[ "$(pg_owner)" = hindsight.service ] || fail "pg0 runs in $(pg_owner), not hindsight.service"

release=$(readlink "$GO_HOME/current" 2>/dev/null || true)
release=${release##*/}
kit=$(sed -n 's/^stamp=//p' "$KIT/VERSION" 2>/dev/null || true)
fact release "$release"
fact kit "${kit:-none}"
[ -n "$kit" ] && [ "$kit" = "$release" ] || fail "$KIT is not the kit of the current release (deploy it with install.sh first)"
[ -f "$KIT/units/go-only/hindsight-go.service" ] && [ -f "$KIT/env/go-only.env" ] || fail "$KIT has no go-only unit or env file"
if [ -x "$GO_PG0" ]; then
	fact pg0_binary "$GO_PG0"
elif [ -x "$PY_PG0" ]; then
	fact pg0_binary "$PY_PG0 (copied to $GO_PG0 by the switch)"
else
	fail "no pg0 binary at $GO_PG0 or $PY_PG0"
fi
! grep -q '^HINDSIGHT_API_DATABASE_URL=' "$PY_ENV" || fail "$PY_ENV sets HINDSIGHT_API_DATABASE_URL; Go would not start pg0"
[ -z "$(stray_dotenv)" ] || fail "$(stray_dotenv) would override the env files of the unit; move its keys there"
if out=$("$GO_HOME/current/hindsight-api" check-config --env-file "$PY_ENV" --env-file "$KIT/env/go-only.env" \
	--working-dir "$GO_HOME" 2>&1); then
	fact check_config "$out"
else
	fail "check-config of the go-only env: $out"
fi

pinned=$(sed -n 's/^HSFRONT_PYTHON_ROUTES=//p' "$GO_HOME/hsfront.env" 2>/dev/null | tr -d '"')
fact hsfront_pinned_to_python "${pinned:-none}"
[ -z "$pinned" ] || fail "routes are pinned to Python: $pinned"
skipped=$(sed -n 's/^HINDSIGHT_GO_WORKER_SKIP_TYPES=//p' "$GO_HOME/worker.env" 2>/dev/null | tr -d '"')
fact go_worker_skip_types "${skipped:-none}"
[ -z "$skipped" ] || fail "task types are left to Python: $skipped"
fact mcp_side_expected "$(mcp_expected_side)"
[ "$(mcp_expected_side)" = go ] || fail "HINDSIGHT_GO_SERVE_MCP is false"

first=$(journalctl -u hsfront.service -o short-unix --no-pager 2>/dev/null | sed -n '1s/^\([0-9]*\).*/\1/p')
now=$(date +%s)
if [ -z "$first" ]; then
	fail "the hsfront log is empty"
else
	days=$(((now - first) / 86400))
	fact hsfront_log_days "$days"
	[ "$days" -ge "$window" ] || fail "the hsfront log covers $days days, not $window"
fi
since=0
[ "$window" = 0 ] || since=$((now - window * 86400))
served=$(journalctl -u hsfront.service --since "@$since" -o cat --no-pager 2>/dev/null | grep -c '"side":"python"' || true)
fact python_served_in_window "$served"
[ "$served" = 0 ] || fail "$served requests were served by Python in the window"

open=$(q "SELECT count(*) FROM async_operations WHERE status IN ('pending', 'processing')")
fact ops_open "$open"
[ "$open" = 0 ] || fail "$open operations are pending or processing"
python_only=$(q "SELECT count(*) FROM async_operations WHERE operation_type NOT IN ('retain', 'batch_retain', 'graph_maintenance', 'consolidation', 'refresh_mental_model', 'webhook_delivery') OR task_payload ? '_file_metadata'")
fact ops_python_only_types "$python_only"
[ "$python_only" = 0 ] || fail "$python_only operations of types only Python runs"

last=$(find /root/backups/hindsight -name 'hindsight-*.dump' -mmin -1500 2>/dev/null | wc -l)
fact backups_last_25h "$last"
[ "$last" -ge 1 ] || fail "no backup in the last 25 hours (hindsight-backup.timer)"
free=$(df -Pm /root | awk 'NR == 2 {print $4}')
fact disk_free_root_mb "$free"
[ "$free" -ge 1024 ] || fail "less than 1 GB free for the backup"
fact pre_check_failures "$fails"
[ "$fails" = 0 ]
