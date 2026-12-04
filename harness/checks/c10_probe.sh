#!/usr/bin/env bash
# C10 probe (Linux only): pg0's postgres exec'd directly under libfaketime with a clock file.
# Usage: c10_probe.sh <pg bin dir> <libfaketime.so> <out dir>; writes <out>/result.json, exit 0 if all ok.
set -euo pipefail
pgbin=$1 lib=$2 out=$3
[ "$(uname)" = Linux ] || { echo "c10_probe.sh: Linux only" >&2; exit 2; }
mkdir -p "$out"
pid=
work=$(mktemp -d)
trap 'kill "$pid" 2>/dev/null; wait "$pid" 2>/dev/null; rm -rf "$work"' EXIT
clockf=$work/clock.txt
t0='2026-03-01 09:00:00'
t1='2026-03-02 09:00:00'
printf '%s\n' "$t0" > "$clockf"

locale=en_US.UTF-8
locale -a 2>/dev/null | grep -qix 'en_US.utf8' || locale=C.UTF-8
PATH=/usr/bin:/bin TZ=UTC LC_ALL=$locale "$pgbin/initdb" -D "$work/data" -U hindsight --auth=trust \
	--encoding=UTF8 --locale=$locale --no-sync > "$work/initdb.log" 2>&1
port=55432
# Direct exec, no shell in between (as pgctl does; 14 §6.2).
env -i PATH=/usr/bin:/bin TZ=UTC LC_ALL=$locale LD_PRELOAD="$lib" FAKETIME_TIMESTAMP_FILE="$clockf" \
	FAKETIME_NO_CACHE=1 FAKETIME_DONT_FAKE_MONOTONIC=1 \
	"$pgbin/postgres" -D "$work/data" -c port=$port -c listen_addresses=127.0.0.1 \
	-c unix_socket_directories= -c fsync=off -c timezone=UTC > "$work/postgres.log" 2>&1 &
pid=$!
q() { PATH=/usr/bin:/bin "$pgbin/psql" -X -q -At -h 127.0.0.1 -p $port -U hindsight -d postgres -c "$1"; }
for _ in $(seq 100); do q 'SELECT 1' > /dev/null 2>&1 && break; sleep 0.1; done

ok=true
checks=()
check() { # name want got
	local pass=false
	[ "$2" = "$3" ] && pass=true || ok=false
	checks+=("{\"name\":\"$1\",\"want\":\"$2\",\"got\":\"$3\",\"ok\":$pass}")
	printf '%-5s %-28s want %-26s got %s\n' "$([ $pass = true ] && echo ok || echo FAIL)" "$1" "$2" "$3"
}
ts() { printf "to_char(%s AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS')" "$1"; }
check "t0/now()" "$t0" "$(q "SELECT $(ts 'now()')")"
check "t0/clock_timestamp()" "$t0" "$(q "SELECT $(ts 'clock_timestamp()')")"
check "t0/statement_timestamp()" "$t0" "$(q "SELECT $(ts 'statement_timestamp()')")"
printf '%s\n' "$t1" > "$clockf"
check "t1/now() next transaction" "$t1" "$(q "SELECT $(ts 'now()')")"
q 'CREATE EXTENSION vector' > /dev/null
check "vector cosine distance" "0" "$(q "SELECT '[1,2,3]'::vector <=> '[2,4,6]'::vector")"
check "vector(3) round trip" "[1,2,3]" "$(q "SELECT '[1,2,3]'::vector(3)")"
check "DEFAULT now() row" "$t1" "$(q "CREATE TABLE t (id uuid DEFAULT gen_random_uuid(), at timestamptz DEFAULT now()); INSERT INTO t DEFAULT VALUES; SELECT $(ts 'at') FROM t")"
check "gen_random_uuid() v4" "4" "$(q "SELECT substr(gen_random_uuid()::text, 15, 1)")"
check "two uuids differ" "2" "$(q "SELECT count(DISTINCT u) FROM (SELECT gen_random_uuid() u FROM generate_series(1,2)) s")"

ver=$(q 'SHOW server_version')
vec=$(q "SELECT extversion FROM pg_extension WHERE extname = 'vector'")
ftver=$(dpkg-query -W -f '${Version}' libfaketime 2>/dev/null || echo unknown)
summary="postgres $ver (pgvector $vec) exec'd directly under LD_PRELOAD libfaketime $ftver: ${#checks[@]} checks, all ok: $ok"
printf '{"id":"C10","platform":"%s","expected":%s,"summary":"%s","details":{"os":"%s","server_version":"%s","pgvector":"%s","libfaketime":"%s","locale":"%s","checks":[%s]}}\n' \
	"$(uname -s | tr "[:upper:]" "[:lower:]")/$(uname -m)" "$ok" "$summary" "$(. /etc/os-release && echo "$PRETTY_NAME")" "$ver" "$vec" \
	"$ftver" "$locale" "$(IFS=,; echo "${checks[*]}")" > "$out/result.json"
$ok
