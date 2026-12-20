#!/usr/bin/env bash
# P6.17a drill (plan phase 6 P6.12 in the D14 form) on a fresh read-only copy of the family database, in an
# Ubuntu 24.04 container with a real systemd, the production hindsight.service and the Python 1.3.0 venv from
# the production freeze (test/drill/Dockerfile); hsfakellm answers chat and embeddings for both servers.
#   pure Python (prod before DF.5) -> install.sh: hybrid -> cutover.sh: go-only -> kill -9 of Go -> kill -9 of the
#   postmaster -> canary -> backup -> reboot -> restore.sh of that backup into an empty instance ->
#   rollback-to-hybrid.sh.
# A prober in the container asks /v1/version on :8888 every 200 ms and counts the postmasters on the data
# directory: downtime per step is the longest run without a 200, and no sample may see two postmasters. Recall
# answers (ids and types of observation,world recalls for corpus/private/queries.yaml) must equal those of the
# hybrid after every step. Private data (dump, answers) stays in out/p617a-drill/private and is deleted at the end.
# --upgrade runs the release upgrade drill of test/drill/upgrade.sh instead (go-only v0.2.1 -> v0.3.0 -> back),
# in out/upgrade-drill.
# Usage: deploy/familyclaw/test/drill.sh --dump FILE [--upgrade] [--keep]
set -euo pipefail
kit=$(cd "$(dirname "$0")/.." && pwd)
root=$(cd "$kit/../.." && pwd)
cd "$root"
dump=
keep=
upgrade=
while [ $# -gt 0 ]; do
	case $1 in
	--dump)
		dump=$2
		shift
		;;
	--keep) keep=1 ;;
	--upgrade) upgrade=1 ;;
	*)
		echo "usage: $0 --dump FILE [--upgrade] [--keep]" >&2
		exit 2
		;;
	esac
	shift
done
[ -f "$dump" ] || {
	echo "drill: --dump FILE (a pg_dump -Fc of familyclaw, scripts/gate/familyclaw-copy.sh --fetch)" >&2
	exit 2
}
name=p617a-drill-$$
out=$root/out/p617a-drill
if [ -n "$upgrade" ]; then
	name=upgrade-drill-$$
	out=$root/out/upgrade-drill
fi
priv=$out/private
export FAMILYCLAW_HOST=docker:$name
case $(docker info --format '{{.Architecture}}') in
aarch64 | arm64) export DF_GOARCH=arm64 ;;
*) export DF_GOARCH=amd64 ;;
esac
PG_BIN=/home/openclaw/.pg0/installation/18.7.0/bin
fails=0
results=()
check() {
	if eval "$2"; then echo "PASS $1"; else
		echo "FAIL $1"
		fails=$((fails + 1))
	fi
	results+=("$1")
}
die() {
	echo "drill: $*" >&2
	exit 1
}
in_c() { docker exec -i "$name" sh -c "$1"; }
cleanup() {
	if [ -n "$keep" ]; then
		echo "drill: kept container $name and $out"
	else
		docker rm -f -v "$name" >/dev/null 2>&1 || true
		/bin/rm -rf "$priv" "$root/out/deploy"
	fi
}
trap cleanup EXIT
now_ms() { in_c 'date +%s%3N'; }
wait_up() { # PORT PATH SECONDS
	local n=0
	until in_c "curl -sf -o /dev/null --max-time 5 http://127.0.0.1:$1$2"; do
		n=$((n + 1))
		[ "$n" -lt "$3" ] || return 1
		sleep 1
	done
}
wait_systemd() {
	local n=0
	until in_c 'systemctl is-system-running 2>/dev/null | grep -Eq "running|degraded"'; do
		n=$((n + 1))
		[ "$n" -lt 120 ] || return 1
		sleep 1
	done
}
pgq() { in_c "PGPASSWORD=hindsight PGOPTIONS='-c default_transaction_read_only=on' $PG_BIN/psql -X -q -At -h 127.0.0.1 -p 5432 -U hindsight -d hindsight -c \"$1\""; }
counts() { # FILE: row count of every public table but llm_requests (each server start traces its LLM probe there)
	pgq "SELECT string_agg(format('select %L, count(*) from %I', tablename, tablename), ' union all ' ORDER BY tablename) FROM pg_tables WHERE schemaname = 'public' AND tablename <> 'llm_requests'" >"$priv/counts.sql"
	pgq "$(cat "$priv/counts.sql") order by 1" >"$1"
}
snap() { # NAME: recall answers through :8888
	in_c "/usr/local/bin/hs-snap /root/drill-queries.txt /root/snap-$1.txt"
	docker cp -q "$name:/root/snap-$1.txt" "$priv/snap-$1.txt"
}
same_snap() { cmp -s "$priv/snap-hybrid.txt" "$priv/snap-$1.txt"; }
snap_diff() { paste -d '\t' "$priv/snap-hybrid.txt" "$priv/snap-$1.txt" | awk -F '\t' '$1 != $2' | wc -l | tr -d ' '; }
mark() { marks+=("$1 $2 $3"); } # STEP START_MS END_MS
marks=()
finish() { # GATED_STEPS: downtime and postmasters from the prober; the steps named must stay within 60 s
	local gated=$1
	docker cp -q "$name:/var/log/hs-probe.log" "$out/probe.log"
	check "no sample saw two postmasters on the data directory ($(wc -l <"$out/probe.log" | tr -d ' ') samples)" \
		"[ \"\$(awk '\$3 > 1' '$out/probe.log' | wc -l | tr -d ' ')\" = 0 ]"
	: >"$out/downtime.tsv"
	for m in "${marks[@]}"; do
		# shellcheck disable=SC2086
		set -- $m
		awk -v s="$1" -v a="$2" -v b="$3" '
			$1 >= a && $1 <= b + 2000 { if ($2 == 200) { if (down) { gap = $1 - first; if (gap > max) max = gap; down = 0 } } else if (!down) { down = 1; first = $1 } }
			END { printf "%s\t%.1f\n", s, max / 1000 }' "$out/probe.log" >>"$out/downtime.tsv"
	done
	sed 's/^/  downtime_s  /' "$out/downtime.tsv"
	check "downtime of $gated at most 60 s" \
		"awk -F '\t' -v g=' $gated ' 'index(g, \" \" \$1 \" \") && \$2 > 60 { bad = 1 } END { exit bad }' '$out/downtime.tsv'"

	jq -n --argjson fails "$fails" --argjson checks "${#results[@]}" --rawfile dt "$out/downtime.tsv" \
		'{ok: ($fails == 0), checks: $checks, failed: $fails,
		  downtime_s: ($dt | split("\n") | map(select(length > 0) | split("\t") | {(.[0]): (.[1] | tonumber)}) | add)}' >"$out/summary.json"
	echo "drill: $fails failed of ${#results[@]} checks (summary $out/summary.json)"
	[ "$fails" = 0 ]
}

/bin/rm -rf "$out"
mkdir -p "$priv"
chmod 700 "$out" "$priv"
.venv-ref/bin/python -I -c '
import sys, yaml
for q in yaml.safe_load(open(sys.argv[1]))["queries"]:
    print(" ".join(q["query"].split()))' corpus/private/queries.yaml >"$priv/queries.txt"

ctx=$out/image
mkdir -p "$ctx"
cp "$kit/test/drill/Dockerfile" "$kit/test/drill/hindsight.service" harness/ref/requirements-prod.txt "$ctx/"
docker build -q -t p617a-familyclaw "$ctx" >/dev/null
GOOS=linux GOARCH=$DF_GOARCH CGO_ENABLED=0 go build -trimpath -o "$out/bin/" ./cmd/hsfakellm
docker run -d --name "$name" --hostname familyclaw --privileged --cgroupns=host -v /sys/fs/cgroup:/sys/fs/cgroup:rw \
	--tmpfs /run --tmpfs /run/lock p617a-familyclaw >/dev/null
wait_systemd || die "systemd did not come up"

# hsfakellm, the production env file shape with the fake upstream, the prober and the snapshot helper
docker cp -q "$out/bin/hsfakellm" "$name:/usr/local/bin/hsfakellm"
{
	cat "$kit/test/container/python.env"
	printf '%s\n' HINDSIGHT_API_LLM_BASE_URL=http://127.0.0.1:18080/v1 HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai \
		HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL=openai/text-embedding-3-small HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=dummy \
		HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=http://127.0.0.1:18080/v1
} >"$out/env"
docker cp -q "$out/env" "$name:/home/openclaw/.hindsight-server/env"
docker cp -q "$priv/queries.txt" "$name:/root/drill-queries.txt"
docker cp -q "$kit/test/drill/reembed.sh" "$name:/usr/local/bin/hs-reembed"
in_c 'cat >/etc/systemd/system/hsfakellm.service' <<'UNIT'
[Unit]
Description=hsfakellm: chat and embeddings for the drill
Before=hindsight.service hindsight-go.service
[Service]
ExecStart=/usr/local/bin/hsfakellm -port 18080 -reflect
Restart=always
[Install]
WantedBy=multi-user.target
UNIT
in_c 'cat >/usr/local/bin/hs-probe && chmod 0755 /usr/local/bin/hs-probe' <<'PROBE'
#!/bin/sh
# one line every 200 ms: epoch_ms, HTTP status of /v1/version on :8888, postmasters on the data directory (a
# backend that still has the postmaster's command line right after the fork is not counted)
d=/home/openclaw/.pg0/instances/hindsight/data
while :; do
	c=$(curl -s -o /dev/null -w '%{http_code}' --max-time 1 http://127.0.0.1:8888/v1/version)
	p=$(ps -eo pid=,ppid=,args= | awk -v d="$d" '$3 ~ /\/postgres$/ && $4 == "-D" && $5 == d { pm[$1] = $2 }
		END { n = 0; for (x in pm) if (!(pm[x] in pm)) n++; print n }')
	echo "$(date +%s%3N) $c $p" >>/var/log/hs-probe.log
	sleep 0.2
done
PROBE
in_c 'cat >/etc/systemd/system/hs-probe.service' <<'UNIT'
[Unit]
Description=drill prober
[Service]
ExecStart=/usr/local/bin/hs-probe
Restart=always
[Install]
WantedBy=multi-user.target
UNIT
in_c 'cat >/usr/local/bin/hs-snap && chmod 0755 /usr/local/bin/hs-snap' <<'SNAP'
#!/bin/sh
# hs-snap QUERIES OUT: per query, the ids and types of an observation,world recall on bank family through :8888
: >"$2"
while IFS= read -r q; do
	body=$(jq -cn --arg q "$q" '{query: $q, types: ["observation", "world"], budget: "mid", max_tokens: 4096}')
	curl -s --max-time 60 -X POST -H 'Content-Type: application/json' -d "$body" \
		http://127.0.0.1:8888/v1/default/banks/family/memories/recall |
		jq -c 'if has("results") then [.results[] | [.id, .type]] else "error" end' >>"$2" || echo error >>"$2"
done <"$1"
SNAP
in_c 'chown openclaw:openclaw /home/openclaw/.hindsight-server/env && chmod 0600 /home/openclaw/.hindsight-server/env && systemctl daemon-reload && systemctl enable -q --now hsfakellm.service'

# the family copy in the pg0 instance "hindsight", then pure Python on :8888 as before DF.5
docker cp -q "$dump" "$name:/root/familyclaw-copy.dump"
pg0=/home/openclaw/.hindsight-server/venv/lib/python3.12/site-packages/pg0/bin/pg0
in_c "chmod 0644 /root/familyclaw-copy.dump && runuser -u openclaw -- env HOME=/home/openclaw $pg0 start --name hindsight --username hindsight --password hindsight --database hindsight >/dev/null"
in_c "PGPASSWORD=hindsight $PG_BIN/pg_restore --no-owner --exit-on-error -h 127.0.0.1 -p 5432 -U hindsight -d hindsight /root/familyclaw-copy.dump && rm /root/familyclaw-copy.dump"
in_c 'chmod 0755 /usr/local/bin/hs-reembed && hs-reembed' >"$out/reembed.txt"
in_c "runuser -u openclaw -- env HOME=/home/openclaw $pg0 stop --name hindsight >/dev/null"
if [ -n "$upgrade" ]; then
	# shellcheck source=deploy/familyclaw/test/drill/upgrade.sh
	. "$kit/test/drill/upgrade.sh"
	finish "upgrade rollback failed-upgrade"
	exit
fi
in_c 'systemctl enable -q --now hindsight.service'
wait_up 8888 /health 600 || die "Python did not come up on :8888 ($(in_c 'journalctl -u hindsight -n 20 -o cat' | tail -n 5))"
in_c 'systemctl enable -q --now hs-probe.service'
counts "$priv/counts-copy.txt"
check "pure Python on :8888 serves the family copy (bank family, $(awk -F'|' '$1 == "memory_units" {print $2}' "$priv/counts-copy.txt") memory units)" \
	"[ \"\$(awk -F'|' '\$1 == \"memory_units\" {print \$2}' '$priv/counts-copy.txt')\" -gt 0 ]"

# 1. hybrid, as on prod since DF.5
t0=$(now_ms)
"$kit/install.sh" >"$out/install.txt" 2>&1 && r=0 || r=$?
mark install "$t0" "$(now_ms)"
check "install.sh: hybrid" "[ $r = 0 ]"
[ "$r" = 0 ] || die "install.sh failed ($out/install.txt)"
"$kit/status.sh" --expect hybrid >"$out/status-hybrid.txt" 2>&1 && r=0 || r=$?
check "status.sh --expect hybrid; pg0 in hindsight.service" "[ $r = 0 ] && grep -qx 'pg0_owner	hindsight.service' '$out/status-hybrid.txt'"
snap hybrid
check "the family copy re-embedded with hsfakellm ($(cat "$out/reembed.txt"))" "grep -q 're-embedded [1-9]' '$out/reembed.txt'"
check "hybrid: $(wc -l <"$priv/snap-hybrid.txt" | tr -d ' ') recalls answered, $(grep -cv '^\[\]$' "$priv/snap-hybrid.txt") with results" \
	"! grep -q error '$priv/snap-hybrid.txt' && grep -qv '^\[\]$' '$priv/snap-hybrid.txt'"

# 2. cutover
t0=$(now_ms)
"$kit/cutover.sh" --window-days 0 --queries /root/drill-queries.txt >"$out/cutover.txt" 2>&1 && r=0 || r=$?
mark cutover "$t0" "$(now_ms)"
check "cutover.sh: exit 0 ($(grep -o 'downtime_s [0-9.]*' "$out/cutover.txt" || true))" "[ $r = 0 ]"
[ "$r" = 0 ] || die "cutover.sh failed ($out/cutover.txt)"
"$kit/status.sh" --expect go-only >"$out/status-go-only.txt" 2>&1 && r=0 || r=$?
check "status.sh --expect go-only: Go on :8888 owns the only postmaster, Python and hsfront disabled" "[ $r = 0 ]"
check "the Python venv and its unit stay on disk" \
	"in_c '[ -x /home/openclaw/.hindsight-server/venv/bin/hindsight-api ] && [ -f /etc/systemd/system/hindsight.service ] && [ -f /home/openclaw/.hindsight-server/env ]'"
snap go-only
check "go-only: recall answers equal the hybrid's ($(snap_diff go-only) differ)" "same_snap go-only"

# 3. kill -9 of Go
pid=$(in_c 'systemctl show -p MainPID --value hindsight-go.service')
t0=$(now_ms)
in_c 'systemctl kill -s KILL --kill-whom=main hindsight-go.service'
sleep 2
wait_up 8888 /health 300 || true
mark kill-go "$t0" "$(now_ms)"
"$kit/status.sh" --expect go-only >"$out/status-kill-go.txt" 2>&1 && r=0 || r=$?
check "kill -9 of Go: a new Go owns pg0 again" "[ $r = 0 ] && [ \"\$(in_c 'systemctl show -p MainPID --value hindsight-go.service')\" != '$pid' ]"

# 4. kill -9 of the postmaster
pm=$(in_c "head -n 1 /home/openclaw/.pg0/instances/hindsight/data/postmaster.pid")
t0=$(now_ms)
in_c "kill -9 $pm"
sleep 3
wait_up 8888 /health 300 || true
mark kill-postmaster "$t0" "$(now_ms)"
"$kit/status.sh" --expect go-only >"$out/status-kill-pg.txt" 2>&1 && r=0 || r=$?
check "kill -9 of the postmaster: Go saw it, exited and came back with pg0" \
	"[ $r = 0 ] && in_c 'journalctl -u hindsight-go.service -o cat --no-pager | grep -c \"is no longer running; shutting down\"' >/dev/null"
counts "$priv/counts-after-kills.txt"
check "the kills lost no row" "cmp -s '$priv/counts-copy.txt' '$priv/counts-after-kills.txt'"
snap kills
check "after the kills: recall answers equal the hybrid's ($(snap_diff kills) differ)" "same_snap kills"

# 5. canary (Go runs every task alone) and the go-only backup
"$kit/canary.sh" 4 >"$out/canary.txt" 2>&1 && r=0 || r=$?
check "canary.sh in go-only: Go retain, consolidation, refresh; bank deleted" "[ $r = 0 ]"
in_c 'systemctl start hindsight-backup.service'
backup=$(in_c 'ls -1t /root/backups/hindsight/hindsight-*-daily.dump | head -n 1')
counts "$priv/counts-backup.txt"
check "backup in go-only: $(basename "$backup"), pg_restore --list ok" "[ -n '$backup' ] && in_c '$PG_BIN/pg_restore --list $backup >/dev/null'"

# 6. reboot
t0=$(now_ms)
t_boot=$(in_c 'date +%s')
docker restart -t 120 "$name" >/dev/null
wait_systemd || die "systemd did not come back after the reboot"
wait_up 8888 /health 300 || true
mark reboot "$t0" "$(now_ms)"
"$kit/status.sh" --expect go-only >"$out/status-reboot.txt" 2>&1 && r=0 || r=$?
check "reboot: go-only again, Go started pg0 itself" \
	"[ $r = 0 ] && in_c 'journalctl -u hindsight-go.service --since @$t_boot -o cat --no-pager | grep -c \"PostgreSQL started: \"' >/dev/null"
check "reboot: the shutdown stopped Postgres cleanly" \
	"in_c 'cat /home/openclaw/.pg0/instances/hindsight/data/log/postgresql-*.log | grep \"database system was\" | tail -n 1' | grep -c 'shut down at' >/dev/null"
snap reboot
check "after the reboot: recall answers equal the hybrid's ($(snap_diff reboot) differ)" "same_snap reboot"

# 7. restore of the go-only backup into an empty instance
t0=$(now_ms)
"$kit/restore.sh" --yes "$(basename "$backup")" >"$out/restore.txt" 2>&1 && r=0 || r=$?
mark restore "$t0" "$(now_ms)"
check "restore.sh: exit 0, the old instance kept aside" \
	"[ $r = 0 ] && in_c 'ls -d /home/openclaw/.pg0/instances/hindsight.pre-restore-*' >/dev/null"
[ "$r" = 0 ] || die "restore.sh failed ($out/restore.txt)"
"$kit/status.sh" --expect go-only >"$out/status-restore.txt" 2>&1 && r=0 || r=$?
check "status.sh --expect go-only after the restore" "[ $r = 0 ]"
counts "$priv/counts-restore.txt"
check "the restored instance has the backup's row counts" "cmp -s '$priv/counts-backup.txt' '$priv/counts-restore.txt'"
snap restore
check "after the restore: recall answers equal the hybrid's ($(snap_diff restore) differ)" "same_snap restore"
in_c 'systemctl start hindsight-invariants.service' && r=0 || r=$?
check "invariants on the restored database" "[ $r = 0 ]"

# 8. back to the hybrid
t_hyb=$(in_c 'date +%s')
t0=$(now_ms)
"$kit/rollback-to-hybrid.sh" >"$out/to-hybrid.txt" 2>&1 && r=0 || r=$?
mark to-hybrid "$t0" "$(now_ms)"
check "rollback-to-hybrid.sh: exit 0" "[ $r = 0 ]"
"$kit/status.sh" --expect hybrid >"$out/status-back.txt" 2>&1 && r=0 || r=$?
check "status.sh --expect hybrid; pg0 in hindsight.service again" "[ $r = 0 ] && grep -qx 'pg0_owner	hindsight.service' '$out/status-back.txt'"
check "Python after the return: no migration, no dimension mismatch" \
	"[ \"\$(in_c 'journalctl -u hindsight.service --since @$t_hyb -o cat --no-pager | grep -Ec \"Running upgrade|dimension mismatch\" || true')\" = 0 ]"
snap back
check "back in the hybrid: recall answers equal the hybrid's ($(snap_diff back) differ)" "same_snap back"

finish "cutover to-hybrid"
