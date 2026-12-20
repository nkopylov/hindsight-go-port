#!/bin/sh
# go-only -> hybrid (rollback-to-hybrid.sh, and install.sh after a failed activation in go-only): Go stops and
# stops its pg0, Python starts pg0 again on :8889, then Go on :8890 and hsfront on :8888. Then the activation's
# checks: /v1/version and MCP through hsfront, a recall on bank family served by Go. Args: [RELEASE] to point
# current back to.
if [ "$(topology)" = hybrid ] && [ "$(systemctl is-active hindsight.service 2>/dev/null || true)" = active ]; then
	echo "already hybrid"
	exit 0
fi
why=$(python_refusal)
[ -z "$why" ] || {
	echo "to-hybrid: $why; nothing was changed" >&2
	exit 1
}
t0=$(date +%s.%N)
to_hybrid "${1:-}"
t1=$(date +%s.%N)
echo "downtime_s $(awk -v a="$t0" -v b="$t1" 'BEGIN { printf "%.1f", b - a }')"
code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 http://127.0.0.1:8888/v1/version || true)
[ "$code" = 200 ] || {
	echo "to-hybrid: GET /v1/version via hsfront answered $code" >&2
	exit 1
}
since=$(date +%s)
code=$(mcp_status 8888)
by=$(mcp_side "$since")
[ "$code" = 200 ] && [ "$by" = "$(mcp_expected_side)" ] || {
	echo "to-hybrid: MCP initialize via hsfront answered $code, served by $by" >&2
	exit 1
}
r=$(recall_ids 8888 'deploy health check')
case $r in http*)
	echo "to-hybrid: recall on bank family via hsfront answered $r" >&2
	exit 1
	;;
esac
sleep 1
journalctl -u hsfront.service --since "@$since" -o cat --no-pager | grep -F '/memories/recall"' | tail -n 1 | grep -q '"side":"go"' || {
	echo "to-hybrid: the recall was not served by Go (hsfront log)" >&2
	exit 1
}
echo "hybrid checks: /v1/version 200, MCP 200 served by $by, recall on family served by Go"
