#!/bin/sh
# The kit against a real systemd: an ubuntu:24.04 container (test/container) stands in for familyclaw, with
# the production hindsight.service and env file shape around a stub server, pg tool stubs and a test drop-in
# that runs a stub in place of the Go binary (the real hsfront runs). Through FAMILYCLAW_HOST=docker:<name>:
# systemd-analyze verify, install -> status --expect hybrid -> restart propagation -> backup timer and
# pruning -> idempotent re-install -> failed activation rolls back -> install -> rollback -> status python.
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
cleanup() { [ -n "$keep" ] || docker rm -f "$name" >/dev/null 2>&1 || true; }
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
"$kit/install.sh" >"$log/install-1.txt" 2>&1 && r=0 || r=$?
check "install exits 0" "[ $r = 0 ]"
check "verify: systemd-analyze verify of the installed units" \
	"in_c 'systemd-analyze verify /etc/systemd/system/hindsight-go.service /etc/systemd/system/hsfront.service /etc/systemd/system/hindsight-backup.service /etc/systemd/system/hindsight-backup.timer /etc/systemd/system/hindsight.service' >'$log/verify.txt' 2>&1"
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
check "status.sh --expect hybrid exits 0" "[ $r = 0 ] && grep -q 'side_go' '$log/status-hybrid.txt' && grep -q 'side_python' '$log/status-hybrid.txt'"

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

"$kit/install.sh" >"$log/install-2.txt" 2>&1 && r=0 || r=$?
check "re-install of the same build is idempotent" "[ $r = 0 ] && grep -q 'already installed' '$log/install-2.txt'"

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
