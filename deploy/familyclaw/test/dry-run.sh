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
PATH=$work/shim:$PATH "$kit/cutover.sh" --dry-run >"$work/cutover.txt" 2>&1
PATH=$work/shim:$PATH "$kit/rollback-to-hybrid.sh" --dry-run >"$work/to-hybrid.txt" 2>&1
PATH=$work/shim:$PATH "$kit/restore.sh" --dry-run latest >"$work/restore.txt" 2>&1
PATH=$work/shim:$PATH "$kit/restore.sh" latest >"$work/restore-noyes.txt" 2>&1 && restore_noyes=0 || restore_noyes=$?
PATH=$work/shim:$PATH "$kit/cutover.sh" --dry-run --queries "/x;reboot" >"$work/cutover-bad.txt" 2>&1 && cutover_bad=0 || cutover_bad=$?
PATH=$work/shim:$PATH "$kit/restore.sh" --dry-run --release v0.2.1 hindsight-x-pre-v0.3.0.dump >"$work/restore-rel.txt" 2>&1
PATH=$work/shim:$PATH "$kit/restore.sh" --dry-run --release '../x' latest >"$work/restore-rel-bad.txt" 2>&1 && restore_rel_bad=0 || restore_rel_bad=$?
# --release from a local base URL: a stand-in archive with the three binaries and its checksums
rel=$work/rel/v9.9.9
mkdir -p "$rel/files"
for b in hindsight-api hsfront hindsight-admin; do printf 'stand-in\n' >"$rel/files/$b"; done
tar -czf "$rel/hindsight-go-port_9.9.9_linux_amd64.tar.gz" -C "$rel/files" hindsight-api hsfront hindsight-admin
(cd "$rel" && shasum -a 256 hindsight-go-port_9.9.9_linux_amd64.tar.gz >checksums.txt)
PATH=$work/shim:$PATH DF_RELEASE_BASE=file://$work/rel "$kit/install.sh" --dry-run --release v9.9.9 >"$work/install-rel.txt" 2>&1 && install_rel=0 || install_rel=$?

i=$work/install.txt
check "no remote call was made" "[ ! -s '$work/calls' ]"
check "build is linux/amd64" "grep -q 'go=go.* linux/amd64' '$root'/out/deploy/*/bin/VERSION"
check "order: preflight < upload < backup < activate" \
	"before '### preflight' '### upload stage' '$i' && before '### upload stage' '### backup before deploy' '$i' && before '### backup before deploy' '### activate' '$i'"
check "backup runs pg_dump -Fc and pg_restore --list" "grep -q 'pg_dump\" -Fc' '$kit/remote/backup.sh' && grep -q 'hindsight-backup \"pre-' '$i'"
sed -n '/systemctl enable hindsight-go.service hsfront.service/,$p' "$i" >"$work/install-hybrid.txt"
check "restart order in the hybrid: Python < Go < hsfront" \
	"before 'systemctl restart hindsight.service' 'systemctl restart hindsight-go.service' '$work/install-hybrid.txt' && before 'systemctl restart hindsight-go.service' 'systemctl restart hsfront.service' '$work/install-hybrid.txt'"
sed -n '/topo" = go-only ]; then/,/^  | 	exit 0/p' "$i" >"$work/install-go-only.txt"
check "go-only activation restarts Go only, and checks that Go holds :8888 and pg0" \
	"[ \"\$(grep -c 'systemctl restart' '$work/install-go-only.txt')\" = 1 ] && grep -q 'systemctl restart hindsight-go.service' '$work/install-go-only.txt' && grep -q 'go_listens 8888' '$work/install-go-only.txt' && grep -q 'pg_owner' '$work/install-go-only.txt'"
check "units change only after the backup" "before '### backup before deploy' 'install -m 0644 -t \"\$UNITS\"' '$i'"
check "health: /healthz and a recall on bank family" "grep -qF '8888/healthz' '$i' && grep -qF '/v1/default/banks/family/memories/recall' '$i'"
check "health: an MCP initialize through hsfront, served by the expected side" "grep -qF 'code=\$(mcp_status 8888)' '$i' && grep -qF 'mcp_by=\$(mcp_side' '$i'"
check "Go serves MCP: the staged env file does not set HINDSIGHT_GO_SERVE_MCP" "! grep -q HINDSIGHT_GO_SERVE_MCP '$kit/env/hindsight-go.env'"
check "staged files include the invariants check, its script and its units" \
	"grep -qF './bin/hsinvariants' '$i' && grep -qF './remote/invariants.sh' '$i' && [ \"\$(grep -c '^  | ./units/hindsight-invariants' '$i')\" = 3 ]"
check "staged files include both binaries, units and the drop-in" \
	"grep -qF './bin/hindsight-api' '$i' && grep -qF './bin/hsfront' '$i' && grep -qF './units/hindsight.service.d/hybrid-port.conf' '$i'"
stray() { (
	# shellcheck source=deploy/familyclaw/remote/common.sh
	. "$kit/remote/common.sh"
	# shellcheck disable=SC2034 # stray_dotenv reads it
	GO_HOME=$work/home/openclaw/.hindsight-go
	stray_dotenv
); }
mkdir -p "$work/home/openclaw/.hindsight-go"
: >"$work/home/.env"
check "a .env above the service directory is found" "[ \"\$(stray)\" = '$work/home/.env' ]"
: >"$work/home/openclaw/.hindsight-go/.env"
check "a .env in the service directory is found first" "[ \"\$(stray)\" = '$work/home/openclaw/.hindsight-go/.env' ]"
/bin/rm -r "${work:?}/home"
check "a deploy and the cutover stop on it before any change" "grep -q stray_dotenv '$kit/remote/preflight.sh' && grep -q stray_dotenv '$kit/remote/cutover-pre.sh'"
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
x=$work/cutover.txt
check "cutover: read-only pre-checks first, with a 14-day window, then the switch as a transient unit" \
	"before '### pre-checks (read-only)' '### switch to go-only' '$x' && grep -qF 'sh -s -- 14' '$x' && grep -q 'systemd-run --unit=hindsight-df-cutover-' '$x'"
check "cutover pre-checks: no unit change, every psql session read-only" \
	"! { sed -n '/### pre-checks/,/### switch/p' '$x' | grep -v 'is-active' | grep -Eq 'systemctl (start|stop|restart|enable|disable)|install -|rm -'; } && sed -n '/### pre-checks/,/### switch/p' '$x' | grep -q 'default_transaction_read_only=on'"
check "cutover: snapshot and backup before hsfront stops; drain before Go and Python stop; Go starts after" \
	"before 'snapshot 8888 \"\$work/recall-before.txt\"' 'systemctl stop hsfront.service' '$x' && before 'hindsight-backup \"pre-cutover-' 'systemctl stop hsfront.service' '$x' && before 'until [ \"\$(q ' 'systemctl stop hindsight.service' '$x' && before 'wait_no_postmaster 60 || back' 'install_topology go-only' '$x' && before 'install_topology go-only' 'systemctl start hindsight-go.service' '$x'"
check "cutover: a failure after the stop returns to the hybrid" "grep -qF \"if to_hybrid ''; then\" '$x' && grep -qF 'exit 3' '$x'"
check "cutover: refuses a query path with shell characters" "[ $cutover_bad = 2 ]"
check "go-only unit: no Python dependency, conflicts with it, no DB URL in its env" \
	"! grep -Eq '^(Requires|After)=.*hindsight.service' '$kit/units/go-only/hindsight-go.service' && grep -qx 'Conflicts=hindsight.service' '$kit/units/go-only/hindsight-go.service' && ! grep -q '^HINDSIGHT_API_DATABASE_URL' '$kit/env/go-only.env' && grep -qx 'HINDSIGHT_API_PORT=8888' '$kit/env/go-only.env'"
h=$work/to-hybrid.txt
check "to-hybrid: transient unit; Go stops before Python starts; Python before Go before hsfront" \
	"grep -q 'systemd-run --unit=hindsight-df-to-hybrid-' '$h' && grep -qF 'to_hybrid \"\${1:-}\"' '$h'"
t=$work/restore.txt
check "restore: services stop before the instance moves; pg0 creates it on 5432; old instance kept" \
	"before 'wait_no_postmaster 60 ||' 'mv \"\$inst\" \"\$aside\"' '$t' && grep -qF 'start --name hindsight --port 5432' '$t' && ! grep -q 'rm -rf \"\$aside\"' '$t'"
check "restore: refuses to run without --yes" "[ $restore_noyes = 2 ]"
check "install: staged kit has both topologies and the query file" \
	"grep -qF './units/go-only/hindsight-go.service' '$i' && grep -qF './env/go-only.env' '$i' && grep -qF './cutover-queries.txt' '$i' && grep -qF './bin/hindsight-admin' '$i'"
check "install: a failed activation in go-only restores the pre-deploy dump with the previous release" \
	"grep -qF 'restore.sh \"\$predump\" \"\$prev\"' '$kit/install.sh' && ! grep -q 'to-hybrid.sh' '$kit/install.sh'"
check "install --release: a DF_RELEASE_BASE archive is verified and staged under the tag" \
	"[ $install_rel = 0 ] && grep -q '^stamp=v9.9.9$' '$root/out/deploy/v9.9.9/bin/VERSION' && [ \"\$(cat '$root/out/deploy/v9.9.9/bin/hsfront')\" = stand-in ] && [ ! -s '$work/calls' ]"
check "restore --release: the release goes to the remote script, which checks it before any stop and sets it after the restore" \
	"grep -qF '.sh /root/backups/hindsight/hindsight-x-pre-v0.3.0.dump v0.2.1' '$work/restore-rel.txt' && before 'no release \$release' 'systemctl stop' '$work/restore-rel.txt' && before 'pg_restore\" --exit-on-error' 'set_current \"\$release\"' '$work/restore-rel.txt' && before 'set_current \"\$release\"' 'start_services || {' '$work/restore-rel.txt'"
check "backup: pg0 started for the dump only in go-only with no postmaster and Go not active, and stopped after it" \
	"grep -qF 'if [ \"\$(topology)\" = go-only ] && [ -z \"\$(postmasters)\" ] && ! systemctl is-active --quiet hindsight-go.service; then' '$i' && before 'pg0cli start' 'hindsight-backup \"pre-' '$i' && before 'hindsight-backup \"pre-' 'wait_no_postmaster 60' '$i'"
check "restore: refuses a --release that is not a plain name" "[ $restore_rel_bad = 2 ]"
check "rollback and to-hybrid: refuse before any stop when Python cannot take pg0 back" \
	"before 'why=\$(python_refusal)' 'systemctl disable --now' '$r' && before 'why=\$(python_refusal)' 'to_hybrid' '$kit/remote/to-hybrid.sh' && grep -q 'PY_HEAD=kbtok1a2b3c4' '$kit/remote/common.sh'"
check "go-only without Python: preflight, status and activation do not need its units" \
	"grep -qF '[ \"\$(topology)\" = go-only ] || unit_exists hindsight.service' '$kit/remote/preflight.sh' && grep -q 'want_off hindsight.service' '$kit/remote/status.sh' && grep -q 'want_off hsfront.service' '$kit/remote/status.sh' && grep -qF 'if [ \"\$topo\" = hybrid ] || [ -f \"\$UNITS/hsfront.service\" ]; then' '$i'"
echo "dry-run: $fails failed"
[ "$fails" = 0 ] && /bin/rm -rf "$work" "$root/out/deploy"
[ "$fails" = 0 ]
