#!/bin/sh
# Back to pure Python on :8888 from either topology: stops and disables hsfront and Go (in go-only Go stops pg0),
# removes the port drop-in and the topology marker, enables and restarts Python, which starts pg0. The database
# is not touched. Args: [RELEASE] to point $GO_HOME/current back to.
go_worker=familyclaw-go
why=$(python_refusal)
[ -z "$why" ] || {
	echo "rollback: $why; nothing was changed" >&2
	exit 1
}
for u in hsfront.service hindsight-go.service; do
	if unit_exists "$u"; then
		systemctl disable --now "$u"
	fi
done
wait_no_postmaster 60 || {
	echo "rollback: a postmaster still runs on $PG_DATA ($(postmasters | xargs))" >&2
	exit 1
}
rm -f "$DROPIN/hybrid-port.conf" "$DROPIN/hybrid-port.env" "$TOPOLOGY_FILE"
rmdir "$DROPIN" 2>/dev/null || true
if [ -n "${1:-}" ] && [ -d "$GO_HOME/releases/$1" ]; then
	ln -sfn "releases/$1" "$GO_HOME/current.new"
	chown -h openclaw:openclaw "$GO_HOME/current.new"
	mv -T "$GO_HOME/current.new" "$GO_HOME/current"
	echo "current release back to $1"
fi
systemctl daemon-reload
systemctl enable hindsight.service
systemctl restart hindsight.service
wait_http http://127.0.0.1:8888/health 300
echo "python serves :8888 again"
n=$(PGPASSWORD=hindsight PGOPTIONS='-c default_transaction_read_only=on' "$PG_BIN/psql" -X -At -h 127.0.0.1 -p 5432 \
	-U hindsight -d hindsight -c "SELECT count(*) FROM async_operations WHERE status = 'processing' AND worker_id = '$go_worker'")
echo "processing rows still owned by $go_worker: $n"
if [ "$n" != 0 ]; then
	echo "release them with: sudo -u openclaw env HINDSIGHT_API_DATABASE_URL=postgresql://hindsight:hindsight@127.0.0.1:5432/hindsight" \
		"/home/openclaw/.hindsight-server/venv/bin/hindsight-admin decommission-worker $go_worker --yes"
fi
