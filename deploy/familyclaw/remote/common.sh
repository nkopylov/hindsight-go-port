# shellcheck shell=sh disable=SC2034
# Prepended to every remote script (run as root on familyclaw with sh -s).
set -eu
GO_HOME=/home/openclaw/.hindsight-go
UNITS=/etc/systemd/system
DROPIN=$UNITS/hindsight.service.d
PY_ENV=/home/openclaw/.hindsight-server/env
PG_BIN=/home/openclaw/.pg0/installation/18.7.0/bin
PG_DATA=/home/openclaw/.pg0/instances/hindsight/data
PY_PG0=/home/openclaw/.hindsight-server/venv/lib/python3.12/site-packages/pg0/bin/pg0
PY_API=/home/openclaw/.hindsight-server/venv/bin/hindsight-api
# alembic head of hindsight-api 1.3.0: Python and the Go releases before v0.3.0 refuse any other
PY_HEAD=kbtok1a2b3c4
GO_PG0=$GO_HOME/bin/pg0
KIT=/root/hindsight-df/kit
TOPOLOGY_FILE=$GO_HOME/topology

# wait_http URL SECONDS: until URL answers 2xx.
wait_http() {
	n=0
	until curl -sf -o /dev/null --max-time 5 "$1"; do
		n=$((n + 2))
		if [ "$n" -ge "$2" ]; then
			echo "timeout after ${2}s waiting for $1" >&2
			return 1
		fi
		sleep 2
	done
}

# mcp_status PORT: HTTP status of an MCP initialize request.
mcp_status() {
	curl -s -o /dev/null -w '%{http_code}' --max-time 20 -X POST -H 'Content-Type: application/json' \
		-H 'Accept: application/json, text/event-stream' \
		-d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"deploy-check","version":"0"}}}' \
		"http://127.0.0.1:$1/mcp/family/" || true
}

# mcp_expected_side: python when Go's env files set HINDSIGHT_GO_SERVE_MCP to false, else go.
mcp_expected_side() {
	v=$(cat "$PY_ENV" "$GO_HOME/env" "$GO_HOME/worker.env" 2>/dev/null | sed -n 's/^HINDSIGHT_GO_SERVE_MCP=//p' | tail -n 1 | tr -d '"')
	case $v in
	0 | f | F | false | FALSE | False) echo python ;;
	*) echo go ;;
	esac
}

# mcp_side SINCE: side in the hsfront log of the last request to /mcp/family/ since epoch second SINCE, or none.
mcp_side() {
	for _ in 1 2 3 4 5 6 7 8 9 10; do
		side=$(journalctl -u hsfront.service --since "@$1" -o cat --no-pager 2>/dev/null |
			grep -F '"path":"/mcp/family/"' | tail -n 1 | sed -n 's/.*"side":"\([a-z]*\)".*/\1/p')
		[ -z "$side" ] || {
			echo "$side"
			return
		}
		sleep 1
	done
	echo none
}

# stray_dotenv: the .env a server started in $GO_HOME would read (there or above; it wins over the unit's EnvironmentFile=), or nothing.
stray_dotenv() {
	d=$GO_HOME
	while :; do
		[ ! -e "${d%/}/.env" ] || {
			echo "${d%/}/.env"
			return
		}
		[ "$d" != / ] || return 0
		d=$(dirname "$d")
	done
}

# unit_exists UNIT
unit_exists() { systemctl cat "$1" >/dev/null 2>&1; }

# python_present: the Python 1.3.0 venv and its unit are on disk (P6.17 removes both).
python_present() { [ -f "$UNITS/hindsight.service" ] && [ -x "$PY_API" ]; }

# python_refusal: why Python 1.3.0 cannot take pg0 back (no venv or unit, or a schema above its head); empty when
# it can. Reads alembic_version read-only while the current owner runs pg0.
python_refusal() {
	if ! python_present; then
		echo "Python 1.3.0 is not on this server ($UNITS/hindsight.service or $PY_API missing)"
		return
	fi
	v=$(PGPASSWORD=hindsight PGOPTIONS='-c default_transaction_read_only=on' "$PG_BIN/psql" -X -q -At -h 127.0.0.1 -p 5432 \
		-U hindsight -d hindsight -c 'SELECT version_num FROM alembic_version' 2>/dev/null || true)
	[ "$v" = "$PY_HEAD" ] || echo "the schema is at alembic revision ${v:-unknown}, not $PY_HEAD (hindsight-api 1.3.0); restore a dump of that revision instead (restore.sh --release)"
}

# topology: go-only when the marker says so, else hybrid.
topology() {
	if [ "$(cat "$TOPOLOGY_FILE" 2>/dev/null)" = go-only ]; then echo go-only; else echo hybrid; fi
}

# postmasters: pids of the postmasters running on the instance's data directory (one per line). A backend keeps
# the postmaster's command line for a moment after the fork, so a match whose parent matches too is not counted.
postmasters() {
	ps -eo pid=,ppid=,args= | awk -v d="$PG_DATA" '$3 ~ /(^|\/)postgres$/ && $4 == "-D" && $5 == d { pm[$1] = $2 }
		END { for (p in pm) if (!(pm[p] in pm)) print p }'
}

# pg_owner: the unit whose cgroup holds the postmaster; none, or "several" when more than one runs.
pg_owner() {
	# shellcheck disable=SC2046
	set -- $(postmasters)
	case $# in
	0) echo none ;;
	1) sed -n 's|^0::.*/\([^/]*\)$|\1|p' "/proc/$1/cgroup" ;;
	*) echo several ;;
	esac
}

# wait_no_postmaster SECONDS: until no postmaster runs on the data directory.
wait_no_postmaster() {
	n=0
	while [ -n "$(postmasters)" ]; do
		n=$((n + 1))
		[ "$n" -le "$1" ] || return 1
		sleep 1
	done
}

# go_listens PORT: yes when hindsight-go.service's main process holds the listener on 127.0.0.1:PORT.
go_listens() {
	pid=$(systemctl show -p MainPID --value hindsight-go.service)
	if [ "${pid:-0}" != 0 ] && ss -Hltnp "sport = :$1" | grep -q "pid=$pid,"; then echo yes; else echo no; fi
}

# set_current RELEASE: points $GO_HOME/current at releases/RELEASE.
set_current() {
	ln -sfn "releases/$1" "$GO_HOME/current.new"
	chown -h openclaw:openclaw "$GO_HOME/current.new"
	mv -T "$GO_HOME/current.new" "$GO_HOME/current"
}

# install_topology hybrid|go-only: Go's unit and env file of the topology from $KIT, and the marker. The
# Python port drop-in stays in both while Python's unit exists: a Python started by hand never takes :8888 from Go.
install_topology() {
	case $1 in
	hybrid)
		install -m 0644 "$KIT/units/hindsight-go.service" "$UNITS/hindsight-go.service"
		install -o openclaw -g openclaw -m 0600 "$KIT/env/hindsight-go.env" "$GO_HOME/env"
		;;
	go-only)
		install -m 0644 "$KIT/units/go-only/hindsight-go.service" "$UNITS/hindsight-go.service"
		install -o openclaw -g openclaw -m 0600 "$KIT/env/go-only.env" "$GO_HOME/env"
		;;
	*) return 2 ;;
	esac
	if [ "$1" = hybrid ] || [ -f "$UNITS/hindsight.service" ]; then
		install -d -m 0755 "$DROPIN"
		install -m 0644 -t "$DROPIN" "$KIT/units/hindsight.service.d/hybrid-port.conf" "$KIT/units/hindsight.service.d/hybrid-port.env"
	fi
	printf '%s\n' "$1" >"$TOPOLOGY_FILE.new"
	mv "$TOPOLOGY_FILE.new" "$TOPOLOGY_FILE"
	systemctl daemon-reload
}

# recall_ids PORT QUERY: ids of an observation,world recall on bank family as one line of JSON, or "http CODE".
recall_ids() {
	body=$(python3 -I -c 'import json, sys; print(json.dumps({"query": sys.argv[1], "types": ["observation", "world"], "budget": "mid", "max_tokens": 4096}))' "$2")
	code=$(curl -s -o /tmp/hindsight-df-recall.json -w '%{http_code}' --max-time 60 -X POST -H 'Content-Type: application/json' \
		-d "$body" "http://127.0.0.1:$1/v1/default/banks/family/memories/recall" || true)
	if [ "$code" = 200 ]; then
		python3 -I -c 'import json, sys; print(json.dumps([r["id"] for r in json.load(open(sys.argv[1]))["results"]]))' /tmp/hindsight-df-recall.json
	else
		echo "http $code"
	fi
	rm -f /tmp/hindsight-df-recall.json
}

# to_hybrid [RELEASE]: go-only -> hybrid with the units of $KIT. Go stops, and with it the pg0 it owns; Python starts
# pg0 again, then Go and hsfront start. RELEASE points current back first.
to_hybrid() {
	systemctl stop hsfront.service hindsight-go.service
	wait_no_postmaster 60 || {
		echo "to_hybrid: a postmaster still runs on $PG_DATA ($(postmasters | xargs))" >&2
		return 1
	}
	if [ -n "${1:-}" ] && [ -d "$GO_HOME/releases/$1" ]; then
		set_current "$1"
		echo "current release back to $1"
	fi
	install_topology hybrid
	systemctl enable hindsight.service hindsight-go.service hsfront.service
	systemctl start hindsight.service
	wait_http http://127.0.0.1:8889/health 300 || return 1
	systemctl start hindsight-go.service
	wait_http http://127.0.0.1:8890/health 300 || return 1
	systemctl start hsfront.service
	wait_http http://127.0.0.1:8888/healthz 60 || return 1
	[ "$(pg_owner)" = hindsight.service ] || {
		echo "to_hybrid: pg0 runs in $(pg_owner), not hindsight.service" >&2
		return 1
	}
	echo "hybrid again: Python :8889 owns pg0, Go :8890, hsfront :8888"
}
