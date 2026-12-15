#!/bin/sh
# The switch hybrid -> go-only (run by cutover.sh after cutover-pre.sh, as a transient unit). Steps: recall
# snapshot through hsfront, pre-cutover dump, pg0 binary out of the venv, hsfront stopped, queue drained, Go and
# Python stopped (Python stops pg0), go-only unit and env, Go started: it starts pg0 and serves :8888. Then the
# checks. Any failure after the first stop returns to the hybrid (to_hybrid) and exits 1; 3 when that failed too.
# Args: [QUERIES] (a file of recall queries, one per line; default the kit's cutover-queries.txt).
queries=${1:-$KIT/cutover-queries.txt}
ts=$(date -u +%Y%m%dT%H%M%SZ)
work=/root/hindsight-df/cutover-$ts
mkdir -p "$work"
chmod 0700 "$work"
q() {
	PGPASSWORD=hindsight PGOPTIONS='-c default_transaction_read_only=on' "$PG_BIN/psql" -X -q -At -v ON_ERROR_STOP=1 \
		-h 127.0.0.1 -p 5432 -U hindsight -d hindsight -c "$1"
}
# snapshot PORT FILE: one line of recall ids per query
snapshot() {
	: >"$2"
	while IFS= read -r line; do
		[ -n "$line" ] && recall_ids "$1" "$line" >>"$2"
	done <"$queries"
}
switched=
back() {
	echo "cutover: FAILED: $*" >&2
	if [ -z "$switched" ]; then
		systemctl start hsfront.service || true
		echo "cutover: nothing was switched; hsfront started again" >&2
		exit 1
	fi
	echo "cutover: returning to the hybrid" >&2
	if to_hybrid ''; then
		echo "cutover: back in the hybrid topology" >&2
		exit 1
	fi
	echo "cutover: THE RETURN TO THE HYBRID FAILED; see deploy/familyclaw/README.md (go-only)" >&2
	exit 3
}

[ "$(topology)" = hybrid ] || back "the topology is $(topology), not hybrid"
[ -f "$queries" ] || back "no query file $queries"
snapshot 8888 "$work/recall-before.txt"
echo "recall snapshot before: $(wc -l <"$work/recall-before.txt") queries through hsfront"
inv_before=ok
systemctl start hindsight-invariants.service || inv_before=failed
echo "invariants before: $inv_before"
f=$(/usr/local/sbin/hindsight-backup "pre-cutover-$ts") || back "the pre-cutover backup failed"
echo "backup $f ($(du -h "$f" | cut -f1)), pg_restore --list ok"
if ! cmp -s "$PY_PG0" "$GO_PG0" 2>/dev/null; then
	[ -x "$PY_PG0" ] || [ -x "$GO_PG0" ] || back "no pg0 binary"
	if [ -x "$PY_PG0" ]; then
		install -d -o openclaw -g openclaw -m 0750 "$GO_HOME/bin"
		install -o openclaw -g openclaw -m 0755 "$PY_PG0" "$GO_PG0.new"
		mv "$GO_PG0.new" "$GO_PG0"
		echo "pg0 binary copied to $GO_PG0 ($(runuser -u openclaw -- "$GO_PG0" --version))"
	fi
fi

t_stop=$(date +%s.%N)
systemctl stop hsfront.service || back "hsfront did not stop"
n=0
until [ "$(q "SELECT count(*) FROM async_operations WHERE status IN ('pending', 'processing')")" = 0 ]; do
	n=$((n + 2))
	[ "$n" -lt 300 ] || back "the queue did not drain within 300 s"
	sleep 2
done
echo "hsfront stopped, queue empty"
switched=1
systemctl stop hindsight-go.service || back "Go did not stop"
systemctl stop hindsight.service || back "Python did not stop"
wait_no_postmaster 60 || back "a postmaster still runs after Python stopped ($(postmasters | xargs))"
echo "Python stopped and pg0 with it"
install_topology go-only || back "the go-only unit was not installed"
systemctl disable hsfront.service hindsight.service || back "hsfront and Python were not disabled"
systemctl enable hindsight-go.service || back "Go was not enabled"
systemctl start hindsight-go.service || back "Go did not start"
wait_http http://127.0.0.1:8888/health 300 || back "Go did not answer /health on :8888"
t_up=$(date +%s.%N)
echo "go-only: Go serves :8888; downtime_s $(awk -v a="$t_stop" -v b="$t_up" 'BEGIN { printf "%.1f", b - a }')"

for u in hindsight.service hsfront.service; do
	[ "$(systemctl is-active "$u" 2>/dev/null || true)" != active ] || back "$u is active"
done
[ "$(go_listens 8888)" = yes ] || back "the listener on :8888 is not hindsight-go.service's process"
[ "$(pg_owner)" = hindsight-go.service ] || back "pg0 runs in $(pg_owner), not hindsight-go.service"
journalctl -u hindsight-go.service --since "@${t_stop%.*}" -o cat --no-pager | grep -q '^.*PostgreSQL started: ' ||
	back "Go's journal does not show it starting pg0"
code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 http://127.0.0.1:8888/v1/version || true)
[ "$code" = 200 ] || back "GET /v1/version answered $code"
code=$(mcp_status 8888)
[ "$code" = 200 ] || back "MCP initialize answered $code"
snapshot 8888 "$work/recall-after.txt"
paste -d '\t' "$work/recall-before.txt" "$work/recall-after.txt" | awk -F '\t' '
	$1 == $2 { same++; next }
	$1 ~ /^http/ || $2 ~ /^http/ { bad++; next }
	$1 != "[]" && $2 == "[]" { bad++; next }
	{ differ++ }
	END { printf "recall after the switch: %d queries, %d same ids in the same order, %d differ, %d failed\n", NR, same, differ, bad; exit bad > 0 }' ||
	back "a recall failed or lost all its results after the switch"
inv_after=ok
systemctl start hindsight-invariants.service || inv_after=failed
echo "invariants after: $inv_after ($(sed -n 's/^  "summary": "\(.*\)",$/\1/p' /var/lib/hindsight-invariants/last.json))"
[ "$inv_before" = failed ] || [ "$inv_after" = ok ] || back "the invariants check passed before the switch and fails after it"
echo "cutover done at $ts: go-only, backup $f, snapshots in $work"
