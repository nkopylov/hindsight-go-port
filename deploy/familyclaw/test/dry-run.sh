#!/bin/sh
# install.sh, rollback.sh and status.sh in --dry-run: no ssh/scp/docker runs (a PATH shim records any call),
# and the printed plan has the required order: preflight, upload, backup, activation; inside the activation
# Python restarts before Go and Go before hsfront, and the backup comes before any unit change.
set -eu
kit=$(cd "$(dirname "$0")/.." && pwd)
root=$(cd "$kit/../.." && pwd)
work=$root/out/df3-dry-run
/bin/rm -rf "$work"
mkdir -p "$work/shim"
for c in ssh scp docker; do
	printf '#!/bin/sh\necho "%s $*" >>"%s/calls"\nexit 99\n' "$c" "$work" >"$work/shim/$c"
	chmod +x "$work/shim/$c"
done
fails=0
check() {
	if eval "$2"; then echo "PASS $1"; else
		echo "FAIL $1"
		fails=$((fails + 1))
	fi
}
# line NEEDLE FILE: first line number of a fixed string
line() { grep -nF -- "$1" "$2" | head -n 1 | cut -d: -f1; }
before() { a=$(line "$1" "$3") && b=$(line "$2" "$3") && [ -n "$a" ] && [ -n "$b" ] && [ "$a" -lt "$b" ]; }

PATH=$work/shim:$PATH "$kit/install.sh" --dry-run >"$work/install.txt" 2>&1
PATH=$work/shim:$PATH "$kit/rollback.sh" --dry-run >"$work/rollback.txt" 2>&1
PATH=$work/shim:$PATH "$kit/status.sh" --expect hybrid --dry-run >"$work/status.txt" 2>&1
PATH=$work/shim:$PATH "$kit/pin.sh" --dry-run 'POST /v1/default/banks/{bank_id}/memories/recall' >"$work/pin.txt" 2>&1
PATH=$work/shim:$PATH "$kit/pin.sh" --dry-run "POST /x';reboot;'" >"$work/pin-bad.txt" 2>&1 && pin_bad=0 || pin_bad=$?
PATH=$work/shim:$PATH "$kit/canary.sh" --dry-run 5 >"$work/canary.txt" 2>&1

i=$work/install.txt
check "no remote call was made" "[ ! -s '$work/calls' ]"
check "build is linux/amd64" "grep -q 'go=go.* linux/amd64' '$root'/out/deploy/*/bin/VERSION"
check "order: preflight < upload < backup < activate" \
	"before '### preflight' '### upload stage' '$i' && before '### upload stage' '### backup before deploy' '$i' && before '### backup before deploy' '### activate' '$i'"
check "backup runs pg_dump -Fc and pg_restore --list" "grep -q 'pg_dump\" -Fc' '$kit/remote/backup.sh' && grep -q 'hindsight-backup \"pre-' '$i'"
check "restart order: Python < Go < hsfront" \
	"before 'systemctl restart hindsight.service' 'systemctl restart hindsight-go.service' '$i' && before 'systemctl restart hindsight-go.service' 'systemctl restart hsfront.service' '$i'"
check "units change only after the backup" "before '### backup before deploy' 'install -m 0644 -t \"\$UNITS\"' '$i'"
check "health: /healthz and a recall on bank family" "grep -qF '8888/healthz' '$i' && grep -qF '/v1/default/banks/family/memories/recall' '$i'"
check "health: an MCP initialize through hsfront, served by the expected side" "grep -qF 'code=\$(mcp_status 8888)' '$i' && grep -qF 'mcp_by=\$(mcp_side' '$i'"
check "Go serves MCP: the staged env file does not set HINDSIGHT_GO_SERVE_MCP" "! grep -q HINDSIGHT_GO_SERVE_MCP '$kit/env/hindsight-go.env'"
check "staged files include the invariants check, its script and its units" \
	"grep -qF './bin/hsinvariants' '$i' && grep -qF './remote/invariants.sh' '$i' && [ \"\$(grep -c '^  | ./units/hindsight-invariants' '$i')\" = 3 ]"
check "staged files include both binaries, units and the drop-in" \
	"grep -qF './bin/hindsight-api' '$i' && grep -qF './bin/hsfront' '$i' && grep -qF './units/hindsight.service.d/hybrid-port.conf' '$i'"
r=$work/rollback.txt
check "rollback: stop hsfront and Go before restarting Python" \
	"before 'systemctl disable --now' 'systemctl restart hindsight.service' '$r' && before 'rm -f \"\$DROPIN/hybrid-port.conf\"' 'systemctl restart hindsight.service' '$r'"
check "rollback: one psql call, read-only, a SELECT" \
	"[ \"\$(grep -c 'psql' '$r')\" = 1 ] && grep 'PG_BIN/psql' '$r' | grep -q 'default_transaction_read_only=on' && grep -q '\"SELECT count(\*) FROM async_operations' '$r'"
check "rollback: hindsight-admin only inside the printed hint" "[ \"\$(grep -c 'hindsight-admin' '$r')\" = 1 ] && grep 'hindsight-admin' '$r' | grep -q '^  | 		\"/home/openclaw'"
s=$work/status.txt
check "status: read-only SQL and the hsfront journal" "grep -q 'default_transaction_read_only=on' '$s' && grep -q 'journalctl -u hsfront.service' '$s'"
p=$work/pin.txt
check "pin: routes passed in the environment, checked by hsfront -check before the restart" \
	"grep -qF \"HSFRONT_PYTHON_ROUTES='POST /v1/default/banks/{bank_id}/memories/recall' sh -s\" '$p' && before 'hsfront\" -check' 'systemctl restart hsfront.service' '$p'"
check "pin: restarts hsfront only" "[ \"\$(grep -c 'systemctl restart' '$p')\" = 2 ] && [ \"\$(grep 'systemctl restart' '$p' | grep -vc hsfront.service)\" = 0 ]"
check "pin: refuses a quote in the list" "[ $pin_bad = 2 ] && grep -q 'unexpected character' '$work/pin-bad.txt'"
c=$work/canary.txt
check "canary: every psql call is read-only, writes go through hsfront only" \
	"[ \"\$(grep -c 'PG_BIN/psql' '$c')\" = 1 ] && grep 'PG_BIN/psql' -B1 '$c' | grep -q 'default_transaction_read_only=on' && ! grep -q 'systemctl' '$c'"
check "canary: a mental-model refresh that the Go worker must run" "grep -q 'mental-models' '$c' && grep -q 'by refresh_mental_model go' '$c'"
check "canary: bank hs-canary, deleted at the end" "grep -q '^  | bank=hs-canary' '$c' && grep -q 'X DELETE' '$c'"
echo "dry-run: $fails failed"
[ "$fails" = 0 ] && /bin/rm -rf "$work" "$root/out/deploy"
[ "$fails" = 0 ]
