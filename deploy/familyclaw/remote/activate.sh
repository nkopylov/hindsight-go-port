#!/bin/sh
# Installs the staged release STAMP (/root/hindsight-df/STAMP) in the current topology and keeps its units and env
# files in $KIT for cutover.sh and rollback-to-hybrid.sh. Hybrid: restarts Python (now :8889), then Go (:8890),
# then hsfront (:8888). go-only: restarts Go on :8888, which stops and starts pg0. Then the checks. Args: STAMP.
stamp=$1
stage=/root/hindsight-df/$stamp
rel=$GO_HOME/releases/$stamp
[ -f "$stage/bin/SHA256SUMS" ] || {
	echo "activate: $stage is not staged" >&2
	exit 1
}

install -d -o openclaw -g openclaw -m 0750 "$GO_HOME" "$GO_HOME/releases"
if (cd "$rel" 2>/dev/null && sha256sum -c --quiet "$stage/bin/SHA256SUMS" >/dev/null 2>&1); then
	echo "release $stamp already installed"
else
	rm -rf "$rel.tmp"
	install -d -o openclaw -g openclaw -m 0750 "$rel.tmp"
	install -o openclaw -g openclaw -m 0755 -t "$rel.tmp" "$stage/bin/hindsight-api" "$stage/bin/hsfront" "$stage/bin/hsinvariants" \
		"$stage/bin/hindsight-admin"
	install -o openclaw -g openclaw -m 0644 -t "$rel.tmp" "$stage/bin/VERSION" "$stage/bin/SHA256SUMS"
	(cd "$rel.tmp" && sha256sum -c --quiet SHA256SUMS)
	rm -rf "$rel"
	mv "$rel.tmp" "$rel"
	echo "release $stamp installed in $rel"
fi

rm -rf "$KIT.new"
install -d -m 0700 "$KIT.new"
cp -R "$stage/units" "$stage/env" "$KIT.new/"
cp "$stage/bin/VERSION" "$stage/cutover-queries.txt" "$KIT.new/"
rm -rf "$KIT"
mv "$KIT.new" "$KIT"
topo=$(topology)
echo "topology $topo"
[ -f "$GO_HOME/hsfront.env" ] || install -o openclaw -g openclaw -m 0644 "$stage/env/hsfront.env" "$GO_HOME/hsfront.env"
# go-only after P6.17 has no hsfront unit; the kit keeps it for the way back
if [ "$topo" = hybrid ] || [ -f "$UNITS/hsfront.service" ]; then
	install -m 0644 -t "$UNITS" "$stage/units/hsfront.service"
fi
install -m 0644 -t "$UNITS" "$stage/units/hindsight-backup.service" "$stage/units/hindsight-backup.timer" \
	"$stage/units/hindsight-invariants.service" "$stage/units/hindsight-invariants.timer" \
	"$stage/units/hindsight-invariants-alert.service"
install -m 0755 "$stage/remote/backup.sh" /usr/local/sbin/hindsight-backup
install -m 0755 "$stage/remote/invariants.sh" /usr/local/sbin/hindsight-invariants
install -m 0755 "$stage/bin/hsinvariants" /usr/local/sbin/hsinvariants
install -m 0644 "$stage/units/hindsight-flashrank.conf" /etc/tmpfiles.d/hindsight-flashrank.conf
model=/tmp/ms-marco-MiniLM-L-12-v2
if [ -d "$model" ] && [ ! -s "$model/flashrank-MiniLM-L-12-v2_Q.onnx" ]; then
	echo "activate: $model has lost its model file; removed, Python fetches it again at start"
	rm -rf "$model"
fi
set_current "$stamp"
install_topology "$topo"
systemctl enable hindsight-backup.timer hindsight-invariants.timer
systemctl start hindsight-backup.timer hindsight-invariants.timer

if [ "$topo" = go-only ]; then
	[ -x "$GO_PG0" ] || {
		echo "activate: go-only without $GO_PG0" >&2
		exit 1
	}
	systemctl enable hindsight-go.service
	systemctl restart hindsight-go.service
	wait_http http://127.0.0.1:8888/health 300
	echo "go up on :8888"
	for u in hindsight.service hsfront.service; do
		[ "$(systemctl is-active "$u" 2>/dev/null || true)" != active ] || {
			echo "activate: $u is active in go-only" >&2
			exit 1
		}
	done
	[ "$(go_listens 8888)" = yes ] || {
		echo "activate: the listener on :8888 is not hindsight-go.service's process" >&2
		exit 1
	}
	[ "$(pg_owner)" = hindsight-go.service ] || {
		echo "activate: pg0 runs in $(pg_owner), not hindsight-go.service" >&2
		exit 1
	}
	code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 http://127.0.0.1:8888/v1/version || true)
	[ "$code" = 200 ] || {
		echo "activate: GET /v1/version answered $code" >&2
		exit 1
	}
	code=$(mcp_status 8888)
	[ "$code" = 200 ] || {
		echo "activate: MCP initialize answered $code" >&2
		exit 1
	}
	r=$(recall_ids 8888 'deploy health check')
	case $r in http*)
		echo "activate: recall on bank family answered $r" >&2
		exit 1
		;;
	esac
	echo "activated $stamp (go-only): /v1/version 200, MCP 200, recall on family 200, pg0 owned by Go"
	rm -rf "$stage"
	# shellcheck disable=SC2012
	ls -1t "$GO_HOME/releases" | tail -n +6 | while read -r old; do
		[ "$old" = "$stamp" ] || rm -rf "${GO_HOME:?}/releases/$old"
	done
	exit 0
fi

systemctl enable hindsight-go.service hsfront.service

systemctl stop hsfront.service
systemctl restart hindsight.service
wait_http http://127.0.0.1:8889/health 300
echo "python up on :8889"
systemctl restart hindsight-go.service
wait_http http://127.0.0.1:8890/health 300
echo "go up on :8890"
systemctl restart hsfront.service
wait_http http://127.0.0.1:8888/healthz 60
echo "hsfront up on :8888 (both backends healthy)"

for u in hindsight.service hindsight-go.service hsfront.service; do
	systemctl is-active --quiet "$u" || {
		echo "activate: $u is not active" >&2
		exit 1
	}
done
code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 http://127.0.0.1:8888/v1/version || true)
[ "$code" = 200 ] || {
	echo "activate: GET /v1/version via hsfront answered $code" >&2
	exit 1
}
since=$(date +%s)
code=$(mcp_status 8888)
[ "$code" = 200 ] || {
	echo "activate: MCP initialize via hsfront answered $code" >&2
	exit 1
}
mcp_want=$(mcp_expected_side)
mcp_by=$(mcp_side "$since")
[ "$mcp_by" = "$mcp_want" ] || {
	echo "activate: MCP initialize via hsfront was served by $mcp_by, not $mcp_want (hsfront log)" >&2
	exit 1
}
recall=/v1/default/banks/family/memories/recall
code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 60 -X POST -H 'Content-Type: application/json' \
	-d '{"query":"deploy health check","types":["observation","world"],"budget":"low","max_tokens":256}' \
	"http://127.0.0.1:8888$recall" || true)
[ "$code" = 200 ] || {
	echo "activate: recall on bank family via hsfront answered $code" >&2
	exit 1
}
sleep 1
served=$(journalctl -u hsfront.service -n 50 -o cat --no-pager | grep -F "\"path\":\"$recall\"" | tail -n 1)
case $served in
*'"side":"go"'*) ;;
*'"side":"python","reason":"pinned"'*) echo "activate: recall is pinned to Python ($GO_HOME/hsfront.env)" ;;
*)
	echo "activate: the recall was not served by Go (hsfront log)" >&2
	exit 1
	;;
esac
echo "activated $stamp: /v1/version 200, MCP 200 served by $mcp_by, recall on family answered 200"

rm -rf "$stage"
# shellcheck disable=SC2012
ls -1t "$GO_HOME/releases" | tail -n +6 | while read -r old; do
	[ "$old" = "$stamp" ] || rm -rf "${GO_HOME:?}/releases/$old"
done
