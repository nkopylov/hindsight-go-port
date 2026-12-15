# shellcheck shell=sh disable=SC2034
# Prepended to every remote script (run as root on familyclaw with sh -s).
set -eu
GO_HOME=/home/openclaw/.hindsight-go
UNITS=/etc/systemd/system
DROPIN=$UNITS/hindsight.service.d
PY_ENV=/home/openclaw/.hindsight-server/env
PG_BIN=/home/openclaw/.pg0/installation/18.7.0/bin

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

# unit_exists UNIT
unit_exists() { systemctl cat "$1" >/dev/null 2>&1; }
