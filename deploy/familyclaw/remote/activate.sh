#!/bin/sh
# Installs the staged release STAMP (/root/hindsight-df/STAMP) and switches to the hybrid topology:
# restarts Python (now :8889), then Go (:8890), then hsfront (:8888), and checks them. Args: STAMP.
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
	install -o openclaw -g openclaw -m 0755 -t "$rel.tmp" "$stage/bin/hindsight-api" "$stage/bin/hsfront" "$stage/bin/hsinvariants"
	install -o openclaw -g openclaw -m 0644 -t "$rel.tmp" "$stage/bin/VERSION" "$stage/bin/SHA256SUMS"
	(cd "$rel.tmp" && sha256sum -c --quiet SHA256SUMS)
	rm -rf "$rel"
	mv "$rel.tmp" "$rel"
	echo "release $stamp installed in $rel"
fi

install -o openclaw -g openclaw -m 0600 "$stage/env/hindsight-go.env" "$GO_HOME/env"
[ -f "$GO_HOME/hsfront.env" ] || install -o openclaw -g openclaw -m 0644 "$stage/env/hsfront.env" "$GO_HOME/hsfront.env"
install -m 0644 -t "$UNITS" "$stage/units/hindsight-go.service" "$stage/units/hsfront.service" \
	"$stage/units/hindsight-backup.service" "$stage/units/hindsight-backup.timer" \
	"$stage/units/hindsight-invariants.service" "$stage/units/hindsight-invariants.timer" \
	"$stage/units/hindsight-invariants-alert.service"
install -d -m 0755 "$DROPIN"
install -m 0644 -t "$DROPIN" "$stage/units/hindsight.service.d/hybrid-port.conf" "$stage/units/hindsight.service.d/hybrid-port.env"
install -m 0755 "$stage/remote/backup.sh" /usr/local/sbin/hindsight-backup
install -m 0755 "$stage/remote/invariants.sh" /usr/local/sbin/hindsight-invariants
install -m 0755 "$stage/bin/hsinvariants" /usr/local/sbin/hsinvariants
install -m 0644 "$stage/units/hindsight-flashrank.conf" /etc/tmpfiles.d/hindsight-flashrank.conf
model=/tmp/ms-marco-MiniLM-L-12-v2
if [ -d "$model" ] && [ ! -s "$model/flashrank-MiniLM-L-12-v2_Q.onnx" ]; then
	echo "activate: $model has lost its model file; removed, Python fetches it again at start"
	rm -rf "$model"
fi
ln -sfn "releases/$stamp" "$GO_HOME/current.new"
chown -h openclaw:openclaw "$GO_HOME/current.new"
mv -T "$GO_HOME/current.new" "$GO_HOME/current"
systemctl daemon-reload
systemctl enable hindsight-go.service hsfront.service hindsight-backup.timer hindsight-invariants.timer
systemctl start hindsight-backup.timer hindsight-invariants.timer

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
