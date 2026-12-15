#!/bin/sh
# The kit against a real systemd: an ubuntu:24.04 container (test/container) stands in for familyclaw, with
# the production hindsight.service and env file shape around a stub server, pg tool stubs and a test drop-in
# that runs a stub in place of the Go binary (the real hsfront runs). Through FAMILYCLAW_HOST=docker:<name>:
# systemd-analyze verify, install -> status --expect hybrid -> MCP way back to Python -> restart propagation -> backup timer and
# pruning -> the invariants check against a real Postgres (pgvector image in the container's network) -> pin.sh pin (bad list refused, status) -> idempotent re-install keeps the pin -> unpin -> failed activation rolls back -> install -> rollback -> status python.
# Usage: deploy/familyclaw/test/systemd.sh [--keep]
set -eu
kit=$(cd "$(dirname "$0")/.." && pwd)
root=$(cd "$kit/../.." && pwd)
name=df3-systemd-$$
keep=
[ "${1:-}" = --keep ] && keep=1
export FAMILYCLAW_HOST=docker:$name
case $(docker info --format '{{.Architecture}}') in
aarch64 | arm64) export DF_GOARCH=arm64 ;;
*) export DF_GOARCH=amd64 ;;
esac
fails=0
check() {
	if eval "$2"; then echo "PASS $1"; else
		echo "FAIL $1"
		fails=$((fails + 1))
	fi
}
in_c() { docker exec "$name" sh -c "$1"; }
code() { in_c "curl -s -o /dev/null -w '%{http_code}' --max-time 10 $*" || true; }
cleanup() { [ -n "$keep" ] || docker rm -f -v "$name-pg" "$name" >/dev/null 2>&1 || true; }
trap cleanup EXIT

docker build -q -t df3-familyclaw-standin "$kit/test/container" >/dev/null
docker run -d --name "$name" --privileged --cgroupns=host -v /sys/fs/cgroup:/sys/fs/cgroup:rw \
	--tmpfs /run --tmpfs /run/lock df3-familyclaw-standin >/dev/null
i=0
until in_c 'systemctl is-system-running 2>/dev/null | grep -Eq "running|degraded"'; do
	i=$((i + 1))
	[ "$i" -lt 60 ] || {
		echo "systemd did not come up" >&2
		exit 1
	}
	sleep 1
done
check "stand-in Python serves :8888 before the deploy" "[ \"\$(code http://127.0.0.1:8888/health)\" = 200 ]"

log=$root/out/df3-systemd
/bin/rm -rf "$log"
mkdir -p "$log"
model=/tmp/ms-marco-MiniLM-L-12-v2
in_c "mkdir $model"
"$kit/install.sh" >"$log/install-1.txt" 2>&1 && r=0 || r=$?
check "install exits 0" "[ $r = 0 ]"
check "verify: systemd-analyze verify of the installed units" \
	"in_c 'systemd-analyze verify /etc/systemd/system/hindsight-go.service /etc/systemd/system/hsfront.service /etc/systemd/system/hindsight-backup.service /etc/systemd/system/hindsight-backup.timer /etc/systemd/system/hindsight-invariants.service /etc/systemd/system/hindsight-invariants.timer /etc/systemd/system/hindsight-invariants-alert.service /etc/systemd/system/hindsight.service' >'$log/verify.txt' 2>&1"
check "drop-in moves Python to :8889 (EnvironmentFile wins over the unit's own)" \
	"in_c 'grep -q \"\\\"HINDSIGHT_API_PORT\\\": \\\"8889\\\"\" /home/openclaw/python-env.json'"
check "Python's other settings unchanged" "in_c 'grep -q \"openai/gpt-6-luna\" /home/openclaw/python-env.json'"
check "Go env: Python env plus the Go delta (port, DB, worker id, claim filter)" \
	"in_c 'grep -q \"\\\"HINDSIGHT_API_PORT\\\": \\\"8890\\\"\" /home/openclaw/go-env.json && grep -q \"openai/gpt-6-luna\" /home/openclaw/go-env.json && grep -q \"\\\"HINDSIGHT_API_WORKER_ID\\\": \\\"familyclaw-go\\\"\" /home/openclaw/go-env.json && grep -q \"\\\"HINDSIGHT_GO_WORKER_CLAIM_PORTED_ONLY\\\": \\\"true\\\"\" /home/openclaw/go-env.json && grep -q \"postgresql://hindsight:hindsight@127.0.0.1:5432/hindsight\" /home/openclaw/go-env.json'"
check "Go unit: MemoryMax 400M, runs as openclaw" \
	"[ \"\$(in_c 'systemctl show -p MemoryMax --value hindsight-go.service')\" = 419430400 ] && [ \"\$(in_c 'systemctl show -p User --value hindsight-go.service')\" = openclaw ]"
check "hsfront: recall served by Go, reflect replayed to Python" \
	"[ \"\$(code -X POST -d {} http://127.0.0.1:8888/v1/default/banks/family/memories/recall)\" = 200 ] && in_c 'curl -s -X POST -d {} http://127.0.0.1:8888/v1/default/banks/family/reflect' | grep -q '\"served_by\": \"python\"' && in_c 'journalctl -u hsfront.service -o cat --no-pager' | grep -F '/reflect\"' | tail -n 1 | grep -q '\"side\":\"python\".*\"go_status\":501'"
"$kit/status.sh" --expect hybrid >"$log/status-hybrid.txt" 2>&1 && r=0 || r=$?
check "an emptied reranker model directory is removed by the activation" "in_c '[ ! -e $model ]' && grep -q 'has lost its model file' '$log/install-1.txt'"
check "the model directory is out of the age cleaning of /tmp" \
	"in_c 'systemd-tmpfiles --cat-config | grep -qx \"x $model\"'"
check "status.sh --expect hybrid exits 0" "[ $r = 0 ] && grep -q 'side_go' '$log/status-hybrid.txt' && grep -q 'side_python' '$log/status-hybrid.txt'"
check "MCP through hsfront is served by Go (activation and status)" \
	"grep -q 'MCP 200 served by go' '$log/install-1.txt' && grep -qx 'front_mcp_side_8888	go' '$log/status-hybrid.txt'"
go_env=/home/openclaw/.hindsight-go/env
in_c "echo HINDSIGHT_GO_SERVE_MCP=false >>$go_env"
"$kit/status.sh" --expect hybrid >"$log/status-mcp-stale.txt" 2>&1 && r=0 || r=$?
check "status fails while Go serves MCP against its env file" "[ $r = 1 ] && grep -qx 'front_mcp_side_8888	go (want python)' '$log/status-mcp-stale.txt'"
in_c 'systemctl restart hindsight-go.service' && in_c 'until curl -sf -o /dev/null http://127.0.0.1:8890/health; do sleep 1; done'
"$kit/status.sh" --expect hybrid >"$log/status-mcp-python.txt" 2>&1 && r=0 || r=$?
check "HINDSIGHT_GO_SERVE_MCP=false and a Go restart send MCP to Python" \
	"[ $r = 0 ] && grep -qx 'front_mcp_side_8888	python' '$log/status-mcp-python.txt' && in_c 'journalctl -u hsfront.service -o cat --no-pager' | grep -F '\"path\":\"/mcp/family/\"' | tail -n 1 | grep -q '\"side\":\"python\".*\"go_status\":501'"

before=$(in_c 'systemctl show -p InvocationID --value hindsight-go.service')
in_c 'systemctl restart hindsight.service'
sleep 3
after=$(in_c 'systemctl show -p InvocationID --value hindsight-go.service')
check "restarting Python restarts Go (Requires=)" "[ '$before' != '$after' ] && in_c 'systemctl is-active --quiet hindsight-go.service'"

check "pre-deploy dump exists" "in_c 'ls /root/backups/hindsight/hindsight-*-pre-*.dump' >/dev/null"
check "backup timer enabled and waiting" "in_c 'systemctl is-enabled --quiet hindsight-backup.timer && systemctl is-active --quiet hindsight-backup.timer'"
# shellcheck disable=SC2016
in_c 'for d in 01 02 03 04 05 06 07 08 09 10 11 12 13 14 15 16; do touch -d "2026-11-$d 03:00" /root/backups/hindsight/hindsight-202611${d}T030000Z-daily.dump; done'
in_c 'systemctl start hindsight-backup.service'
check "daily backup run keeps the 14 newest daily dumps" \
	"[ \"\$(in_c 'ls /root/backups/hindsight/ | grep -c daily')\" = 14 ] && in_c 'ls /root/backups/hindsight/ | grep -q 20261116T' && ! in_c 'ls /root/backups/hindsight/ | grep -Eq \"202611(01|02|03)T\"' && [ \"\$(in_c 'ls /root/backups/hindsight/ | grep -c pre-')\" -ge 1 ]"

# hindsight-invariants: the real binary; INVARIANTS_WAIT is shortened by a drop-in. state/FILE is under its state directory.
state=/var/lib/hindsight-invariants
in_c "mkdir -p /etc/systemd/system/hindsight-invariants.service.d && printf '[Service]\nEnvironment=INVARIANTS_WAIT=2s\n' >/etc/systemd/system/hindsight-invariants.service.d/wait.conf && systemctl daemon-reload"
inv_run() { # one check; waits for the alert unit
	in_c "systemctl start hindsight-invariants.service" >/dev/null 2>&1 && r=0 || r=$?
	in_c 'while systemctl is-active hindsight-invariants-alert.service | grep -q activating; do sleep 0.2; done'
	"$kit/status.sh" --expect hybrid >"$log/status-invariants.txt" 2>&1 && st=0 || st=$?
}
alert_is() { in_c "cat $state/alerts/\$(date -u +%F)-prod.json" | jq -e "$1" >/dev/null; }
pgsql() { docker exec "$name-pg" psql -U hindsight -d hindsight -X -q -v ON_ERROR_STOP=1 -c "$1"; }
check "invariants timer: daily, 30 min after the backup's" \
	"in_c 'systemctl is-enabled --quiet hindsight-invariants.timer' && [ \"\$(in_c 'systemctl show -p NextElapseUSecRealtime --value hindsight-invariants.timer' | grep -o '..:30:00')\" = 03:30:00 ] && in_c 'systemctl show -p After --value hindsight-invariants.service' | grep -q hindsight-backup.service"
check "status: no invariants report and no alert after the deploy" "grep -qx 'last_invariants	no report' '$log/status-hybrid.txt' && grep -qx 'invariants_alerts	0' '$log/status-hybrid.txt'"
inv_run
check "invariants: Postgres down fails the service, writes the alert and fails status" \
	"[ $r != 0 ] && [ $st = 1 ] && alert_is '.service_result == \"exit-code\" and .exit_status == \"2\" and .report.ok == false and (.report.error | contains(\"refused\"))' && grep -q '^last_invariants	FAILED: could not run (0h ago)' '$log/status-invariants.txt'"
docker run -d --name "$name-pg" --network "container:$name" -e POSTGRES_USER=hindsight -e POSTGRES_PASSWORD=hindsight \
	-e POSTGRES_DB=hindsight pgvector/pgvector:0.8.7-pg18-trixie >/dev/null
i=0
until docker exec "$name-pg" pg_isready -q -h 127.0.0.1 -U hindsight; do
	i=$((i + 1))
	[ "$i" -lt 60 ] || {
		echo "postgres did not come up" >&2
		exit 1
	}
	sleep 1
done
docker exec -i "$name-pg" psql -U hindsight -d hindsight -X -q -v ON_ERROR_STOP=1 \
	<"$root/docs/research/03-schema-public-1.3.0-dim1536.sql" >"$log/schema.txt" 2>&1
in_c "touch -d '-2 hours' $state/alerts/*"
inv_run
check "invariants: a clean database passes; status shows the result and the old alert" \
	"[ $r = 0 ] && [ $st = 0 ] && grep -Eq '^last_invariants	[0-9]+ invariants: [0-9]+ pass, 0 fail, 0 warn, 0 info, 0 skipped \(quiescent\) \(0h ago\)' '$log/status-invariants.txt' && grep -q '^invariants_alerts	1 (last ' '$log/status-invariants.txt' && alert_is '.report.ok == false'"
check "invariants: files are private to openclaw" "[ \"\$(in_c 'stat -L -c %U:%a $state $state/last.json | xargs')\" = 'openclaw:750 openclaw:600' ]"
pgsql "INSERT INTO banks (bank_id) VALUES ('b'); INSERT INTO async_operations (operation_id, bank_id, operation_type, status, task_payload) VALUES (gen_random_uuid(), 'b', 'retain', 'processing', '{}')"
inv_run
check "invariants: a processing row without a worker is named in the alert and in status" \
	"[ $r != 0 ] && [ $st = 1 ] && alert_is '.exit_status == \"1\" and ([.report.results[] | select(.name == \"queue_i1_processing_owned\") | .rows] == [1]) and .report.quiescent == false' && grep -q '^last_invariants	FAILED: .*queue_i1_processing_owned=1' '$log/status-invariants.txt'"
in_c 'mv /usr/local/sbin/hsinvariants /usr/local/sbin/hsinvariants.off'
inv_run
check "invariants: a check without a report still leaves an alert" \
	"[ $r != 0 ] && [ $st = 1 ] && alert_is '.report == null and .exit_status == \"127\"' && grep -q '^last_invariants	FAILED: no report' '$log/status-invariants.txt'"
in_c 'mv /usr/local/sbin/hsinvariants.off /usr/local/sbin/hsinvariants'
pgsql 'DELETE FROM async_operations; DELETE FROM banks'
# shellcheck disable=SC2016
in_c 'cd /var/lib/hindsight-invariants/results && for i in $(seq 10 79); do touch "202601${i}T033000Z-prod.json"; done'
inv_run
check "invariants: green again after the repair; the 60 newest results stay" \
	"[ $r = 0 ] && [ $st = 0 ] && [ \"\$(in_c 'ls $state/results | wc -l')\" = 60 ] && in_c 'ls $state/results' | grep -q 20260179T && ! in_c 'ls $state/results' | grep -q 20260110T"

inv() { in_c "systemctl show -p InvocationID --value $1"; }
recall_by() {
	in_c 'curl -s -X POST -d {} http://127.0.0.1:8888/v1/default/banks/family/memories/recall' | grep -q "\"served_by\": \"$1\"" &&
		in_c 'journalctl -u hsfront.service -o cat --no-pager' | grep -F '/memories/recall"' | tail -n 1 | grep -q "$2"
}
pin_file_has() { in_c "grep -qxF 'HSFRONT_PYTHON_ROUTES=\"$1\"' /home/openclaw/.hindsight-go/hsfront.env"; }
recall_route='POST /v1/default/banks/{bank_id}/memories/recall'
check "hsfront.env installed with no pinned route" "pin_file_has ''"
py0=$(inv hindsight.service) go0=$(inv hindsight-go.service) fr0=$(inv hsfront.service)
"$kit/pin.sh" "$recall_route" >"$log/pin.txt" 2>&1 && r=0 || r=$?
check "pin.sh recall: Python serves it, log side=python reason=pinned, only hsfront restarted" \
	"[ $r = 0 ] && pin_file_has '$recall_route' && recall_by python '\"side\":\"python\",\"reason\":\"pinned\"' && [ \"\$(inv hindsight.service)\" = '$py0' ] && [ \"\$(inv hindsight-go.service)\" = '$go0' ] && [ \"\$(inv hsfront.service)\" != '$fr0' ]"
fr1=$(inv hsfront.service)
"$kit/pin.sh" 'GET /v1/default/banks/{bank_id}/nope' >"$log/pin-bad.txt" 2>&1 && r=0 || r=$?
check "pin.sh rejects an unknown route before touching hsfront" \
	"[ $r != 0 ] && grep -q 'not the METHOD TEMPLATE' '$log/pin-bad.txt' && pin_file_has '$recall_route' && [ \"\$(inv hsfront.service)\" = '$fr1' ]"
"$kit/status.sh" --expect hybrid >"$log/status-pinned.txt" 2>&1 && r=0 || r=$?
check "status.sh shows the pinned route and its requests" \
	"[ $r = 0 ] && grep -qF 'hsfront_pinned_to_python	$recall_route' '$log/status-pinned.txt' && grep -qF 'pinned /v1/default/banks/{bank_id}/memories/recall' '$log/status-pinned.txt'"

"$kit/install.sh" >"$log/install-2.txt" 2>&1 && r=0 || r=$?
check "re-install of the same build is idempotent" "[ $r = 0 ] && grep -q 'already installed' '$log/install-2.txt'"
check "a deploy installs the env file again: MCP back on Go" "grep -q 'MCP 200 served by go' '$log/install-2.txt' && ! in_c 'grep -q SERVE_MCP $go_env'"
check "a deploy keeps the pin; activation accepts a pinned recall" \
	"grep -q 'recall is pinned to Python' '$log/install-2.txt' && pin_file_has '$recall_route' && recall_by python '\"reason\":\"pinned\"'"
"$kit/pin.sh" '' >"$log/unpin.txt" 2>&1 && r=0 || r=$?
check "pin.sh '': recall back on Go" "[ $r = 0 ] && pin_file_has '' && recall_by go '\"side\":\"go\"'"

in_c 'touch /home/openclaw/go-stub-recall-500'
"$kit/install.sh" >"$log/install-fail.txt" 2>&1 && r=0 || r=$?
in_c 'rm -f /home/openclaw/go-stub-recall-500'
check "a failed activation exits 1 and rolls back" "[ $r = 1 ] && grep -q 'rolling back to pure Python' '$log/install-fail.txt'"
"$kit/status.sh" --expect python >"$log/status-after-fail.txt" 2>&1 && r=0 || r=$?
check "after the failed activation: status --expect python exits 0" "[ $r = 0 ]"

"$kit/install.sh" >"$log/install-3.txt" 2>&1 && r=0 || r=$?
check "install again after a rollback" "[ $r = 0 ]"
"$kit/rollback.sh" >"$log/rollback.txt" 2>&1 && r=0 || r=$?
check "rollback.sh exits 0" "[ $r = 0 ] && grep -q 'processing rows still owned by familyclaw-go: 0' '$log/rollback.txt'"
"$kit/status.sh" --expect python >"$log/status-python.txt" 2>&1 && r=0 || r=$?
check "status --expect python exits 0; Python back on :8888" \
	"[ $r = 0 ] && in_c 'grep -q \"\\\"HINDSIGHT_API_PORT\\\": \\\"8888\\\"\" /home/openclaw/python-env.json'"
"$kit/status.sh" --expect hybrid >"$log/status-wrong.txt" 2>&1 && r=0 || r=$?
check "status --expect hybrid fails after the rollback" "[ $r = 1 ]"

echo "systemd: $fails failed (logs in $log)"
[ "$fails" = 0 ] && [ -z "$keep" ] && /bin/rm -rf "$log" "$root/out/deploy"
[ "$fails" = 0 ]
